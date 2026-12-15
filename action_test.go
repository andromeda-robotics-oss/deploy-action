// Copyright 2025 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type dockerCapture struct {
	Args []string
	Env  map[string]string
}

func TestDockerProcess(t *testing.T) {
	if os.Getenv("TEST_DOCKER") != "1" {
		return
	}
	got := dockerCapture{Args: os.Args, Env: map[string]string{}}
	for _, entry := range os.Environ() {
		parts := strings.SplitN(entry, "=", 2)
		got.Env[parts[0]] = parts[1]
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("CAPTURE"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, arg := range got.Args {
		if strings.HasSuffix(arg, ":/github/output") {
			f, err := os.OpenFile(strings.TrimSuffix(arg, ":/github/output"), os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fmt.Fprintln(f, "build-version=from-container")
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestActionRun(t *testing.T) {
	data, err := os.ReadFile("action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Inputs  map[string]interface{}
		Outputs map[string]struct{ Value string }
		Runs    struct {
			Steps []struct {
				ID, Shell, Run string
				Env            map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(data, &action); err != nil {
		t.Fatal(err)
	}
	step := action.Runs.Steps[0]
	if strings.Contains(step.Run, "${{") {
		t.Fatal("action interpolates expressions into shell code")
	}
	if action.Outputs["build-version"].Value != "${{ steps.deploy.outputs.build-version }}" || step.ID != "deploy" {
		t.Fatal("missing composite output")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec \"$TEST_BINARY\" -test.run='^TestDockerProcess$' -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "output")
	if err := os.WriteFile(output, nil, 0600); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(dir, "capture.json")
	marker := filepath.Join(dir, "injected")
	evil := "$(touch " + marker + "); 'quoted' \"value\"\nnext-line"
	cmd := exec.Command("bash", "-e", "-c", step.Run)
	cmd.Env = []string{"TMPDIR=" + os.Getenv("TMPDIR"), "PATH=" + dir + ":" + os.Getenv("PATH"), "TEST_BINARY=" + binary, "TEST_DOCKER=1", "CAPTURE=" + capture, "GITHUB_ACTION_PATH=" + root, "GITHUB_WORKSPACE=" + dir, "GITHUB_OUTPUT=" + output}
	inputs := []string{"OPERATION", "WORKING_DIRECTORY", "TIMEOUT", "REGION", "DEPLOYMENT", "IMAGE_TAR", "ATTRIBUTES", "VERSION", "REPORT_PATH"}
	for _, key := range inputs {
		if _, ok := action.Inputs[key]; !ok {
			t.Fatalf("missing input %s", key)
		}
		env := "INPUT_" + key
		if step.Env[env] != "${{ inputs."+key+" }}" {
			t.Fatalf("missing input env %s", env)
		}
		cmd.Env = append(cmd.Env, env+"="+evil)
	}
	for _, key := range []string{"SLACK_TOKEN", "SLACK_CHANNEL"} {
		if step.Env[key] != "${{ inputs."+key+" }}" {
			t.Fatalf("missing input env %s", key)
		}
		cmd.Env = append(cmd.Env, key+"="+evil)
	}
	for _, key := range []string{"LIVEKIT_URL", "LIVEKIT_API_KEY", "LIVEKIT_API_SECRET", "SECRET_LIST", "GITHUB_RUN_ID"} {
		cmd.Env = append(cmd.Env, key+"="+evil)
	}
	result, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("action: %v\n%s", err, result)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("shell executed input")
	}
	data, err = os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got dockerCapture
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range inputs {
		if got.Env["INPUT_"+key] != evil {
			t.Fatalf("input changed: %s", key)
		}
	}
	for _, key := range []string{"SLACK_TOKEN", "SLACK_CHANNEL", "LIVEKIT_URL", "LIVEKIT_API_KEY", "LIVEKIT_API_SECRET", "SECRET_LIST", "GITHUB_RUN_ID"} {
		if got.Env[key] != evil {
			t.Fatalf("environment changed: %s", key)
		}
	}
	if got.Env["GITHUB_OUTPUT"] != output {
		t.Fatal("host output environment changed")
	}
	image, err := os.ReadFile("IMAGE")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(got.Args, "\n")
	if strings.Contains(args, "/tmp/shared") {
		t.Fatal("action mounts an unused host directory")
	}
	for _, want := range []string{output + ":/github/output", "GITHUB_OUTPUT=/github/output", dir + ":/workspace", strings.TrimSpace(string(image))} {
		if !strings.Contains(args, want) {
			t.Fatalf("missing Docker argument %q", want)
		}
	}
	data, err = os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "build-version=from-container\n" {
		t.Fatalf("output=%q", data)
	}
}

func TestPublishWorkflow(t *testing.T) {
	ignore, err := os.ReadFile(".dockerignore")
	if err != nil {
		t.Fatal(err)
	}
	entries := strings.Split(string(ignore), "\n")
	for _, excluded := range []string{".git", "cloud-agents-github-plugin"} {
		found := false
		for _, entry := range entries {
			found = found || entry == excluded
		}
		if !found {
			t.Fatalf("Docker build includes %s", excluded)
		}
	}
	data, err := os.ReadFile(".github/workflows/publish.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Permissions map[string]string
		Jobs        map[string]struct {
			If              string
			Needs           string
			ContinueOnError bool `yaml:"continue-on-error"`
			Permissions     map[string]string
			Steps           []struct {
				Uses, Run, If   string
				With            map[string]string
				ContinueOnError bool `yaml:"continue-on-error"`
			}
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	job := workflow.Jobs["publish"]
	if job.If != "github.event_name != 'pull_request' && github.ref == 'refs/heads/main'" {
		t.Fatal("pull request code can obtain a package publishing token")
	}
	if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" || len(job.Permissions) != 2 || job.Permissions["contents"] != "read" || job.Permissions["packages"] != "write" {
		t.Fatal("wrong workflow permissions")
	}
	verification, ok := workflow.Jobs["test"]
	if !ok || job.Needs != "test" || verification.If != "" || verification.ContinueOnError || len(verification.Permissions) != 0 {
		t.Fatal("publication must depend on successful read-only verification")
	}
	var tested, vetted, built bool
	for _, step := range verification.Steps {
		if step.If != "" || step.ContinueOnError {
			t.Fatal("verification must not skip or ignore failures")
		}
		tested = tested || strings.Contains(step.Run, "go test -race ./...")
		vetted = vetted || strings.Contains(step.Run, "go vet ./...")
		built = built || strings.Contains(step.Run, "go build ./...")
	}
	if !tested || !vetted || !built {
		t.Fatalf("verification: test=%v vet=%v build=%v", tested, vetted, built)
	}
	var pushed, loggedIn bool
	for _, step := range job.Steps {
		if step.Run != "" || strings.HasPrefix(step.Uses, "actions/setup-go@") {
			t.Fatal("publication repeats host verification instead of relying on the test job")
		}
		if strings.HasPrefix(step.Uses, "docker/login-action@") {
			loggedIn = step.With["registry"] == "ghcr.io" && step.With["password"] == "${{ secrets.GITHUB_TOKEN }}" && step.If == "github.event_name != 'pull_request' && github.ref == 'refs/heads/main'"
		}
		if strings.HasPrefix(step.Uses, "docker/build-push-action@") {
			pushed = step.With["tags"] == "ghcr.io/andromeda-robotics-oss/deploy-action:sha-${{ github.sha }}" && step.With["push"] == "${{ github.event_name != 'pull_request' && github.ref == 'refs/heads/main' }}" && strings.Contains(step.With["labels"], "org.opencontainers.image.source=https://github.com/andromeda-robotics-oss/deploy-action")
		}
	}
	if !pushed || !loggedIn {
		t.Fatalf("push=%v login=%v", pushed, loggedIn)
	}
}
