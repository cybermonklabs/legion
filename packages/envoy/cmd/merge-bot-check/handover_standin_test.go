package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	standInAppToken     = "app-installation-token"
	standInRulesetToken = "ruleset-token"
)

// handoverStandIn stands in for a scratch repository's git data, pull requests, check runs, ruleset
// and HEADGREEN merge queue. A merge group runs the workflows of its own tree: the mirrored ci.yaml
// before the cutover gives ci-ok and pr-title, the cutover's title workflow gives pr-title. Those
// checks stay in progress for hold queue reads, then pass. GitHub merges every entry up to the last
// merge group whose required checks all passed, and a removal rebuilds every group behind it.
type handoverStandIn struct {
	t     *testing.T
	mu    sync.Mutex
	hold  int
	rules []any
	seq   int
	// trees holds each tree's files, changes the entries that made a tree from its base, commits each
	// commit's tree.
	trees   map[string]map[string]string
	changes map[string]map[string]*string
	commits map[string]string
	refs    map[string]string
	main    string
	pulls   map[int]*standInPull
	queue   []int
	group   map[int]string        // each queued entry's merge group
	reads   map[string]int        // queue reads that have seen each merge group
	bot     map[string][]checkRun // the checker's own check runs on each commit
	// rulesetWrites counts PUTs of the ruleset.
	rulesetWrites int
}

type standInPull struct {
	number int
	head   string
	merged *time.Time
}

func newHandoverStandIn(t *testing.T) *handoverStandIn {
	s := &handoverStandIn{t: t, hold: 5, trees: map[string]map[string]string{}, changes: map[string]map[string]*string{}, commits: map[string]string{}, refs: map[string]string{}, pulls: map[int]*standInPull{}, group: map[int]string{}, reads: map[string]int{}, bot: map[string][]checkRun{}}
	// The scratch repository as the 2026-12-07 measurement left it: a workflow named gate, and
	// merge-bot alone required.
	s.trees["tree-0"] = map[string]string{".github/workflows/gate.yaml": "name: gate\n", "README.md": "scratch\n"}
	s.commits["main-0"] = "tree-0"
	s.main = "main-0"
	var ruleset map[string]any
	if err := json.Unmarshal([]byte(`{"rules":[
		{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"merge-bot"}]}},
		{"type":"merge_queue","parameters":{"max_entries_to_build":50,"max_entries_to_merge":50,"grouping_strategy":"HEADGREEN","merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0,"check_response_timeout_minutes":180}}]}`), &ruleset); err != nil {
		t.Fatal(err)
	}
	s.rules = ruleset["rules"].([]any)
	return s
}

func (s *handoverStandIn) next(kind string) string {
	s.seq++
	return fmt.Sprintf("%s-%d", kind, s.seq)
}

// required is the ruleset's required checks, by context and pinned App.
func (s *handoverStandIn) required() []requiredCheck {
	var out []requiredCheck
	for _, rule := range s.rules {
		rule := rule.(map[string]any)
		if rule["type"] != "required_status_checks" {
			continue
		}
		for _, check := range rule["parameters"].(map[string]any)["required_status_checks"].([]any) {
			check := check.(map[string]any)
			app, _ := check["integration_id"].(float64)
			out = append(out, requiredCheck{check["context"].(string), int64(app)})
		}
	}
	return out
}

// isGroup is whether a commit is a merge group the queue built.
func (s *handoverStandIn) isGroup(sha string) bool {
	return strings.HasPrefix(sha, "group-")
}

