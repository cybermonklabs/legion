package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// groupsStandIn stands in for GitHub's scratch repository, Actions and merge queue as the live
// run of 2026-12-14 met them:
// Actions posts pr-title at a new head some reads after the pull request opens, GitHub refuses
// to enter a pull request whose required check is missing ("Required status check ... is
// expected"), and a failed head entry leaves the queue, which then builds new merge groups for the
// entries behind it.
type groupsStandIn struct {
	t         *testing.T
	mu        sync.Mutex
	appID     int64 // the App GitHub names for the checker's own check posts
	different bool
	// titleAfter is how many reads of a head's checks pass before Actions' pr-title succeeds
	// there; -1 never. titleApp is the App that posts it.
	titleAfter  map[int]int
	newerFailed map[int]bool
	titleReads  map[int]int
	titleApp    int64
	// pinnedApp, when set, makes the ruleset require pr-title from that App alone.
	pinnedApp int64
	// keepFailed keeps a failed entry in the queue, as GitHub does until the check-response
	// timeout; otherwise a failed head entry leaves and the groups behind it are rebuilt.
	keepFailed bool
	// emptyAfterAll empties the queue once every entry's group has a result, which GitHub does
	// not do.
	emptyAfterAll  bool
	nullEmptyQueue bool // return unreadable null nodes where an empty queue should be an array
	blockQueueOnce bool // let one queue read outlive the measurement deadline
	failQueueOnce  bool // refuse one queue read before the deadline
	failEnqueueAt  int  // simulate a refused enqueue after earlier entries succeeded
	// mergeDelay is the time from the final group's merge-bot success to the merge.
	mergeDelay time.Duration
	// foreignHead is a pull request GitHub answers with a head other than the commit the run
	// created for it, 0 for none.
	foreignHead int
	// repoAs and repoID are the full_name and id GitHub answers for the scratch repository; empty
	// and 0 answer acme/spike and 42. A renamed repository's old name answers its new one.
	repoAs string
	repoID int64
	// enforcement, when set, is the merge-queue ruleset's enforcement in place of the fixture's.
	enforcement string
	// redirectWrite answers the first write with GitHub's 307 to the same path of
	// cybermonklabs/legion, as GitHub answers a write to a renamed repository's old name.
	redirectWrite bool
	writes        int // requests that are not GET
	legionHits    int // requests that reached a path of cybermonklabs/legion

	opened, snapshots int
	enqueued, refused []int
	enteredAt         map[int]time.Time // each entry's time, which the timeline reports
	dequeued          []int
	queue             []int // entered pull requests still queued, in order
	generation        int   // rebuilds of the queue's groups
	built             bool  // every entry has a merge group
	posted            map[string]string
	postedEarly       bool
	mergeTime         time.Time
}

func newGroupsStandIn(t *testing.T, different bool) *groupsStandIn {
	return &groupsStandIn{t: t, appID: queueWriterAppID, different: different, titleAfter: map[int]int{}, newerFailed: map[int]bool{}, titleReads: map[int]int{}, titleApp: 15368, posted: map[string]string{}, enteredAt: map[int]time.Time{}, mergeDelay: time.Second}
}

func (s *groupsStandIn) groupSHA(number int) string {
	if s.generation == 0 {
		return fmt.Sprintf("group-%d", number)
	}
	return fmt.Sprintf("group-g%d-%d", s.generation, number)
}

// titleSucceeded is whether titleApp's pr-title has succeeded at the head of number.
func (s *groupsStandIn) titleSucceeded(number int) bool {
	after, ok := s.titleAfter[number]
	return !ok || after >= 0 && s.titleReads[number] > after
}

// titleSatisfies is whether GitHub counts that run for the required pr-title.
func (s *groupsStandIn) titleSatisfies(number int) bool {
	return s.titleSucceeded(number) && !s.newerFailed[number] && (s.pinnedApp == 0 || s.titleApp == s.pinnedApp)
}

