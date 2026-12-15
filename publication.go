// Copyright 2026 Andromeda Robotics.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/server-sdk-go/v2/pkg/cloudagents"
)

const publicationKey = "publication_id"

type binding struct {
	ID      string `json:"agentId"`
	Name    string `json:"agentName"`
	Version string `json:"version"`
}

func identity(a *livekit.AgentInfo) binding {
	return binding{a.GetAgentId(), a.GetAgentName(), a.GetVersion()}
}

type receipt struct {
	Project       string   `json:"project"`
	AgentID       string   `json:"agent_id"`
	PublicationID string   `json:"publication_id"`
	Previous      binding  `json:"previous_agent"`
	Verified      *binding `json:"verified_agent,omitempty"`
	NewVersion    string   `json:"new_version,omitempty"`
	Phase         string   `json:"phase"`
	ExitCode      int      `json:"exit_code"`
	State         string   `json:"agent_state,omitempty"`
	// A version allocated by the registry is not proof the upload became current.
	UploadObserved bool `json:"upload_observed,omitempty"`
}

type reportFile struct {
	*os.Root
	path string
}

func openReport(path string) (reportFile, error) {
	if !filepath.IsLocal(path) || filepath.Clean(path) == "." {
		return reportFile{}, errors.New("REPORT_PATH must name a workspace-relative file")
	}
	workspace := os.Getenv("GITHUB_WORKSPACE")
	if workspace == "" {
		workspace = "."
	}
	root, err := os.OpenRoot(workspace)
	return reportFile{root, filepath.Clean(path)}, err
}

// Invalidate prior observations before parsing credentials or contacting the service.
func (f reportFile) beginRecovery() (*receipt, error) {
	data, err := f.ReadFile(f.path)
	if err != nil {
		return nil, err
	}
	var r receipt
	if err = json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	r.State = "unknown"
	if err = f.save(&r, false); err != nil {
		return nil, err
	}
	if r.AgentID == "" || r.AgentID != r.Previous.ID || r.Previous.Version == "" || r.Previous.Name == "" || r.PublicationID == "" || r.Project == "" || r.NewVersion == r.Previous.Version {
		return nil, errors.New("invalid publication receipt")
	}
	return &r, nil
}

