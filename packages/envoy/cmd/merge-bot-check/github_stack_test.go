package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// checkStackFixture replays a recorded github-stack run with the flags its name records: a
// control- record was made with --last-group-differs and a no-wait- record with --no-wait.
func checkStackFixture(t *testing.T, tc fixtureCase) {
	t.Helper()
	args := []string{"github-stack", "--from-file", filepath.Join("testdata", "github-stack", tc.name+".json")}
	if strings.HasPrefix(tc.name, "control-") {
		args = append(args, "--last-group-differs")
	}
	if strings.HasPrefix(tc.name, "no-wait-") {
		args = append(args, "--no-wait")
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if code != tc.code {
		t.Fatalf("exit = %d, want %d: %s", code, tc.code, text)
	}
	if tc.fault != "" && !strings.Contains(text, tc.fault) {
		t.Errorf("output does not name %q: %s", tc.fault, text)
	}
	if (tc.code == 0) != strings.Contains(text, "PASS") {
		t.Errorf("exit %d and PASS disagree: %s", tc.code, text)
	}
}

func TestGithubStackFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"top-layer-only", 1, "not the whole stack"},
		{"out-of-order", 1, "out of stack order"},
		{"last-entry-6m", 1, "from the last entry"},
		{"no-wait-plain-ahead", 1, "ahead of layer"},
		{"no-merge-async", 3, "merge-async"},
		{"layer-without-stack", 3, "stack object"},
		{"squash-out-of-order", 1, "squash commits"},
		{"pushed-layer-merged", 1, "pushed after its tests"},
		{"control-nothing-merged", 0, ""},
		{"control-layer-merged", 1, "merged despite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStackFixture(t, tc)
		})
	}
}

func TestGithubStackRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"github-stack", "--from-file", "testdata/github-stack/pass.json", "--record", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d: %s", code, &stderr)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"merge_async"`, `"queue_reads"`, `"pushed"`, `"merge_commits"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("recording lacks %s", key)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"github-stack", "--from-file", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay of the recording: exit=%d: %s", code, &stderr)
	}
}

func TestGithubStackHelpDescribesEvidenceBeforeFlags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "github-stack") {
		t.Fatalf("top-level help: exit=%d: %s", code, &stderr)
	}
	stderr.Reset()
	code := run(t.Context(), []string{"github-stack", "--help"}, &stdout, &stderr)
	text := stderr.String()
	evidence, flags := strings.Index(text, "Evidence:"), strings.Index(text, "Flags:")
	if code != 0 || evidence < 0 || flags < evidence {
		t.Fatalf("exit=%d, description does not precede flags: %s", code, text)
	}
	for _, flag := range []string{"-layers", "-last-group-differs", "-no-wait", "-from-file", "-record"} {
		if !strings.Contains(text[flags:], flag) {
			t.Errorf("help omits %s: %s", flag, text)
		}
	}
}

