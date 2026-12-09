package windowjudge

//ci:reads packages/daemon/internal/sim/testdata/windows/*.json Recorded-window tests read the public format-3 fixtures

import (
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/sim/windowfeed"
)

const repository = "acme/repo-1"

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

func input(at time.Time) bridge.SnapshotInput {
	in := bridge.SnapshotInput{Repo: repository, ReadAt: &at, QueueReadAt: &at, DefaultBranch: "main", BaseSHA: "base",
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
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int]bridge.PullRequestVerdict{}
	for _, head := range prepared.ProveCarry(bridge.CarryLookups{}).Judge(nil).Heads {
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
					t.Fatalf("#%d = %+v; want not-judged, GitHub not read yet", n, v)
				}
			}
			if got[1].Kind != bridge.Queued {
				t.Fatalf("queued #1 = %+v", got[1])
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
		{"merger_write_permission", nil},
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
			if !slices.Equal(p.Unread, row.unread) {
				t.Fatalf("%s: unread=%v, want %v", row.field, p.Unread, row.unread)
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
				t.Fatalf("%s kept an incomplete issue", field)
			}
		}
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

func TestRecordedWindowWithoutGitKeepsConflictsAndMissingFactsUnread(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	result, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded-window", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	entries, counts := map[int]bool{}, map[string]int{}
	for _, v := range result.EntryVerdicts {
		entries[v.Entry], counts[v.Kind] = true, counts[v.Kind]+1
		if v.Kind == bridge.Name(bridge.Free) || v.Kind == "" {
			t.Fatalf("invented a free or absent verdict: %+v", v)
		}
		if v.Kind == bridge.Name(bridge.NotJudged) && (len(v.Missing) == 0 || len(v.Unread) == 0) {
			t.Fatalf("Not judged without missing/unread facts: %+v", v)
		}
		if v.QueueCap != 0 || v.ApprovalMode != "review" {
			t.Fatalf("unstated experiment parameters: %+v", v)
		}
	}
	for _, p := range w.Repositories[repository].PullRequests {
		if len(p.QueueStays) > 0 && !entries[p.Number] {
			t.Errorf("no verdict at #%d's recorded entry", p.Number)
		}
	}
	if counts[bridge.Name(bridge.Queued)] == 0 || counts[bridge.Name(bridge.NotJudged)] == 0 || !reflect.DeepEqual(counts, result.EntryVerdictCounts) {
		t.Fatalf("verdict counts=%v, recomputed=%v", result.EntryVerdictCounts, counts)
	}
	at := moment(t, "11:15:00")
	in := input(at)
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.ProveCarry(bridge.CarryLookups{}).Questions()) == 0 {
		t.Fatal("no directional conflict question was exercised")
	}
	r := &Rule{}
	got := r.judge(in, at)
	want := prepared.ProveCarry(bridge.CarryLookups{}).Judge(nil)
	if r.ObservationErr() != nil || !reflect.DeepEqual(got, want) || len(r.readers) != 0 {
		t.Fatalf("a run without clones supplied conflict answers: %+v, %v", got, r.ObservationErr())
	}
}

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
					t.Fatal("a rule without a hook gained observations")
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
	repo := w.Repositories[repository]
	repo.BaseCommits[0].Branch = "main"
	repo.BaseCommits = append(repo.BaseCommits, window.BaseCommit{At: moment(t, "11:00:00"), Branch: "main", SHA: "later-base"})
	w.Issues["ACME-2"].ResolvedPriority = []window.ResolvedAt{{At: w.From, Priority: "P1"}, {At: moment(t, "11:10:00"), Priority: "P0"}}
	r := &Rule{}
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	at := moment(t, "10:45:00")
	pulls := []sim.QueuePull{{Number: 10, Head: "h0000001", Rank: 100}, {Number: 20, Head: "h0000004", WorkAt: moment(t, "11:15:00"), Rank: 999}}
	q := sim.Queue{Repo: repository, Waiting: []sim.QueueEntry{{PullRequest: 20}}}
	in, _ := r.snapshot(q, pulls, nil, at)
	p := in.PullRequests[1]
	if in.BaseSHA != "b0000001" || p.Head != "h0000004" || p.FactsHead != "h0000004" {
		t.Fatalf("repository/pull clocks were mixed: %+v", in)
	}
	if p.Rank != (bridge.DeliveryRank{}) || in.Issues["ACME-2"].Priority == nil || *in.Issues["ACME-2"].Priority != 0 {
		t.Fatalf("rank was not left to BuildSnapshot: %+v", in)
	}
	if p.Approvals != nil || !slices.Contains(p.Unread, bridge.UnreadReviews) {
		t.Fatalf("raw reviews became approval evidence: %+v", p)
	}
	if got := evaluated(t, in, at)[20]; got.Kind != bridge.NotJudged || !slices.Contains(got.Unread, "the state of #20 at h000000") {
		t.Fatalf("verdict = %+v; want unread state", got)
	}
}

