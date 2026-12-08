package windowjudge

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/sim/windowfeed"
)

func fixture(t *testing.T, name string) window.Window {
	t.Helper()
	w, _, err := window.Read(filepath.Join("..", "sim", "testdata", "windows", name+".json"), "")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func moment(t *testing.T, clock string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, "2001-03-05T"+clock+"Z")
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// Extract both Missing{"field", "reason"} and the elided literals in []Missing from the
// production feed, including dynamic declarations no public fixture happens to exercise.
func TestMissingFieldTableCoversEveryFeedDeclaration(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "sim", "windowfeed", "feed.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{}
	add := func(lit *ast.CompositeLit) {
		t.Helper()
		if len(lit.Elts) != 2 {
			t.Fatalf("Missing declaration has %d fields", len(lit.Elts))
		}
		word, ok := lit.Elts[0].(*ast.BasicLit)
		if !ok || word.Kind != token.STRING {
			t.Fatal("Missing.Field is no string literal; extend the coverage reader")
		}
		field, err := strconv.Unquote(word.Value)
		if err != nil {
			t.Fatal(err)
		}
		fields[field] = true
	}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if typ, ok := lit.Type.(*ast.Ident); ok && typ.Name == "Missing" {
			add(lit)
		}
		if typ, ok := lit.Type.(*ast.ArrayType); ok {
			if elt, ok := typ.Elt.(*ast.Ident); ok && elt.Name == "Missing" {
				for _, value := range lit.Elts {
					if missing, ok := value.(*ast.CompositeLit); ok && missing.Type == nil {
						add(missing)
					}
				}
			}
		}
		return true
	})
	if len(fields) == 0 {
		t.Fatal("the source reader found no Missing declarations")
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		t.Run(field, func(t *testing.T) {
			if _, ok := missingFields[field]; !ok {
				t.Fatalf("feed field %q has no mapping row", field)
			}
		})
	}
	for field := range missingFields {
		if !fields[field] {
			t.Errorf("mapping row %q is not a feed declaration", field)
		}
	}
}

func input(at time.Time) bridge.SnapshotInput {
	in := bridge.SnapshotInput{Repo: "acme/repo-1", ReadAt: &at, QueueReadAt: &at, DefaultBranch: "main", BaseSHA: "base",
		Issues: map[string]bridge.IssueFacts{"ACME-1": {Project: "ACME", Rank: "a0"}},
		Queue:  []bridge.QueueEntry{{Number: 1, Position: 1, Head: "h1"}},
	}
	for n := 1; n <= 3; n++ {
		head := "h" + strconv.Itoa(n)
		in.PullRequests = append(in.PullRequests, bridge.SnapshotPullRequest{
			PullRequest: bridge.PullRequest{Number: n, Head: head, FactsHead: head, BaseRef: "main", HeadRef: "branch" + head,
				StackKnown: true, Unread: []string{bridge.UnreadReviews}, Queued: n == 1, QueueHead: head},
			IssueKey: "ACME-1", CheckedAt: &at,
		})
	}
	return in
}

func evaluated(t *testing.T, in bridge.SnapshotInput, at time.Time) map[int]bridge.PullRequestVerdict {
	t.Helper()
	evaluation, err := bridge.Judge(in, 0, nil, at)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int]bridge.PullRequestVerdict{}
	for _, head := range evaluation.Heads {
		for _, verdict := range head.PullRequests {
			out[verdict.Number] = verdict
		}
	}
	return out
}

func TestMissingUnknownFieldFailsClosedAtEveryScope(t *testing.T) {
	t.Parallel()
	at := moment(t, "11:15:00")
	for _, scope := range []string{"repository", "pull", "issue"} {
		t.Run(scope, func(t *testing.T) {
			in := input(at)
			var p *bridge.SnapshotPullRequest
			if scope != "repository" {
				p = &in.PullRequests[1]
			}
			applyMissing(&in, p, []windowfeed.Missing{{Field: "a_new_unmapped_fact"}}, false)
			if in.ReadAt != nil {
				t.Fatal("an unknown field kept ReadAt")
			}
			got := evaluated(t, in, at)
			for _, n := range []int{2, 3} {
				v, held := got[n]
				if !held || v.Kind != bridge.NotJudged || !slices.Equal(v.Unread, []string{"GitHub not read yet"}) {
					t.Fatalf("#%d = %+v; want %s, GitHub not read yet", n, v, bridge.Name(bridge.NotJudged))
				}
			}
			if got[1].Kind != bridge.Queued {
				t.Fatalf("queued #1 = %+v; want %s", got[1], bridge.Name(bridge.Queued))
			}
		})
	}
}