// The live run writes pull requests, a stack and queue entries, so it refuses
// cybermonklabs/legion and a repository left to the default, as github-groups does.
func TestGithubStackRefusesTheProductionRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--repo", "cybermonklabs/legion"}, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "CyberMonkLabs/Legion"}, "github-stack requires --repo naming a scratch repository"},
		{nil, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "acme/spike", "--layers", "2"}, "--layers must be from 3 through 49"},
		{[]string{"--repo", "acme/spike", "--layers", "50"}, "--layers must be from 3 through 49"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append([]string{"github-stack"}, tc.args...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}

// stackStandIn stands in for a scratch repository with GitHub stacks and a HEADGREEN merge queue,
// as GitHub's stacked pull requests reference describes them: merge-async answers 202 and queues
// the requested layer and every open layer below it in stack order a little later, all or none,
// and fails a stack whose layers lost their linear history. The queue builds one merge group per
// entry, merges every entry when the group of all of them passes, and empties when that group
// fails.
type stackStandIn struct {
	t  *testing.T
	mu sync.Mutex

	onlyTop       bool // queue only the requested layer
	outOfOrder    bool // queue the stack's top two layers swapped
	enqueueBroken bool // queue a stack that lost its linear history instead of failing it
	noStack       int  // a pull request answered without its stack object

	commits   map[string]standCommit
	trees     map[string][]string // tree id to its sorted paths
	branches  map[string]string
	prs       map[int]*standPR
	stacks    map[int][]int
	main      string
	asyncs    map[string]*standAsync
	timeline  map[int][]string
	groups    map[string][]int // merge-group head to its members
	posted    map[string]string
	queue     []int
	reads     int // queue reads
	changedAt int // the read count when the queue last changed; groups show from the next read

	asyncCalls  []int
	enqueued    []int
	dequeued    []int
	plainQueued []int // the queue as the plain pull request entered it
}

type standCommit struct {
	tree    string
	parents []string
}

type standPR struct {
	branch, base, head string
	merged             *time.Time
	squash             string
}

type standAsync struct {
	layers []int
	broken bool
	status string
	ticks  int
}

func newStackStandIn(t *testing.T) *stackStandIn {
	return &stackStandIn{
		t: t, commits: map[string]standCommit{"base": {tree: "tree()"}}, trees: map[string][]string{"tree()": nil},
		branches: map[string]string{}, prs: map[int]*standPR{}, stacks: map[int][]int{}, main: "base",
		asyncs: map[string]*standAsync{}, timeline: map[int][]string{}, groups: map[string][]int{}, posted: map[string]string{},
	}
}

func (s *stackStandIn) treeOf(paths []string) string {
	slices.Sort(paths)
	paths = slices.Compact(paths)
	id := "tree(" + strings.Join(paths, ",") + ")"
	s.trees[id] = paths
	return id
}

// stackOf answers the stack holding number and its place there, from 0.
func (s *stackStandIn) stackOf(number int) (int, []int, int) {
	for id, layers := range s.stacks {
		if i := slices.Index(layers, number); i >= 0 {
			return id, layers, i
		}
	}
	return 0, nil, -1
}

func (s *stackStandIn) event(number int, kind string) {
	s.timeline[number] = append(s.timeline[number], fmt.Sprintf(`{"__typename":%q,"createdAt":%q}`, kind, time.Now().UTC().Format(time.RFC3339Nano)))
}

func (s *stackStandIn) enter(numbers ...int) {
	for _, n := range numbers {
		s.queue = append(s.queue, n)
		s.event(n, "AddedToMergeQueueEvent")
	}
	s.changedAt = s.reads
}

func (s *stackStandIn) leave(numbers ...int) {
	for _, n := range numbers {
		if slices.Contains(s.queue, n) {
			s.queue = slices.DeleteFunc(s.queue, func(q int) bool { return q == n })
			s.event(n, "RemovedFromMergeQueueEvent")
		}
	}
	s.changedAt = s.reads
}

// tick lets each pending merge request resolve on the second read after it was made.
func (s *stackStandIn) tick() {
	for _, a := range s.asyncs {
		if a.status != "pending" {
			continue
		}
		if a.ticks++; a.ticks < 2 {
			continue
		}
		if a.broken && !s.enqueueBroken {
			a.status = "failed"
			continue
		}
		layers := slices.Clone(a.layers)
		switch {
		case s.onlyTop:
			layers = layers[len(layers)-1:]
		case s.outOfOrder:
			layers[len(layers)-1], layers[len(layers)-2] = layers[len(layers)-2], layers[len(layers)-1]
		}
		s.enter(layers...)
		a.status = "enqueued"
	}
}

// post takes the checker's merge-bot result on a merge group. The group of every queued entry
// decides the queue: success merges each entry as one squash commit in queue order, failure
// empties the queue.
func (s *stackStandIn) post(sha, conclusion string, at time.Time) {
	s.posted[sha] = conclusion
	members := s.groups[sha]
	if !slices.Equal(members, s.queue) {
		return
	}
	if conclusion != "success" {
		s.leave(members...)
		return
	}
	for i, n := range members {
		merged := at.Add(time.Duration(i+1) * time.Second)
		squash := fmt.Sprintf("squash-%d", n)
		s.commits[squash] = standCommit{tree: s.commits[s.prs[n].head].tree, parents: []string{s.main}}
		s.main = squash
		s.prs[n].merged, s.prs[n].squash = &merged, squash
	}
	s.queue = nil
	s.changedAt = s.reads
}

func (s *stackStandIn) handler() http.HandlerFunc {
	t := s.t
	fixture := readFixture[githubStackRecord](t, "github-stack", "pass")
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case r.URL.Path == "/graphql":
			s.graphql(w, body)
		case path == "":
			answer(map[string]string{"default_branch": "main"})
		case path == "/rulesets":
			answer([]map[string]int{{"id": 12331919}})
		case path == "/rulesets/12331919":
			answer(fixture.Ruleset)
		case path == "/git/ref/heads/main":
			answer(map[string]any{"object": map[string]string{"sha": s.main}})
		case path == "/git/trees":
			paths := slices.Clone(s.trees[body["base_tree"].(string)])
			for _, entry := range body["tree"].([]any) {
				paths = append(paths, entry.(map[string]any)["path"].(string))
			}
			answer(map[string]string{"sha": s.treeOf(paths)})
		case path == "/git/commits":
			sha := fmt.Sprintf("c%d", len(s.commits))
			var parents []string
			for _, p := range body["parents"].([]any) {
				parents = append(parents, p.(string))
			}
			s.commits[sha] = standCommit{tree: body["tree"].(string), parents: parents}
			answer(map[string]string{"sha": sha})
		case strings.HasPrefix(path, "/git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, ok := s.commits[sha]
			if !ok {
				http.NotFound(w, r)
				return
			}
			parents := []map[string]string{}
			for _, p := range commit.parents {
				parents = append(parents, map[string]string{"sha": p})
			}
			answer(map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case path == "/git/refs":
			s.branches[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			answer(map[string]any{})
		case strings.HasPrefix(path, "/git/refs/heads/") && r.Method == http.MethodPatch:
			branch := strings.TrimPrefix(path, "/git/refs/heads/")
			s.branches[branch] = body["sha"].(string)
			for _, pr := range s.prs {
				if pr.branch == branch {
					pr.head = body["sha"].(string)
				}
			}
			answer(map[string]any{})
		case path == "/pulls":
			n := len(s.prs) + 1
			head := body["head"].(string)
			s.prs[n] = &standPR{branch: head, base: body["base"].(string), head: s.branches[head]}
			answer(map[string]int{"number": n})
		case path == "/stacks":
			var layers []int
			for _, n := range body["pull_requests"].([]any) {
				layers = append(layers, int(n.(float64)))
			}
			for i, n := range layers {
				if want := "main"; i > 0 {
					want = s.prs[layers[i-1]].branch
					if s.prs[n].base != want {
						http.Error(w, "the pull requests cannot form a stack", http.StatusUnprocessableEntity)
						return
					}
				} else if s.prs[n].base != want {
					http.Error(w, "the bottom layer is not based on main", http.StatusUnprocessableEntity)
					return
				}
			}
			id := 100 + len(s.stacks)
			s.stacks[id] = layers
			answer(map[string]int{"number": id})
		case len(parts) == 2 && parts[0] == "pulls":
			n, _ := strconv.Atoi(parts[1])
			pr := s.prs[n]
			read := map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "head": map[string]string{"sha": pr.head}, "created_at": time.Now().UTC(), "merged_at": pr.merged, "merge_commit_sha": pr.squash}
			if id, layers, i := s.stackOf(n); i >= 0 && n != s.noStack {
				read["stack"] = map[string]any{"number": id, "position": i + 1, "size": len(layers), "base": map[string]string{"ref": "main"}}
			}
			answer(read)
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge-async" && r.Method == http.MethodPut:
			n, _ := strconv.Atoi(parts[1])
			s.asyncCalls = append(s.asyncCalls, n)
			_, layers, i := s.stackOf(n)
			if i < 0 || body["sha"] != s.prs[n].head || body["merge_action"] != "merge_queue" {
				http.Error(w, `{"status":"failed","details":{"message":"not a stack layer at that head"}}`, http.StatusUnprocessableEntity)
				return
			}
			broken := false
			for k := 1; k <= i; k++ {
				broken = broken || !slices.Contains(s.commits[s.prs[layers[k]].head].parents, s.prs[layers[k-1]].head)
			}
			uuid := fmt.Sprintf("uuid-%d", len(s.asyncs))
			s.asyncs[uuid] = &standAsync{layers: layers[:i+1], broken: broken, status: "pending"}
			w.WriteHeader(http.StatusAccepted)
			answer(map[string]any{"status": "pending", "details": map[string]string{"uuid": uuid, "message": "The merge request is pending."}})
		case len(parts) == 4 && parts[0] == "pulls" && parts[2] == "merge-async":
			s.tick()
			a := s.asyncs[parts[3]]
			message := ""
			if a.status == "failed" {
				message = "The stack does not have a linear history."
			}
			answer(map[string]any{"status": a.status, "details": map[string]string{"message": message}})
		case path == "/check-runs":
			at, _ := time.Parse(time.RFC3339Nano, body["completed_at"].(string))
			sha := body["head_sha"].(string)
			if _, ok := s.groups[sha]; ok {
				s.post(sha, body["conclusion"].(string), at)
			}
			answer(map[string]any{"id": 1, "name": body["name"], "head_sha": sha, "conclusion": body["conclusion"], "completed_at": at, "app": map[string]int64{"id": queueWriterAppID}})
		case strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			sha := strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs")
			answer(map[string]any{"total_count": 1, "check_runs": []map[string]any{{"id": 2, "name": "pr-title", "head_sha": sha, "status": "completed", "conclusion": "success", "app": map[string]int64{"id": 15368}}}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

func (s *stackStandIn) graphql(w http.ResponseWriter, body map[string]any) {
	query, _ := body["query"].(string)
	variables, _ := body["variables"].(map[string]any)
	number := func() int {
		id, _ := variables["id"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(id, "PR_"))
		return n
	}
	switch {
	case strings.Contains(query, "enqueuePullRequest"):
		n := number()
		if variables["head"] != s.prs[n].head {
			_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":null},"errors":[{"message":"expected head does not match"}]}`)
			return
		}
		s.enqueued = append(s.enqueued, n)
		s.plainQueued = slices.Clone(s.queue)
		s.enter(n)
		_, _ = fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"queued"}}}}`)
	case strings.Contains(query, "dequeuePullRequest"):
		n := number()
		s.dequeued = append(s.dequeued, n)
		leaving := []int{n}
		if _, layers, i := s.stackOf(n); i >= 0 {
			leaving = layers[i:]
		}
		s.leave(leaving...)
		_, _ = fmt.Fprint(w, `{"data":{"dequeuePullRequest":{"clientMutationId":null}}}`)
	case strings.Contains(query, "timelineItems"):
		n := int(variables["number"].(float64))
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}}`, strings.Join(s.timeline[n], ","))
	default:
		s.reads++
		s.tick()
		nodes := []map[string]any{}
		var paths []string
		paths = append(paths, s.trees[s.commits[s.main].tree]...)
		for i, n := range s.queue {
			node := map[string]any{"position": i + 1, "pullRequest": map[string]int{"number": n}}
			paths = append(paths, s.trees[s.commits[s.prs[n].head].tree]...)
			if s.reads > s.changedAt {
				members := slices.Clone(s.queue[:i+1])
				sha := "group"
				for _, m := range members {
					sha += "-" + strconv.Itoa(m)
				}
				s.groups[sha] = members
				s.commits[sha] = standCommit{tree: s.treeOf(slices.Clone(paths))}
				node["headCommit"] = map[string]string{"oid": sha}
			}
			nodes = append(nodes, node)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]bool{"hasNextPage": false}, "nodes": nodes}}}}})
	}
}