func TestSnapshotSkipsUncreatedPullsOutsideQueueAndWaiting(t *testing.T) {
	t.Parallel()
	before, created, after := moment(t, "10:30:00"), moment(t, "10:35:00"), moment(t, "10:45:00")
	for _, row := range []struct {
		name            string
		at, workAt      time.Time
		queued, waiting bool
		zeroCreated     bool
		unrecorded      bool
		want            bool
		unread          bool
		missing         []string
	}{
		{name: "before creation", at: before},
		{name: "at creation", at: created, want: true},
		{name: "after creation", at: after, want: true},
		{name: "earlier reached moment", at: after, workAt: before},
		{name: "later reached moment", at: before, workAt: after, want: true},
		{name: "queued", at: before, queued: true, want: true, missing: []string{"head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
		{name: "waiting", at: before, waiting: true, want: true, missing: []string{"head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
		{name: "unknown creation", at: before, zeroCreated: true, want: true, missing: []string{"created", "head_sha", "open"}},
		{name: "unrecorded creation", at: before, unrecorded: true, want: true, missing: []string{"head_sha", "open"}},
		{name: "at reach start", at: after, workAt: moment(t, "10:00:00")},
		{name: "before reach", at: after, workAt: moment(t, "09:59:59"), want: true, unread: true, missing: []string{"head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
		{name: "after reach", at: after, workAt: moment(t, "14:00:01"), want: true, unread: true, missing: []string{"head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
		{name: "zero reached moment", want: true, unread: true, missing: []string{"observation_coverage", "head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := fixture(t, "merge-window")
			p := &w.Repositories[repository].PullRequests[1]
			p.Created = created.In(time.FixedZone("offset", 3600))
			if row.zeroCreated {
				p.Created = time.Time{}
			}
			r := &Rule{}
			if err := r.ObserveWindow(&w); err != nil {
				t.Fatal(err)
			}
			if row.zeroCreated {
				if _, held := r.created[repository][20]; held {
					t.Fatal("unknown creation time was recorded")
				}
			} else if got := r.created[repository][20]; !got.Equal(created) || got.Location() != time.UTC {
				t.Fatalf("creation = %v; want %v in UTC", got, created)
			}
			if row.unrecorded {
				delete(r.created[repository], 20)
			}
			q := sim.Queue{Repo: repository}
			if row.queued {
				q.Entries = []sim.QueueEntry{{PullRequest: 20}}
			}
			if row.waiting {
				q.Waiting = []sim.QueueEntry{{PullRequest: 20}}
			}
			pulls := []sim.QueuePull{{Number: 20, Head: "h0000002", WorkAt: row.workAt}}
			in, missing := r.snapshot(q, pulls, nil, row.at)
			if !row.want {
				if len(in.PullRequests) != 0 || len(missing) != 0 {
					t.Fatalf("uncreated pull was included: %+v, missing=%v", in, missing)
				}
				if !row.workAt.IsZero() && !row.workAt.Equal(row.at) {
					if _, held := r.views[repository].entries[row.workAt]; held {
						t.Fatal("skipped pull triggered a reached-moment projection")
					}
				}
				return
			}
			if len(in.PullRequests) != 1 || in.PullRequests[0].Number != 20 || in.PullRequests[0].Queued != row.queued {
				t.Fatalf("pull was not preserved: %+v", in.PullRequests)
			}
			if (in.ReadAt == nil) != row.unread {
				t.Fatalf("ReadAt = %v; unread=%t", in.ReadAt, row.unread)
			}
			for _, field := range row.missing {
				if !slices.Contains(missing[20], field) {
					t.Errorf("missing fields = %v; want %s", missing[20], field)
				}
			}
		})
	}
}

func TestViewAtCachesProjectionsAndMissingObservations(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	r := &Rule{}
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	at := moment(t, "10:45:00")
	first := r.viewAt(repository, at)
	if first == nil {
		t.Fatal("recorded repository has no projection")
	}
	feed := r.feeds[repository]
	r.feeds[repository] = nil
	if got := r.viewAt(repository, at.In(time.FixedZone("offset", 3600))); got != first {
		t.Fatal("repeated moment did not reuse its projection")
	}
	missingAt := at.Add(time.Nanosecond)
	if got := r.viewAt(repository, missingAt); got != nil {
		t.Fatal("missing feed supplied a projection")
	}
	if got, held := r.views[repository].entries[missingAt]; !held || got != nil {
		t.Fatal("missing projection was not cached")
	}
	r.feeds[repository] = feed
	if got := r.viewAt(repository, missingAt); got != nil {
		t.Fatal("cached missing observation was projected again")
	}
	if got := r.viewAt(repository, missingAt.Add(time.Nanosecond)); got == nil {
		t.Fatal("uncached moment did not read the restored feed")
	}
	if got := r.viewAt("acme/missing", at); got != nil {
		t.Fatal("repository borrowed another repository's cached projection")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if r.views != nil || r.created != nil {
		t.Fatal("Close retained cached projections or creation times")
	}
}

func TestViewCacheStaysBoundedAcrossManyMoments(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	repo := w.Repositories[repository]
	repo.BaseCommits[0].Branch = "main"
	repo.BaseCommits = append(repo.BaseCommits, window.BaseCommit{At: moment(t, "11:00:00"), Branch: "main", SHA: "later-base"})
	w.Issues["ACME-2"].ResolvedPriority = []window.ResolvedAt{
		{At: w.From, Priority: "P1"},
		{At: moment(t, "11:10:00"), Priority: "invalid"},
		{At: moment(t, "12:00:00"), Priority: "P0"},
	}
	r := &Rule{}
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	checkBound := func() {
		t.Helper()
		cache := r.views[repository]
		if len(cache.entries) > maxCachedViews || len(cache.order) != len(cache.entries) || cap(cache.order) > maxCachedViews {
			t.Fatalf("cache entries/order/capacity = %d/%d/%d; limit %d", len(cache.entries), len(cache.order), cap(cache.order), maxCachedViews)
		}
	}
	const moments = 2*maxCachedViews + 8
	var latest *cachedView
	for i := range moments {
		at := w.From.Add(time.Duration(i) * 2 * time.Minute)
		got := r.viewAt(repository, at)
		if got == nil {
			t.Fatalf("no projection at %v", at)
		}
		projected, err := r.feeds[repository].At(at)
		if err != nil || len(projected) != 1 {
			t.Fatalf("feed at %v: %v, %d projections", at, err, len(projected))
		}
		want := &projected[0]
		if got.baseBranch != want.BaseBranch || got.baseSHA != want.BaseSHA || !reflect.DeepEqual(got.missing, want.Missing) || len(got.pulls) != len(want.PullRequests) {
			t.Fatalf("repository projection at %v = %+v; want %+v", at, got, want)
		}
		for _, p := range want.PullRequests {
			expected := cachedPull{
				headSHA: p.HeadSHA, recordedBase: p.RecordedBase, open: p.Open, merged: p.Merged,
				missing: slices.Clone(p.Missing),
			}
			if p.Issue != nil {
				facts, missing := issueFacts(p.Issue)
				expected.issueKey, expected.issueFacts = p.Issue.Key, &facts
				expected.missing = append(expected.missing, missing...)
			}
			if observed, held := got.pulls[p.Number]; !held || !reflect.DeepEqual(observed, expected) {
				t.Fatalf("pull #%d at %v = %+v; want %+v", p.Number, at, observed, expected)
			}
		}
		checkBound()
		latest = got
	}
	cache := r.views[repository]
	if len(cache.entries) != maxCachedViews {
		t.Fatalf("cache has %d entries; want %d", len(cache.entries), maxCachedViews)
	}
	if _, held := cache.entries[w.From]; held {
		t.Fatal("oldest projection was not evicted")
	}
	oldest := w.From.Add(time.Duration(moments-maxCachedViews) * 2 * time.Minute)
	if !cache.order[0].Equal(oldest) {
		t.Fatalf("oldest retained moment = %v; want %v", cache.order[0], oldest)
	}
	latestAt := w.From.Add(time.Duration(moments-1) * 2 * time.Minute)
	if got := r.viewAt(repository, latestAt.In(time.FixedZone("offset", 3600))); got != latest {
		t.Fatal("retained moment did not reuse its projection")
	}
	for i := range moments {
		at := w.End().Add(time.Duration(i+1) * time.Second)
		if got := r.viewAt(repository, at); got != nil {
			t.Fatalf("outside-reach moment %v supplied a projection", at)
		}
		if got, held := cache.entries[at]; !held || got != nil {
			t.Fatalf("outside-reach miss at %v was not cached", at)
		}
		checkBound()
	}
	if _, held := cache.entries[w.End().Add(time.Second)]; held {
		t.Fatal("oldest missing projection was not evicted")
	}
	missingAt := w.From.Add(time.Nanosecond)
	feed := r.feeds[repository]
	r.feeds[repository] = nil
	if got := r.viewAt(repository, missingAt); got != nil {
		t.Fatal("missing feed supplied a projection")
	}
	r.feeds[repository] = feed
	if got, held := cache.entries[missingAt]; !held || got != nil {
		t.Fatal("missing-feed observation was not cached")
	}
	if got := r.viewAt(repository, missingAt); got != nil {
		t.Fatal("cached miss was recomputed after the feed returned")
	}
	for i := range maxCachedViews {
		at := w.From.Add(time.Duration(i) * time.Minute)
		if got := r.viewAt(repository, at); got == nil {
			t.Fatalf("eviction changed the projection at %v", at)
		}
		checkBound()
	}
	if _, held := cache.entries[missingAt]; held {
		t.Fatal("oldest cached miss was not evicted")
	}
	if got := r.viewAt(repository, missingAt); got == nil {
		t.Fatal("evicted miss was not recomputed from the restored feed")
	}
	checkBound()
}

// hookRule supplies optional hooks without changing the wrapped queue rule.
type hookRule struct {
	sim.MergeRule
	observe        func(*window.Window) error
	configure      func(map[string]string) error
	observationErr func() error
	verdicts       []sim.EntryVerdict
	close          func() error
}

func (r *hookRule) ObserveWindow(w *window.Window) error {
	if r.observe != nil {
		return r.observe(w)
	}
	if observer, ok := r.MergeRule.(sim.WindowObserver); ok {
		return observer.ObserveWindow(w)
	}
	return nil
}

func (r *hookRule) ConfigureGitDirs(dirs map[string]string) error {
	if r.configure != nil {
		return r.configure(dirs)
	}
	if observer, ok := r.MergeRule.(sim.GitDirsObserver); ok {
		return observer.ConfigureGitDirs(dirs)
	}
	return nil
}

func (r *hookRule) EntryVerdicts() []sim.EntryVerdict {
	if r.verdicts != nil {
		return r.verdicts
	}
	if observer, ok := r.MergeRule.(sim.EntryObserver); ok {
		return observer.EntryVerdicts()
	}
	return nil
}

func (r *hookRule) ObservationErr() error {
	if r.observationErr != nil {
		return r.observationErr()
	}
	if observer, ok := r.MergeRule.(sim.EntryObserver); ok {
		return observer.ObservationErr()
	}
	return nil
}

func (r *hookRule) Close() error {
	if r.close != nil {
		return r.close()
	}
	if closer, ok := r.MergeRule.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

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

func recordedRule(t *testing.T) *Rule {
	t.Helper()
	r, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, "recorded-window")
	if err != nil {
		t.Fatal(err)
	}
	return r.(*Rule)
}

func TestWindowHookRefusalStopsPreparation(t *testing.T) {
	t.Parallel()
	refused := errors.New("no recorded window")
	for _, seeds := range []bool{false, true} {
		configured, closed := 0, 0
		rules := hookRegistry(t, func() sim.MergeRule {
			return &hookRule{
				observe:   func(*window.Window) error { return refused },
				configure: func(map[string]string) error { configured++; return nil },
				close:     func() error { closed++; return nil },
			}
		})
		opts := sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first", Seeds: []uint64{1}}
		if seeds {
			_, err := sim.RunSeeds(fixture(t, "merge-window"), opts)
			if !errors.Is(err, refused) {
				t.Fatalf("RunSeeds refusal = %v", err)
			}
		} else if _, err := sim.Run(fixture(t, "merge-window"), opts); !errors.Is(err, refused) {
			t.Fatalf("Run refusal = %v", err)
		}
		if configured != 0 || closed != 1 {
			t.Fatalf("configured=%d closed=%d; want 0, 1", configured, closed)
		}
	}
}

func TestResultClonesEntryVerdicts(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	var mu sync.Mutex
	var built []*hookRule
	observed, configured, closed := 0, 0, 0
	dirs := map[string]string{repository: "captured"}
	rules := hookRegistry(t, func() sim.MergeRule {
		r := &hookRule{MergeRule: recordedRule(t).github}
		r.observe = func(got *window.Window) error {
			mu.Lock()
			defer mu.Unlock()
			observed++
			if got.Expect != nil || got.Validation != nil || !reflect.DeepEqual(got.Repositories, w.Repositories) || !reflect.DeepEqual(got.Issues, w.Issues) {
				return errors.New("hook did not receive the whole run-safe window")
			}
			r.verdicts = []sim.EntryVerdict{{Kind: "not-judged", Unread: []string{"original"}, Missing: []string{"open"}}}
			return nil
		}
		r.configure = func(got map[string]string) error {
			mu.Lock()
			defer mu.Unlock()
			configured++
			if !reflect.DeepEqual(got, dirs) {
				return errors.New("hook did not receive GitDirs")
			}
			return nil
		}
		r.close = func() error {
			mu.Lock()
			defer mu.Unlock()
			// Only an initialized observer owns verdict storage to close.
			if r.verdicts == nil {
				return nil
			}
			closed++
			// Closing must not invalidate either outer or nested result storage.
			r.verdicts[0].Kind, r.verdicts[0].Unread[0], r.verdicts[0].Missing[0] = "changed", "changed", "changed"
			return nil
		}
		mu.Lock()
		built = append(built, r)
		mu.Unlock()
		return r
	})
	opts := sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first", GitDirs: dirs, Seeds: []uint64{1, 7, 9}}
	report, err := sim.RunSeeds(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	check := func(result sim.Result) {
		t.Helper()
		if len(result.EntryVerdicts) != 1 || result.EntryVerdicts[0].Kind != "not-judged" || result.EntryVerdicts[0].Unread[0] != "original" || result.EntryVerdicts[0].Missing[0] != "open" || result.EntryVerdictCounts["not-judged"] != 1 {
			t.Fatalf("Result borrowed verdict storage: %+v", result)
		}
	}
	check(report.Result)
	if observed != 1 || configured != 1 || closed != 1 || len(built) != 3 || report.Seed != 1 || !slices.Equal(report.Seeds, opts.Seeds) || len(report.Scorecards) != 3 {
		t.Fatalf("observed/configured/closed/built=%d/%d/%d/%d, first seed=%d, seeds=%v, scorecards=%d", observed, configured, closed, len(built), report.Seed, report.Seeds, len(report.Scorecards))
	}
	result, err := sim.Run(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	check(result)
	if observed != 2 || configured != 2 || closed != 2 {
		t.Fatalf("Run did not use the same hooks: %d/%d/%d", observed, configured, closed)
	}
}

func TestRunPropagatesConfigureObservationAndCloseErrors(t *testing.T) {
	t.Parallel()
	configureErr, observationErr, closeErr := errors.New("configure failed"), errors.New("observation failed"), errors.New("close failed")
	for _, seeds := range []bool{false, true} {
		for _, failure := range []string{"configure", "observation", "close"} {
			t.Run(strconv.FormatBool(seeds)+"/"+failure, func(t *testing.T) {
				closed := 0
				rules := hookRegistry(t, func() sim.MergeRule {
					return &hookRule{
						MergeRule: recordedRule(t).github,
						configure: func(map[string]string) error {
							if failure == "configure" {
								return configureErr
							}
							return nil
						},
						observationErr: func() error {
							if failure == "observation" {
								return observationErr
							}
							return nil
						},
						close: func() error { closed++; return closeErr },
					}
				})
				opts := sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first", Seeds: []uint64{1}}
				var err error
				if seeds {
					_, err = sim.RunSeeds(fixture(t, "merge-window"), opts)
				} else {
					_, err = sim.Run(fixture(t, "merge-window"), opts)
				}
				if !errors.Is(err, closeErr) || closed != 1 {
					t.Fatalf("close error=%v, calls=%d", err, closed)
				}
				if failure == "configure" && !errors.Is(err, configureErr) || failure == "observation" && !errors.Is(err, observationErr) {
					t.Fatalf("lost primary %s error: %v", failure, err)
				}
			})
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
		"GIT_AUTHOR_DATE=2001-03-05T09:00:00Z", "GIT_COMMITTER_DATE=2001-03-05T09:00:00Z",
		"GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func capturedRepo(t *testing.T) (source, base, protected, conflicting, clean string) {
	t.Helper()
	source = t.TempDir()
	git(t, source, "init", "--quiet", "--initial-branch=main")
	commit := func(name, path, content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		git(t, source, "add", path)
		git(t, source, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", name)
		sha := git(t, source, "rev-parse", "HEAD")
		git(t, source, "update-ref", "refs/heads/"+name, sha)
		return sha
	}
	base = commit("base", "shared.txt", "base\n")
	protected = commit("protected", "shared.txt", "protected\n")
	git(t, source, "checkout", "--quiet", "--detach", base)
	conflicting = commit("conflicting", "shared.txt", "conflicting\n")
	git(t, source, "checkout", "--quiet", "--detach", base)
	clean = commit("clean", "separate.txt", "clean\n")
	git(t, source, "remote", "add", "origin", "https://example.invalid/not-used.git")
	return source, base, protected, conflicting, clean
}

type capturedFile struct {
	mode fs.FileMode
	hash [32]byte
}

func capturedFiles(t *testing.T, root string) map[string]capturedFile {
	t.Helper()
	files := map[string]capturedFile{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file := capturedFile{mode: info.Mode()}
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file.hash = sha256.Sum256(data)
		}
		files[rel] = file
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func gitWindow(t *testing.T, base, protected, conflicting, clean string) window.Window {
	t.Helper()
	w := fixture(t, "merge-window")
	repo := w.Repositories[repository]
	repo.BaseCommits[0].Branch, repo.BaseCommits[0].SHA = "main", base
	for i, sha := range []string{protected, conflicting} {
		p := &repo.PullRequests[i]
		p.Heads = []window.PRHead{{At: p.Created, SHA: sha, Tip: sha, MergeBase: base}}
	}
	peer := repo.PullRequests[0]
	peer.Number, peer.Issue, peer.OtherProject, peer.State = 30, "", true, "open"
	peer.Created, peer.Merged, peer.Closed = w.From, time.Time{}, time.Time{}
	peer.QueueStays, peer.Reviews = nil, nil
	peer.Heads = []window.PRHead{{At: w.From, SHA: clean, Tip: clean, MergeBase: base}}
	repo.PullRequests = append(repo.PullRequests, peer)
	return w
}

func TestRecordedWindowWithCapturedGitCloneAnswersCanonicalConflictsAndCleansScratch(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	bare := filepath.Join(t.TempDir(), "captured.git")
	git(t, source, "clone", "--quiet", "--bare", "--no-hardlinks", source, bare)
	for _, source := range []string{source, bare} {
		t.Run(filepath.Base(source), func(t *testing.T) {
			before := capturedFiles(t, source)
			w := gitWindow(t, base, protected, conflicting, clean)
			r := recordedRule(t)
			var parent string
			var reader *gitReader
			rules := hookRegistry(t, func() sim.MergeRule {
				return &hookRule{MergeRule: r, configure: func(dirs map[string]string) error {
					err := r.ConfigureGitDirs(dirs)
					parent = r.scratchParent
					reader = r.readers[repository]
					return err
				}}
			})
			result, err := sim.Run(w, sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first", GitDirs: map[string]string{repository: source}})
			if err != nil {
				t.Fatal(err)
			}
			if parent == "" {
				t.Fatal("run opened no canonical executor")
			}
			if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("scratch parent remains after Run: %s, %v", parent, err)
			}
			for _, row := range []struct {
				head string
				want bridge.Verdict
			}{{conflicting, bridge.VerdictConflict}, {clean, bridge.VerdictClean}} {
				key := bridge.ConflictKey{Base: base, Head: row.head, Protected: protected}
				answer, held := reader.conflicts[key]
				if !held || answer.Verdict != row.want || answer.Method != bridge.MethodVersion || answer.Question != (bridge.Question{Head: row.head, Protected: protected}) || answer.Error != "" {
					t.Fatalf("canonical answer at %+v = %+v, held=%t", key, answer, held)
				}
				if row.want == bridge.VerdictConflict && !slices.Contains(answer.Files, "shared.txt") {
					t.Fatalf("conflict lost canonical files: %+v", answer)
				}
			}
			if len(result.EntryVerdicts) == 0 {
				t.Fatal("no observed entry verdicts")
			}
			for _, v := range result.EntryVerdicts {
				if v.Kind == "free" {
					t.Fatalf("Git answers invented missing feed facts: %+v", v)
				}
			}
			if got := capturedFiles(t, source); !reflect.DeepEqual(got, before) {
				t.Fatal("canonical executor changed the captured source clone")
			}
			if err := r.Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
		})
	}
}

func TestRecordedWindowMemoisesCarryAndConflictAnswersAndSkipsUnknownBase(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	at := moment(t, "11:15:00")
	r := &Rule{}
	if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	in := input(at)
	in.BaseSHA, in.Queue[0].Head = base, protected
	for i, head := range []string{protected, conflicting, clean} {
		p := &in.PullRequests[i]
		p.Head, p.FactsHead = head, head
		if i == 0 {
			p.QueueHead = head
		} else {
			p.QueueHead = ""
			p.Unread = nil
			p.FirstApproved = base
			p.Approvals = []bridge.Approval{{Reviewer: "recorded-reviewer", Commit: base}}
			p.ApprovalReads = p.Approvals
		}
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	planned := prepared.CarryQuestions()
	if len(planned) == 0 {
		t.Fatal("fixture planned no carry questions")
	}
	first := r.judge(in, at)
	if r.ObservationErr() != nil {
		t.Fatal(r.ObservationErr())
	}
	for _, q := range planned {
		answer, held := r.readers[repository].carry[q]
		if !held || answer.Pair != q.Pair || answer.ConflictMerges == nil || answer.Error != "" {
			t.Fatalf("planned carry answer missing: %+v => %+v", q, answer)
		}
	}
	if err := r.readers[repository].executor.Close(); err != nil {
		t.Fatal(err)
	}
	if second := r.judge(in, at); r.ObservationErr() != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("memoised evaluation called closed Git: %v", r.ObservationErr())
	}
	in.BaseSHA = ""
	_ = r.judge(in, at)
	if r.ObservationErr() != nil {
		t.Fatalf("unknown base was sent to Git: %v", r.ObservationErr())
	}
	for key := range r.readers[repository].conflicts {
		if key.Base == "" {
			t.Fatalf("unknown base gained an answer: %+v", key)
		}
	}
}

func TestRecordedWindowUnreadRepositoryKeepsVerdictsWithClosedGitExecutor(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	w := gitWindow(t, base, protected, conflicting, clean)
	w.Unreadable = append(w.Unreadable, window.UnreadableInput{Kind: "repository", Subject: repository, Reason: "GitHub read not recorded"})
	projection := &Rule{}
	if err := projection.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	at, entered := moment(t, "11:15:00"), moment(t, "11:10:00")
	in, _ := projection.snapshot(sim.Queue{
		Repo: repository, Entries: []sim.QueueEntry{{PullRequest: 10, Entered: entered}},
		Waiting: []sim.QueueEntry{{PullRequest: 20}},
	}, []sim.QueuePull{{Number: 10, Head: protected}, {Number: 20, Head: conflicting}, {Number: 30, Head: clean}},
		map[int]enteredHead{10: {head: protected, at: entered}}, at)
	if in.ReadAt != nil || in.BaseSHA != base {
		t.Fatalf("fixture must leave the repository unread with a known base: %+v", in)
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.ProveCarry(bridge.CarryLookups{}).Questions()) == 0 {
		t.Fatal("fixture planned no uncached directional conflict question")
	}
	opts := sim.Options{Admission: "main", Merge: "recorded-window", Priority: "priority-first", Seed: 1}
	want, err := sim.Run(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := recordedRule(t)
	opts.Rules = hookRegistry(t, func() sim.MergeRule {
		return &hookRule{MergeRule: r, configure: func(dirs map[string]string) error {
			if err := r.ConfigureGitDirs(dirs); err != nil {
				return err
			}
			return r.readers[repository].executor.Close()
		}}
	})
	opts.Merge, opts.GitDirs = "hook", map[string]string{repository: source}
	got, err := sim.Run(w, opts)
	if err != nil {
		t.Fatalf("an unread repository consulted the closed Git executor: %v", err)
	}
	if !reflect.DeepEqual(got.EntryVerdicts, want.EntryVerdicts) {
		t.Fatalf("closed Git changed unread entry verdicts:\ngot: %+v\nwant: %+v", got.EntryVerdicts, want.EntryVerdicts)
	}
	queued, notJudged := false, false
	for _, v := range got.EntryVerdicts {
		switch v.Kind {
		case bridge.Name(bridge.Queued):
			queued = true
		case bridge.Name(bridge.NotJudged):
			notJudged = true
			if !slices.Equal(v.Unread, []string{"GitHub not read yet"}) {
				t.Fatalf("unread repository lost its not-judged reason: %+v", v)
			}
		default:
			t.Fatalf("unread repository received another verdict: %+v", v)
		}
	}
	if !queued || !notJudged {
		t.Fatalf("missing queued or not-judged entry verdicts: %+v", got.EntryVerdicts)
	}
}

func TestRecordedWindowPropagatesFatalRefusalAndExecutorErrorWithoutPanic(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	for _, failure := range []string{"refusal", "conflicts", "carry"} {
		t.Run(failure, func(t *testing.T) {
			r := recordedRule(t)
			var parent string
			rules := hookRegistry(t, func() sim.MergeRule {
				return &hookRule{MergeRule: r, configure: func(map[string]string) error {
					at := moment(t, "11:15:00")
					in := input(at)
					in.BaseSHA, in.Queue[0].Head = base, protected
					for i, head := range []string{protected, conflicting, clean} {
						in.PullRequests[i].Head, in.PullRequests[i].FactsHead, in.PullRequests[i].QueueHead = head, head, head
					}
					if failure == "refusal" {
						in.PullRequests[1].Rank.Known = true
					} else {
						if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
							return err
						}
						parent = r.scratchParent
						if err := r.readers[repository].executor.Close(); err != nil {
							return err
						}
						if failure == "carry" {
							p := &in.PullRequests[1]
							p.Unread, p.FirstApproved = nil, base
							p.Approvals = []bridge.Approval{{Reviewer: "recorded-reviewer", Commit: base}}
							p.ApprovalReads = p.Approvals
						}
					}
					_ = r.judge(in, at)
					return nil
				}}
			})
			_, err := sim.Run(gitWindow(t, base, protected, conflicting, clean), sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first"})
			if err == nil || r.ObservationErr() == nil {
				t.Fatalf("fatal %s was lost: %v", failure, err)
			}
			if failure == "refusal" {
				var refusal *bridge.Refusal
				if !errors.As(err, &refusal) {
					t.Fatalf("Prepare refusal was lost: %v", err)
				}
			} else {
				if !errors.Is(err, os.ErrClosed) {
					t.Fatalf("executor error was lost: %v", err)
				}
				stage := "conflicts of "
				if failure == "carry" {
					stage = "forward merges of "
				}
				if !strings.HasPrefix(r.ObservationErr().Error(), stage) {
					t.Fatalf("fatal %s came from the wrong stage: %v", failure, r.ObservationErr())
				}
				if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("error left scratch %s: %v", parent, err)
				}
			}
		})
	}
}

func TestConfigureGitDirsCleansPartialFailureAndCloseIsIdempotent(t *testing.T) {
	t.Parallel()
	source, _, _, _, _ := capturedRepo(t)
	parent := t.TempDir()
	r := &Rule{}
	if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
		t.Fatal(err)
	}
	owned := r.scratchParent
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(owned); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Close left scratch: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.ConfigureGitDirs(map[string]string{"a/repo": source, "z/repo": filepath.Join(parent, "missing")}); err == nil {
		t.Fatal("invalid second clone was accepted")
	}
	if r.scratchParent != "" || len(r.readers) != 0 || r.views != nil {
		t.Fatalf("partial failure kept owned resources: %+v", r)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("Close removed source: %v", err)
	}
}