func TestMissingFieldsKeepBridgeInputsUnread(t *testing.T) {
	t.Parallel()
	at := moment(t, "11:15:00")
	for _, row := range []struct {
		field  string
		unread []string
	}{
		{"draft_head_ref_base_ref_stack_course", []string{bridge.UnreadState, bridge.UnreadStack}},
		{"reviewer_permission", []string{bridge.UnreadReviews}},
		{"merger_write_permission", []string{bridge.UnreadReviews}},
		{"forward_merge_carry", []string{bridge.UnreadReviews}},
		{"required_check_contexts_course", []string{bridge.UnreadChecks, bridge.UnreadApprovalCheck}},
		{"required_check_context_results", []string{bridge.UnreadChecks, bridge.UnreadApprovalCheck}},
		{"head_sha", []string{bridge.UnreadState}},
		{"base_branch", []string{bridge.UnreadState}},
		{"open", []string{bridge.UnreadState}},
	} {
		t.Run(row.field, func(t *testing.T) {
			in := input(at)
			p := &in.PullRequests[1]
			p.Unread = nil
			applyMissing(&in, p, []windowfeed.Missing{{Field: row.field}}, false)
			for _, unread := range row.unread {
				if !slices.Contains(p.Unread, unread) {
					t.Errorf("%s did not mark %s: %+v", row.field, unread, p)
				}
			}
			if row.field == "draft_head_ref_base_ref_stack_course" && p.HeadRef != "" {
				t.Fatal("invented a head ref")
			}
			if slices.Contains([]string{"head_sha", "base_branch", "open"}, row.field) && (p.FactsHead != "" || p.BaseRef != "") {
				t.Fatalf("missing state kept facts: %+v", p)
			}
			if p.Approvals != nil || p.ApprovalReads != nil || p.FirstApproved != "" || p.Rank != (bridge.DeliveryRank{}) {
				t.Fatalf("derived evidence entered the bridge: %+v", p)
			}
		})
	}
	for _, field := range []string{"project", "resolved_priority", "board_rank", "issue_attribution_and_rank", "other_project_attribution_rank"} {
		t.Run(field, func(t *testing.T) {
			in := input(at)
			p := &in.PullRequests[1]
			if field == "issue_attribution_and_rank" || field == "other_project_attribution_rank" {
				p.IssueKey = ""
			}
			applyMissing(&in, p, []windowfeed.Missing{{Field: field}}, false)
			if p.CheckedAt != nil {
				t.Fatalf("%s kept a decided attribution", field)
			}
			if field == "project" || field == "resolved_priority" || field == "board_rank" {
				if _, held := in.Issues["ACME-1"]; held {
					t.Fatalf("%s left the incomplete issue in Issues", field)
				}
			}
		})
	}
	for _, row := range []struct{ queued, seen, unread bool }{{false, false, false}, {true, false, true}, {true, true, false}} {
		in := input(at)
		p := &in.PullRequests[1]
		p.Queued = row.queued
		applyMissing(&in, p, []windowfeed.Missing{{Field: "queue_head_sha"}}, row.seen)
		if got := slices.Contains(p.Unread, bridge.UnreadQueue); got != row.unread {
			t.Fatalf("queued=%t seen=%t: unread queue=%t", row.queued, row.seen, got)
		}
	}
}

