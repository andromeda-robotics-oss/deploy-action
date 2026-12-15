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
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/server-sdk-go/v2/pkg/cloudagents"
	"google.golang.org/protobuf/proto"
)

func TestParseAttributes(t *testing.T) {
	for _, tc := range []struct {
		input   string
		want    map[string]string
		invalid bool
	}{
		{input: ""},
		{input: `{}`, want: map[string]string{}},
		{input: `{"commit":"abc","note":"$(echo unsafe)\nquoted"}`, want: map[string]string{"commit": "abc", "note": "$(echo unsafe)\nquoted"}},
		{input: `null`, invalid: true},
		{input: `[]`, invalid: true},
		{input: `{"count":1}`, invalid: true},
		{input: `{"empty":null}`, invalid: true},
		{input: `{"nested":{}}`, invalid: true},
		{input: `{`, invalid: true},
		{input: `{} {}`, invalid: true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := parseAttributes(tc.input)
			if (err != nil) != tc.invalid {
				t.Fatalf("error=%v, invalid=%v", err, tc.invalid)
			}
			if !tc.invalid && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestDeployArchive(t *testing.T) {
	image, err := random.Image(1024, 1)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "image.tar")
	if err := crane.Save(image, "local/image:test", archive); err != nil {
		t.Fatal(err)
	}
	attrs := map[string]string{"commit": "public-test"}
	var mu sync.Mutex
	var calls []string
	var gotSecrets *livekit.UpdateAgentSecretsRequest
	var manifestAttrs map[string]string
	var authenticated bool
	report := filepath.Join(filepath.Dir(archive), "reports", "publish.json")
	var receiptMode bool
	var unready bool
	var interrupt context.CancelFunc
	reg := registry.New()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/ListAgents"):
			version := "old"
			if manifestAttrs["publication_id"] != "" {
				version = "server-version"
			}
			agent := &livekit.AgentInfo{AgentId: "agent-test", AgentName: "dispatch", Version: version, AgentDeployments: []*livekit.AgentDeployment{{Version: version, Status: "Running", Replicas: 1}, {Deployment: "preview", Status: "Sleeping"}}}
			if unready && version != "old" {
				agent.AgentDeployments[0].MinReplicas = 2
			}
			data, _ := proto.Marshal(&livekit.ListAgentsResponse{Agents: []*livekit.AgentInfo{{AgentId: "unrelated"}, agent}})
			w.Header().Set("Content-Type", "application/protobuf")
			_, _ = w.Write(data)
		case strings.HasSuffix(r.URL.Path, "/ListAgentVersions"):
			data, _ := proto.Marshal(&livekit.ListAgentVersionsResponse{Versions: []*livekit.AgentVersion{{Version: "server-version", Current: true, Attributes: manifestAttrs}}})
			w.Header().Set("Content-Type", "application/protobuf")
			_, _ = w.Write(data)
		case strings.HasSuffix(r.URL.Path, "/UpdateAgentSecrets"):
			data, _ := io.ReadAll(r.Body)
			gotSecrets = &livekit.UpdateAgentSecretsRequest{}
			if err := proto.Unmarshal(data, gotSecrets); err != nil {
				t.Error(err)
			}
			data, _ = proto.Marshal(&livekit.UpdateAgentSecretsResponse{Success: true})
			w.Header().Set("Content-Type", "application/protobuf")
			_, _ = w.Write(data)
		case r.URL.Path == "/push-target":
			if receiptMode {
				var intent struct {
					Publication string            `json:"publication_id"`
					Agent       string            `json:"agent_id"`
					Exit        int               `json:"exit_code"`
					Previous    map[string]string `json:"previous_agent"`
				}
				data, err := os.ReadFile(report)
				if err != nil || json.Unmarshal(data, &intent) != nil || intent.Publication == "" || intent.Agent != "agent-test" || intent.Exit == 0 || intent.Previous["agentId"] != "agent-test" || intent.Previous["agentName"] != "dispatch" || intent.Previous["version"] != "old" {
					t.Errorf("no durable upload intent: %s (%v)", data, err)
				}
			}
			if r.URL.Query().Get("agent_id") != "agent-test" {
				t.Error("wrong agent")
			}
			_ = json.NewEncoder(w).Encode(cloudagents.PushTarget{ProxyHost: strings.TrimPrefix(server.URL, "http://"), Name: "agent-test", Tag: "server-version"})
		default:
			if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
				authenticated = strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
				data, err := base64.StdEncoding.DecodeString(r.Header.Get("X-LIVEKIT-AGENT-VERSION-ATTRIBUTES"))
				if err != nil {
					t.Error(err)
				}
				if err := json.Unmarshal(data, &manifestAttrs); err != nil {
					t.Error(err)
				}
			}
			reg.ServeHTTP(w, r)
			if interrupt != nil && r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") {
				interrupt()
			}
		}
	}))
	defer server.Close()
	t.Setenv("LK_AGENTS_URL", server.URL)
	client, err := cloudagents.New(cloudagents.WithProject(server.URL, "test-key", "test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	secrets := []*livekit.AgentSecret{{Name: "TEST_VALUE", Value: []byte("public-test")}}
	version, err := deployArchive(context.Background(), client, "agent-test", archive, "", secrets, attrs)
	if err != nil {
		t.Fatal(err)
	}
	if version != "server-version" {
		t.Fatalf("version=%q", version)
	}
	mu.Lock()
	if !authenticated || !reflect.DeepEqual(manifestAttrs, attrs) {
		t.Fatalf("auth=%v attributes=%v", authenticated, manifestAttrs)
	}
	if gotSecrets == nil || gotSecrets.AgentId != "agent-test" || gotSecrets.Overwrite || !proto.Equal(gotSecrets.Secrets[0], secrets[0]) {
		t.Fatalf("secrets=%v", gotSecrets)
	}
	mu.Unlock()
	pushed, err := crane.Pull(strings.TrimPrefix(server.URL, "http://") + "/agent-test:server-version")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := image.Digest()
	got, _ := pushed.Digest()
	if got != want {
		t.Fatalf("digest=%s, want %s", got, want)
	}

	for _, tc := range []struct{ path, deployment string }{
		{archive, "preview"},
		{filepath.Join(t.TempDir(), "missing.tar"), ""},
	} {
		mu.Lock()
		before := len(calls)
		mu.Unlock()
		if _, err := deployArchive(context.Background(), client, "agent-test", tc.path, tc.deployment, secrets, attrs); err == nil {
			t.Fatal("expected rejection")
		}
		mu.Lock()
		after := len(calls)
		mu.Unlock()
		if after != before {
			t.Fatal("rejected archive made a remote call")
		}
	}
	invalid := filepath.Join(t.TempDir(), "invalid.tar")
	if err := os.WriteFile(invalid, []byte("not an archive"), 0600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	before := len(calls)
	mu.Unlock()
	if _, err := deployArchive(context.Background(), client, "agent-test", invalid, "", secrets, attrs); err == nil {
		t.Fatal("invalid archive accepted")
	}
	mu.Lock()
	after := len(calls)
	mu.Unlock()
	if after != before {
		t.Fatal("invalid archive made a remote call")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, LiveKitTOMLFile), []byte("[project]\nsubdomain='test'\n[agent]\nid='agent-test'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "output")
	if err := os.WriteFile(output, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	cmd.Dir = filepath.Dir(archive)
	cmd.Env = []string{"TMPDIR=" + os.Getenv("TMPDIR"), "TEST_RUN_MAIN=1", "INPUT_OPERATION=deploy", "INPUT_WORKING_DIRECTORY=" + dir, "INPUT_IMAGE_TAR=" + filepath.Base(archive), "INPUT_ATTRIBUTES={\"commit\":\"public-test\"}", "INPUT_DEPLOYMENT=production", "GITHUB_OUTPUT=" + output, "LK_AGENTS_URL=" + server.URL, "LIVEKIT_URL=" + server.URL, "LIVEKIT_API_KEY=test-key", "LIVEKIT_API_SECRET=test-secret", "SECRET_LIST="}
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("CLI: %v\n%s", err, data)
	}
	data, err = os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "build-version=server-version\n" {
		t.Fatalf("CLI output=%q", data)
	}
	mu.Lock()
	receiptMode = true
	reg = registry.New()
	mu.Unlock()
	run := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	run.Env = append(cmd.Env, "INPUT_REPORT_PATH=reports/publish.json", "INPUT_TIMEOUT=1s")
	run.Dir = cmd.Dir
	if data, err := run.CombinedOutput(); err != nil {
		t.Fatalf("receipt deploy: %v: %s", err, data)
	}
	for _, extra := range [][]string{nil, {"INPUT_ATTRIBUTES={\"publication_id\":\"reused\"}", "INPUT_REPORT_PATH=reports/conflict.json"}, {"INPUT_REPORT_PATH=../outside.json"}} {
		mu.Lock()
		start := len(calls)
		mu.Unlock()
		rejected := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
		rejected.Dir = run.Dir
		rejected.Env = append(run.Env, extra...)
		if err := rejected.Run(); err == nil {
			t.Fatal("accepted conflicting receipt inputs", extra)
		}
		mu.Lock()
		for _, call := range calls[start:] {
			if !strings.HasSuffix(call, "/ListAgents") {
				t.Error("unexpected side effect for rejected receipt", call)
			}
		}
		mu.Unlock()
	}
	data, err = os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Publication string            `json:"publication_id"`
		Version     string            `json:"new_version"`
		Verified    map[string]string `json:"verified_agent"`
		Phase       string
		Exit        int `json:"exit_code"`
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if receipt.Phase != "complete" || receipt.Exit != 0 || receipt.Version != "server-version" || receipt.Verified["agentName"] != "dispatch" || receipt.Verified["version"] != receipt.Version || receipt.Verified["agentId"] != "agent-test" || receipt.Publication == "" || manifestAttrs["publication_id"] != receipt.Publication || manifestAttrs["commit"] != "public-test" {
		t.Fatalf("receipt=%s attributes=%v", data, manifestAttrs)
	}
	// Kill the child after the manifest is stored, before it receives the reply.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	interrupt = cancel
	reg = registry.New()
	manifestAttrs = nil
	report = filepath.Join(filepath.Dir(report), "interrupted.json")
	mu.Unlock()
	killed := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainProcess$")
	killed.Dir = cmd.Dir
	killed.Env = append(cmd.Env, "INPUT_REPORT_PATH=reports/interrupted.json", "INPUT_TIMEOUT=1s")
	if err := killed.Run(); err == nil || ctx.Err() == nil {
		t.Fatalf("expected process interruption, error=%v", err)
	}
	inspect := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	inspect.Dir = killed.Dir
	inspect.Env = append(killed.Env, "INPUT_OPERATION=inspect-publication", "INPUT_IMAGE_TAR=")
	if out, err := inspect.CombinedOutput(); err != nil {
		t.Fatalf("inspect interrupted deploy: %v: %s", err, out)
	}
	var inspected struct {
		State       string `json:"agent_state"`
		Publication string `json:"publication_id"`
		Version     string `json:"new_version"`
		Phase       string
		Exit        int `json:"exit_code"`
	}
	data, err = os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &inspected); err != nil || inspected.State != "uploaded" || inspected.Publication == "" || inspected.Publication == receipt.Publication || inspected.Exit == 0 || inspected.Phase == "complete" || inspected.Version != "server-version" {
		t.Fatalf("interrupted receipt=%s (%v)", data, err)
	}
	// A publication seen as current before readiness times out is not an ambiguous push.
	mu.Lock()
	interrupt = nil
	unready = true
	reg = registry.New()
	manifestAttrs = nil
	report = filepath.Join(filepath.Dir(report), "unready.json")
	mu.Unlock()
	notReady := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	notReady.Dir = cmd.Dir
	notReady.Env = append(cmd.Env, "INPUT_REPORT_PATH=reports/unready.json", "INPUT_TIMEOUT=150ms")
	if err := notReady.Run(); err == nil {
		t.Fatal("unready deployment succeeded")
	}
	mu.Lock()
	manifestAttrs = nil
	mu.Unlock()
	restore := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	restore.Dir = cmd.Dir
	restore.Env = append(notReady.Env, "INPUT_OPERATION=restore-publication", "INPUT_IMAGE_TAR=")
	if out, err := restore.CombinedOutput(); err != nil {
		t.Fatalf("restore previous after observed upload: %v: %s", err, out)
	}
}

func TestMainProcess(t *testing.T) {
	if os.Getenv("TEST_RUN_MAIN") == "1" {
		main()
	}
}

func TestMalformedSecretListDoesNotExposeValues(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	cmd.Env = []string{"TMPDIR=" + os.Getenv("TMPDIR"), "TEST_RUN_MAIN=1", "INPUT_OPERATION=deploy", "LIVEKIT_URL=https://unused.example", "LIVEKIT_API_KEY=test-key", "LIVEKIT_API_SECRET=test-secret", "SECRET_LIST=KEY=first-part,private-fragment"}
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("malformed secret list was accepted")
	}
	if strings.Contains(string(output), "private-fragment") {
		t.Fatal("malformed secret value was exposed in logs")
	}
}

func TestCreateAttributes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var buildAttrs map[string]string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/CreateAgent"):
			data, _ := proto.Marshal(&livekit.CreateAgentResponse{AgentId: "agent-created", PresignedPostRequest: &livekit.PresignedPostRequest{Url: "http://" + r.Host + "/upload"}})
			w.Header().Set("Content-Type", "application/protobuf")
			_, _ = w.Write(data)
		case r.URL.Path == "/upload":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/build":
			data, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-LIVEKIT-AGENT-VERSION-ATTRIBUTES"))
			_ = json.Unmarshal(data, &buildAttrs)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainProcess$")
	cmd.Env = []string{"TMPDIR=" + os.Getenv("TMPDIR"), "TEST_RUN_MAIN=1", "INPUT_OPERATION=create", "INPUT_WORKING_DIRECTORY=" + dir, "INPUT_IMAGE_TAR=", "INPUT_ATTRIBUTES={\"commit\":\"public-test\"}", "INPUT_DEPLOYMENT=", "LK_AGENTS_URL=" + server.URL, "LIVEKIT_URL=" + server.URL, "LIVEKIT_API_KEY=test-key", "LIVEKIT_API_SECRET=test-secret", "SECRET_LIST="}
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("CLI: %v\n%s", err, data)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(buildAttrs, map[string]string{"commit": "public-test"}) {
		t.Fatalf("attributes=%v", buildAttrs)
	}
	config, exists, err := LoadTOMLFile(dir, LiveKitTOMLFile)
	if err != nil || !exists || config.Agent.ID != "agent-created" {
		t.Fatalf("config=%v exists=%v error=%v", config, exists, err)
	}
}