// runStackAgainst runs github-stack live against s with args added, then replays its record with
// the same flags, and answers the live exit, its output and the replay's exit.
func runStackAgainst(t *testing.T, s *stackStandIn, args ...string) (int, string, int) {
	t.Helper()
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", "test-installation-token")
	record := filepath.Join(t.TempDir(), "stack.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"github-stack", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}, args...), &stdout, &stderr)
	out := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), append([]string{"github-stack", "--from-file", record}, args...), &stdout, &stderr)
	return code, out, replay
}

// fastStackBounds shortens the measurement's polls and bounds for a local stand-in.
func fastStackBounds(t *testing.T) {
	t.Helper()
	fastGroupsBounds(t, 30*time.Second)
	queued := stackQueuedWait
	stackQueuedWait = 300 * time.Millisecond
	t.Cleanup(func() { stackQueuedWait = queued })
}

func TestGithubStackStandIn(t *testing.T) {
	t.Run("the stack and the plain pull request merge as one tested group", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		if !slices.Equal(s.asyncCalls, []int{3, 7}) || !slices.Equal(s.enqueued, []int{4}) || !slices.Equal(s.plainQueued, []int{1, 2, 3}) {
			t.Fatalf("merge-async calls %v, enqueued %v with the queue at %v; want the top layers of both stacks, and #4 behind the whole first stack", s.asyncCalls, s.enqueued, s.plainQueued)
		}
		for n := 1; n <= 4; n++ {
			if s.prs[n].merged == nil {
				t.Errorf("#%d did not merge", n)
			}
		}
		for n := 5; n <= 7; n++ {
			if s.prs[n].merged != nil {
				t.Errorf("#%d of the pushed stack merged", n)
			}
		}
	})
	t.Run("the different-tree control merges nothing", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s, "--last-group-differs")
		if code != 0 || replay != 0 || len(s.queue) != 0 {
			t.Fatalf("live exit %d, replay exit %d, queue %v: %s", code, replay, s.queue, out)
		}
		for sha, conclusion := range s.posted {
			if conclusion != "failure" {
				t.Errorf("control posted %s on %s", conclusion, sha)
			}
		}
		for n, pr := range s.prs {
			if pr.merged != nil {
				t.Errorf("#%d merged under the control", n)
			}
		}
	})
	t.Run("the no-wait control enters the plain pull request ahead of the stack", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s, "--no-wait")
		if code != 1 || replay != 1 || len(s.plainQueued) != 0 || !strings.Contains(out, "before a queue read showed every layer queued") || !strings.Contains(out, "ahead of layer") {
			t.Fatalf("live exit %d, replay exit %d, queue at the plain entry %v: %s", code, replay, s.plainQueued, out)
		}
	})
	t.Run("a stack queued as its top layer alone keeps the plain pull request out", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.onlyTop = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || len(s.enqueued) != 0 || !slices.Contains(s.dequeued, 3) || !strings.Contains(out, "not the whole stack") {
			t.Fatalf("live exit %d, replay exit %d, enqueued %v, dequeued %v: %s", code, replay, s.enqueued, s.dequeued, out)
		}
	})
	t.Run("layers queued out of stack order keep the plain pull request out", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.outOfOrder = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || len(s.enqueued) != 0 || !strings.Contains(out, "out of stack order") {
			t.Fatalf("live exit %d, replay exit %d, enqueued %v: %s", code, replay, s.enqueued, out)
		}
	})
	t.Run("a layer without a stack object stops the run before any entry", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.noStack = 2
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.asyncCalls) != 0 || len(s.enqueued) != 0 || !strings.Contains(out, "stack object") {
			t.Fatalf("live exit %d, merge-async calls %v, enqueued %v: %s", code, s.asyncCalls, s.enqueued, out)
		}
	})
	t.Run("a pushed stack that GitHub queues fails every merge group and merges no layer", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.enqueueBroken = true
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		posted := 0
		for sha, conclusion := range s.posted {
			if members := s.groups[sha]; slices.Contains(members, 6) {
				posted++
				if conclusion != "failure" {
					t.Errorf("posted %s on the pushed stack's merge group %s", conclusion, sha)
				}
			}
		}
		if posted == 0 || s.prs[5].merged != nil || s.prs[6].merged != nil || s.prs[7].merged != nil {
			t.Fatalf("pushed stack: %d merge groups posted, merged %v %v %v", posted, s.prs[5].merged, s.prs[6].merged, s.prs[7].merged)
		}
	})
}