func TestRegisteredRuleObservesEveryRecordedEntry(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	result, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded-window", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	entries := map[int]bool{}
	counts := map[string]int{}
	queued := 0
	for _, v := range result.EntryVerdicts {
		entries[v.Entry] = true
		counts[v.Kind]++
		if v.Kind == bridge.Name(bridge.Free) || v.Kind == "" {
			t.Fatalf("invented a free or absent verdict: %+v", v)
		}
		if v.Kind == bridge.Name(bridge.NotJudged) && (len(v.Missing) == 0 || len(v.Unread) == 0) {
			t.Fatalf("Not judged without evidence: %+v", v)
		}
		if v.Kind == bridge.Name(bridge.Queued) {
			queued++
			if v.PullRequest != 10 || v.Entry != 20 {
				t.Fatalf("unexpected queued verdict: %+v", v)
			}
		}
		if v.QueueCap != 0 || v.ApprovalMode != "review" {
			t.Fatalf("unstated experiment parameters: %+v", v)
		}
	}
	for _, p := range w.Repositories["acme/repo-1"].PullRequests {
		if len(p.QueueStays) > 0 && !entries[p.Number] {
			t.Errorf("no verdict at #%d's recorded entry", p.Number)
		}
	}
	if queued == 0 {
		t.Fatal("the output never showed the already queued pull as Queued")
	}
	if !reflect.DeepEqual(counts, result.EntryVerdictCounts) {
		t.Fatalf("counts=%v, want %v", result.EntryVerdictCounts, counts)
	}
}

// Observe-only must preserve the whole Result, including conflicts, distributions, groups
// rebuilt and issue/slot timing. Exercise all public windows, including no-queue windows.
func TestRuleChangesNothingAboutTheRun(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("..", "sim", "testdata", "windows", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("fixtures: %v (%d)", err, len(paths))
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			w, _, err := window.Read(path, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, seed := range []uint64{1, 7} {
				opts := sim.Options{Admission: "main", Merge: "github-queue", Priority: "priority-first", Seed: seed}
				plain, err := sim.Run(w, opts)
				if err != nil {
					t.Fatal(err)
				}
				opts.Merge = "recorded-window"
				observed, err := sim.Run(w, opts)
				if err != nil {
					t.Fatal(err)
				}
				if plain.EntryVerdicts != nil || plain.EntryVerdictCounts != nil {
					t.Fatal("a rule without the optional hook gained output")
				}
				observed.EntryVerdicts, observed.EntryVerdictCounts = nil, nil
				observed.Rules[sim.Merge] = plain.Rules[sim.Merge]
				if !reflect.DeepEqual(plain, observed) {
					t.Fatalf("seed %d: observation changed the run\nplain: %+v\nobserved: %+v", seed, plain, observed)
				}
			}
		})
	}
}

func TestSnapshotReadsEachPullAtItsOwnReachedMoment(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	repo := w.Repositories["acme/repo-1"]
	repo.BaseCommits[0].Branch = "main"
	repo.BaseCommits = append(repo.BaseCommits, window.BaseCommit{At: moment(t, "11:00:00"), Branch: "main", SHA: "later-base"})
	w.Issues["ACME-2"].ResolvedPriority = []window.ResolvedAt{{At: w.From, Priority: "P1"}, {At: moment(t, "11:10:00"), Priority: "P0"}}
	feed, err := windowfeed.New(&w, []string{"acme/repo-1"})
	if err != nil {
		t.Fatal(err)
	}
	at := moment(t, "10:45:00")
	pulls := []sim.QueuePull{{Number: 10, Head: "h0000001", Rank: 100}, {Number: 20, Head: "h0000004", WorkAt: moment(t, "11:15:00"), Rank: 999}}
	q := sim.Queue{Repo: "acme/repo-1", Waiting: []sim.QueueEntry{{PullRequest: 20}}}
	in, _ := snapshot(feed, q, pulls, nil, at)
	if in.BaseSHA != "b0000001" {
		t.Fatalf("repository facts came from the pull's clock: %s", in.BaseSHA)
	}
	p := in.PullRequests[1]
	if p.Head != "h0000004" || p.FactsHead != "h0000004" {
		t.Fatalf("pull facts came from the run's clock: %+v", p)
	}
	if p.Rank != (bridge.DeliveryRank{}) || in.Issues["ACME-2"].Priority == nil || *in.Issues["ACME-2"].Priority != 0 {
		t.Fatalf("rank was not left to BuildSnapshot: %+v, issues %+v", p, in.Issues)
	}
	if p.Approvals != nil || !slices.Contains(p.Unread, bridge.UnreadReviews) {
		t.Fatalf("reviews became approval evidence: %+v", p)
	}
	// No fabricated conflict answer can free an unread pull, even when the record has a
	// clean pair verdict. The bridge's own kinds and its actual unread text are asserted.
	if got := evaluated(t, in, at)[20]; got.Kind != bridge.NotJudged || !slices.Contains(got.Unread, "the state of #20 at h000000") {
		t.Fatalf("verdict = %+v; want %s and unread state", got, bridge.Name(bridge.NotJudged))
	}
}

