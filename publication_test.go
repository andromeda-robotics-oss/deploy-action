// Copyright 2026 Andromeda Robotics.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/livekit/protocol/livekit"
	"google.golang.org/protobuf/proto"
)

func TestRecoveryOperations(t *testing.T) {
	for _, tc := range []struct {
		name, op, current, change, rollback, state string
		duplicate, observed, fail                  bool
		calls                                      int
	}{
		{name: "inspect unique upload", op: "inspect", current: "new", state: "uploaded"},
		{name: "inspect previous only says what is running", op: "inspect", current: "old", state: "previous"},
		{name: "duplicate publication", op: "inspect", current: "new", duplicate: true, state: "unknown", fail: true},
		{name: "incomplete upload not yet current", op: "restore", current: "old", state: "previous", fail: true},
		{name: "ownership changes before rollback", op: "restore", current: "new", change: "renamed", state: "foreign", fail: true},
		{name: "conflicting ownership of current build", op: "restore", current: "new", change: "conflicting-attributes", state: "unknown", fail: true},
		{name: "publisher changes before rollback", op: "restore", current: "new", change: "other-publisher", state: "foreign", fail: true},
		{name: "rollback accepted but not yet ready", op: "restore", current: "new", rollback: "not-ready", state: "previous", fail: true, calls: 1},
		{name: "foreign version", op: "restore", current: "different", state: "foreign", fail: true},
		{name: "rejected rollback", op: "restore", current: "new", rollback: "rejected", state: "uploaded", fail: true, calls: 1},
		{name: "lost response after rollback", op: "restore", current: "new", rollback: "accepted-error", state: "previous", calls: 1},
		{name: "previous already restored", op: "restore", current: "old", observed: true, state: "previous"},
		{name: "no matching agent", op: "inspect", current: "missing", state: "unknown", fail: true},
		{name: "authentication setup fails before inspect", op: "inspect", current: "no-credentials", state: "unknown", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "receipt.json")
			current := tc.current
			count, rollbacks := 0, 0
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				data, _ := io.ReadAll(r.Body)
				var reply proto.Message
				switch filepath.Base(r.URL.Path) {
				case "ListAgents":
					var req livekit.ListAgentsRequest
					if proto.Unmarshal(data, &req) != nil || req.AgentId != "CA_target" {
						t.Error("wrong inventory request")
					}
					count++
					name := "dispatch"
					if count >= 2 && tc.change == "renamed" {
						name = tc.change
					}
					id := "CA_target"
					if current == "missing" {
						id = "CA_unrelated"
					}
					a := &livekit.AgentInfo{AgentId: id, AgentName: name, Version: current, AgentDeployments: []*livekit.AgentDeployment{{Status: "Running", Version: current, Replicas: int32(count)}}}
					if current == "old" && tc.rollback == "not-ready" {
						a.AgentDeployments[0].MinReplicas = 10
					}
					reply = &livekit.ListAgentsResponse{Agents: []*livekit.AgentInfo{a}}
				case "ListAgentVersions":
					var req livekit.ListAgentVersionsRequest
					if proto.Unmarshal(data, &req) != nil || req.AgentId != "CA_target" {
						t.Error("wrong version request")
					}
					rows := []*livekit.AgentVersion{{Version: "old"}, {Version: "new", Attributes: map[string]string{publicationKey: "ours"}}}
					if tc.change == "conflicting-attributes" {
						rows = append(rows, &livekit.AgentVersion{Version: "new", Attributes: map[string]string{publicationKey: "other"}})
					}
					if count >= 1 && tc.change == "other-publisher" {
						rows[1].Attributes[publicationKey] = "other"
					}
					if tc.duplicate {
						rows = append(rows, &livekit.AgentVersion{Version: "other", Attributes: map[string]string{publicationKey: "ours"}})
					}
					reply = &livekit.ListAgentVersionsResponse{Versions: rows}
				case "RollbackAgent":
					var req livekit.RollbackAgentRequest
					if proto.Unmarshal(data, &req) != nil || req.AgentId != "CA_target" || req.Version != "old" {
						t.Error("wrong rollback request")
					}
					rollbacks++
					if tc.rollback == "accepted-error" {
						current = "old"
						http.Error(w, "lost reply", 500)
						return
					}
					if tc.rollback == "not-ready" {
						current = "old"
					}
					reply = &livekit.RollbackAgentResponse{Success: tc.rollback == "not-ready"}
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/protobuf")
				data, _ = proto.Marshal(reply)
				_, _ = w.Write(data)
			}))
			defer server.Close()
			report := receipt{Project: strings.TrimPrefix(server.URL, "http://"), AgentID: "CA_target", Previous: binding{"CA_target", "dispatch", "old"}, PublicationID: "ours", Phase: "uploading", ExitCode: 1, State: "uploaded", UploadObserved: tc.observed}
			b, _ := json.Marshal(report)
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			run := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
			run.Dir = dir
			run.Env = []string{"TEST_RUN_MAIN=1", "INPUT_OPERATION=" + tc.op + "-publication", "INPUT_REPORT_PATH=receipt.json", "INPUT_TIMEOUT=150ms", "LK_AGENTS_URL=" + server.URL, "LIVEKIT_URL=" + server.URL, "LIVEKIT_API_KEY=test", "LIVEKIT_API_SECRET=test"}
			if tc.current == "no-credentials" {
				run.Env = append(run.Env, "LIVEKIT_API_KEY=")
			}
			out, err := run.CombinedOutput()
			if (err != nil) != tc.fail {
				t.Fatalf("error=%v output=%s", err, out)
			}
			b, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var result receipt
			if err = json.Unmarshal(b, &result); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if result.State != tc.state || rollbacks != tc.calls || result.PublicationID != "ours" || result.Phase != report.Phase || result.ExitCode != report.ExitCode {
				t.Fatalf("state=%s rollbacks=%d report=%s", result.State, rollbacks, b)
			}
		})
	}
}
