package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGithubGroupsLiveCreatesAndMeasuresTheWholeGroup(t *testing.T) {
	for _, different := range []bool{false, true} {
		t.Run(fmt.Sprintf("different=%v", different), func(t *testing.T) {
			var mu sync.Mutex
			var opened, enqueued int
			var snapshots int
			posted := map[string]string{}
			var mergeTime time.Time
			fixture := readFixture[githubGroupsRecord](t, "github-groups", "all-merge")
			var rules map[string]any
			b, _ := json.Marshal(fixture.Ruleset)
			json.Unmarshal(b, &rules)
			rules["rules"] = append(rules["rules"].([]any), map[string]any{"type": "merge_queue", "parameters": map[string]int{"max_entries_to_build": 50, "max_entries_to_merge": 50}})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
				switch {
				case path == "/rulesets":
					fmt.Fprint(w, `[{"id":12331919}]`)
				case path == "/rulesets/12331919":
					json.NewEncoder(w).Encode(rules)
				case path == "":
					fmt.Fprint(w, `{"default_branch":"main"}`)
				case path == "/git/ref/heads/main":
					fmt.Fprint(w, `{"object":{"sha":"base"}}`)
				case path == "/git/commits/base":
					fmt.Fprint(w, `{"tree":{"sha":"base-tree"}}`)
				case path == "/git/trees":
					var body struct {
						Tree []json.RawMessage `json:"tree"`
					}
					json.NewDecoder(r.Body).Decode(&body)
					tree := "one-file-tree"
					if len(body.Tree) > 1 {
						tree = "tested-tree"
						if different {
							tree = "different-tested-tree"
						}
					}
					json.NewEncoder(w).Encode(map[string]string{"sha": tree})
				case path == "/git/commits":
					json.NewEncoder(w).Encode(map[string]string{"sha": fmt.Sprintf("head-%d", opened+1)})
				case path == "/git/refs":
					fmt.Fprint(w, `{}`)
				case path == "/pulls":
					opened++
					json.NewEncoder(w).Encode(map[string]int{"number": opened})
				case strings.HasPrefix(path, "/pulls/"):
					n, _ := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
					var merged *time.Time
					if !mergeTime.IsZero() {
						merged = &mergeTime
					}
					json.NewEncoder(w).Encode(map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "head": map[string]string{"sha": fmt.Sprintf("head-%d", n)}, "created_at": time.Now().UTC(), "merged_at": merged})
				case path == "/check-runs":
					var body struct {
						Head       string    `json:"head_sha"`
						Name       string    `json:"name"`
						Conclusion string    `json:"conclusion"`
						At         time.Time `json:"completed_at"`
					}
					json.NewDecoder(r.Body).Decode(&body)
					if strings.HasPrefix(body.Head, "group-") {
						posted[body.Head] = body.Conclusion
						if body.Head == "group-10" && body.Conclusion == "success" {
							mergeTime = body.At.Add(time.Second)
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"id": 1, "completed_at": body.At})
				case strings.HasPrefix(path, "/git/commits/group-"):
					sha := strings.TrimPrefix(path, "/git/commits/")
					tree := "part-tree"
					if sha == "group-10" {
						tree = "tested-tree"
					}
					json.NewEncoder(w).Encode(map[string]any{"tree": map[string]string{"sha": tree}})
				case strings.HasPrefix(path, "/commits/group-") && strings.HasSuffix(path, "/check-runs"):
					fmt.Fprint(w, `{"check_runs":[{"name":"pr-title","conclusion":"success"}]}`)
				case r.URL.Path == "/graphql":
					var body struct {
						Query string `json:"query"`
					}
					json.NewDecoder(r.Body).Decode(&body)
					switch {
					case strings.Contains(body.Query, "enqueuePullRequest"):
						enqueued++
						fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"queued"}}}}`)
					case strings.Contains(body.Query, "timelineItems"):
						fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"AddedToMergeQueueEvent","createdAt":%q}]}}}}}`, time.Now().UTC().Format(time.RFC3339Nano))
					default:
						var nodes []map[string]any
						snapshots++
						if snapshots == 2 && len(posted) > 0 {
							t.Error("posted an earlier group's result before the final group existed")
						}
						if len(posted) < 10 {
							for n := 1; n <= 10; n++ {
								if snapshots == 1 && n == 10 {
									break
								}
								nodes = append(nodes, map[string]any{"headCommit": map[string]string{"oid": fmt.Sprintf("group-%d", n)}, "position": n, "pullRequest": map[string]int{"number": n}})
							}
						}
						json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]bool{"hasNextPage": false}, "nodes": nodes}}}}})
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("GH_TOKEN", "test-installation-token")
			record := filepath.Join(t.TempDir(), "groups.json")
			args := []string{"github-groups", "--repo", "acme/spike", "--entries", "10", "--github-api", server.URL, "--record", record}
			if different {
				args = append(args, "--last-group-differs")
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
				t.Fatalf("live exit %d: %s", code, &stderr)
			}
			if opened != 10 || enqueued != 10 || len(posted) != 10 {
				t.Fatalf("opened=%d enqueued=%d posted=%d", opened, enqueued, len(posted))
			}
			stdout.Reset()
			stderr.Reset()
			args = []string{"github-groups", "--from-file", record}
			if different {
				args = append(args, "--last-group-differs")
			}
			if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
				t.Fatalf("record replay exit %d: %s", code, &stderr)
			}
		})
	}
}
