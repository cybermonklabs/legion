package main

import (
	"bytes"
	"cmp"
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

// probeRefusal is GitHub's answer to a merge whose head lacks App 5341240's merge-bot
// (stack-layers-merged-probe.md, arm a).
const probeRefusal = `Required status check "merge-bot" was not set by the expected GitHub app.`

// stackFlags answers the replay flags a fixture's name records. Every fixture is one of the probe's
// two-layer stacks, so --layers 2; a control- record adds its control's flag.
func stackFlags(name string) []string {
	flags := []string{"--layers", "2"}
	switch {
	case strings.HasPrefix(name, "control-top-only-"):
		flags = append(flags, "--top-layer-only")
	case strings.HasPrefix(name, "control-main-moved-"):
		flags = append(flags, "--main-moves")
	}
	return flags
}

// checkStackReplay replays path with flags and needs the exit code and each of names in the output.
func checkStackReplay(t *testing.T, path string, flags []string, code int, names ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	got := run(t.Context(), append([]string{"github-stack", "--from-file", path}, flags...), &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if got != code {
		t.Fatalf("exit = %d, want %d: %s", got, code, text)
	}
	for _, name := range names {
		if !strings.Contains(text, name) {
			t.Errorf("output does not name %q: %s", name, text)
		}
	}
	if (code == 0) != strings.Contains(text, "PASS") {
		t.Errorf("exit %d and PASS disagree: %s", code, text)
	}
}

// The fixtures are the probe's raw answers (stack-layers-merged-probe.md, stackprobe.9gtf7p/): pass
// is arm f1b, arm-f1-merge-commits is arm f1, post-from-another-app and the top-only controls are
// arm a's stack, and the main-moved records put arm b's plain pull request #43 behind arm a's stack
// as the mover. The probe read pull requests under API version 2026-03-10, which drops
// merge_commit_sha; the checker reads under 2022-11-28, so each merged layer's merge_commit_sha is
// the commit main's log in the same arm shows for it. The run's main reads and posts sit inside the
// seconds of the probe's own requests, in the run's order; the rules add legion's
// required_linear_history beside the probe's rules, which the probe's repository did not hold.
func TestGithubStackFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  int
		names []string
	}{
		{"pass", 0, []string{"one squash commit per layer"}},
		{"arm-f1-merge-commits", 1, []string{"has 2 parents", "merge_method"}},
		{"squash-out-of-order", 1, []string{"out of stack order"}},
		{"layer-open-after-merged", 1, []string{"left open"}},
		{"post-after-main-moved", 1, []string{"main had moved"}},
		{"post-from-another-app", 1, []string{"App 15368, not App 5341240"}},
		{"tree-differs", 1, []string{"not the tested tree"}},
		{"legion-repository", 1, []string{"not a scratch repository"}},
		{"no-merge-async", 3, []string{"no merge-async call"}},
		{"result-never-ended", 3, []string{"never ended"}},
		{"layer-without-stack", 3, []string{"stack object"}},
		{"rules-not-met", 3, []string{"linear history"}},
		{"guard-found-main-moved", 3, []string{"main moved from 9e912699fe48a2cd47264225fed164d082ba2d2b to 36d9d9361030030e44bef9eb82df33f38e53a1f7"}},
		{"control-top-only-refused", 0, []string{probeRefusal}},
		{"control-top-only-merged", 1, []string{"merged under --top-layer-only"}},
		{"control-main-moved-guarded", 0, []string{"no merge-async call"}},
		{"control-main-moved-called", 1, []string{"merge-async was called", "merged under --main-moves"}},
		{"replay-flags-differ", 1, []string{"record does not match --top-layer-only"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStackReplay(t, filepath.Join("testdata", "github-stack", tc.name+".json"), stackFlags(tc.name), tc.code, tc.names...)
		})
	}
}

// stackValue answers the value at path in a decoded record: map keys and list indexes.
func stackValue(v any, path ...any) any {
	for _, step := range path {
		switch key := step.(type) {
		case string:
			v = v.(map[string]any)[key]
		case int:
			v = v.([]any)[key]
		}
	}
	return v
}

