package windowjudge

//ci:reads packages/daemon/internal/sim/testdata/windows/*.json Recorded-window tests read the public format-3 fixtures

import (
	"crypto/sha256"
	"encoding/json"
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
		RequiredChecks: []string{}, Issues: map[string]bridge.IssueFacts{"ACME-1": rawIssue("ACME", "a0", nil, at)},
		Queue: []bridge.QueueEntry{{Number: 1, Position: 1, Head: "h1"}},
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
		{"draft_course", []string{bridge.UnreadState}},
		{"head_ref", nil},
		{"base_ref_course", []string{bridge.UnreadState}},
		{"stack_course", []string{bridge.UnreadStack}},
		{"reviewer_permission", []string{bridge.UnreadReviews}},
		{"merger_write_permission", nil},
		{"forward_merge_carry", nil},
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
			if row.field == "head_ref" && p.HeadRef != "" {
				t.Fatal("invented a head ref")
			}
			if slices.Contains([]string{"head_sha", "base_branch", "open"}, row.field) && (p.FactsHead != "" || p.BaseRef != "") {
				t.Fatalf("missing state kept facts: %+v", p)
			}
			if p.Approvals != nil || p.Rank != (bridge.DeliveryRank{}) {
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
		switch field {
		case "issue_attribution_and_rank", "other_project_attribution_rank":
			if p.CheckedAt != nil {
				t.Fatalf("%s kept a decided attribution", field)
			}
		case "project", "board_rank":
			if issue, held := in.Issues["ACME-1"]; !held || issue.Unread == "" || p.CheckedAt == nil {
				t.Fatalf("%s lost the named issue or its unread source: %+v", field, in)
			}
		case "resolved_priority":
			if p.CheckedAt == nil || in.Issues["ACME-1"].Unread != "" {
				t.Fatal("optional priority metadata made the board rank unread")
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
		if v.PullRequest != v.Entry || !slices.Contains(v.Missing, "repository_read_times") {
			t.Fatalf("row is not the entry's own verdict or omits unknown read times: %+v", v)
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
	if counts[bridge.Name(bridge.NotJudged)] == 0 || result.OtherVerdictCounts[bridge.Name(bridge.Queued)] == 0 || !reflect.DeepEqual(counts, result.EntryVerdictCounts) {
		t.Fatalf("verdict counts=%v, recomputed=%v, other counts=%v", result.EntryVerdictCounts, counts, result.OtherVerdictCounts)
	}
	if result.EntryVerdictBound != sim.MaxEntryVerdicts {
		t.Fatalf("entry verdict bound=%d; want %d", result.EntryVerdictBound, sim.MaxEntryVerdicts)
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
	got, _ := r.judge(in, at, false)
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
				if plain.EntryVerdicts != nil || plain.EntryVerdictCounts != nil || plain.OtherVerdictCounts != nil ||
					plain.EntryVerdictBound != 0 || plain.Questions != nil || plain.RuleJudgement != nil {
					t.Fatal("a rule without a hook gained observations")
				}
				observed.EntryVerdicts, observed.EntryVerdictCounts, observed.OtherVerdictCounts = nil, nil, nil
				observed.EntryVerdictBound, observed.Questions, observed.RuleJudgement = 0, nil, nil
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
	in, _ := r.snapshot(q, pulls, nil, at, nil)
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
		{name: "before reach", at: after, workAt: moment(t, "09:59:59"), want: true, missing: []string{"observation_coverage", "head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
		{name: "after reach", at: after, workAt: moment(t, "14:00:01"), want: true, missing: []string{"observation_coverage", "head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"}},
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
			in, missing := r.snapshot(q, pulls, nil, row.at, nil)
			if !row.want {
				if len(in.PullRequests) != 0 || len(missing) != 0 {
					t.Fatalf("uncreated pull was included: %+v, missing=%v", in, missing)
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

// A pull request whose work clock ran past the input reach while the moment itself lies inside it
// is unread, naming observation_coverage; the repository and the pull requests read at the moment
// stay read.
func TestSnapshotLeavesOnlyAnOutOfReachPullUnread(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	r := &Rule{}
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	at := moment(t, "10:45:00")
	pulls := []sim.QueuePull{{Number: 10, Head: "h0000001"}, {Number: 20, Head: "h0000002", WorkAt: moment(t, "14:00:01")}}
	in, missing := r.snapshot(sim.Queue{Repo: repository}, pulls, nil, at, nil)
	if in.ReadAt == nil || !in.ReadAt.Equal(at) {
		t.Fatalf("ReadAt = %v; want %v", in.ReadAt, at)
	}
	if len(in.PullRequests) != 2 || in.PullRequests[0].Number != 10 || in.PullRequests[1].Number != 20 {
		t.Fatalf("pulls = %+v; want #10 and #20", in.PullRequests)
	}
	read, unreached := in.PullRequests[0], in.PullRequests[1]
	if read.FactsHead != "h0000001" || read.BaseRef != "main" {
		t.Fatalf("in-reach pull lost its read facts: %+v", read)
	}
	// The feed names observation_coverage (unsupported) and queue_head_sha for every pull request
	// it reads too, so only the out-of-reach pull's own unread facts tell the two apart.
	for _, field := range []string{"head_sha", "base_branch", "open", "issue_attribution_and_rank"} {
		if slices.Contains(missing[10], field) {
			t.Errorf("in-reach pull missing = %v; want no %s", missing[10], field)
		}
	}
	for _, field := range []string{"observation_coverage", "head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"} {
		if !slices.Contains(missing[20], field) {
			t.Errorf("out-of-reach pull missing = %v; want %s", missing[20], field)
		}
	}
	if unreached.FactsHead != "" || unreached.BaseRef != "" || unreached.IssueKey != "" || !slices.Contains(unreached.Unread, bridge.UnreadState) {
		t.Fatalf("out-of-reach pull kept facts: %+v", unreached)
	}
	verdicts := evaluated(t, in, at)
	if got := verdicts[10]; slices.Contains(got.Unread, "GitHub not read yet") {
		t.Fatalf("in-reach verdict = %+v; want the repository read", got)
	}
	if got := verdicts[20]; got.Kind != bridge.NotJudged || slices.Contains(got.Unread, "GitHub not read yet") ||
		!strings.Contains(got.Line, "the state of #20 at h000000 not read") {
		t.Fatalf("out-of-reach verdict = %+v; want its own state unread", got)
	}
}

// A pull request the record merges at or before the replay's start is never the run's to merge,
// so no moment holds it as a subject, whatever moment its work stands at, and it leaves the
// repository read; only a read or timeline gap or an unplaced work clock, which leave that merge
// unread, keep it. One the record merges after the start stays a subject the run has not merged:
// the run's merge wins over the record's.
func TestSnapshotOmitsPullsMergedBeforeTheReplay(t *testing.T) {
	t.Parallel()
	early, at := moment(t, "09:30:00"), moment(t, "10:45:00")
	for _, row := range []struct {
		name               string
		merged, workAt, at time.Time
		gap                string
		unplaced           bool
		want               bool
	}{
		{name: "merged before the replay", merged: early, at: at},
		{name: "merged at the replay's start", merged: moment(t, "10:00:00"), at: at},
		{name: "work before the input reach", merged: early, workAt: early, at: at},
		{name: "pull read gap", merged: early, at: at, gap: "pull-request", want: true},
		{name: "timeline gap", merged: early, at: at, gap: "timeline", want: true},
		{name: "unplaced work clock", merged: early, at: at, unplaced: true, want: true},
		{name: "merged after the replay's start", merged: moment(t, "11:25:00"), at: moment(t, "11:30:00"), want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := fixture(t, "merge-window")
			p := &w.Repositories[repository].PullRequests[1]
			if !row.merged.After(w.From) {
				p.Created, p.Heads, p.QueueStays = moment(t, "09:00:00"), p.Heads[:1], nil
				p.Heads[0].At = p.Created
			}
			p.Merged = row.merged.In(time.FixedZone("offset", 3600))
			if row.gap != "" {
				w.Unreadable = []window.UnreadableInput{{Kind: row.gap, Subject: repository + "#20"}}
			}
			r := &Rule{}
			if err := r.ObserveWindow(&w); err != nil {
				t.Fatal(err)
			}
			if got := r.merged[repository][20]; !got.Equal(row.merged) || got.Location() != time.UTC {
				t.Fatalf("merge = %v; want %v in UTC", got, row.merged)
			}
			var unread map[int]bool
			if row.unplaced {
				unread = map[int]bool{20: true}
			}
			pulls := []sim.QueuePull{{Number: 20, Head: "h0000002", WorkAt: row.workAt}}
			in, missing := r.snapshot(sim.Queue{Repo: repository}, pulls, nil, row.at, unread)
			if in.ReadAt == nil || !in.ReadAt.Equal(row.at) {
				t.Fatalf("ReadAt = %v; want %v", in.ReadAt, row.at)
			}
			if !row.want {
				if len(in.PullRequests) != 0 || len(missing) != 0 {
					t.Fatalf("pull merged before the replay was included: %+v, missing=%v", in.PullRequests, missing)
				}
				return
			}
			if len(in.PullRequests) != 1 || in.PullRequests[0].Number != 20 {
				t.Fatalf("pull was not preserved: %+v", in.PullRequests)
			}
			if row.merged.After(w.From) && in.PullRequests[0].FactsHead != "h0000004" {
				t.Fatalf("pull merged after the start was not read as recorded: %+v", in.PullRequests[0])
			}
		})
	}
}

func TestSnapshotProjectsOnlyTheKeptPullsOncePerMoment(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	repo := w.Repositories[repository]
	repo.BaseCommits[0].Branch = "main"
	repo.BaseCommits = append(repo.BaseCommits, window.BaseCommit{At: moment(t, "11:00:00"), Branch: "main", SHA: "later-base"})
	repo.PullRequests[0].Heads = append(repo.PullRequests[0].Heads, window.PRHead{At: moment(t, "11:10:00"), SHA: "h0000010", Tip: "h0000010", MergeBase: "later-base"})
	repo.PullRequests = append(repo.PullRequests,
		window.PullRequest{Number: 10, Issue: "ACME-1", State: "open", Base: "release", Created: moment(t, "10:25:00"),
			Heads: []window.PRHead{{At: moment(t, "10:25:00"), SHA: "h-duplicate", Tip: "h-duplicate", MergeBase: "b0000001"}}},
		window.PullRequest{Number: 30, Issue: "ACME-1", State: "open", Base: "main", Created: moment(t, "10:25:00"),
			Heads: []window.PRHead{
				{At: moment(t, "10:25:00"), SHA: "h0000030a", Tip: "h0000030a", MergeBase: "b0000001"},
				{At: moment(t, "11:10:00"), SHA: "h0000030b", Tip: "h0000030b", MergeBase: "later-base"},
			}},
		window.PullRequest{Number: 40, Issue: "ACME-1", State: "open", Base: "main", Created: moment(t, "10:25:00"),
			Heads: []window.PRHead{{At: moment(t, "10:25:00"), SHA: "h0000040", Tip: "h0000040", MergeBase: "b0000001"}}},
		window.PullRequest{Number: 50, Issue: "ACME-1", State: "open", Base: "main", Created: moment(t, "10:25:00"),
			Heads: []window.PRHead{{At: moment(t, "10:25:00"), SHA: "h0000050", Tip: "h0000050", MergeBase: "b0000001"}}},
		window.PullRequest{Number: 60, Issue: "ACME-1", State: "open", Base: "main", Created: moment(t, "10:25:00"),
			Heads: []window.PRHead{{At: moment(t, "10:25:00"), SHA: "h0000060", Tip: "h0000060", MergeBase: "b0000001"}}},
	)
	w.Issues["ACME-2"].ResolvedPriority = []window.ResolvedAt{{At: w.From, Priority: "P1"}, {At: moment(t, "11:10:00"), Priority: "P0"}}
	r := &Rule{}
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	at, later := moment(t, "10:45:00"), moment(t, "11:15:00")
	pulls := []sim.QueuePull{
		{Number: 30, Head: "h0000030b", WorkAt: later.In(time.FixedZone("offset", 3600))},
		{Number: 10, Head: "h0000001"},
		{Number: 50, Head: "h0000050", Merged: true},
		{Number: 20, Head: "h0000004", WorkAt: later},
	}
	q := sim.Queue{Repo: repository, Waiting: []sim.QueueEntry{{PullRequest: 20}}}
	in, missing := r.snapshot(q, pulls, nil, at, nil)
	if in.ReadAt == nil || !in.ReadAt.Equal(at) || in.BaseSHA != "b0000001" || in.DefaultBranch != "main" {
		t.Fatalf("repository facts did not come from entry moment: %+v", in)
	}
	var numbers []int
	for _, p := range in.PullRequests {
		numbers = append(numbers, p.Number)
	}
	if !slices.Equal(numbers, []int{30, 10, 20}) {
		t.Fatalf("pull order = %v; want [30 10 20]", numbers)
	}
	if in.PullRequests[0].FactsHead != "h0000030b" || in.PullRequests[1].FactsHead != "h0000001" || in.PullRequests[2].FactsHead != "h0000004" {
		t.Fatalf("pulls did not get their own reached moments: %+v", in.PullRequests)
	}
	if in.PullRequests[1].BaseRef != "main" {
		t.Fatalf("duplicate pull entry did not keep the first record: %+v", in.PullRequests[1])
	}
	if in.Issues["ACME-2"].Priority == nil || *in.Issues["ACME-2"].Priority != 0 {
		t.Fatalf("reached issue priority = %+v; want P0", in.Issues["ACME-2"])
	}
	for _, excluded := range []int{40, 50} {
		if _, held := missing[excluded]; held {
			t.Fatalf("unkept pull #%d appeared in missing: %v", excluded, missing)
		}
	}

	pullsWithErr := []sim.QueuePull{
		{Number: 20, Head: "h0000004", WorkAt: later},
		{Number: 60, Head: "h0000060", WorkAt: moment(t, "14:00:01")},
		{Number: 10, Head: "h0000001"},
	}
	inErr, missingErr := r.snapshot(q, pullsWithErr, nil, at, nil)
	if inErr.ReadAt == nil || !inErr.ReadAt.Equal(at) {
		t.Fatalf("out-of-reach pull left the repository unread: ReadAt = %v", inErr.ReadAt)
	}
	numbers = numbers[:0]
	for _, p := range inErr.PullRequests {
		numbers = append(numbers, p.Number)
	}
	if !slices.Equal(numbers, []int{20, 60, 10}) {
		t.Fatalf("pull order with errored moment = %v; want [20 60 10]", numbers)
	}
	if inErr.PullRequests[0].FactsHead != "h0000004" || inErr.PullRequests[1].FactsHead != "" || inErr.PullRequests[2].FactsHead != "h0000001" {
		t.Fatalf("errored moment corrupted sibling pulls: %+v", inErr.PullRequests)
	}
	for _, field := range []string{"observation_coverage", "head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"} {
		if !slices.Contains(missingErr[60], field) {
			t.Errorf("errored pull missing = %v; want %s", missingErr[60], field)
		}
	}

	missingIn, missingRepo := r.snapshot(sim.Queue{Repo: "acme/missing"}, []sim.QueuePull{{Number: 10, Head: "h0000001"}}, nil, at, nil)
	if missingIn.ReadAt != nil {
		t.Fatalf("unrecorded repository kept ReadAt = %v", missingIn.ReadAt)
	}
	for _, field := range []string{"observation_coverage", "head_sha", "base_branch", "open", "issue_attribution_and_rank", "queue_head_sha"} {
		if !slices.Contains(missingRepo[10], field) {
			t.Errorf("unrecorded repository missing = %v; want %s", missingRepo[10], field)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if r.created != nil {
		t.Fatal("Close retained creation times")
	}
}

// hookRule supplies optional hooks without changing the wrapped queue rule.
type hookRule struct {
	sim.MergeRule
	observe        func(*window.Window) error
	configure      func(map[string]string) error
	observationErr func() error
	verdicts       []sim.EntryVerdict
	others         map[string]int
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

func (r *hookRule) OtherVerdictCounts() map[string]int {
	if r.others != nil {
		return r.others
	}
	if observer, ok := r.MergeRule.(sim.EntryObserver); ok {
		return observer.OtherVerdictCounts()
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

func (r *hookRule) ObserveEnd(queues []sim.Queue, end time.Time) {
	if observer, ok := r.MergeRule.(sim.EndObserver); ok {
		observer.ObserveEnd(queues, end)
	}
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
			r.others = map[string]int{"queued": 2}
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
			r.others["queued"] = 99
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
		if len(result.EntryVerdicts) != 1 || result.EntryVerdicts[0].Kind != "not-judged" || result.EntryVerdicts[0].Unread[0] != "original" || result.EntryVerdicts[0].Missing[0] != "open" || result.EntryVerdictCounts["not-judged"] != 1 || result.OtherVerdictCounts["queued"] != 2 || result.EntryVerdictBound != sim.MaxEntryVerdicts {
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
			p.Approvals = []bridge.Approval{{Reviewer: "recorded-reviewer", Commit: base}}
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
	first, _ := r.judge(in, at, false)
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
	if second, _ := r.judge(in, at, false); r.ObservationErr() != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("memoised evaluation called closed Git: %v", r.ObservationErr())
	}
	in.BaseSHA = ""
	_, _ = r.judge(in, at, false)
	if r.ObservationErr() != nil {
		t.Fatalf("unknown base was sent to Git: %v", r.ObservationErr())
	}
	for key := range r.readers[repository].conflicts {
		if key.Base == "" {
			t.Fatalf("unknown base gained an answer: %+v", key)
		}
	}
}

func TestRecordedWindowMovableQuestionsKeepHeldUnreadSubjects(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	at := moment(t, "11:15:00")
	in := input(at)
	in.BaseSHA, in.Queue[0].Head = base, protected
	in.Issues["ACME-2"] = rawIssue("ACME", "a2", nil, at)
	in.Issues["ACME-3"] = rawIssue("ACME", "a1", nil, at)
	for i, head := range []string{protected, conflicting, clean} {
		p := &in.PullRequests[i]
		p.Head, p.FactsHead, p.QueueHead = head, head, ""
		if i == 0 {
			p.QueueHead = head
		} else {
			p.IssueKey = "ACME-" + strconv.Itoa(i+1)
		}
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	complete := prepared.ProveCarry(bridge.CarryLookups{}).Questions()
	if want := []bridge.Question{
		{Head: conflicting, Protected: protected}, {Head: conflicting, Protected: clean}, {Head: clean, Protected: protected},
	}; !slices.Equal(complete, want) {
		t.Fatalf("complete questions=%+v; want %+v", complete, want)
	}
	book := newQuestionBook()
	book.file, book.bases = &bridge.QuestionFile{Repo: repository}, map[string]int{}
	r := &Rule{books: map[string]*questionBook{repository: book}}
	if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	evaluation, answers := r.judge(in, at, false)
	if err := r.ObservationErr(); err != nil {
		t.Fatal(err)
	}
	verdicts := map[int]bridge.PullRequestVerdict{}
	for _, h := range evaluation.Heads {
		for _, v := range h.PullRequests {
			verdicts[v.Number] = v
		}
	}
	held := verdicts[2]
	if held.Kind != bridge.Held || len(held.Holders) != 1 || held.Holders[0].Number != 1 || held.Holders[0].Layer != 2 ||
		!slices.Contains(held.Holders[0].Files, "shared.txt") || verdicts[1].Kind != bridge.Queued || verdicts[3].Kind != bridge.NotJudged {
		t.Fatalf("strict planning lost the unread subject's real Git hold or changed its peers: %+v", verdicts)
	}
	retained := []bridge.Question{{Head: conflicting, Protected: protected}, {Head: clean, Protected: protected}}
	if want := []bridge.BaseQuestions{{Base: base, Questions: retained}}; !reflect.DeepEqual(book.file.Bases, want) {
		t.Fatalf("recorded questions=%+v; want %+v in selected order", book.file.Bases, want)
	}
	report := r.QuestionReports()[0]
	if report.Asked != 2 || report.Distinct != 2 || report.Unanswered != 0 || report.CarryAsked != 0 || report.MaxPerStep != 2 {
		t.Fatalf("strict question accounting=%+v; want two answered questions instead of %d", report, len(complete))
	}
	reader := r.readers[repository]
	omitted := bridge.ConflictKey{Base: base, Head: conflicting, Protected: clean}
	if _, asked := answers[omitted]; asked || len(reader.conflicts) != 2 {
		t.Fatalf("the non-holder uncertainty reached Git: %+v", reader.conflicts)
	}
	// A clean confirmed-holder answer cannot free the subject. The omitted peer
	// still has no answer, and the subject's own reviews are still unread.
	if err := reader.executor.Close(); err != nil {
		t.Fatal(err)
	}
	reader.conflicts[bridge.ConflictKeyOf(base, retained[0])] = bridge.Answer{
		Question: retained[0], Verdict: bridge.VerdictClean, Method: bridge.MethodVersion,
	}
	evaluation, _ = r.judge(in, at, false)
	if err := r.ObservationErr(); err != nil {
		t.Fatalf("a memoised strict plan asked omitted questions of closed Git: %v", err)
	}
	clear(verdicts)
	for _, h := range evaluation.Heads {
		for _, v := range h.PullRequests {
			verdicts[v.Number] = v
		}
	}
	unread := verdicts[2]
	if unread.Kind != bridge.NotJudged || !slices.Contains(unread.Unread, "the reviews of #2") ||
		!slices.Contains(unread.Unread, "the state of #3") {
		t.Fatalf("omitted uncertainty became clean or the unread subject became free: %+v", unread)
	}
}

func TestRecordedWindowMovableQuestionsSkipUnreadAndGiveWayGitWork(t *testing.T) {
	t.Parallel()
	source, _, _, _, _ := capturedRepo(t)
	at := moment(t, "11:15:00")
	stale := at.Add(-16 * time.Minute)
	for _, row := range []struct {
		name      string
		read      *time.Time
		kind      bridge.VerdictKind
		unplanned int
	}{
		{"never read", nil, bridge.NotJudged, 1},
		{"giving way", &stale, bridge.GivesWay, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := input(at)
			in.ReadAt = row.read
			prepared, err := bridge.Prepare(in, 0, at)
			if err != nil {
				t.Fatal(err)
			}
			if complete := prepared.ProveCarry(bridge.CarryLookups{}).Questions(); len(complete) != 2 {
				t.Fatalf("fixture complete questions=%+v; want two uncached questions", complete)
			}
			book := newQuestionBook()
			r := &Rule{books: map[string]*questionBook{repository: book}}
			if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := r.Close(); err != nil {
					t.Error(err)
				}
			})
			reader := r.readers[repository]
			if err := reader.executor.Close(); err != nil {
				t.Fatal(err)
			}
			evaluation, _ := r.judge(in, at, false)
			if err := r.ObservationErr(); err != nil {
				t.Fatalf("an unread or giving-way snapshot asked closed Git: %v", err)
			}
			if book.steps != 1 || book.unplanned != row.unplanned || book.asked != 0 || book.carryAsked != 0 || len(reader.conflicts) != 0 {
				t.Fatalf("snapshot counted or answered Git questions: book=%+v, answers=%+v", book, reader.conflicts)
			}
			verdicts := 0
			for _, h := range evaluation.Heads {
				for _, v := range h.PullRequests {
					verdicts++
					want := row.kind
					if v.Number == 1 {
						want = bridge.Queued
					}
					if v.Kind != want {
						t.Fatalf("#%d kind=%s; want %s", v.Number, bridge.Name(v.Kind), bridge.Name(want))
					}
				}
			}
			if verdicts != 3 {
				t.Fatalf("judged %d pull requests; want the queued and two unread subjects", verdicts)
			}
		})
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
		map[int]enteredHead{10: {head: protected, at: entered}}, at, nil)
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
	queued, notJudged := got.OtherVerdictCounts[bridge.Name(bridge.Queued)] > 0, false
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
							p.Unread = nil
							p.Approvals = []bridge.Approval{{Reviewer: "recorded-reviewer", Commit: base}}
						}
					}
					_, _ = r.judge(in, at, false)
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
	if r.scratchParent != "" || len(r.readers) != 0 {
		t.Fatalf("partial failure kept owned resources: %+v", r)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("Close removed source: %v", err)
	}
}

// All nonqueued pulls in this fixture already have unread reviews and state. Compare the
// snapshot's missing fields, Unread and read moment as well as the entry verdicts: another
// NotJudged verdict alone would not demonstrate that a gap has only its specified effect.
func TestRecordedWindowGapKindsAffectOnlyNamedFacts(t *testing.T) {
	t.Parallel()
	at, entered := moment(t, "11:15:00"), moment(t, "11:10:00")
	type observation struct {
		in          bridge.SnapshotInput
		missing     map[int][]string
		repoMissing []string
		rows        []sim.EntryVerdict
	}
	observe := func(gap *window.UnreadableInput) observation {
		t.Helper()
		w := fixture(t, "merge-window")
		w.Repositories[repository].BaseCommits[0].Branch = "main"
		if gap != nil {
			w.Unreadable = []window.UnreadableInput{*gap}
		}
		r := recordedRule(t)
		if err := r.ObserveWindow(&w); err != nil {
			t.Fatal(err)
		}
		q := sim.Queue{
			Repo: repository, Entries: []sim.QueueEntry{{PullRequest: 10, Entered: entered}},
			Waiting: []sim.QueueEntry{{PullRequest: 20}},
		}
		pulls := []sim.QueuePull{{Number: 10, Head: "h0000001"}, {Number: 20, Head: "h0000004"}}
		in, missing := r.snapshot(q, pulls, map[int]enteredHead{10: {head: "h0000001", at: entered}}, at, nil)
		evaluation, _ := r.judge(in, at, false)
		r.record(q, pulls, evaluation, missing, at)
		if err := r.ObservationErr(); err != nil {
			t.Fatal(err)
		}
		view, err := r.feeds[repository].Select(repository, at, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		repoMissing := []string{"repository_read_times"}
		for _, field := range view.Missing {
			repoMissing = append(repoMissing, field.Field)
		}
		return observation{in: in, missing: missing, repoMissing: repoMissing, rows: r.EntryVerdicts()}
	}
	baseline := observe(nil)
	if baseline.in.ReadAt == nil || len(baseline.rows) != 1 || baseline.rows[0].Kind != bridge.Name(bridge.NotJudged) {
		t.Fatalf("unexpected baseline: %+v", baseline)
	}
	for _, fields := range baseline.missing {
		if !slices.Contains(fields, "repository_read_times") {
			t.Fatalf("baseline omits complete-read times: %v", baseline.missing)
		}
	}
	type gapCase struct {
		name, kind, subject, reason string
		owner                       string
		pullRead, timeline, unread  bool
		dropped                     bool
		extra                       string
	}
	cases := []gapCase{
		{name: "pull-request", kind: "pull-request", subject: repository + "#20", pullRead: true},
		{name: "timeline", kind: "timeline", subject: repository + "#20", timeline: true},
		{name: "git head", kind: "git", subject: repository + "#20@h0000004"},
		{name: "git base paths", kind: "git", subject: repository},
		{name: "git-pair", kind: "git-pair", subject: repository + "#10+#20"},
		{name: "commits", kind: "commits", subject: repository + ":main"},
		{name: "commit-pulls", kind: "commit-pulls", subject: repository + ":b0000001"},
		{name: "branch-rules", kind: "branch-rules", subject: repository + ":main"},
		{name: "ruleset", kind: "ruleset", subject: repository + ":7"},
		{name: "ruleset-history", kind: "ruleset-history", subject: repository + ":main"},
		{name: "base-branch", kind: "base-branch", subject: repository},
		{name: "repository unread", kind: "repository", subject: repository, unread: true},
		{name: "repository renamed", kind: "repository", subject: repository, reason: "renamed"},
		{name: "repository unrecorded", kind: "repository", subject: "acme/missing", dropped: true},
		{name: "repository nonexact", kind: "repository", subject: repository + ":main"},
		{name: "repository empty", kind: "repository"},
		{name: "ancestor", kind: "ancestor", subject: "ACME-0"},
		{name: "gate-history", kind: "gate-history", subject: "ACME-1"},
		// An owner's unread audit log, for want of the admin grant or of one family, names the
		// owner; the builder scopes it to that owner's recorded facts, so no repository is unread.
		{name: "audit of another owner", kind: "audit", owner: "sjawhar", reason: "no-admin-grant"},
		{name: "audit of the owner", kind: "audit", owner: "acme", reason: "no-admin-grant"},
		{name: "audit family", kind: "audit", owner: "acme", subject: "team", reason: "http-403"},
		{name: "unknown kind", kind: "new-gap-kind", subject: repository, unread: true, extra: "unreadable_kind:new-gap-kind"},
	}
	for _, kind := range []string{"boot", "pause", "hold", "linger", "entry", "move", "turn", "slot", "future-kind"} {
		cases = append(cases, gapCase{name: "unplaced-" + kind, kind: "unplaced-" + kind})
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			got := observe(&window.UnreadableInput{Kind: row.kind, Subject: row.subject, Reason: row.reason, Owner: row.owner})
			if (got.in.ReadAt == nil) != row.unread || got.in.QueueReadAt == nil || !got.in.QueueReadAt.Equal(at) {
				t.Fatalf("read clocks: %+v; repository unread=%t", got.in, row.unread)
			}
			if got.in.ReadAt != nil && !got.in.ReadAt.Equal(at) {
				t.Fatalf("repository read moved from entry: %v", got.in.ReadAt)
			}
			if got.in.BaseSHA != baseline.in.BaseSHA || got.in.DefaultBranch != baseline.in.DefaultBranch {
				t.Fatalf("a gap changed unrelated repository facts: %+v", got.in)
			}
			for i, p := range got.in.PullRequests {
				want := baseline.in.PullRequests[i]
				fields := slices.Clone(baseline.missing[p.Number])
				if p.Number == 20 && row.pullRead {
					fields = slices.Clone(baseline.repoMissing)
				}
				if !row.dropped {
					fields = append(fields, "unreadable_inputs")
				}
				if row.extra != "" {
					fields = append(fields, row.extra)
				}
				if p.Number == 20 && (row.pullRead || row.timeline) {
					want.FactsHead, want.BaseRef = "", ""
					fields = append(fields, "head_sha", "open", "queue_head_sha")
					if row.pullRead {
						want.IssueKey, want.CheckedAt = "", nil
						fields = append(fields, "base_branch", "issue_attribution_and_rank")
					}
				}
				slices.Sort(fields)
				fields = slices.Compact(fields)
				if !reflect.DeepEqual(p, want) || !slices.Equal(got.missing[p.Number], fields) {
					t.Fatalf("#%d facts=%+v, missing=%v; want %+v, missing=%v", p.Number, p, got.missing[p.Number], want, fields)
				}
			}
			if row.pullRead {
				if _, held := got.in.Issues["ACME-2"]; held {
					t.Fatal("an unread pull kept its issue facts")
				}
			} else if !reflect.DeepEqual(got.in.Issues, baseline.in.Issues) {
				t.Fatalf("unrelated issue facts changed: %+v", got.in.Issues)
			}
			if len(got.rows) != 1 || got.rows[0].Entry != 20 || got.rows[0].PullRequest != 20 || got.rows[0].Kind != bridge.Name(bridge.NotJudged) {
				t.Fatalf("entry verdicts=%+v", got.rows)
			}
			if row.unread {
				if !slices.Equal(got.rows[0].Unread, []string{"GitHub not read yet"}) {
					t.Fatalf("repository unread reason=%v", got.rows[0].Unread)
				}
			} else if row.pullRead || row.timeline {
				// The gap names the entering pull request itself, so its own verdict may change; it
				// stays Not judged, and every other pull request is checked above.
				if len(got.rows[0].Unread) == 0 {
					t.Fatalf("a gap on the entering pull request left its verdict nothing unread: %+v", got.rows[0])
				}
			} else if !slices.Equal(got.rows[0].Unread, baseline.rows[0].Unread) {
				t.Fatalf("unrelated entry unread reasons changed: %v; want %v", got.rows[0].Unread, baseline.rows[0].Unread)
			}
			if !slices.Equal(got.rows[0].Missing, got.missing[20]) {
				t.Fatalf("entry row omits snapshot missing facts: %+v", got.rows[0])
			}
			if v := evaluated(t, got.in, at)[10]; v.Kind != bridge.Queued {
				t.Fatalf("unaffected queued pull=%+v", v)
			}
		})
	}
}

func TestRecordedWindowKeepsOwnRowsAndCountsEveryOtherVerdict(t *testing.T) {
	t.Parallel()
	at := moment(t, "11:15:00")
	unread := []string{"the reviews of #20"}
	missing := map[int][]string{20: {"repository_read_times", "reviewer_permission"}}
	evaluation := bridge.Evaluation{Heads: []bridge.HeadVerdict{
		{Head: "h1", PullRequests: []bridge.PullRequestVerdict{{Number: 10, Kind: bridge.Queued, Line: "queued"}}},
		{Head: "h2", PullRequests: []bridge.PullRequestVerdict{{Number: 20, Kind: bridge.NotJudged, Unread: unread, Line: "not judged"}}},
	}}
	r := &Rule{others: map[string]int{}}
	r.record(sim.Queue{Repo: repository, Waiting: []sim.QueueEntry{{PullRequest: 20}, {PullRequest: 30}}},
		[]sim.QueuePull{{Number: 20, Head: "h2"}, {Number: 30, Head: "h3"}}, evaluation, missing, at)
	want := []sim.EntryVerdict{
		{Repo: repository, At: at.Format(time.RFC3339Nano), Entry: 20, PullRequest: 20, Head: "h2",
			Kind: "not-judged", Unread: []string{"the reviews of #20"}, Missing: []string{"repository_read_times", "reviewer_permission"},
			Line: "not judged", ApprovalMode: "review"},
		{Repo: repository, At: at.Format(time.RFC3339Nano), Entry: 30, PullRequest: 30, Head: "h3",
			Kind: noVerdict, Missing: []string{"repository_read_times"},
			Line: "the entering pull request is in no verdict of the snapshot", ApprovalMode: "review"},
	}
	if !reflect.DeepEqual(r.EntryVerdicts(), want) || !reflect.DeepEqual(r.OtherVerdictCounts(), map[string]int{"queued": 2, "not-judged": 1}) {
		t.Fatalf("rows=%+v, other counts=%v", r.EntryVerdicts(), r.OtherVerdictCounts())
	}
	unread[0], missing[20][0] = "changed", "changed"
	if !reflect.DeepEqual(r.EntryVerdicts(), want) {
		t.Fatal("own rows borrow evaluation or missing-field storage")
	}
}

func TestRecordedWindowEntryVerdictBoundRefusesRun(t *testing.T) {
	t.Parallel()
	for _, seeds := range []bool{false, true} {
		var r *Rule
		opts := sim.Options{
			Rules: hookRegistry(t, func() sim.MergeRule {
				rule := recordedRule(t)
				rule.verdicts = make([]sim.EntryVerdict, sim.MaxEntryVerdicts-1)
				if !seeds {
					r = rule
				}
				return rule
			}),
			Admission: "main", Merge: "hook", Priority: "priority-first", Seeds: []uint64{1, 7},
		}
		var err error
		if seeds {
			_, err = sim.RunSeeds(fixture(t, "merge-window"), opts)
		} else {
			_, err = sim.Run(fixture(t, "merge-window"), opts)
			if len(r.verdicts) != sim.MaxEntryVerdicts {
				t.Fatalf("retained %d rows; want exactly the bound", len(r.verdicts))
			}
		}
		for _, text := range []string{"sim: observe merge rule:", "50000", repository, "2001-03-05T"} {
			if err == nil || !strings.Contains(err.Error(), text) {
				t.Fatalf("bound refusal=%v; want %q", err, text)
			}
		}
	}
}

// Check mode supplies a judged control for the Git-answer gate; recorded snapshots themselves
// retain unread reviewer permissions. Each row still obtains its gap classification from a
// small recorded window, and reports the resulting entering pull's own verdict through Rule.
func TestRecordedWindowGitGapsWithholdCoveredConflictAnswers(t *testing.T) {
	t.Parallel()
	source, _, _, _, _ := capturedRepo(t)
	at := moment(t, "11:15:00")
	in := input(at)
	in.RequiredChecks = []string{"approval"}
	in.ApprovalCheck = bridge.ApprovalCheck{Name: "approval", AppID: 7}
	in.Queue[0].Number = 10
	for i := range in.PullRequests {
		p := &in.PullRequests[i]
		p.Number = (i + 1) * 10
		p.Unread = nil
		p.ChecksHead = p.Head
	}
	bottom, top := &in.PullRequests[1], &in.PullRequests[2]
	bottom.Stack = &bridge.StackPlace{Number: 9, Trunk: "main"}
	top.BaseRef, top.Stack = bottom.HeadRef, bottom.Stack
	top.ApprovalCheck = &bridge.ApprovalCheckRun{
		Head: top.Head, AppID: 7, ID: 1, Conclusion: "success", CompletedAt: at.Add(-time.Minute),
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	proved := prepared.ProveCarry(bridge.CarryLookups{})
	questions := proved.Questions()
	if !slices.Equal(questions, []bridge.Question{{Head: "h2", Protected: "h1"}, {Below: "h2", Head: "h3", Protected: "h1"}}) {
		t.Fatalf("stacked fixture questions=%+v", questions)
	}
	all := bridge.Answers{}
	for _, q := range questions {
		all[bridge.ConflictKeyOf(in.BaseSHA, q)] = bridge.Answer{Question: q, Verdict: bridge.VerdictClean}
	}
	cases := []struct {
		name, kind, subject string
		covered             []bool
	}{
		{name: "no gap", covered: []bool{false, false}},
		{name: "git Below", kind: "git", subject: repository + "#20@h2", covered: []bool{true, true}},
		{name: "git Head", kind: "git", subject: repository + "#30@h3", covered: []bool{false, true}},
		{name: "git Protected", kind: "git", subject: repository + "#10@h1", covered: []bool{true, true}},
		{name: "git unrelated commit", kind: "git", subject: repository + "#30@old-head", covered: []bool{false, false}},
		{name: "git base path", kind: "git", subject: repository, covered: []bool{false, false}},
		{name: "git-pair", kind: "git-pair", subject: repository + "#20+#30", covered: []bool{false, true}},
		{name: "git-pair reversed", kind: "git-pair", subject: repository + "#30+#20", covered: []bool{false, true}},
		{name: "git-pair Protected is not Below", kind: "git-pair", subject: repository + "#10+#30", covered: []bool{false, false}},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			w := fixture(t, "merge-window")
			if row.kind != "" {
				w.Unreadable = []window.UnreadableInput{{Kind: row.kind, Subject: row.subject, Reason: "not recorded"}}
			}
			r := recordedRule(t)
			if err := r.ObserveWindow(&w); err != nil {
				t.Fatal(err)
			}
			if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := r.Close(); err != nil {
					t.Error(err)
				}
			})
			reader := r.readers[repository]
			if err := reader.executor.Close(); err != nil {
				t.Fatal(err)
			}
			for key, answer := range all {
				reader.conflicts[key] = answer
			}
			known := bridge.Answers{}
			for i, q := range questions {
				if !row.covered[i] {
					key := bridge.ConflictKeyOf(in.BaseSHA, q)
					known[key] = all[key]
				}
			}
			want := proved.Judge(known)
			got, _ := r.judge(in, at, false)
			if r.ObservationErr() != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("covered memoized answers reached the judge: err=%v\ngot=%+v\nwant=%+v", r.ObservationErr(), got, want)
			}
			// Missing covered answers must not be sent to the closed executor either.
			for i, q := range questions {
				if row.covered[i] {
					delete(reader.conflicts, bridge.ConflictKeyOf(in.BaseSHA, q))
				}
			}
			got, _ = r.judge(in, at, false)
			if r.ObservationErr() != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("a covered question consulted Git: %v", r.ObservationErr())
			}
			r.record(sim.Queue{Repo: repository, Waiting: []sim.QueueEntry{{PullRequest: 30}}}, nil, got,
				map[int][]string{30: {"repository_read_times"}}, at)
			v := r.EntryVerdicts()[0]
			if v.Entry != 30 || v.PullRequest != 30 {
				t.Fatalf("wrong own row: %+v", v)
			}
			if row.covered[0] || row.covered[1] {
				if v.Kind != bridge.Name(bridge.NotJudged) || len(v.Unread) == 0 {
					t.Fatalf("covered conflict did not stay unread: %+v", v)
				}
			} else if v.Kind != bridge.Name(bridge.Free) {
				t.Fatalf("unaffected entry stopped being judged free: %+v", v)
			}
			for _, head := range got.Heads {
				for _, verdict := range head.PullRequests {
					if verdict.Number == 10 && verdict.Kind != bridge.Queued {
						t.Fatalf("unaffected queue verdict=%+v", verdict)
					}
				}
			}
		})
	}
}

func TestRecordedWindowGitGapWithholdsCoveredCarryAnswers(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	at := moment(t, "11:15:00")
	in := input(at)
	in.BaseSHA, in.Queue[0].Head = base, protected
	for i, head := range []string{protected, conflicting, clean} {
		p := &in.PullRequests[i]
		p.Head, p.FactsHead, p.ChecksHead = head, head, head
		if i == 0 {
			p.QueueHead = head
		} else {
			p.Unread = nil
			p.Approvals = []bridge.Approval{{Reviewer: "recorded-reviewer", Commit: base}}
		}
	}
	prepared, err := bridge.Prepare(in, 0, at)
	if err != nil {
		t.Fatal(err)
	}
	planned := prepared.CarryQuestions()
	if len(planned) == 0 {
		t.Fatal("fixture planned no carry")
	}
	for _, gapHead := range []string{"", conflicting, base} {
		t.Run(gapHead, func(t *testing.T) {
			w := gitWindow(t, base, protected, conflicting, clean)
			if gapHead != "" {
				w.Unreadable = []window.UnreadableInput{{Kind: "git", Subject: repository + "#20@" + gapHead}}
			}
			r := recordedRule(t)
			if err := r.ObserveWindow(&w); err != nil {
				t.Fatal(err)
			}
			if err := r.ConfigureGitDirs(map[string]string{repository: source}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := r.Close(); err != nil {
					t.Error(err)
				}
			})
			reader := r.readers[repository]
			if err := reader.executor.Close(); err != nil {
				t.Fatal(err)
			}
			for _, q := range planned {
				if q.Pair.From != gapHead && q.Pair.To != gapHead {
					reader.carry[q] = bridge.ForwardMergeAnswer{Pair: q.Pair, ForwardMergeOnly: true, ConflictMerges: []string{}}
				}
			}
			lookups := bridge.CarryLookups{Answer: func(base string, pair bridge.ForwardMergePair) (bridge.ForwardMergeAnswer, bool) {
				answer, held := reader.carry[bridge.CarryQuestion{Base: base, Pair: pair}]
				return answer, held
			}}
			proved := prepared.ProveCarry(lookups)
			known := bridge.Answers{}
			for _, q := range proved.Questions() {
				if q.Below != gapHead && q.Head != gapHead && q.Protected != gapHead || gapHead == "" {
					known[bridge.ConflictKeyOf(in.BaseSHA, q)] = bridge.Answer{Question: q, Verdict: bridge.VerdictClean}
				}
			}
			for key, answer := range known {
				reader.conflicts[key] = answer
			}
			want := proved.Judge(known)
			// The complete planner supplies the semantic baseline. Strict planning may
			// leave secondary facts unread, so rendered explanations need not match.
			assertVerdicts := func(stage string, got bridge.Evaluation) {
				t.Helper()
				if err := r.ObservationErr(); err != nil {
					t.Fatalf("%s: covered carry consulted Git: %v", stage, err)
				}
				if len(got.Heads) != len(want.Heads) {
					t.Fatalf("%s: heads=%+v; want %+v", stage, got.Heads, want.Heads)
				}
				for i, head := range got.Heads {
					wantHead := want.Heads[i]
					if head.Head != wantHead.Head || head.Conclusion != wantHead.Conclusion || head.Kept != wantHead.Kept ||
						!reflect.DeepEqual(head.Rank, wantHead.Rank) {
						t.Fatalf("%s: head verdict=%+v; want semantics of %+v", stage, head, wantHead)
					}
					if len(head.PullRequests) != len(wantHead.PullRequests) {
						t.Fatalf("%s: head %s pull requests=%+v; want %+v", stage, head.Head, head.PullRequests, wantHead.PullRequests)
					}
					coveredCarry := gapHead != "" && slices.ContainsFunc(planned, func(q bridge.CarryQuestion) bool {
						return q.Pair.To == head.Head && (q.Pair.From == gapHead || q.Pair.To == gapHead)
					})
					for j, verdict := range head.PullRequests {
						wantVerdict := wantHead.PullRequests[j]
						if verdict.Number != wantVerdict.Number || verdict.Kind != wantVerdict.Kind ||
							!reflect.DeepEqual(verdict.Holders, wantVerdict.Holders) ||
							!reflect.DeepEqual(verdict.Wait, wantVerdict.Wait) || verdict.LowerLayer != wantVerdict.LowerLayer {
							t.Fatalf("%s: head %s verdict=%+v; want semantics of %+v", stage, head.Head, verdict, wantVerdict)
						}
						if coveredCarry && (verdict.Kind != bridge.NotJudged ||
							!slices.Contains(verdict.Unread, "the approval carry of #"+strconv.Itoa(verdict.Number))) {
							t.Fatalf("%s: covered carry became proven or lost its unread reason: %+v", stage, verdict)
						}
					}
				}
				if len(got.Admissions) != len(want.Admissions) {
					t.Fatalf("%s: admissions=%+v; want %+v", stage, got.Admissions, want.Admissions)
				}
				for i, admission := range got.Admissions {
					wantAdmission := want.Admissions[i]
					if admission.Number != wantAdmission.Number || admission.Head != wantAdmission.Head ||
						admission.Kind != wantAdmission.Kind || admission.Rank != wantAdmission.Rank ||
						admission.Readiness != wantAdmission.Readiness || !admission.Since.Equal(wantAdmission.Since) {
						t.Fatalf("%s: admission=%+v; want semantics of %+v", stage, admission, wantAdmission)
					}
				}
			}
			got, _ := r.judge(in, at, false)
			assertVerdicts("without covered carry memo", got)
			for _, q := range planned {
				if gapHead != "" && (q.Pair.From == gapHead || q.Pair.To == gapHead) {
					if _, held := reader.carry[q]; held {
						t.Fatalf("covered carry acquired an answer: %+v", q)
					}
				}
			}
			// Even an earlier memoized answer cannot fill a named carry gap.
			for _, q := range planned {
				reader.carry[q] = bridge.ForwardMergeAnswer{Pair: q.Pair, ForwardMergeOnly: true, ConflictMerges: []string{}}
			}
			got, _ = r.judge(in, at, false)
			assertVerdicts("with covered carry memo", got)
		})
	}
}

func TestRecordedWindowReposFilterOnlyObservations(t *testing.T) {
	t.Parallel()
	w := fixture(t, "merge-window")
	second := *w.Repositories[repository]
	second.PullRequests = slices.Clone(second.PullRequests)
	for i := range second.PullRequests {
		second.PullRequests[i].Issue, second.PullRequests[i].OtherProject = "", true
	}
	const other = "acme/repo-2"
	w.Repositories[other] = &second
	run := func(merge string) sim.Result {
		t.Helper()
		out, err := sim.Run(w, sim.Options{Admission: "main", Merge: merge, Priority: "priority-first", Seed: 1})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	all := run("recorded-window")
	summed := map[string]int{}
	for _, repo := range []string{repository, other} {
		only := run("recorded-window+repos=" + repo)
		var want []sim.EntryVerdict
		for _, v := range all.EntryVerdicts {
			if v.Repo == repo {
				want = append(want, v)
			}
		}
		if len(want) == 0 || !reflect.DeepEqual(only.EntryVerdicts, want) {
			t.Fatalf("%s rows=%+v; want %+v", repo, only.EntryVerdicts, want)
		}
		for kind, count := range only.OtherVerdictCounts {
			summed[kind] += count
		}
		ownReports := slices.DeleteFunc(slices.Clone(all.Questions), func(q sim.QuestionReport) bool { return q.Repo != repo })
		if len(ownReports) != 1 || !reflect.DeepEqual(only.Questions, ownReports) {
			t.Fatalf("%s question reports=%+v; want %+v alone", repo, only.Questions, ownReports)
		}
		unchanged := all
		for _, result := range []*sim.Result{&only, &unchanged} {
			result.EntryVerdicts, result.EntryVerdictCounts, result.OtherVerdictCounts = nil, nil, nil
			result.EntryVerdictBound, result.Questions, result.RuleJudgement = 0, nil, nil
		}
		only.Rules[sim.Merge] = unchanged.Rules[sim.Merge]
		if !reflect.DeepEqual(only, unchanged) {
			t.Fatalf("repos=%s changed queue simulation", repo)
		}
	}
	if !reflect.DeepEqual(summed, all.OtherVerdictCounts) {
		t.Fatalf("unobserved repositories were counted: filtered sum=%v, full=%v", summed, all.OtherVerdictCounts)
	}
	both := run("recorded-window+repos=" + other + "," + repository + "+build=2")
	plain := run("github-queue+build=2")
	both.EntryVerdicts, both.EntryVerdictCounts, both.OtherVerdictCounts = nil, nil, nil
	both.EntryVerdictBound, both.Questions, both.RuleJudgement, both.Rules[sim.Merge] = 0, nil, nil, plain.Rules[sim.Merge]
	if !reflect.DeepEqual(both, plain) {
		t.Fatal("repos was forwarded to github-queue or changed its parameters")
	}
	for _, row := range []struct{ names, reason string }{
		{repository + "," + repository, "names " + repository + " twice"},
		{"acme/missing", "acme/missing is no repository the window records"},
		{repository + ",", "names an empty repository"},
	} {
		_, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded-window+repos=" + row.names, Priority: "priority-first"})
		if err == nil || !strings.Contains(err.Error(), row.reason) {
			t.Fatalf("repos=%s refusal=%v; want %s", row.names, err, row.reason)
		}
	}
}

// questionReport runs w under recorded-window with opts' sources of Git answers and files, and
// answers the run and its one repository's account of the Git questions it planned.
func questionReport(t *testing.T, w window.Window, opts sim.Options) (sim.Result, sim.QuestionReport) {
	t.Helper()
	opts.Admission, opts.Priority, opts.Seed = "main", "priority-first", 1
	if opts.Merge == "" {
		opts.Merge = "recorded-window"
	}
	result, err := sim.Run(w, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Questions) != 1 || result.Questions[0].Repo != repository {
		t.Fatalf("question reports=%+v; want one of %s", result.Questions, repository)
	}
	return result, result.Questions[0]
}

// answersOf asks a fresh canonical executor over source every question of questions, as the
// build Job that makes an answers file asks it.
func answersOf(t *testing.T, source string, questions bridge.QuestionFile) bridge.AnswerFile {
	t.Helper()
	executor, err := bridge.NewLocalExecutor(t.Context(), source, questions.Repo, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := executor.Close(); err != nil {
			t.Error(err)
		}
	}()
	answers := bridge.AnswerFile{Repo: questions.Repo, Method: bridge.MethodVersion}
	for _, base := range questions.Bases {
		for batch := range slices.Chunk(base.Questions, bridge.MaxBatchSize) {
			response, err := executor.Conflicts(t.Context(), base.Base, batch)
			if err != nil {
				t.Fatal(err)
			}
			for _, answer := range response.Answers {
				answers.Conflicts = append(answers.Conflicts, bridge.BaseAnswer{Base: base.Base, Answer: answer})
			}
		}
	}
	for _, carry := range questions.Carries {
		response, err := executor.ForwardMerges(t.Context(), carry.Base, []bridge.ForwardMergePair{{From: carry.From, To: carry.To}})
		if err != nil {
			t.Fatal(err)
		}
		for _, answer := range response.Answers {
			answers.Carries = append(answers.Carries, bridge.BaseCarryAnswer{Base: carry.Base, Answer: answer})
		}
	}
	return answers
}

// fullSHA reports whether s is 40 lowercase hex digits.
func fullSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

// The rule lists and counts each snapshot's Git questions whether or not it has a source of
// answers: with none, every listed question no gap covers is unanswered; a clone answers some
// and lists the same; and a git gap naming #20's head covers the questions that name it.
func TestRecordedWindowCountsItsQuestionsWithAndWithoutAClone(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	_, without := questionReport(t, gitWindow(t, base, protected, conflicting, clean), sim.Options{})
	_, with := questionReport(t, gitWindow(t, base, protected, conflicting, clean), sim.Options{GitDirs: map[string]string{repository: source}})
	gapped := gitWindow(t, base, protected, conflicting, clean)
	gapped.Unreadable = []window.UnreadableInput{{Kind: "git", Subject: repository + "#20@" + conflicting, Reason: "head-unreachable"}}
	_, covered := questionReport(t, gapped, sim.Options{})
	if without.Steps == 0 || without.Asked == 0 || without.Distinct == 0 || without.Distinct > without.Asked ||
		without.MaxPerStep == 0 || without.MaxPerStep > without.Asked || without.DistinctCapped || without.CarryDistinctCapped {
		t.Fatalf("counts without a clone: %+v", without)
	}
	if without.Covered != 0 || without.Unanswered != without.Asked {
		t.Fatalf("with no source of Git answers every listed question is unanswered: %+v", without)
	}
	// No review is read, so no approval needs a carry, and the clone's answers change no question.
	if with.CarryAsked != 0 || with.Steps != without.Steps || with.Asked != without.Asked || with.Distinct != without.Distinct ||
		with.Unanswered >= with.Asked {
		t.Fatalf("counts with a clone: %+v; without: %+v", with, without)
	}
	if covered.Covered == 0 || covered.Asked != without.Asked || covered.Covered+covered.Unanswered != covered.Asked {
		t.Fatalf("counts under a git gap naming #20's head: %+v", covered)
	}
}

// Enumerating and counting the questions changes no verdict: a rule with no book lists and asks
// the same questions and keeps the same rows and counts.
func TestRecordedWindowQuestionAccountingChangesNoVerdict(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	for _, dirs := range []map[string]string{nil, {repository: source}} {
		w := gitWindow(t, base, protected, conflicting, clean)
		counted, report := questionReport(t, w, sim.Options{GitDirs: dirs})
		if report.Asked == 0 {
			t.Fatal("the fixture lists no question, so it proves nothing of their accounting")
		}
		r := recordedRule(t)
		rules := hookRegistry(t, func() sim.MergeRule {
			return &hookRule{MergeRule: r, configure: func(dirs map[string]string) error {
				r.books = nil
				return r.ConfigureGitDirs(dirs)
			}}
		})
		uncounted, err := sim.Run(w, sim.Options{Rules: rules, Admission: "main", Merge: "hook", Priority: "priority-first", Seed: 1, GitDirs: dirs})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.QuestionReports()) != 0 || !reflect.DeepEqual(counted.EntryVerdicts, uncounted.EntryVerdicts) ||
			!reflect.DeepEqual(counted.EntryVerdictCounts, uncounted.EntryVerdictCounts) ||
			!reflect.DeepEqual(counted.OtherVerdictCounts, uncounted.OtherVerdictCounts) {
			t.Fatalf("accounting changed the observations (clone %t):\ncounted: %+v\nuncounted: %+v", dirs != nil, counted, uncounted)
		}
	}
}

// A recorded repository's questions file holds each distinct question the run listed, and
// nothing but the repository's name and commit SHAs. The rule refuses, before any step, a path
// that exists, a path whose directory is missing or no directory, a repository it does not
// observe, and the simulator a rule that records none.
func TestRecordedWindowWritesItsDistinctQuestionsAsCommitsOnly(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	w := gitWindow(t, base, protected, conflicting, clean)
	dir := t.TempDir()
	path := filepath.Join(dir, "questions.json")
	_, report := questionReport(t, w, sim.Options{GitDirs: map[string]string{repository: source}, QuestionsOut: map[string]string{repository: path}})
	recorded, err := bridge.ReadQuestionFile(path)
	if err != nil {
		t.Fatal(err)
	}
	listed := 0
	for _, base := range recorded.Bases {
		listed += len(base.Questions)
	}
	if recorded.Repo != repository || listed == 0 || listed != report.Distinct || len(recorded.Carries) != report.CarryDistinct {
		t.Fatalf("questions file %+v holds %d questions; the run counted %+v", recorded, listed, report)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	keys := []string{".Repo", ".Bases", ".Bases[].Base", ".Bases[].Questions", ".Bases[].Questions[].below",
		".Bases[].Questions[].head", ".Bases[].Questions[].protected", ".Carries", ".Carries[].Base", ".Carries[].From", ".Carries[].To"}
	var walk func(at string, v any)
	walk = func(at string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, value := range v {
				if !slices.Contains(keys, at+"."+key) {
					t.Errorf("the questions file holds the key %s.%s", at, key)
				}
				walk(at+"."+key, value)
			}
		case []any:
			for _, value := range v {
				walk(at+"[]", value)
			}
		case string:
			if !fullSHA(v) && !(v == "" && at == ".Bases[].Questions[].below") && !(v == repository && at == ".Repo") {
				t.Errorf("the questions file holds %q at %s", v, at)
			}
		default:
			t.Errorf("the questions file holds %v at %s", v, at)
		}
	}
	walk("", parsed)
	for _, row := range []struct {
		merge, repo, path, says string
	}{
		{"recorded-window", repository, path, "exists already"},
		{"recorded-window", repository, filepath.Join(dir, "missing", "questions.json"), "has no directory to be written in"},
		{"recorded-window", repository, filepath.Join(path, "questions.json"), path + " is no directory"},
		{"recorded-window", "acme/missing", filepath.Join(dir, "missing.json"), "observes no repository acme/missing"},
		{"github-queue", repository, filepath.Join(dir, "github.json"), "records no Git questions"},
	} {
		_, err := sim.Run(w, sim.Options{Admission: "main", Merge: row.merge, Priority: "priority-first", Seed: 1,
			QuestionsOut: map[string]string{row.repo: row.path}})
		if err == nil || !strings.Contains(err.Error(), row.says) {
			t.Fatalf("--questions-out %s=%s under %s: %v; want a refusal saying %q", row.repo, row.path, row.merge, err, row.says)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("the refused runs wrote %d files, %v; want the first file alone", len(entries), err)
	}
	r := recordedRule(t)
	if err := r.ObserveWindow(&w); err != nil {
		t.Fatal(err)
	}
	if err := r.RecordQuestions(map[string]string{repository: filepath.Join(dir, "missing", "unit.json")}); err == nil ||
		!strings.Contains(err.Error(), "has no directory to be written in") {
		t.Fatalf("a questions file in a missing directory was taken before any step: %v", err)
	}
	if _, held := r.Questions(repository); held {
		t.Fatal("the rule records the questions of a path it refused")
	}
	if err := r.RecordQuestions(map[string]string{repository: filepath.Join(dir, "unit.json")}); err != nil {
		t.Fatal(err)
	}
	if file, held := r.Questions(repository); !held || file.Repo != repository || len(file.Bases) != 0 {
		t.Fatalf("recorded questions before any step: %+v, %t", file, held)
	}
	if _, held := r.Questions("acme/missing"); held {
		t.Fatal("the rule records questions of a repository it was not asked to")
	}
}

// An answers file the canonical executor made of the run's own questions stands in for the
// clone: the rows, counts and question reports are the clone run's. A question the file lacks
// stays unanswered, and a repository given both a clone and an answers file is refused.
func TestRecordedWindowReadsAnAnswersFileInPlaceOfItsClone(t *testing.T) {
	t.Parallel()
	source, base, protected, conflicting, clean := capturedRepo(t)
	w := gitWindow(t, base, protected, conflicting, clean)
	dir := t.TempDir()
	questionsPath := filepath.Join(dir, "questions.json")
	cloned, clonedReport := questionReport(t, w, sim.Options{GitDirs: map[string]string{repository: source},
		QuestionsOut: map[string]string{repository: questionsPath}})
	questions, err := bridge.ReadQuestionFile(questionsPath)
	if err != nil {
		t.Fatal(err)
	}
	answers := answersOf(t, source, questions)
	complete := filepath.Join(dir, "answers.json")
	if err := bridge.WriteAnswerFile(complete, answers); err != nil {
		t.Fatal(err)
	}
	read, readReport := questionReport(t, w, sim.Options{Answers: map[string]string{repository: complete}})
	if !reflect.DeepEqual(read.EntryVerdicts, cloned.EntryVerdicts) || !reflect.DeepEqual(read.OtherVerdictCounts, cloned.OtherVerdictCounts) ||
		!reflect.DeepEqual(readReport, clonedReport) {
		t.Fatalf("the answers file did not stand in for the clone:\nanswers: %+v\nclone: %+v", read, cloned)
	}
	dropped := slices.IndexFunc(answers.Conflicts, func(a bridge.BaseAnswer) bool { return a.Answer.Verdict != bridge.VerdictError })
	if dropped < 0 {
		t.Fatal("the executor answered no question, so no dropped answer can stay unanswered")
	}
	partial := answers
	partial.Conflicts = slices.Delete(slices.Clone(answers.Conflicts), dropped, dropped+1)
	partialPath := filepath.Join(dir, "partial.json")
	if err := bridge.WriteAnswerFile(partialPath, partial); err != nil {
		t.Fatal(err)
	}
	if _, partialReport := questionReport(t, w, sim.Options{Answers: map[string]string{repository: partialPath}}); partialReport.Unanswered <= clonedReport.Unanswered {
		t.Fatalf("a question the answers file lacks was answered: %+v; clone: %+v", partialReport, clonedReport)
	}
	_, err = sim.Run(w, sim.Options{Admission: "main", Merge: "recorded-window", Priority: "priority-first", Seed: 1,
		GitDirs: map[string]string{repository: source}, Answers: map[string]string{repository: complete}})
	if err == nil || !strings.Contains(err.Error(), "both a captured clone and an answers file") {
		t.Fatalf("a clone and an answers file for one repository were taken: %v", err)
	}
	r := recordedRule(t)
	if err := r.LoadAnswers(repository, answers); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadAnswers(repository, answers); err == nil || !strings.Contains(err.Error(), "a source of Git answers already") {
		t.Fatalf("a second source of answers was taken: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("closing an answers file's reader, which has no executor: %v", err)
	}
}

// Not parallel: it lowers the package's bounds, which every other test reads. A distinct count
// past its bound stops and says so; recording past either bound fails the run and writes no file.
func TestRecordedWindowQuestionBoundsAreNeverSilent(t *testing.T) {
	defer func(distinct, record int) { distinctBound, recordBound = distinct, record }(distinctBound, recordBound)
	commit := func(d byte) string { return strings.Repeat(string(d), 40) }
	w := gitWindow(t, commit('b'), commit('1'), commit('2'), commit('3'))
	distinctBound = 1
	_, capped := questionReport(t, w, sim.Options{})
	if capped.Distinct != 1 || !capped.DistinctCapped || capped.Asked < 2 {
		t.Fatalf("a count past its bound: %+v; want 1 distinct, capped", capped)
	}
	path := filepath.Join(t.TempDir(), "questions.json")
	for _, row := range []struct {
		distinct, record int
		says             string
	}{
		{1, recordedQuestionBound, "the distinct questions of " + repository + " passed the 1 keys a count holds"},
		{distinctQuestionBound, 1, "recorded-window keeps at most 1 distinct conflict questions of " + repository},
	} {
		distinctBound, recordBound = row.distinct, row.record
		_, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded-window", Priority: "priority-first", Seed: 1,
			QuestionsOut: map[string]string{repository: path}})
		if err == nil || !strings.Contains(err.Error(), "sim: observe merge rule: ") || !strings.Contains(err.Error(), row.says) {
			t.Fatalf("recording past a bound: %v; want the run to fail saying %q", err, row.says)
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a run that failed wrote its questions file: %v", err)
		}
	}
}