func (s *groupsStandIn) handler() http.HandlerFunc {
	t := s.t
	fixture := readFixture[githubGroupsRecord](t, "github-groups", "all-merge")
	var rules map[string]any
	b, _ := json.Marshal(fixture.Ruleset)
	_ = json.Unmarshal(b, &rules)
	if s.enforcement != "" {
		rules["enforcement"] = s.enforcement
	}
	if s.pinnedApp != 0 {
		for _, rule := range rules["rules"].([]any) {
			rule := rule.(map[string]any)
			if rule["type"] != "required_status_checks" {
				continue
			}
			for _, check := range rule["parameters"].(map[string]any)["required_status_checks"].([]any) {
				if check := check.(map[string]any); check["context"] == "pr-title" {
					check["integration_id"] = s.pinnedApp
				}
			}
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/repos/cybermonklabs/legion") {
			s.legionHits++
			t.Errorf("%s %s reached cybermonklabs/legion", r.Method, r.URL.Path)
			http.Error(w, "production", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet {
			s.writes++
			if s.redirectWrite {
				http.Redirect(w, r, strings.Replace(r.URL.Path, "/repos/acme/spike", "/repos/cybermonklabs/legion", 1), http.StatusTemporaryRedirect)
				return
			}
		}
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		switch {
		case path == "/rulesets":
			_, _ = fmt.Fprint(w, `[{"id":12331919}]`)
		case path == "/rulesets/12331919":
			_ = json.NewEncoder(w).Encode(rules)
		case path == "":
			name, id := "acme/spike", int64(42)
			if s.repoAs != "" {
				name = s.repoAs
			}
			if s.repoID != 0 {
				id = s.repoID
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": name, "default_branch": "main"})
		case path == "/git/ref/heads/main":
			_, _ = fmt.Fprint(w, `{"object":{"sha":"base"}}`)
		case path == "/git/commits/base":
			_, _ = fmt.Fprint(w, `{"tree":{"sha":"base-tree"}}`)
		case path == "/git/trees":
			var body struct {
				Tree []json.RawMessage `json:"tree"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			tree := "one-file-tree"
			if len(body.Tree) > 1 {
				tree = "tested-tree"
				if s.different {
					tree = "different-tested-tree"
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": tree})
		case path == "/git/commits":
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": fmt.Sprintf("head-%d", s.opened+1)})
		case path == "/git/refs":
			_, _ = fmt.Fprint(w, `{}`)
		case path == "/pulls":
			s.opened++
			_ = json.NewEncoder(w).Encode(map[string]int{"number": s.opened})
		case strings.HasPrefix(path, "/pulls/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
			var merged *time.Time
			if !s.mergeTime.IsZero() {
				merged = &s.mergeTime
			}
			head := fmt.Sprintf("head-%d", n)
			if n == s.foreignHead {
				head = "someone-elses-commit"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "head": map[string]string{"sha": head}, "created_at": time.Now().UTC(), "merged_at": merged})
		case path == "/check-runs":
			var body struct {
				Head       string    `json:"head_sha"`
				Name       string    `json:"name"`
				Conclusion string    `json:"conclusion"`
				At         time.Time `json:"completed_at"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.HasPrefix(body.Head, "group-") {
				s.post(body.Head, body.Conclusion, body.At)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": body.Name, "head_sha": body.Head, "completed_at": body.At, "app": map[string]int64{"id": s.appID}})
		case strings.HasPrefix(path, "/commits/head-") && strings.HasSuffix(path, "/check-runs"):
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/commits/head-"), "/check-runs"))
			s.titleReads[n]++
			runs := []map[string]any{}
			if s.titleSucceeded(n) {
				runs = append(runs, map[string]any{"id": 9000 + n, "name": "pr-title", "head_sha": fmt.Sprintf("head-%d", n), "status": "completed", "conclusion": "success", "app": map[string]int64{"id": s.titleApp}})
				if s.newerFailed[n] {
					runs = append(runs, map[string]any{"id": 19000 + n, "name": "pr-title", "head_sha": fmt.Sprintf("head-%d", n), "status": "completed", "conclusion": "failure", "app": map[string]int64{"id": s.titleApp}})
				}
			} else if s.titleReads[n] > 1 {
				runs = append(runs, map[string]any{"id": 9000 + n, "name": "pr-title", "head_sha": fmt.Sprintf("head-%d", n), "status": "in_progress", "conclusion": nil, "app": map[string]int64{"id": s.titleApp}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		case strings.HasPrefix(path, "/git/commits/group-"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			tree := "part-tree"
			if sha == "group-10" {
				tree = "tested-tree"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]string{"sha": tree}})
		case strings.HasPrefix(path, "/commits/group-") && strings.HasSuffix(path, "/check-runs"):
			_, _ = fmt.Fprint(w, `{"total_count":1,"check_runs":[{"name":"pr-title","conclusion":"success"}]}`)
		case r.URL.Path == "/graphql":
			s.graphql(w, r)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

// post records the checker's merge-bot result on a merge group, merges the whole queue on the
// final group's success, and removes a failed head entry unless keepFailed holds it.
func (s *groupsStandIn) post(sha, conclusion string, at time.Time) {
	if !s.built {
		s.postedEarly = true
	}
	s.posted[sha] = conclusion
	if sha == "group-10" && conclusion == "success" {
		s.mergeTime = at.Add(s.mergeDelay)
		s.queue = nil
		return
	}
	if s.emptyAfterAll {
		if len(s.posted) >= 10 {
			s.queue = nil
		}
		return
	}
	if conclusion == "failure" && !s.keepFailed && len(s.queue) > 0 && sha == s.groupSHA(s.queue[0]) {
		s.queue = s.queue[1:]
		s.generation++
	}
}

func (s *groupsStandIn) graphql(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	number := func() int {
		id, _ := body.Variables["id"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(id, "PR_"))
		return n
	}
	switch {
	case strings.Contains(body.Query, "enqueuePullRequest"):
		n := number()
		if n == s.failEnqueueAt {
			_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":null},"errors":[{"message":"enqueue refused"}]}`)
			return
		}
		if !s.titleSatisfies(n) {
			s.refused = append(s.refused, n)
			_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":null},"errors":[{"type":"UNPROCESSABLE","path":["enqueuePullRequest"],"message":"Pull request Required status check \"pr-title\" is expected."}]}`)
			return
		}
		s.enqueued = append(s.enqueued, n)
		s.enteredAt[n] = time.Now().UTC()
		s.queue = append(s.queue, n)
		_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"queued"}}}}`)
	case strings.Contains(body.Query, "dequeuePullRequest"):
		n := number()
		s.dequeued = append(s.dequeued, n)
		s.queue = slices.DeleteFunc(s.queue, func(q int) bool { return q == n })
		_, _ = fmt.Fprint(w, `{"data":{"dequeuePullRequest":{"mergeQueueEntry":{"id":"left"}}}}`)
	case strings.Contains(body.Query, "timelineItems"):
		n, _ := body.Variables["number"].(float64)
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"AddedToMergeQueueEvent","createdAt":%q}]}}}}}`, s.enteredAt[int(n)].Format(time.RFC3339Nano))
	default:
		if s.blockQueueOnce {
			s.blockQueueOnce = false
			<-r.Context().Done()
			return
		}
		if s.failQueueOnce {
			s.failQueueOnce = false
			http.Error(w, "queue unavailable", http.StatusServiceUnavailable)
			return
		}
		s.snapshots++
		nodes := []map[string]any{}
		if len(s.queue) == 0 && s.nullEmptyQueue {
			nodes = nil
		}
		for i, n := range s.queue {
			node := map[string]any{"position": i + 1, "pullRequest": map[string]int{"number": n}}
			// The first read after the last entry finds its group not yet built.
			if s.generation > 0 || s.snapshots > 1 || i < len(s.queue)-1 {
				node["headCommit"] = map[string]string{"oid": s.groupSHA(n)}
			}
			nodes = append(nodes, node)
		}
		if len(s.queue) == 10 && s.snapshots > 1 {
			s.built = true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]bool{"hasNextPage": false}, "nodes": nodes}}}}})
	}
}