// runs is every check run on a commit: the checker's, then the workflows its tree runs.
func (s *handoverStandIn) runs(sha string) []checkRun {
	out := slices.Clone(s.bot[sha])
	files := s.trees[s.commits[sha]]
	workflow := func(name string, done bool) {
		run := checkRun{ID: int64(len(out) + 1000), Name: name, HeadSHA: sha, Status: "in_progress"}
		run.App.ID = githubActionsAppID
		if done {
			run.Status, run.Conclusion = "completed", "success"
		}
		out = append(out, run)
	}
	if !s.isGroup(sha) {
		if strings.Contains(files[handoverCIPath], "pull_request:") {
			workflow("ci-ok", true)
			workflow("pr-title", true)
		}
		return out
	}
	done := s.reads[sha] >= s.hold
	if strings.Contains(files[handoverCIPath], "merge_group:") {
		workflow("ci-ok", done)
		workflow("pr-title", done)
	}
	if _, ok := files[handoverTitlePath]; ok {
		workflow("pr-title", done)
	}
	return out
}

func (s *handoverStandIn) passes(sha string) bool {
	runs := s.runs(sha)
	for _, check := range s.required() {
		if !slices.ContainsFunc(runs, func(run checkRun) bool {
			return run.Name == check.Context && run.Status == "completed" && run.Conclusion == "success" && (check.App == 0 || run.App.ID == check.App)
		}) {
			return false
		}
	}
	return true
}

// rebuild makes a new merge group for each entry from position from on: main's files and the
// changes of every entry up to it.
func (s *handoverStandIn) rebuild(from int) {
	for i := from; i < len(s.queue); i++ {
		files := maps.Clone(s.trees[s.commits[s.main]])
		for _, n := range s.queue[:i+1] {
			for path, content := range s.changes[s.commits[s.pulls[n].head]] {
				if content == nil {
					delete(files, path)
				} else {
					files[path] = *content
				}
			}
		}
		tree, sha := s.next("tree"), s.next("group")
		s.trees[tree], s.commits[sha] = files, tree
		s.group[s.queue[i]] = sha
	}
}

// readQueue counts a read of each queued merge group, then merges every entry up to the last group
// whose required checks all passed.
func (s *handoverStandIn) readQueue() {
	for _, n := range s.queue {
		s.reads[s.group[n]]++
	}
	for j := len(s.queue) - 1; j >= 0; j-- {
		if !s.passes(s.group[s.queue[j]]) {
			continue
		}
		at := time.Now().UTC()
		for _, n := range s.queue[:j+1] {
			s.pulls[n].merged = &at
		}
		s.main = s.group[s.queue[j]]
		s.queue = s.queue[j+1:]
		break
	}
}

