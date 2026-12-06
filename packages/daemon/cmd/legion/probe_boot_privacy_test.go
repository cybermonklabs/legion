package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

type probePrivacyEvent struct {
	Type   string         `json:"type"`
	Object map[string]any `json:"object"`
}

func TestTheProbeBootCommandRefusesAClosingOrPrivateProject(t *testing.T) {
	// Not parallel: legionState sets environment variables of the whole process.
	legionState(t)
	for _, state := range []string{"closing", "private", "pendingReturn", "public"} {
		t.Run(state, func(t *testing.T) {
			var mu sync.Mutex
			created := 0
			objects := map[string]map[string]map[string]any{"sandboxes": {}, "pods": {}, "services": {}}
			watches := map[string][]chan probePrivacyEvent{}
			notify := func(resource string, event probePrivacyEvent) {
				for _, watch := range watches[resource] {
					watch <- event
				}
			}
			cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "sandboxes.agents.x-k8s.io"}, "spec": map[string]any{"versions": []any{map[string]any{"name": "v1beta1", "served": true}}}})
					return
				case "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "agent-sandbox-controller", "namespace": "agent-sandbox-system"}, "status": map[string]any{"availableReplicas": 1}})
					return
				}
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				resource, name := "", ""
				for i, part := range parts {
					if part == "namespaces" && i+2 < len(parts) && parts[i+1] == "legion" {
						resource = parts[i+2]
						if i+3 < len(parts) {
							name = parts[i+3]
						}
						break
					}
				}
				version, kind := "v1", "Pod"
				if resource == "sandboxes" {
					version, kind = "agents.x-k8s.io/v1beta1", "Sandbox"
				} else if resource == "services" {
					kind = "Service"
				}
				if strings.HasSuffix(r.URL.Path, "/log") {
					w.Header().Set("Content-Type", "text/plain")
					_, _ = fmt.Fprintln(w, bootprobe.OKLine("/opt/omp/bin/omp", api.DaemonAPIVersion(), bootprobe.SessionStorageSkipped, bootprobe.AgentModelsResolved, bootprobe.CapabilitiesAll, bootprobe.ModelFallbackOff, "omp/18.18.6", bootprobe.SessionIDFlagTaken))
					return
				}
				if resource == "" {
					t.Errorf("unexpected Kubernetes request %s %s", r.Method, r.URL)
					w.WriteHeader(404)
					return
				}
				if r.URL.Query().Get("watch") == "true" {
					ch := make(chan probePrivacyEvent, 16)
					mu.Lock()
					watches[resource] = append(watches[resource], ch)
					var initial []map[string]any
					for _, o := range objects[resource] {
						initial = append(initial, o)
					}
					mu.Unlock()
					defer func() {
						mu.Lock()
						old := watches[resource]
						kept := old[:0]
						for _, held := range old {
							if held != ch {
								kept = append(kept, held)
							}
						}
						watches[resource] = kept
						mu.Unlock()
					}()
					enc := json.NewEncoder(w)
					for _, o := range initial {
						_ = enc.Encode(probePrivacyEvent{Type: "ADDED", Object: o})
					}
					_ = enc.Encode(probePrivacyEvent{Type: "BOOKMARK", Object: map[string]any{"apiVersion": version, "kind": kind, "metadata": map[string]any{"resourceVersion": "1", "annotations": map[string]any{"k8s.io/initial-events-end": "true"}}}})
					w.(http.Flusher).Flush()
					for {
						select {
						case <-r.Context().Done():
							return
						case event := <-ch:
							_ = enc.Encode(event)
							w.(http.Flusher).Flush()
						}
					}
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && name == "":
					items := []any{}
					for _, o := range objects[resource] {
						items = append(items, o)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": version, "kind": kind + "List", "metadata": map[string]any{"resourceVersion": "1"}, "items": items})
				case r.Method == http.MethodGet:
					if object := objects[resource][name]; object != nil {
						_ = json.NewEncoder(w).Encode(object)
					} else {
						w.WriteHeader(404)
						_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
					}
				case r.Method == http.MethodPost && resource == "sandboxes":
					var object map[string]any
					if err := json.NewDecoder(r.Body).Decode(&object); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					created++
					meta := object["metadata"].(map[string]any)
					name = meta["name"].(string)
					meta["namespace"], meta["uid"], meta["resourceVersion"] = "legion", "probe-sandbox", "2"
					objects[resource][name] = object
					template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
					pod := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": name, "namespace": "legion", "uid": "probe-pod", "resourceVersion": "3", "labels": meta["labels"], "ownerReferences": []any{map[string]any{"apiVersion": version, "kind": "Sandbox", "name": name, "uid": "probe-sandbox", "controller": true}}},
						"spec": template["spec"], "status": map[string]any{"phase": "Succeeded", "containerStatuses": []any{map[string]any{"name": "probe", "state": map[string]any{"terminated": map[string]any{"reason": "Completed", "exitCode": 0}}}}}}
					objects["pods"][name] = pod
					notify(resource, probePrivacyEvent{Type: "ADDED", Object: object})
					notify("pods", probePrivacyEvent{Type: "ADDED", Object: pod})
					w.WriteHeader(201)
					_ = json.NewEncoder(w).Encode(object)
				case r.Method == http.MethodDelete && resource == "sandboxes":
					if object := objects[resource][name]; object != nil {
						delete(objects[resource], name)
						notify(resource, probePrivacyEvent{Type: "DELETED", Object: object})
					}
					if pod := objects["pods"][name]; pod != nil {
						delete(objects["pods"], name)
						notify("pods", probePrivacyEvent{Type: "DELETED", Object: pod})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Success"})
				default:
					t.Errorf("unexpected Kubernetes request %s %s", r.Method, r.URL)
					w.WriteHeader(404)
				}
			}))
			defer cluster.Close()
			board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/DEMO/privacy" {
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
				}
				answer := map[string]any{"project": "DEMO", "state": state, "closing_since": nil, "confirmations": []any{}, "public_since": nil, "return_confirmations": []any{}}
				if state == "closing" {
					answer["closing_since"] = "2026-12-01T00:00:00Z"
				}
				if state == "pendingReturn" {
					answer["state"], answer["public_since"] = "public", "2026-12-01T00:00:00Z"
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(answer)
			}))
			defer board.Close()
			config := kubernetesCheckConfig(t, "")
			body, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.ReplaceAll(body, []byte("https://dispatch.internal.example"), []byte(board.URL))
			if err := os.WriteFile(config, body, 0o600); err != nil {
				t.Fatal(err)
			}
			kubeconfig := "apiVersion: v1\nkind: Config\nclusters: [{name: example, cluster: {server: \"" + cluster.URL + "\"}}]\nusers: [{name: legion-daemon, user: {token: fixture}}]\ncontexts: [{name: legion-daemon, context: {cluster: example, user: legion-daemon, namespace: legion}}]\ncurrent-context: legion-daemon\n"
			if err := os.WriteFile(filepath.Join(filepath.Dir(config), "kubeconfig"), []byte(kubeconfig), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "probe-boot", "--config", config}, &out, &errb)
			mu.Lock()
			count := created
			mu.Unlock()
			if state == "public" {
				if code != 0 || count != 1 || !strings.Contains(out.String(), "probe-boot: OK") {
					t.Fatalf("public probe: exit=%d creates=%d stdout=%q stderr=%q", code, count, out.String(), errb.String())
				}
			} else {
				want := state
				if state == "pendingReturn" {
					want = "public"
				}
				if code != 1 || count != 0 || !strings.Contains(errb.String(), want) {
					t.Fatalf("private/closing probe: exit=%d creates=%d stderr=%q", code, count, errb.String())
				}
			}
		})
	}
}
