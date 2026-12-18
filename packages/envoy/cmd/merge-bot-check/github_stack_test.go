package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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
	var args []string
	if strings.HasPrefix(tc.name, "control-") {
		args = append(args, "--last-group-differs")
	}
	if strings.HasPrefix(tc.name, "no-wait-") {
		args = append(args, "--no-wait")
	}
	checkStackReplay(t, filepath.Join("testdata", "github-stack", tc.name+".json"), args, tc.code, tc.fault)
}

func checkStackReplay(t *testing.T, path string, flags []string, code int, fault string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	got := run(t.Context(), append([]string{"github-stack", "--from-file", path}, flags...), &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if got != code {
		t.Fatalf("exit = %d, want %d: %s", got, code, text)
	}
	if fault != "" && !strings.Contains(text, fault) {
		t.Errorf("output does not name %q: %s", fault, text)
	}
	if (code == 0) != strings.Contains(text, "PASS") {
		t.Errorf("exit %d and PASS disagree: %s", code, text)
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

// stackAt is a time of the recorded runs' day, 2026-12-17, in UTC.
func stackAt(clock string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, "2026-12-17T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

// stackMergedAt sets the layers' merge times, then the plain pull request's.
func stackMergedAt(r *githubStackRecord, clocks ...string) {
	for i, clock := range clocks {
		at := stackAt(clock)
		if i < len(r.Stack) {
			r.Stack[i].MergedAt = &at
		} else {
			r.Plain.MergedAt = &at
		}
	}
}

// stackRequestRefused records a merge-async answer that carries no merge request.
func stackRequestRefused(call *mergeAsyncCall, status int, message string) {
	call.HTTPStatus, call.Message = status, message
	call.Status, call.UUID, call.Result, call.ResultMessage = "", "", "", ""
}

// Each case is pass.json with one change, so the rule it names is the only one that can decide it.
func TestGithubStackFromChangedPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(r *githubStackRecord)
		flags  []string
		code   int
		fault  string
	}{
		{"the last merge 5m01s after the last entry", func(r *githubStackRecord) {
			stackMergedAt(r, "10:06:08", "10:06:09", "10:06:10", "10:06:11")
		}, nil, 1, "5m1s from the last entry to the merge"},
		{"the last merge 4m59s after the last entry", func(r *githubStackRecord) {
			stackMergedAt(r, "10:06:06", "10:06:07", "10:06:08", "10:06:09")
		}, nil, 0, ""},
		{"merge-async at layer 2's head", func(r *githubStackRecord) { r.MergeAsync.SHA = "head-2" }, nil, 1, "not the top layer #3 at its tested head head-3 with merge_queue"},
		{"merge-async with merge_action merge", func(r *githubStackRecord) { r.MergeAsync.MergeAction = "merge" }, nil, 1, "not the top layer #3 at its tested head head-3 with merge_queue"},
		{"an earlier merge group passes at the tested tree", func(r *githubStackRecord) {
			r.Groups[2].Tree, r.Groups[2].CheckConclusion = "tested-tree", "success"
		}, nil, 1, "merge-bot passes only the group of every entry"},
		{"layers out of order in a read before an in-order one", func(r *githubStackRecord) {
			r.QueueReads = slices.Insert(r.QueueReads, 2, queueOrder{At: stackAt("10:01:05"), Entries: []int{2, 1, 3}})
		}, nil, 1, "out of stack order"},
		{"layer 2 queued before layer 1", func(r *githubStackRecord) {
			r.QueueReads = slices.Insert(r.QueueReads, 2, queueOrder{At: stackAt("10:01:05"), Entries: []int{2}})
		}, nil, 1, "out of stack order"},
		{"the stack queued before the call", func(r *githubStackRecord) { r.QueueReads[0].Entries = []int{1, 2, 3} }, nil, 1, "before the merge-async call"},
		{"the plain pull request queued before its entry", func(r *githubStackRecord) { r.QueueReads[2].Entries = []int{1, 2, 3, 4} }, nil, 1, "before the run entered it"},
		{"no queue read before the call", func(r *githubStackRecord) { r.QueueReads = r.QueueReads[1:] }, nil, 3, "no queue read before the merge-async call"},
		{"queue entries with no time", func(r *githubStackRecord) {
			for i := range r.Timeline {
				r.Timeline[i].At = time.Time{}
			}
		}, nil, 3, "AddedToMergeQueueEvent with no time"},
		{"queue reads with no time", func(r *githubStackRecord) {
			for i := range r.QueueReads {
				r.QueueReads[i].At = time.Time{}
			}
		}, nil, 3, "has no time"},
		{"an empty merge-async record", func(r *githubStackRecord) { r.MergeAsync = &mergeAsyncCall{} }, nil, 3, "made no merge-async call"},
		{"merge-async with no answer time", func(r *githubStackRecord) { r.MergeAsync.AnsweredAt = time.Time{} }, nil, 3, "no call or answer time"},
		{"merge-async with no call time", func(r *githubStackRecord) { r.MergeAsync.CalledAt = time.Time{} }, nil, 3, "no call or answer time"},
		{"the plain pull request's entry with no time", func(r *githubStackRecord) { r.PlainEnteredAt = &time.Time{} }, nil, 3, "entry has no time"},
		{"a merge with no time", func(r *githubStackRecord) { r.Stack[0].MergedAt = &time.Time{} }, nil, 3, "merge with no time"},
		{"merges that are the layers' own heads", func(r *githubStackRecord) {
			for i := range r.Stack {
				r.Stack[i].MergeCommitSHA = r.Stack[i].Head
				r.MergeCommits[i].SHA = r.Stack[i].Head
				if i > 0 {
					r.MergeCommits[i].Parents = []string{r.Stack[i-1].Head}
				}
			}
			r.MergeCommits[3].Parents = []string{r.Stack[2].Head}
		}, nil, 1, "its own head"},
		{"main's tree after the last merge is not the tested tree", func(r *githubStackRecord) { r.MergeCommits[3].Tree = "other-tree" }, nil, 1, "not the tested tree"},
		{"main's last merge commit has no tree", func(r *githubStackRecord) { r.MergeCommits[3].Tree = "" }, nil, 3, "records no tree"},
		{"the pushed stack's call refused for a rate limit", func(r *githubStackRecord) {
			stackRequestRefused(r.Pushed.MergeAsync, http.StatusTooManyRequests, "API rate limit exceeded")
		}, nil, 3, "GitHub did not judge the stack"},
		{"the pushed stack's call refused for a permission", func(r *githubStackRecord) {
			stackRequestRefused(r.Pushed.MergeAsync, http.StatusForbidden, "Resource not accessible by integration")
		}, nil, 3, "GitHub did not judge the stack"},
		{"the first call refused for a rate limit", func(r *githubStackRecord) {
			stackRequestRefused(r.MergeAsync, http.StatusTooManyRequests, "API rate limit exceeded")
		}, nil, 3, "GitHub did not judge the stack"},
		{"GitHub merged the pushed stack", func(r *githubStackRecord) {
			r.Pushed.MergeAsync.Result, r.Pushed.MergeAsync.ResultMessage = "merged", ""
		}, nil, 1, "result is merged"},
		{"the pushed stack enqueued and never seen queued", func(r *githubStackRecord) {
			r.Pushed.MergeAsync.Result, r.Pushed.MergeAsync.ResultMessage = "enqueued", ""
		}, nil, 3, "no queue read showed its layers queued"},
		{"the pushed stack's layer 2 at its old head at the end", func(r *githubStackRecord) { r.Pushed.Final[1].Head = "head-6" }, nil, 3, "not the pushed commit"},
		{"the pushed stack's final state of other pull requests", func(r *githubStackRecord) {
			for i := range r.Pushed.Final {
				r.Pushed.Final[i].Number += 100
			}
		}, nil, 3, "not its layers"},
		{"layer 2 pushed before its tests", func(r *githubStackRecord) { r.Pushed.PushedAt = stackAt("10:03:02") }, nil, 3, "after its tests"},
		{"layer 2's tests unrecorded", func(r *githubStackRecord) { r.Pushed.TestedChecks = nil }, nil, 3, "no passed pr-title check"},
		{"replayed with --layers 4", func(*githubStackRecord) {}, []string{"--layers", "4"}, 1, "does not match --layers"},
		{"a record of cybermonklabs/legion", func(r *githubStackRecord) { r.Repo = "CyberMonkLabs/Legion" }, nil, 1, "not a scratch repository"},
		{"a record that names no repository", func(r *githubStackRecord) { r.Repo = "" }, nil, 3, "names no repository"},
		{"a disabled ruleset", func(r *githubStackRecord) { r.Ruleset.Enforcement = "disabled" }, nil, 3, "enforcement is disabled"},
		{"a ruleset that only evaluates", func(r *githubStackRecord) { r.Ruleset.Enforcement = "evaluate" }, nil, 3, "enforcement is evaluate"},
		{"a ruleset that records no enforcement", func(r *githubStackRecord) { r.Ruleset.Enforcement = "" }, nil, 3, "records no enforcement"},
		{"reads during the merge that hold the layers not yet merged", func(r *githubStackRecord) {
			r.QueueReads = append(r.QueueReads,
				queueOrder{At: stackAt("10:01:40.500"), Entries: []int{2, 3, 4}},
				queueOrder{At: stackAt("10:01:41.500"), Entries: []int{3, 4}},
				queueOrder{At: stackAt("10:01:42.500"), Entries: []int{4}},
				queueOrder{At: stackAt("10:01:44"), Entries: []int{}})
		}, nil, 0, ""},
		{"a read during the merge with the layers out of order", func(r *githubStackRecord) {
			r.QueueReads = append(r.QueueReads, queueOrder{At: stackAt("10:01:40.500"), Entries: []int{3, 2, 4}})
		}, nil, 1, "out of stack order"},
		{"a read during the merge without a layer that never merged", func(r *githubStackRecord) {
			r.Stack[1].MergedAt = nil
			r.QueueReads = append(r.QueueReads, queueOrder{At: stackAt("10:01:41.500"), Entries: []int{3, 4}})
		}, nil, 1, "out of stack order"},
		{"the pushed stack's request still pending", func(r *githubStackRecord) {
			r.Pushed.MergeAsync.Result, r.Pushed.MergeAsync.ResultMessage = "pending", ""
		}, nil, 3, "never ended"},
		{"a pushed layer still queued at the end", func(r *githubStackRecord) { r.Pushed.FinalQueue = []int{5} }, nil, 3, "still queued"},
		{"a layer merged before the last merge group passed", func(r *githubStackRecord) {
			stackMergedAt(r, "10:01:22")
		}, nil, 1, "merged before the last merge group passed"},
		{"the final merge group out of order", func(r *githubStackRecord) { r.Groups[3].Members = []int{1, 2, 4, 3} }, nil, 1, "not the stack in stack order"},
		{"no AddedToMergeQueueEvent for the plain pull request", func(r *githubStackRecord) { r.Timeline = r.Timeline[:3] }, nil, 3, "#4 has no AddedToMergeQueueEvent"},
		{"the stack shown queued 5m01s after the answer", func(r *githubStackRecord) {
			r.QueueReads[2] = queueOrder{At: stackAt("10:06:01.400"), Entries: []int{1, 2, 3}}
			r.QueueReads[3] = queueOrder{At: stackAt("10:06:07"), Entries: []int{1, 2, 3, 4}}
			entered := stackAt("10:06:02")
			r.PlainEnteredAt = &entered
			r.Timeline[3].At = stackAt("10:06:03")
			for i := range r.Groups {
				r.Groups[i].CheckAt = stackAt(fmt.Sprintf("10:06:2%d", i))
			}
			stackMergedAt(r, "10:06:40", "10:06:41", "10:06:42", "10:06:43")
		}, nil, 1, "5m1s after the merge-async answer"},
		{"the last merge group not at the tested tree", func(r *githubStackRecord) {
			r.Groups[3].Tree, r.Groups[3].CheckConclusion = "other-tree", "failure"
		}, nil, 1, "did not pass at the tested tree"},
		{"GitHub failed the stack's merge request", func(r *githubStackRecord) { r.MergeAsync.Result = "failed" }, nil, 1, "refused or failed"},
		{"the plain pull request never entered", func(r *githubStackRecord) {
			r.PlainEnteredAt = nil
			r.QueueReads[3].Entries = []int{1, 2, 3}
		}, nil, 1, "never entered"},
		{"replayed with --no-wait", func(*githubStackRecord) {}, []string{"--no-wait"}, 1, "does not match --no-wait"},
		{"replayed with --last-group-differs", func(*githubStackRecord) {}, []string{"--last-group-differs"}, 1, "does not match --last-group-differs"},
		{"the ruleset does not require merge-bot", func(r *githubStackRecord) {
			r.Ruleset.Rules[0].Parameters.RequiredChecks = r.Ruleset.Rules[0].Parameters.RequiredChecks[:1]
		}, nil, 1, "does not require merge-bot"},
		{"two final merge groups", func(r *githubStackRecord) {
			r.Groups = slices.Insert(r.Groups, 3, measuredGroup{HeadSHA: "group-4a", Tree: "part-4a", Members: []int{1, 2, 3, 4}, CheckConclusion: "failure", CheckAt: stackAt("10:01:22.500")})
		}, nil, 1, "multiple final merge groups"},
		{"a pushed layer without its stack object", func(r *githubStackRecord) { r.Pushed.Stack[1].Stack = nil }, nil, 3, "pushed stack layer #6 has no stack object"},
		{"the pushed stack's merge-async at layer 2's head", func(r *githubStackRecord) { r.Pushed.MergeAsync.SHA = "head-6" }, nil, 1, "the pushed stack's merge-async named #7 at head-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[githubStackRecord](t, "github-stack", "pass")
			tc.change(&r)
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "changed.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			checkStackReplay(t, path, tc.flags, tc.code, tc.fault)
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

	onlyTop       bool   // queue only the requested layer
	outOfOrder    bool   // queue the stack's top two layers swapped
	enqueueBroken bool   // queue a stack that lost its linear history instead of failing it
	failFirst     bool   // fail the first stack's merge request
	noStack       int    // a pull request answered without its stack object
	fullName      string // the name GitHub answers for acme/spike, as for a renamed repository
	// pushedLag is the number of reads between a queued broken stack's request reading enqueued
	// and its layers showing in the queue; -1 is never.
	pushedLag int
	// plainChangesNothing keeps the plain pull request's file out of every tree, so the merge
	// group before it already holds the tested tree.
	plainChangesNothing bool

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

	requests    []string // every request, as its method and path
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
	lag    int   // reads left before queued shows in the queue
	queued []int // the layers an enqueued request has not shown yet
}

func newStackStandIn(t *testing.T) *stackStandIn {
	return &stackStandIn{
		t: t, commits: map[string]standCommit{"base": {tree: "tree()"}}, trees: map[string][]string{"tree()": nil},
		branches: map[string]string{}, prs: map[int]*standPR{}, stacks: map[int][]int{}, main: "base",
		asyncs: map[string]*standAsync{}, timeline: map[int][]string{}, groups: map[string][]int{}, posted: map[string]string{},
	}
}

func (s *stackStandIn) treeOf(paths []string) string {
	if s.plainChangesNothing {
		paths = slices.DeleteFunc(paths, func(path string) bool { return strings.HasSuffix(path, "/plain.txt") })
	}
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
		if a.lag > 0 {
			if a.lag--; a.lag == 0 {
				s.enter(a.queued...)
			}
			continue
		}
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
		a.status = "enqueued"
		if a.broken && s.pushedLag != 0 {
			a.lag, a.queued = s.pushedLag, layers
			continue
		}
		s.enter(layers...)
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
		s.commits[squash] = standCommit{tree: s.treeOf(append(slices.Clone(s.trees[s.commits[s.main].tree]), s.trees[s.commits[s.prs[n].head].tree]...)), parents: []string{s.main}}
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
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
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
			name := s.fullName
			if name == "" {
				name = "acme/spike"
			}
			answer(map[string]any{"id": 4242, "full_name": name, "default_branch": "main"})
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
			broken := s.failFirst && len(s.asyncs) == 0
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
			answer(map[string]any{"total_count": 1, "check_runs": []map[string]any{{"id": 2, "name": "pr-title", "head_sha": sha, "status": "completed", "conclusion": "success", "completed_at": time.Now().UTC(), "app": map[string]int64{"id": 15368}}}})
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
	t.Run("a pushed stack that shows queued only after its request reads enqueued is watched until it leaves", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.enqueueBroken, s.pushedLag = true, 2
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || !slices.ContainsFunc(slices.Collect(maps.Keys(s.posted)), func(sha string) bool { return slices.Contains(s.groups[sha], 6) }) {
			t.Fatalf("live exit %d, replay exit %d, posted %v: %s", code, replay, s.posted, out)
		}
	})
	t.Run("a pushed stack enqueued but never shown queued gives UNKNOWN once the queue wait passes", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.enqueueBroken, s.pushedLag = true, -1
		code, out, replay := runStackAgainst(t, s)
		if code != 3 || replay != 3 || !strings.Contains(out, "no queue read showed its layers queued") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
	})
	t.Run("merge-bot fails the group before the plain pull request even at the tested tree", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.plainChangesNothing = true
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || s.posted["group-1-2-3"] != "failure" || s.posted["group-1-2-3-4"] != "success" {
			t.Fatalf("live exit %d, replay exit %d, posted %v: %s", code, replay, s.posted, out)
		}
	})
	t.Run("a failed stack request under --no-wait fails without waiting for the queue", func(t *testing.T) {
		fastStackBounds(t)
		s := newStackStandIn(t)
		s.failFirst = true
		code, out, replay := runStackAgainst(t, s, "--no-wait")
		if code != 1 || replay != 1 || !strings.Contains(out, "refused or failed") || !slices.Contains(s.dequeued, 4) {
			t.Fatalf("live exit %d, replay exit %d, dequeued %v: %s", code, replay, s.dequeued, out)
		}
	})
	// GitHub answers a renamed repository's old name with the repository it now names, and re-sends
	// a write there, so the run must refuse by the name GitHub answers before it reads anything else.
	for _, tc := range []struct{ label, name, refusal string }{
		{"the production repository", "cybermonklabs/legion", "the production repository is refused"},
		{"another repository", "acme/renamed", "name the scratch repository as GitHub does"},
	} {
		t.Run("a --repo that GitHub answers as "+tc.label+" is refused before any other request", func(t *testing.T) {
			fastStackBounds(t)
			s := newStackStandIn(t)
			s.fullName = tc.name
			code, out, _ := runStackAgainst(t, s)
			if code != 3 || !strings.Contains(out, tc.refusal) || !slices.Equal(s.requests, []string{"GET /repos/acme/spike"}) {
				t.Fatalf("live exit %d, requests %v: %s", code, s.requests, out)
			}
		})
	}
}