type hookRule struct {
	sim.MergeRule
	observe  func(*window.Window) error
	verdicts []sim.EntryVerdict
}

func (r *hookRule) ObserveWindow(w *window.Window) error { return r.observe(w) }
func (r *hookRule) EntryVerdicts() []sim.EntryVerdict    { return r.verdicts }
func (r *hookRule) RebuiltGroups(repo string) []time.Time {
	return r.MergeRule.(sim.GroupsBuilt).RebuiltGroups(repo)
}

func hookRegistry(t *testing.T, build func() sim.MergeRule) *sim.Registry {
	t.Helper()
	rules := sim.NewRegistry()
	for _, err := range []error{
		sim.Register(rules, sim.Admission, sim.Rule[sim.AdmissionRule]{Name: "main", Doc: "the existing admission rule", New: func(sim.Params) (sim.AdmissionRule, error) {
			return sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, "main")
		}}),
		sim.Register(rules, sim.Priority, sim.Rule[sim.PriorityRule]{Name: "priority-first", Doc: "the existing priority rule", New: func(sim.Params) (sim.PriorityRule, error) {
			return sim.Pick[sim.PriorityRule](sim.Rules, sim.Priority, "priority-first")
		}}),
		sim.Register(rules, sim.Merge, sim.Rule[sim.MergeRule]{Name: "hook", Doc: "a window observer", New: func(sim.Params) (sim.MergeRule, error) { return build(), nil }}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return rules
}

func TestWindowHookRunsOncePerSeedAndCopiesVerdicts(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	var mu sync.Mutex
	calls := 0
	var built []*hookRule
	rules := hookRegistry(t, func() sim.MergeRule {
		github, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, "github-queue")
		if err != nil {
			t.Fatal(err)
		}
		r := &hookRule{MergeRule: github, verdicts: []sim.EntryVerdict{{Kind: bridge.Name(bridge.NotJudged), Unread: []string{"original"}, Missing: []string{"open"}}}}
		r.observe = func(got *window.Window) error {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if got.Expect != nil || got.Validation != nil || !reflect.DeepEqual(got.Repositories, w.Repositories) || !reflect.DeepEqual(got.Issues, w.Issues) {
				return errors.New("hook did not receive the whole run-safe window")
			}
			return nil
		}
		mu.Lock()
		built = append(built, r)
		mu.Unlock()
		return r
	})
	opts := sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first", Seeds: []uint64{1, 7, 9}}
	report, err := sim.RunSeeds(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("hook called %d times for three seeds", calls)
	}
	for _, r := range built {
		r.verdicts[0].Kind = "changed"
		r.verdicts[0].Unread[0] = "changed"
		r.verdicts[0].Missing[0] = "changed"
	}
	if v := report.EntryVerdicts[0]; v.Kind != bridge.Name(bridge.NotJudged) || v.Unread[0] != "original" || v.Missing[0] != "open" {
		t.Fatalf("Result borrowed the rule's verdicts: %+v", v)
	}
	opts.Seeds = nil
	if _, err := sim.Run(w, opts); err != nil {
		t.Fatal(err)
	}
	if calls != 4 {
		t.Fatalf("Run did not call the hook exactly once: %d calls", calls)
	}
}

func TestWindowHookRefusalStopsPreparation(t *testing.T) {
	t.Parallel()
	refused := errors.New("no recorded window")
	rules := hookRegistry(t, func() sim.MergeRule { return &hookRule{observe: func(*window.Window) error { return refused }} })
	_, err := sim.Run(fixture(t, "merge-window"), sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first"})
	if !errors.Is(err, refused) {
		t.Fatalf("hook refusal = %v; want %v", err, refused)
	}
}