func TestSourceDeployment(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var req livekit.DeployAgentV2Request
	var uploaded, built bool
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/DeployAgentV2"):
			data, _ := io.ReadAll(r.Body)
			if err := proto.Unmarshal(data, &req); err != nil {
				t.Error(err)
			}
			data, _ = proto.Marshal(&livekit.DeployAgentV2Response{Success: true, PresignedReq: &livekit.PresignedPostRequest{Url: "http://" + r.Host + "/upload"}})
			w.Header().Set("Content-Type", "application/protobuf")
			_, _ = w.Write(data)
		case r.URL.Path == "/upload":
			uploaded = true
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/build":
			built = true
			if r.URL.Query().Get("deployment") != "preview" {
				t.Error("wrong build deployment")
			}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	t.Setenv("LK_AGENTS_URL", server.URL)
	t.Setenv("INPUT_VERSION", "must-not-select-a-different-source-path")
	client, err := cloudagents.New(cloudagents.WithProject(server.URL, "test-key", "test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	attrs := map[string]string{"commit": "test"}
	version, err := deployConfigured(context.Background(), client, "agent-test", dir, "preview", "", nil, attrs)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if version != "" || !uploaded || !built || req.AgentId != "agent-test" || req.Deployment != "preview" || !reflect.DeepEqual(req.Attributes, attrs) {
		t.Fatalf("version=%q upload=%v build=%v req=%v", version, uploaded, built, &req)
	}
}

func TestWriteBuildVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(path, []byte("existing=value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_OUTPUT", path)
	if err := writeBuildVersion("server-version"); err != nil {
		t.Fatal(err)
	}
	if err := writeBuildVersion(""); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"v\nother=value", "v\rbroken"} {
		if err := writeBuildVersion(value); err == nil {
			t.Fatal("accepted output injection")
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "existing=value\nbuild-version=server-version\n" {
		t.Fatalf("output=%q", data)
	}
	t.Setenv("GITHUB_OUTPUT", "")
	if err := writeBuildVersion("server-version"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_OUTPUT", t.TempDir())
	if err := writeBuildVersion("server-version"); err == nil {
		t.Fatal("missing write error")
	}
}