func stackSet(r map[string]any, value any, path ...any) {
	parent := stackValue(r, path[:len(path)-1]...)
	switch key := path[len(path)-1].(type) {
	case string:
		parent.(map[string]any)[key] = value
	case int:
		parent.([]any)[key] = value
	}
}

// stackDrop removes entry i of the list at path.
func stackDrop(r map[string]any, i int, path ...any) {
	stackSet(r, slices.Delete(slices.Clone(stackValue(r, path...).([]any)), i, i+1), path...)
}

const (
	zeroTime  = "0001-01-01T00:00:00Z"
	passMain  = "a64b691486d77a1e1811c9a577a52936d35d5f80"
	movedMain = "0617fb2410225c2ad9955ba414bc1fa808bc6cb2"
)

// Each case is a fixture with one change, so the rule it names is the only one that can decide it.
// pass.json's main reads are 0 the tested main, 1 before #40's post, 2 before #41's and 3 before
// the call; arm a's controls read main before each post and before the call.
func TestGithubStackFromChangedFixture(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fixture string
		change        func(r map[string]any)
		flags         []string
		code          int
		names         []string
	}{
		{"merge-async at layer 1's head", "pass", func(r map[string]any) { stackSet(r, stackValue(r, "stack", 0, "head"), "merge_async", "sha") }, nil, 1, []string{"not the top layer #41 at its tested head"}},
		{"merge-async on layer 1", "pass", func(r map[string]any) { stackSet(r, 40, "merge_async", "number") }, nil, 1, []string{"not the top layer #41 at its tested head"}},
		{"merge-async naming no merge_method", "pass", func(r map[string]any) { stackSet(r, "", "merge_async", "merge_method") }, nil, 1, []string{`merge_method ""`}},
		{"GitHub answering merge_method default", "pass", func(r map[string]any) { stackSet(r, "default", "merge_async", "answered_merge_method") }, nil, 1, []string{`answered "default"`}},
		{"a squash commit with two parents", "pass", func(r map[string]any) {
			stackSet(r, []any{"a7dbe73812bb9989d58271be53de2ccacb574837", "87d286cd5aed59fbfb922922e1625f04cf186743"}, "merge_commits", 1, "parents")
		}, nil, 1, []string{"has 2 parents"}},
		{"main's head past the top layer's squash", "pass", func(r map[string]any) {
			stackSet(r, movedMain, "final_main", "sha")
			stackSet(r, []any{"9e912699fe48a2cd47264225fed164d082ba2d2b"}, "final_main", "parents")
		}, nil, 1, []string{"not the top layer's squash"}},
		{"a post with no main read since the post before it", "pass", func(r map[string]any) { stackDrop(r, 2, "main_reads") }, nil, 1, []string{"merge-bot on #41", "has no main read before it"}},
		{"the first post with no main read before it", "pass", func(r map[string]any) {
			stackDrop(r, 0, "main_reads")
			stackDrop(r, 0, "main_reads")
		}, nil, 1, []string{"merge-bot on #40", "has no main read before it"}},
		{"merge-async with no main read after the last post", "pass", func(r map[string]any) { stackDrop(r, 3, "main_reads") }, nil, 1, []string{"no main read after the last post"}},
		{"merge-async after main moved", "pass", func(r map[string]any) { stackSet(r, movedMain, "main_reads", 3, "sha") }, nil, 1, []string{"merge-async followed a main read of " + movedMain, "main had moved"}},
		{"a post that is not a merge-bot success", "pass", func(r map[string]any) { stackSet(r, "neutral", "posts", 1, "check", "conclusion") }, nil, 1, []string{"not merge-bot success"}},
		{"a layer with no post", "pass", func(r map[string]any) { stackDrop(r, 0, "posts") }, nil, 1, []string{"layer #40 had no merge-bot from App 5341240"}},
		{"a post with no time", "pass", func(r map[string]any) { stackSet(r, zeroTime, "posts", 0, "posted_at") }, nil, 3, []string{"records no time"}},
		{"a main read with no time", "pass", func(r map[string]any) { stackSet(r, zeroTime, "main_reads", 1, "at") }, nil, 3, []string{"has no time"}},
		{"no main reads", "pass", func(r map[string]any) { stackSet(r, []any{}, "main_reads") }, nil, 3, []string{"no main reads"}},
		{"no result read", "pass", func(r map[string]any) { stackSet(r, "", "merge_async", "result") }, nil, 3, []string{"no result"}},
		{"a call GitHub refused", "pass", func(r map[string]any) {
			for key, value := range map[string]any{"http_status": 405, "status": "", "uuid": "", "message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "answered_merge_method": "", "result": "", "result_message": "", "result_sha": ""} {
				stackSet(r, value, "merge_async", key)
			}
		}, nil, 1, []string{"GitHub refused merge-async"}},
		{"a call refused for a rate limit", "pass", func(r map[string]any) {
			for key, value := range map[string]any{"http_status": 429, "status": "", "uuid": "", "message": "API rate limit exceeded", "answered_merge_method": "", "result": ""} {
				stackSet(r, value, "merge_async", key)
			}
		}, nil, 3, []string{"did not judge"}},
		{"a call with no answer time", "pass", func(r map[string]any) { stackSet(r, zeroTime, "merge_async", "answered_at") }, nil, 3, []string{"no call or answer time"}},
		{"GitHub failing the request", "pass", func(r map[string]any) {
			stackSet(r, "failed", "merge_async", "result")
			stackSet(r, probeRefusal, "merge_async", "result_message")
		}, nil, 1, []string{"reads failed"}},
		{"merge commits unread", "pass", func(r map[string]any) { stackSet(r, []any{}, "merge_commits") }, nil, 3, []string{"merge commit is unread"}},
		{"a merged layer with no merge_commit_sha", "pass", func(r map[string]any) { stackSet(r, nil, "stack", 0, "merge_commit_sha") }, nil, 3, []string{"layer #40's merge commit is unread"}},
		{"a merge with no time", "pass", func(r map[string]any) { stackSet(r, zeroTime, "stack", 0, "merged_at") }, nil, 3, []string{"merge with no time"}},
		{"main's head unread at the end", "pass", func(r map[string]any) { stackSet(r, nil, "final_main") }, nil, 3, []string{"main's head at the end is unread"}},
		{"main's tree unread at the end", "pass", func(r map[string]any) { stackSet(r, "", "final_main", "tree") }, nil, 3, []string{"records no tree"}},
		{"main's rules unread", "pass", func(r map[string]any) { stackSet(r, nil, "main_rules") }, nil, 3, []string{"no rules for main"}},
		{"main's rules with a merge queue", "pass", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "merge_queue", "ruleset_id": 28951581}), "main_rules")
		}, nil, 3, []string{"merge_queue"}},
		{"merge-bot from any App", "pass", func(r map[string]any) {
			delete(stackValue(r, "main_rules", 1, "parameters", "required_status_checks", 0).(map[string]any), "integration_id")
		}, nil, 3, []string{"merge-bot from any App, not App 5341240"}},
		{"merge-bot pinned to another App", "pass", func(r map[string]any) {
			stackSet(r, 15368, "main_rules", 1, "parameters", "required_status_checks", 0, "integration_id")
		}, nil, 3, []string{"merge-bot from App 15368, not App 5341240"}},
		{"main's rules without merge-bot", "pass", func(r map[string]any) {
			stackSet(r, []any{}, "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"do not require merge-bot"}},
		{"main's rules requiring another check", "pass", func(r map[string]any) {
			checks := stackValue(r, "main_rules", 1, "parameters", "required_status_checks").([]any)
			stackSet(r, append(checks, map[string]any{"context": "pr-title", "integration_id": 15368}), "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"also require pr-title"}},
		{"replayed with --layers 3", "pass", func(map[string]any) {}, []string{"--layers", "3"}, 1, []string{"record does not match --layers"}},
		{"replayed with --main-moves", "pass", func(map[string]any) {}, []string{"--layers", "2", "--main-moves"}, 1, []string{"record does not match --main-moves"}},
		{"a record that names no repository", "pass", func(r map[string]any) { stackSet(r, "", "repo") }, nil, 3, []string{"names no repository"}},
		{"a layer's stack object at another position", "pass", func(r map[string]any) { stackSet(r, 1, "stack", 1, "stack", "position") }, nil, 3, []string{"layer #41's stack object"}},
		{"no tested tree", "pass", func(r map[string]any) { stackSet(r, "", "tested_tree") }, nil, 3, []string{"tested tree"}},
		{"no tested main", "pass", func(r map[string]any) { stackSet(r, "", "tested_main") }, nil, 3, []string{"tested main"}},
		{"a top-only run that posted on layer 1 too", "control-top-only-refused", func(r map[string]any) {
			post := map[string]any{"number": 44, "posted_at": "2026-12-18T03:49:20.100Z", "check": map[string]any{"id": 154885721020, "name": "merge-bot", "status": "completed", "conclusion": "success", "completed_at": "2026-12-18T03:49:20Z", "head_sha": "7fed8b6ea2479290fb43ad90b8d1e425b39bfdec", "app": map[string]any{"id": 5341240}}}
			stackSet(r, append([]any{post}, stackValue(r, "posts").([]any)...), "posts")
		}, nil, 3, []string{"posted merge-bot on layer #44"}},
		{"a top-only run with no post on the top layer", "control-top-only-refused", func(r map[string]any) { stackSet(r, []any{}, "posts") }, nil, 3, []string{"no merge-bot on the top layer"}},
		{"main moved under --top-layer-only", "control-top-only-refused", func(r map[string]any) {
			stackSet(r, "36d9d9361030030e44bef9eb82df33f38e53a1f7", "final_main", "sha")
		}, nil, 1, []string{"main moved to 36d9d9361030030e44bef9eb82df33f38e53a1f7 under --top-layer-only"}},
		{"a top-only request still pending", "control-top-only-refused", func(r map[string]any) { stackSet(r, "pending", "merge_async", "result") }, nil, 3, []string{"never ended"}},
		{"a top-only call GitHub refused", "control-top-only-refused", func(r map[string]any) {
			for key, value := range map[string]any{"http_status": 405, "status": "", "uuid": "", "message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "answered_merge_method": "", "result": "", "result_message": ""} {
				stackSet(r, value, "merge_async", key)
			}
		}, nil, 0, []string{probeRefusal}},
		{"a mover that never merged", "control-main-moved-guarded", func(r map[string]any) {
			stackSet(r, false, "mover", "merged")
			stackSet(r, "", "mover", "squash")
		}, nil, 3, []string{"did not merge"}},
		{"no main read after the mover", "control-main-moved-guarded", func(r map[string]any) { stackDrop(r, 3, "main_reads") }, nil, 3, []string{"no main read after the mover"}},
		{"a layer merged under --main-moves", "control-main-moved-guarded", func(r map[string]any) {
			stackSet(r, "2026-12-18T03:51:03Z", "stack", 0, "merged_at")
			stackSet(r, "b57e403960263ad4432035d51938e4818179d49c", "stack", 0, "merge_commit_sha")
		}, nil, 1, []string{"layer #44 merged under --main-moves"}},
		{"a mover that merged before the last post", "control-main-moved-guarded", func(r map[string]any) { stackSet(r, "2026-12-18T03:49:21Z", "mover", "answered_at") }, nil, 3, []string{"before the last post"}},
		{"main past the mover's squash at the end", "control-main-moved-guarded", func(r map[string]any) { stackSet(r, movedMain, "final_main", "sha") }, nil, 3, []string{"not the mover's squash"}},
		{"a --main-moves record with no mover", "control-main-moved-guarded", func(r map[string]any) { delete(r, "mover") }, nil, 3, []string{"no mover"}},
		{"a --main-moves run that posted on one layer", "control-main-moved-guarded", func(r map[string]any) { stackDrop(r, 0, "posts") }, nil, 3, []string{"posted merge-bot on 1 of 2 layers"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "github-stack", tc.fixture)
			tc.change(r)
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "changed.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			flags := tc.flags
			if flags == nil {
				flags = stackFlags(tc.fixture)
			}
			checkStackReplay(t, path, flags, tc.code, tc.names...)
		})
	}
}

func TestGithubStackRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"github-stack", "--layers", "2", "--from-file", "testdata/github-stack/pass.json", "--record", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d: %s", code, &stderr)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"main_rules"`, `"main_reads"`, `"posts"`, `"merge_async"`, `"merge_commits"`, `"final_main"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("recording lacks %s", key)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"github-stack", "--layers", "2", "--from-file", path}, &stdout, &stderr); code != 0 {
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
	for _, flag := range []string{"-layers", "-top-layer-only", "-main-moves", "-from-file", "-record"} {
		if !strings.Contains(text[flags:], flag) {
			t.Errorf("help omits %s: %s", flag, text)
		}
	}
	for _, flag := range []string{"-no-wait", "-last-group-differs"} {
		if strings.Contains(text[flags:], flag) {
			t.Errorf("help still offers the queue route's %s: %s", flag, text)
		}
	}
}

// The live run writes pull requests, a stack, checks and merges, so it refuses cybermonklabs/legion
// and a repository left to the default, as github-groups does.
func TestGithubStackRefusesTheProductionRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--repo", "cybermonklabs/legion"}, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "CyberMonkLabs/Legion"}, "github-stack requires --repo naming a scratch repository"},
		{nil, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "acme/spike", "--layers", "1"}, "--layers must be from 2 through 30"},
		{[]string{"--repo", "acme/spike", "--layers", "31"}, "--layers must be from 2 through 30"},
		{[]string{"--repo", "acme/spike", "--top-layer-only", "--main-moves"}, "--top-layer-only and --main-moves are separate controls"},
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

// stackStandIn stands in for a scratch repository whose main GitHub guards as the probe measured it
// (stack-layers-merged-probe.md, arms a, b and f): merge-bot required from App 5341240 and no
// queue. merge-async on a stack layer answers 202 pending, and the merge runs at the second result
// read, all or nothing: it fails with GitHub's message when a layer at or below the requested one
// lacks the App's merge-bot success at its head, and otherwise lands each layer bottom first as one
// squash commit, or as a merge commit when the call names no merge_method, as arm f1 did on a
// repository without linear history. PUT .../merge lands a plain pull request at its pinned head
// under the same rule.
type stackStandIn struct {
	t  *testing.T
	mu sync.Mutex

	fullName   string // the name GitHub answers for acme/spike, as for a renamed repository
	rules      any    // main's rules; nil answers pass.json's
	noStack    int    // a pull request answered without its stack object
	dropMethod bool   // merge as if merge-async named no merge_method
	moveMain   bool   // land a commit on main as merge-bot reaches the top layer's head
	checkApp   int64  // the App GitHub answers as every check's poster; 0 is App 5341240

	commits  map[string]standCommit
	trees    map[string][]string // tree id to its sorted paths
	branches map[string]string
	prs      map[int]*standPR
	stacks   map[int][]int
	checks   map[string][]int64 // head to each App whose merge-bot success it holds
	asyncs   map[string]*standAsync
	main     string

	requests   []string         // every request, as its method and path
	asyncCalls []map[string]any // every merge-async body
}

type standCommit struct {
	tree    string
	parents []string
}

type standPR struct {
	branch, base, head string
	merged             *time.Time
	mergeCommit        string
}

type standAsync struct {
	layers          []int
	squash          bool
	status, message string
	reads           int
}

func newStackStandIn(t *testing.T) *stackStandIn {
	return &stackStandIn{
		t: t, commits: map[string]standCommit{"base": {tree: "tree()"}}, trees: map[string][]string{"tree()": nil},
		branches: map[string]string{}, prs: map[int]*standPR{}, stacks: map[int][]int{}, checks: map[string][]int64{},
		asyncs: map[string]*standAsync{}, main: "base",
	}
}

func (s *stackStandIn) treeOf(paths []string) string {
	paths = slices.Compact(slices.Sorted(slices.Values(paths)))
	id := "tree(" + strings.Join(paths, ",") + ")"
	s.trees[id] = paths
	return id
}

func (s *stackStandIn) commit(tree string, parents ...string) string {
	sha := fmt.Sprintf("c%d", len(s.commits))
	s.commits[sha] = standCommit{tree: tree, parents: parents}
	return sha
}

// land merges pull request n onto main: a squash commit with main its one parent, or a merge commit
// with the head its second.
func (s *stackStandIn) land(n int, squash bool) {
	pr := s.prs[n]
	tree := s.treeOf(append(slices.Clone(s.trees[s.commits[s.main].tree]), s.trees[s.commits[pr.head].tree]...))
	parents := []string{s.main}
	if !squash {
		parents = append(parents, pr.head)
	}
	s.main = s.commit(tree, parents...)
	at := time.Now().UTC()
	pr.merged, pr.mergeCommit = &at, s.main
}

func (s *stackStandIn) appPassed(head string) bool {
	return slices.Contains(s.checks[head], queueWriterAppID)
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

func (s *stackStandIn) topHead(sha string) bool {
	for _, layers := range s.stacks {
		if s.prs[layers[len(layers)-1]].head == sha {
			return true
		}
	}
	return false
}

func (s *stackStandIn) resolve(a *standAsync) {
	for _, n := range a.layers {
		if !s.appPassed(s.prs[n].head) {
			a.status, a.message = "failed", probeRefusal
			return
		}
	}
	for _, n := range a.layers {
		s.land(n, a.squash)
	}
	a.status, a.message = "merged", "Pull request was merged."
}

func (s *stackStandIn) handler() http.HandlerFunc {
	t := s.t
	rules := s.rules
	if rules == nil {
		rules = readFixture[map[string]any](t, "github-stack", "pass")["main_rules"]
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		answer := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		number := func() int {
			n, _ := strconv.Atoi(parts[1])
			return n
		}
		headModified := map[string]string{"message": "Head branch was modified. Review and try the merge again."}
		switch {
		case path == "":
			answer(http.StatusOK, map[string]any{"id": 4242, "full_name": cmp.Or(s.fullName, "acme/spike"), "default_branch": "main"})
		case path == "/rules/branches/main":
			answer(http.StatusOK, rules)
		case path == "/git/ref/heads/main":
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": s.main, "type": "commit"}})
		case path == "/git/trees":
			paths := slices.Clone(s.trees[body["base_tree"].(string)])
			for _, entry := range body["tree"].([]any) {
				paths = append(paths, entry.(map[string]any)["path"].(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.treeOf(paths)})
		case path == "/git/commits":
			var parents []string
			for _, p := range body["parents"].([]any) {
				parents = append(parents, p.(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.commit(body["tree"].(string), parents...)})
		case strings.HasPrefix(path, "/git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, ok := s.commits[sha]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			parents := []map[string]string{}
			for _, p := range commit.parents {
				parents = append(parents, map[string]string{"sha": p})
			}
			answer(http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case path == "/git/refs":
			s.branches[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			answer(http.StatusCreated, map[string]any{"ref": body["ref"], "object": map[string]any{"sha": body["sha"]}})
		case path == "/pulls" && r.Method == http.MethodPost:
			n := len(s.prs) + 1
			head := body["head"].(string)
			s.prs[n] = &standPR{branch: head, base: body["base"].(string), head: s.branches[head]}
			answer(http.StatusCreated, map[string]int{"number": n})
		case path == "/stacks":
			var layers []int
			for _, n := range body["pull_requests"].([]any) {
				layers = append(layers, int(n.(float64)))
			}
			for i, n := range layers {
				want := "main"
				if i > 0 {
					want = s.prs[layers[i-1]].branch
				}
				if s.prs[n].base != want {
					answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
					return
				}
			}
			id := 42 + len(s.stacks)
			s.stacks[id] = layers
			answer(http.StatusCreated, map[string]any{"number": id, "base": map[string]string{"ref": "main"}, "open": true})
		case len(parts) == 2 && parts[0] == "pulls" && r.Method == http.MethodGet:
			n := number()
			pr := s.prs[n]
			// Under API version 2022-11-28 an open pull request's merge_commit_sha is its test merge.
			read := map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "state": "open", "head": map[string]string{"sha": pr.head}, "base": map[string]string{"ref": pr.base}, "created_at": time.Now().UTC(), "merged_at": pr.merged, "merge_commit_sha": fmt.Sprintf("test-merge-%d", n)}
			if pr.merged != nil {
				read["state"], read["merge_commit_sha"] = "closed", pr.mergeCommit
			}
			if id, layers, i := s.stackOf(n); i >= 0 && n != s.noStack {
				read["stack"] = map[string]any{"id": 5414000 + id, "number": id, "position": i + 1, "size": len(layers), "base": map[string]string{"ref": "main"}}
			}
			answer(http.StatusOK, read)
		case path == "/check-runs":
			sha := body["head_sha"].(string)
			app := cmp.Or(s.checkApp, queueWriterAppID)
			if body["name"] == "merge-bot" && body["conclusion"] == "success" {
				s.checks[sha] = append(s.checks[sha], app)
			}
			if s.moveMain && s.topHead(sha) {
				s.main = s.commit(s.treeOf(append(slices.Clone(s.trees[s.commits[s.main].tree]), "elsewhere/landed.txt")), s.main)
			}
			at, _ := time.Parse(time.RFC3339Nano, body["completed_at"].(string))
			answer(http.StatusCreated, map[string]any{"id": len(s.requests), "name": body["name"], "head_sha": sha, "status": "completed", "conclusion": body["conclusion"], "completed_at": at.Truncate(time.Second), "app": map[string]int64{"id": app}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge-async" && r.Method == http.MethodPut:
			n := number()
			s.asyncCalls = append(s.asyncCalls, body)
			_, layers, i := s.stackOf(n)
			if i < 0 {
				answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
				return
			}
			if body["sha"] != s.prs[n].head {
				answer(http.StatusConflict, headModified)
				return
			}
			method, _ := body["merge_method"].(string)
			if s.dropMethod {
				method = ""
			}
			uuid := fmt.Sprintf("uuid-%d", len(s.asyncs))
			s.asyncs[uuid] = &standAsync{layers: slices.Clone(layers[:i+1]), squash: method == "squash", status: "pending", message: "Merge request enqueued."}
			answer(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": uuid, "merge_method": cmp.Or(method, "default"), "merge_action": "default", "expected_head_sha": body["sha"], "bypass_rules": false}})
		case len(parts) == 4 && parts[0] == "pulls" && parts[2] == "merge-async":
			a, ok := s.asyncs[parts[3]]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			if a.status == "pending" {
				if a.reads++; a.reads >= 2 {
					s.resolve(a)
				}
			}
			details := map[string]any{"message": a.message}
			if a.status == "merged" {
				details["sha"] = s.main
			}
			answer(http.StatusOK, map[string]any{"status": a.status, "details": details})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge" && r.Method == http.MethodPut:
			n := number()
			pr := s.prs[n]
			switch {
			case body["sha"] != pr.head:
				answer(http.StatusConflict, headModified)
			case !s.appPassed(pr.head):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + probeRefusal + "\n\n", "status": "405"})
			default:
				s.land(n, body["merge_method"] == "squash")
				answer(http.StatusOK, map[string]any{"sha": s.main, "merged": true, "message": "Pull Request successfully merged"})
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	}
}

// runStackAgainst runs github-stack live against s with args added, then replays its record with
// the same flags, and answers the live exit, its output and the replay's exit.
func runStackAgainst(t *testing.T, s *stackStandIn, args ...string) (int, string, int) {
	t.Helper()
	fastGroupsBounds(t, 30*time.Second)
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

// merged answers the pull requests of s that merged, in number order.
func (s *stackStandIn) merged() []int {
	var out []int
	for n := 1; n <= len(s.prs); n++ {
		if s.prs[n].merged != nil {
			out = append(out, n)
		}
	}
	return out
}

func TestGithubStackStandIn(t *testing.T) {
	t.Run("the stack lands as one squash commit per layer in stack order", func(t *testing.T) {
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		if len(s.asyncCalls) != 1 || s.asyncCalls[0]["merge_method"] != "squash" || s.asyncCalls[0]["sha"] != s.prs[3].head {
			t.Fatalf("merge-async calls %v; want one on the top layer #3 at %s with squash", s.asyncCalls, s.prs[3].head)
		}
		parent := "base"
		for n := 1; n <= 3; n++ {
			pr := s.prs[n]
			if pr.merged == nil || !slices.Equal(s.commits[pr.mergeCommit].parents, []string{parent}) {
				t.Fatalf("#%d merged %v as %s with parents %v, want one parent %s", n, pr.merged, pr.mergeCommit, s.commits[pr.mergeCommit].parents, parent)
			}
			parent = pr.mergeCommit
		}
		if s.main != parent {
			t.Fatalf("main %s, want the top layer's squash %s", s.main, parent)
		}
	})
	t.Run("merge-bot on the top layer alone gets the stack refused", func(t *testing.T) {
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s, "--top-layer-only")
		if code != 0 || replay != 0 || !strings.Contains(out, probeRefusal) {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		if posted := slices.Collect(maps.Keys(s.checks)); !slices.Equal(posted, []string{s.prs[3].head}) || len(s.merged()) != 0 || s.main != "base" {
			t.Fatalf("posted on %v, merged %v, main %s; want only the top layer's head, nothing merged, main at base", posted, s.merged(), s.main)
		}
	})
	t.Run("the guard before the call stops a stack whose main moved after its posts", func(t *testing.T) {
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s, "--main-moves")
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		if len(s.asyncCalls) != 0 || !slices.Equal(s.merged(), []int{4}) || s.main != s.prs[4].mergeCommit {
			t.Fatalf("merge-async calls %v, merged %v, main %s; want no call, only the mover #4 merged, main at its squash", s.asyncCalls, s.merged(), s.main)
		}
	})
	t.Run("a merge-async that GitHub takes without squash is caught", func(t *testing.T) {
		s := newStackStandIn(t)
		s.dropMethod = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, `answered "default"`) || !strings.Contains(out, "has 2 parents") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
	})
	t.Run("a normal run whose main moved makes no call", func(t *testing.T) {
		s := newStackStandIn(t)
		s.moveMain = true
		code, out, replay := runStackAgainst(t, s)
		if code != 3 || replay != 3 || len(s.asyncCalls) != 0 || !strings.Contains(out, "main moved from base to ") {
			t.Fatalf("live exit %d, replay exit %d, merge-async calls %v: %s", code, replay, s.asyncCalls, out)
		}
	})
	t.Run("merge-bot posted as another App gets the stack refused", func(t *testing.T) {
		s := newStackStandIn(t)
		s.checkApp = 15368
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || len(s.merged()) != 0 || !strings.Contains(out, "App 15368, not App 5341240") || !strings.Contains(out, probeRefusal) {
			t.Fatalf("live exit %d, replay exit %d, merged %v: %s", code, replay, s.merged(), out)
		}
	})
	t.Run("main's rules with a merge queue refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		s.rules = append(rules, map[string]any{"type": "merge_queue", "ruleset_id": 28951581})
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "merge_queue") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("a layer without a stack object stops the run before any post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.noStack = 2
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "stack object") {
			t.Fatalf("live exit %d, posts on %v, merge-async calls %v: %s", code, s.checks, s.asyncCalls, out)
		}
	})
	// GitHub answers a renamed repository's old name with the repository it now names, and re-sends
	// a write there, so the run must refuse by the name GitHub answers before it reads anything else.
	for _, tc := range []struct{ label, name, refusal string }{
		{"the production repository", "cybermonklabs/legion", "the production repository is refused"},
		{"another repository", "acme/renamed", "name the scratch repository as GitHub does"},
	} {
		t.Run("a --repo that GitHub answers as "+tc.label+" is refused before any other request", func(t *testing.T) {
			s := newStackStandIn(t)
			s.fullName = tc.name
			code, out, _ := runStackAgainst(t, s)
			if code != 3 || !strings.Contains(out, tc.refusal) || !slices.Equal(s.requests, []string{"GET /repos/acme/spike"}) {
				t.Fatalf("live exit %d, requests %v: %s", code, s.requests, out)
			}
		})
	}
}