func (s *handoverStandIn) handler() http.HandlerFunc {
	t := s.t
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.HasPrefix(path, "/rulesets") != (token == standInRulesetToken) {
			t.Errorf("%s %s used token %q: the ruleset token reads and writes the ruleset alone", r.Method, r.URL.Path, token)
		}
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case path == "/rulesets":
			write([]any{map[string]any{"id": 28951581}})
		case path == "/rulesets/28951581" && r.Method == http.MethodPut:
			s.rules = body["rules"].([]any)
			s.rulesetWrites++
			write(map[string]any{"id": 28951581})
		case path == "/rulesets/28951581":
			write(map[string]any{"id": 28951581, "bypass_actors": []any{}, "rules": s.rules})
		case path == "":
			write(map[string]any{"default_branch": "main"})
		case path == "/git/ref/heads/main":
			write(map[string]any{"object": map[string]any{"sha": s.main}})
		case strings.HasPrefix(path, "/git/commits/"):
			write(map[string]any{"tree": map[string]any{"sha": s.commits[strings.TrimPrefix(path, "/git/commits/")]}})
		case strings.HasPrefix(path, "/git/trees/"):
			var entries []any
			for p, content := range s.trees[strings.TrimPrefix(path, "/git/trees/")] {
				entries = append(entries, map[string]any{"path": p, "type": "blob", "sha": gitBlobSHA(content)})
			}
			write(map[string]any{"truncated": false, "tree": entries})
		case path == "/git/trees":
			files, changed := maps.Clone(s.trees[body["base_tree"].(string)]), map[string]*string{}
			for _, entry := range body["tree"].([]any) {
				entry := entry.(map[string]any)
				p := entry["path"].(string)
				if content, ok := entry["content"].(string); ok {
					files[p], changed[p] = content, &content
				} else {
					delete(files, p)
					changed[p] = nil
				}
			}
			tree := s.next("tree")
			s.trees[tree], s.changes[tree] = files, changed
			write(map[string]any{"sha": tree})
		case path == "/git/commits":
			sha := s.next("commit")
			s.commits[sha] = body["tree"].(string)
			write(map[string]any{"sha": sha})
		case path == "/git/refs":
			s.refs[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			write(map[string]any{})
		case path == "/pulls":
			n := len(s.pulls) + 1
			s.pulls[n] = &standInPull{number: n, head: s.refs[body["head"].(string)]}
			write(map[string]any{"number": n})
		case strings.HasPrefix(path, "/pulls/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
			pr := s.pulls[n]
			write(map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "head": map[string]any{"sha": pr.head}, "created_at": time.Now().UTC(), "merged_at": pr.merged})
		case path == "/check-runs":
			run := checkRun{ID: int64(s.seq + 1), Name: body["name"].(string), HeadSHA: body["head_sha"].(string), Status: "completed", Conclusion: body["conclusion"].(string), CompletedAt: time.Now().UTC()}
			run.App.ID = queueWriterAppID
			s.seq++
			s.bot[run.HeadSHA] = append(s.bot[run.HeadSHA], run)
			write(run)
		case strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			runs := s.runs(strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs"))
			write(map[string]any{"total_count": len(runs), "check_runs": runs})
		case r.URL.Path == "/graphql":
			s.graphql(w, body)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

func (s *handoverStandIn) graphql(w http.ResponseWriter, body map[string]any) {
	query, _ := body["query"].(string)
	vars, _ := body["variables"].(map[string]any)
	number := func() int {
		id, _ := vars["id"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(id, "PR_"))
		return n
	}
	refuse := func(message string) {
		_, _ = fmt.Fprintf(w, `{"data":{"enqueuePullRequest":null},"errors":[{"message":%q}]}`, message)
	}
	switch {
	case strings.Contains(query, "enqueuePullRequest"):
		n := number()
		pr := s.pulls[n]
		if head, _ := vars["head"].(string); pr == nil || head != pr.head {
			refuse("expected head is not the pull request's head")
			return
		}
		for _, check := range s.required() {
			if !slices.ContainsFunc(s.runs(pr.head), func(run checkRun) bool {
				return run.Name == check.Context && run.Conclusion == "success" && (check.App == 0 || run.App.ID == check.App)
			}) {
				refuse(fmt.Sprintf("Required status check %q is expected.", check.Context))
				return
			}
		}
		if jump, _ := vars["jump"].(bool); jump {
			s.queue = append([]int{n}, s.queue...)
			s.rebuild(0)
		} else {
			s.queue = append(s.queue, n)
			s.rebuild(len(s.queue) - 1)
		}
		_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"queued"}}}}`)
	case strings.Contains(query, "dequeuePullRequest"):
		n := number()
		at := slices.Index(s.queue, n)
		if at >= 0 {
			s.queue = slices.Delete(s.queue, at, at+1)
			s.rebuild(at)
		}
		_, _ = fmt.Fprint(w, `{"data":{"dequeuePullRequest":{"clientMutationId":null}}}`)
	case strings.Contains(query, "mergeQueue"):
		s.readQueue()
		nodes := []any{}
		for i, n := range s.queue {
			nodes = append(nodes, map[string]any{"position": i + 1, "pullRequest": map[string]any{"number": n}, "headCommit": map[string]any{"oid": s.group[n]}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}}}}})
	default:
		s.t.Errorf("unexpected GraphQL %s", query)
	}
}

// runHandoverAgainst runs handover live against s with an order's flags, then replays its record,
// and answers the live exit, its output and the replay's exit and output.
func runHandoverAgainst(t *testing.T, s *handoverStandIn, flags ...string) (int, string, int, string) {
	t.Helper()
	poll, wait, watch, checksWait, groupsPoll := handoverPoll, handoverWait, handoverWatch, requiredChecksWait, githubGroupsPoll
	handoverPoll, handoverWait, handoverWatch, requiredChecksWait, githubGroupsPoll = time.Millisecond, 20*time.Second, 300*time.Millisecond, 20*time.Second, time.Millisecond
	t.Cleanup(func() {
		handoverPoll, handoverWait, handoverWatch, requiredChecksWait, githubGroupsPoll = poll, wait, watch, checksWait, groupsPoll
	})
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", standInAppToken)
	t.Setenv("GH_RULESET_TOKEN", standInRulesetToken)
	record := filepath.Join(t.TempDir(), "handover.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"handover", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}, flags...), &stdout, &stderr)
	live := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), []string{"handover", "--from-file", record}, &stdout, &stderr)
	return code, live, replay, stdout.String() + stderr.String()
}

func TestHandoverStandIn(t *testing.T) {
	for _, tc := range []struct {
		name, flag, guarded string
		code                int
	}{
		{name: "handover", code: 0},
		{name: "wrong order", flag: "--wrong-order", guarded: "which removes the merge_group trigger, entered while ci-ok was required", code: 1},
		{name: "entry ahead", flag: "--entry-ahead", guarded: "entered ahead of the revert", code: 1},
		{name: "drain from head", flag: "--drain-from-head", guarded: "from the head of the queue", code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHandoverStandIn(t)
			var flags []string
			if tc.flag != "" {
				flags = append(flags, tc.flag)
			}
			code, live, replay, replayed := runHandoverAgainst(t, s, flags...)
			if code != tc.code || replay != tc.code || !strings.Contains(live, tc.guarded) || !strings.Contains(replayed, tc.guarded) {
				t.Fatalf("live exit %d, replay exit %d, want %d naming %q:\nlive: %s\nreplay: %s", code, replay, tc.code, tc.guarded, live, replayed)
			}
			t.Logf("live: %s", live)
			if len(s.queue) != 0 {
				t.Errorf("the run left %v queued", s.queue)
			}
			if s.rulesetWrites == 0 {
				t.Error("the run never wrote the ruleset")
			}
			if tc.code != 0 {
				return
			}
			files := s.trees[s.commits[s.main]]
			if files[handoverCIPath] != handoverCIBefore || len(slices.DeleteFunc(slices.Collect(maps.Keys(files)), func(p string) bool { return !strings.HasPrefix(p, ".github/workflows/") })) != 1 {
				t.Errorf("main's workflows after the run are not the mirrored ci.yaml alone: %v", slices.Collect(maps.Keys(files)))
			}
			if got := sortedRequired(s.required()); !slices.Equal(got, requiredBeforeCutover) {
				t.Errorf("the run left the required checks %v, want %v", got, requiredBeforeCutover)
			}
		})
	}
}

// Without the ruleset token, or against the production repository, the run writes nothing.
func TestHandoverRefusesBeforeAnyWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		rule    string
		code    int
		message string
	}{
		{"no repository", []string{"handover"}, standInRulesetToken, 2, "requires --repo"},
		{"production", []string{"handover", "--repo", "CybermonkLabs/Legion"}, standInRulesetToken, 2, "requires --repo"},
		{"no ruleset token", []string{"handover", "--repo", "acme/spike"}, "", 3, "GH_RULESET_TOKEN"},
		{"two orders", []string{"handover", "--repo", "acme/spike", "--wrong-order", "--entry-ahead"}, standInRulesetToken, 2, "separate runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
			defer server.Close()
			t.Setenv("GH_TOKEN", standInAppToken)
			t.Setenv("GH_RULESET_TOKEN", tc.rule)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(tc.args, "--github-api", server.URL), &stdout, &stderr)
			if code != tc.code || requests != 0 || !strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("exit %d after %d requests, want %d naming %q and no request: %s", code, requests, tc.code, tc.message, &stderr)
			}
		})
	}
}
