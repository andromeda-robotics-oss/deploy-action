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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/server-sdk-go/v2/pkg/cloudagents"
	"google.golang.org/protobuf/proto"
)

func TestExpectedVersionReadiness(t *testing.T) {
	log = logger.GetLogger()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, LiveKitTOMLFile), []byte("[project]\nsubdomain='test'\n[agent]\nid='agent-test'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, expected, deployment string
		agents                     []*livekit.AgentDeployment
		invalid                    bool
		wrongTarget                bool
	}{
		{name: "old version", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "old", Replicas: 1, MinReplicas: 1}}, invalid: true},
		{name: "healthy but wrong agent", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "new", Replicas: 1}}, wrongTarget: true, invalid: true},
		{name: "no version", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Replicas: 1}}, invalid: true},
		{name: "zero replicas", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "new"}}, invalid: true},
		{name: "too few replicas", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "new", Replicas: 1, MinReplicas: 2}}, invalid: true},
		{name: "ready", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "new", Replicas: 2, MinReplicas: 2}}},
		{name: "other deployment ignored", expected: "new", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "new", Replicas: 1}, {Deployment: "preview", Status: "Sleeping", Version: "old"}}},
		{name: "every region must match", expected: "new", agents: []*livekit.AgentDeployment{{Region: "a", Status: "Running", Version: "new", Replicas: 1}, {Region: "b", Status: "Running", Version: "old", Replicas: 1}}, invalid: true},
		{name: "preview", expected: "new", deployment: "preview", agents: []*livekit.AgentDeployment{{Deployment: "preview", Status: "Running", Version: "new", Replicas: 1}, {Status: "Sleeping", Version: "old"}}},
		{name: "legacy status only", agents: []*livekit.AgentDeployment{{Status: "Running", Version: "old"}}},
		{name: "not running", agents: []*livekit.AgentDeployment{{Status: "Starting"}}, invalid: true},
		{name: "missing deployment", agents: []*livekit.AgentDeployment{{Deployment: "preview", Status: "Running"}}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("INPUT_VERSION", tc.expected)
			t.Setenv("SLACK_TOKEN", "")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				req := &livekit.ListAgentsRequest{}
				if err := proto.Unmarshal(data, req); err != nil {
					t.Error(err)
				}
				if req.AgentId != "agent-test" {
					t.Error("wrong agent id")
				}
				id := "agent-test"
				if tc.wrongTarget {
					id = "another-agent"
				}
				data, _ = proto.Marshal(&livekit.ListAgentsResponse{Agents: []*livekit.AgentInfo{{AgentId: id, Version: "new", AgentDeployments: tc.agents}}})
				w.Header().Set("Content-Type", "application/protobuf")
				_, _ = w.Write(data)
			}))
			defer server.Close()
			t.Setenv("LK_AGENTS_URL", server.URL)
			client, err := cloudagents.New(cloudagents.WithProject(server.URL, "test-key", "test-secret"))
			if err != nil {
				t.Fatal(err)
			}
			err = agentStatus(client, dir, tc.deployment)
			if (err != nil) != tc.invalid {
				t.Fatalf("error=%v, invalid=%v", err, tc.invalid)
			}
		})
	}
}