// Publish a complete fsynced file. Link on first write refuses concurrent or stale receipts.
func (f reportFile) save(r *receipt, initial bool) error {
	dir := filepath.Dir(f.path)
	if err := f.MkdirAll(dir, 0700); err != nil {
		return err
	}
	temp := filepath.Join(dir, ".publication-"+rand.Text())
	file, err := f.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Remove(temp)
	err = json.NewEncoder(file).Encode(r)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if initial {
		err = f.Link(temp, f.path)
	} else {
		err = f.Rename(temp, f.path)
	}
	if err != nil {
		return err
	}
	d, err := f.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func inventory(ctx context.Context, c *cloudagents.Client, id string) (*livekit.AgentInfo, error) {
	if id == "" {
		return nil, errors.New("missing agent ID")
	}
	res, err := c.ListAgents(ctx, &livekit.ListAgentsRequest{AgentId: id})
	if err != nil {
		return nil, err
	}
	var target *livekit.AgentInfo
	for _, a := range res.GetAgents() {
		if a.GetAgentId() == id {
			if target != nil {
				return nil, fmt.Errorf("ambiguous agent %s", id)
			}
			target = a
		}
	}
	if target == nil {
		return nil, fmt.Errorf("agent %s not found", id)
	}
	return target, nil
}

func (r *receipt) observe(ctx context.Context, c *cloudagents.Client) (string, *livekit.AgentInfo, error) {
	// Read current inventory last; history alone does not identify the serving build.
	history, herr := c.ListAgentVersions(ctx, &livekit.ListAgentVersionsRequest{AgentId: r.AgentID})
	a, err := inventory(ctx, c, r.AgentID)
	if err != nil {
		return "unknown", nil, err
	}
	if a.AgentName == "" || a.Version == "" {
		return "unknown", a, errors.New("inventory has no dispatch name or version")
	}
	if a.AgentName != r.Previous.Name {
		return "foreign", a, nil
	}
	if a.Version == r.Previous.Version {
		return "previous", a, nil
	}
	if r.NewVersion != "" && a.Version != r.NewVersion {
		return "foreign", a, nil
	}
	if herr != nil {
		return "unknown", a, herr
	}
	var owned string
	currentListed := false
	for _, v := range history.GetVersions() {
		if v.GetVersion() == a.Version {
			if currentListed {
				return "unknown", a, errors.New("ambiguous current version in history")
			}
			currentListed = true
		}
		if v.GetAttributes()[publicationKey] == r.PublicationID {
			if owned != "" || v.GetVersion() == "" {
				return "unknown", a, errors.New("publication does not identify a unique version")
			}
			owned = v.Version
		}
	}
	if owned == a.Version {
		return "uploaded", a, nil
	}
	if currentListed || owned != "" {
		return "foreign", a, nil
	}
	return "unknown", a, errors.New("current version not visible in history")
}

func productionReady(a *livekit.AgentInfo, version string) bool {
	if version == "" || a.GetVersion() != version {
		return false
	}
	return deploymentStatus(a, "", version) == nil
}

// Retry transient reads and rollout lag, retaining the last diagnostic at timeout.
func poll(ctx context.Context, check func() (bool, error)) error {
	for {
		done, err := check()
		if done {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(5 * time.Second):
		}
	}
}

func (r *receipt) recover(c *cloudagents.Client, f reportFile, restore bool, timeout time.Duration) (result error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	defer func() { result = errors.Join(result, f.save(r, false)) }()
	observe := func(ctx context.Context) (*livekit.AgentInfo, error) {
		state, a, err := r.observe(ctx, c)
		r.State = state
		if state == "uploaded" {
			r.UploadObserved = true
			r.NewVersion = a.Version
		}
		return a, err
	}
	if !restore {
		_, err := observe(ctx)
		return err
	}
	// Before observing the upload as current, a previous build is only a snapshot:
	// an accepted manifest may still replace it. Wait rather than declaring success.
	err := poll(ctx, func() (bool, error) {
		a, err := observe(ctx)
		if err != nil {
			return false, err
		}
		switch r.State {
		case "uploaded":
			return true, nil
		case "previous":
			return r.UploadObserved && productionReady(a, r.Previous.Version), nil
		default:
			return true, errors.New("foreign agent; refusing rollback")
		}
	})
	if err != nil || r.State == "previous" {
		return err
	}

	// A killed process must leave both the historical ownership proof and an
	// unknown current outcome. Re-read ownership immediately before the mutation.
	r.State = "unknown"
	if err = f.save(r, false); err != nil {
		return err
	}
	a, err := observe(ctx)
	if err != nil {
		return err
	}
	if r.State != "uploaded" {
		if r.State == "previous" && productionReady(a, r.Previous.Version) {
			return nil
		}
		return errors.New("ownership changed before rollback")
	}
	resp, rollbackErr := c.RollbackAgent(ctx, &livekit.RollbackAgentRequest{AgentId: r.AgentID, Version: r.Previous.Version})
	if rollbackErr == nil && !resp.GetSuccess() {
		rollbackErr = errors.New("rollback rejected: " + resp.GetMessage())
	}
	// Even a timed-out RPC may have been accepted. Observe under a fresh deadline.
	verify, stop := context.WithTimeout(context.Background(), timeout)
	defer stop()
	return poll(verify, func() (bool, error) {
		a, err := observe(verify)
		if err != nil {
			return false, errors.Join(rollbackErr, err)
		}
		switch r.State {
		case "previous":
			return productionReady(a, r.Previous.Version), nil
		case "uploaded":
			return rollbackErr != nil, rollbackErr
		default:
			return true, errors.Join(rollbackErr, errors.New("foreign agent after rollback"))
		}
	})
}

func deployPublication(c *cloudagents.Client, f reportFile, project, id, archive string, secrets []*livekit.AgentSecret, attrs map[string]string, timeout time.Duration) error {
	if _, ok := attrs[publicationKey]; ok {
		return errors.New("publication_id is reserved in receipt mode")
	}
	ctx := context.Background()
	a, err := inventory(ctx, c, id)
	if err != nil {
		return err
	}
	if a.AgentName == "" || a.Version == "" {
		return errors.New("cannot snapshot without dispatch name and build version")
	}
	r := receipt{Project: project, AgentID: id, Previous: identity(a), PublicationID: rand.Text(), Phase: "uploading", ExitCode: 1}
	if err := f.save(&r, true); err != nil {
		return err
	}
	attrs = maps.Clone(attrs)
	if attrs == nil {
		attrs = map[string]string{}
	}
	attrs[publicationKey] = r.PublicationID
	version, err := deployArchive(ctx, c, id, archive, "", secrets, attrs)
	if err != nil {
		return err
	}
	if version == "" || version == r.Previous.Version {
		return errors.New("upload did not return a distinct build version")
	}
	r.NewVersion = version
	r.Phase = "verifying"
	if err = f.save(&r, false); err != nil {
		return err
	}
	if err = writeBuildVersion(version); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return poll(ctx, func() (bool, error) {
		state, a, err := r.observe(ctx, c)
		if err != nil {
			return false, err
		}
		if state == "foreign" {
			return true, errors.New("agent no longer matches publication")
		}
		if state != "uploaded" {
			return false, errors.New("upload not yet current")
		}
		if !productionReady(a, version) {
			if !r.UploadObserved {
				r.UploadObserved = true
				if err := f.save(&r, false); err != nil {
					return true, err
				}
			}
			return false, errors.New("uploaded build is not ready")
		}
		b := identity(a)
		r.Verified = &b
		r.Phase = "complete"
		r.ExitCode = 0
		r.UploadObserved = true
		return true, f.save(&r, false)
	})
}
