package blockers

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

var mergedAt = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func mergedPull(number int) record.BlockerPullRequest {
	return record.BlockerPullRequest{Repo: "other/repo", Number: number, State: record.PullRequestMerged,
		Base: "trunk", DefaultBranch: "trunk", MergedAt: mergedAt}
}

func readMerge(pulls ...record.BlockerPullRequest) *record.BlockerMerge {
	return &record.BlockerMerge{Issue: "OTHER-9", ReadAt: mergedAt.Add(time.Hour), Known: true, HistoryKnown: true, PullRequests: pulls}
}

// A blocker that is not done stops holding the issue that waits on it once its recorded work has
// merged: no pull request recorded on it is open, and one of them merged into the default branch
// of its repository after the blocker was last reopened from done. Every fact the daemon could
// not read holds the wait, and a merge elsewhere, or a close with no merge, ends none.
func TestABlockerHoldsUntilItIsDoneOrItsWorkMerged(t *testing.T) {
	open := mergedPull(2)
	open.State, open.MergedAt = record.PullRequestOpen, time.Time{}
	closed := open
	closed.State = record.PullRequestClosed
	unread := open
	unread.State = ""
	elsewhere := mergedPull(3)
	elsewhere.Base = "legion/OTHER-4"
	noDefault := mergedPull(4)
	noDefault.DefaultBranch = ""
	noTime := mergedPull(5)
	noTime.MergedAt = time.Time{}
	reopened := func(at time.Time, pulls ...record.BlockerPullRequest) *record.BlockerMerge {
		merge := readMerge(pulls...)
		merge.ReopenedAt = at
		return merge
	}
	unknown := readMerge(mergedPull(1))
	unknown.Known = false
	noHistory := readMerge(mergedPull(1))
	noHistory.HistoryKnown = false
	for _, tc := range []struct {
		name   string
		status string
		merge  *record.BlockerMerge
		held   bool
	}{
		{name: "a blocker in verifying whose one pull request merged into the default branch", status: "verifying", merge: readMerge(mergedPull(1))},
		{name: "a merged pull request beside an open one", status: "verifying", merge: readMerge(mergedPull(1), open), held: true},
		{name: "a merge into another issue's branch alone", status: "verifying", merge: readMerge(elsewhere), held: true},
		{name: "a merge into another issue's branch beside one into the default branch", status: "verifying", merge: readMerge(elsewhere, mergedPull(1))},
		{name: "a pull request closed with no merge alone", status: "verifying", merge: readMerge(closed), held: true},
		{name: "a pull request closed with no merge beside a merged one", status: "verifying", merge: readMerge(closed, mergedPull(1))},
		{name: "a pull request whose state GitHub did not answer beside a merged one", status: "verifying", merge: readMerge(mergedPull(1), unread), held: true},
		{name: "a merge into a repository whose default branch is unread", status: "verifying", merge: readMerge(noDefault), held: true},
		{name: "a merge whose time is unread", status: "verifying", merge: readMerge(noTime), held: true},
		{name: "a merge before the blocker was last reopened from done", status: "in_progress", merge: reopened(mergedAt.Add(time.Second), mergedPull(1)), held: true},
		{name: "a merge at the moment of the last reopen", status: "in_progress", merge: reopened(mergedAt, mergedPull(1))},
		{name: "a merge after the last reopen", status: "in_progress", merge: reopened(mergedAt.Add(-time.Hour), mergedPull(1))},
		{name: "a Dispatch that names no pull request of the issue", status: "verifying", merge: unknown, held: true},
		{name: "an event log the daemon could not read", status: "verifying", merge: noHistory, held: true},
		{name: "a blocker with no pull request", status: "verifying", merge: readMerge(), held: true},
		{name: "a blocker whose merge was never read", status: "verifying", held: true},
		{name: "a done blocker whose merge is unread", status: "done", merge: unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := map[string]Row{
				"LEGION-1": {Status: "todo", Blockers: []string{"OTHER-9"}},
				"OTHER-9":  {Status: tc.status, Merge: tc.merge},
			}
			want := []string{}
			if tc.held {
				want = []string{"OTHER-9"}
			}
			if got := Unfinished(rows, "LEGION-1"); !reflect.DeepEqual(got, want) {
				t.Fatalf("Unfinished = %#v, want %#v", got, want)
			}
			issue := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			var started []string
			if tc.held {
				started = []string{"OTHER-9"}
			}
			if got := waitsOf(rows, issue, record.LineFacts{}); !slices.Equal(got, started) {
				t.Fatalf("a started issue waits on %#v, want %#v: the same rule decides whether it gives back its slot", got, started)
			}
		})
	}
}

// Once a started issue has accepted a blocker's merge, that blocker's later pull request or
// reopen from done takes no slot from it: the acceptance is of the issue's generation, so a
// generation the issue starts again judges the blocker afresh, and an issue that never accepted
// it gives its slot back.
func TestAStartedIssueKeepsItsSlotAfterItsBlockerRegresses(t *testing.T) {
	regressed := readMerge(mergedPull(1), record.BlockerPullRequest{Repo: "other/repo", Number: 2, State: record.PullRequestOpen})
	for _, tc := range []struct {
		name       string
		accepted   map[string]uint64
		generation uint64
		want       []string
	}{
		{name: "accepted at this generation", accepted: map[string]uint64{"OTHER-9": 3}, generation: 3},
		{name: "accepted at an earlier generation", accepted: map[string]uint64{"OTHER-9": 2}, generation: 3, want: []string{"OTHER-9"}},
		{name: "never accepted", generation: 3, want: []string{"OTHER-9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := map[string]Row{
				"LEGION-1": {Status: "in_progress", Blockers: []string{"OTHER-9"}, Accepted: tc.accepted},
				"OTHER-9":  {Status: "in_progress", Merge: regressed},
			}
			issue := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: tc.generation, Status: "in_progress"}
			if got := waitsOf(rows, issue, record.LineFacts{}); !slices.Equal(got, tc.want) {
				t.Fatalf("the started issue waits on %#v, want %#v", got, tc.want)
			}
			if got := Unfinished(rows, "LEGION-1"); !reflect.DeepEqual(got, []string{"OTHER-9"}) {
				t.Fatalf("an issue judged before it starts waits on %#v, want the regressed blocker: each judgement applies the rule afresh", got)
			}
		})
	}
}

// acceptAsAdmissionDoes is the step admission's pass ends with: it judges the line over the
// project's records and accepts each merge a started issue stands past (AcceptMerges).
func acceptAsAdmissionDoes(t *testing.T, tx pgx.Tx, records record.Store, now time.Time) {
	t.Helper()
	ctx := context.Background()
	issues, err := records.LiveIssues(ctx, tx, testProject)
	if err != nil {
		t.Fatal(err)
	}
	slots, err := records.Slots(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
	if err != nil {
		t.Fatal(err)
	}
	own := record.OwnSlots(issues, slots)
	rows, facts, _, _, err := JudgeLine(ctx, tx, records, testProject, issues, own, facts, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := AcceptMerges(ctx, tx, records, rows, issues, own, facts, nil); err != nil {
		t.Fatal(err)
	}
}

// A started issue accepts its blocker's merge as admission judges it, so a later turn's read that
// shows a new pull request of the blocker takes no slot from it, while an issue that has not
// started judges the new read afresh. What the mirror wrote is what a reader that starts with no
// memory of its own reads back.
func TestAStartedIssueKeepsItsSlotAfterTheTurnsReadRegressesItsBlocker(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const started, waiting, blocker = "LEGION-1", "LEGION-2", "OTHER-9"
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	inTx(t, pool, func(tx pgx.Tx) {
		for _, key := range []string{started, waiting} {
			issue := record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Status: "todo", Phase: phase.Admitted, Generation: 2,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject, Seq: 1,
				Status: record.Carry("todo"), Blockers: record.Carry([]string{blocker})}); err != nil {
				t.Fatalf("mirror %s: %v", key, err)
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
			t.Fatalf("put the slot of %s: %v", started, err)
		}
		merged := *readMerge(mergedPull(1))
		merged.Issue, merged.ReadAt = blocker, now
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{
			Observed: []intake.IssueStatus{{Key: blocker, Project: "OTHER", Status: "verifying", Seq: 4}},
			Merges:   []record.BlockerMerge{merged},
		}); err != nil {
			t.Fatalf("apply the turn that read the merge: %v", err)
		}
		acceptAsAdmissionDoes(t, tx, records, now)
		regressed := merged
		regressed.ReadAt = now.Add(time.Hour)
		regressed.PullRequests = append(slices.Clone(merged.PullRequests),
			record.BlockerPullRequest{Repo: "other/repo", Number: 2, State: record.PullRequestOpen})
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{
			Observed: []intake.IssueStatus{{Key: blocker, Project: "OTHER", Status: "in_progress", Seq: 5}},
			Merges:   []record.BlockerMerge{regressed},
		}); err != nil {
			t.Fatalf("apply the turn that read a new pull request: %v", err)
		}
	})
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := Load(ctx, tx, record.NewStore(), testProject, []string{started, waiting})
		if err != nil {
			t.Fatalf("load the mirror: %v", err)
		}
		if got := rows[blocker].Merge; got == nil || len(got.PullRequests) != 2 || !got.ReadAt.Equal(now.Add(time.Hour)) {
			t.Fatalf("the stored merge of %s = %+v, want the second turn's read of two pull requests", blocker, got)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 2}, record.LineFacts{}); len(got) != 0 {
			t.Errorf("the started issue waits on %v, want nothing: it accepted %s's merge before the new pull request", got, blocker)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Errorf("the issue that has not started waits on %v, want %s again", got, blocker)
		}
		if got := rows[waiting].Accepted; len(got) != 0 {
			t.Errorf("the issue that has not started accepted %v, want nothing", got)
		}
	})
}

// A stored read is replaced only by a newer read, so a read the turn made before one already
// written changes nothing.
func TestAnOlderReadOfAMergeChangesNothing(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	newer := *readMerge(mergedPull(1))
	newer.ReadAt = now
	older := *readMerge()
	older.ReadAt = now.Add(-time.Minute)
	inTx(t, pool, func(tx pgx.Tx) {
		for _, merge := range []record.BlockerMerge{newer, older} {
			if err := records.PutBlockerMerge(ctx, tx, merge); err != nil {
				t.Fatalf("put the merge read at %s: %v", merge.ReadAt, err)
			}
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: newer.Issue, Project: "OTHER", Seq: 1, Status: record.Carry("verifying")}); err != nil {
			t.Fatalf("mirror %s: %v", newer.Issue, err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{newer.Issue})
		if err != nil {
			t.Fatalf("load the mirror: %v", err)
		}
		if got := rows[newer.Issue].Merge; got == nil || !reflect.DeepEqual(*got, newer) {
			t.Fatalf("the stored merge = %+v, want the newer read %+v", got, newer)
		}
	})
}

// seedMergeWaiter records key, a root of this project waiting in todo for a slot, and its mirror
// row naming blocker, whose own row shows status in another project.
func seedMergeWaiter(t *testing.T, tx pgx.Tx, records record.Store, key, blocker, status string) {
	t.Helper()
	ctx := context.Background()
	issue := record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Status: "todo", Phase: phase.Admitted, Generation: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
	if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject, Seq: 1,
		Status: record.Carry("todo"), Blockers: record.Carry([]string{blocker})}); err != nil {
		t.Fatalf("mirror %s: %v", key, err)
	}
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 1, Status: record.Carry(status)}); err != nil {
		t.Fatalf("mirror %s: %v", blocker, err)
	}
}

// A blocker whose work has merged holds nothing, yet the turn keeps reading it while the issue it
// held has not started: a new pull request or a reopen from done would hold that issue again, and
// only the turn's read shows either. The turn reads it with the merge the store holds, which the
// read keeps a merged pull request from. A blocker Dispatch shows done is read for nothing, and so
// is one whose only waiting issue has started.
func TestTheTurnReadsAMergedBlockerUntilTheIssueItHeldStarts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	stored := *readMerge(mergedPull(1))
	waitedOn := func(t *testing.T, seed func(pgx.Tx, record.Store)) ([]string, []record.BlockerMerge) {
		t.Helper()
		pool := migratedPool(t)
		records := record.NewStore()
		var keys []string
		var merges []record.BlockerMerge
		inTx(t, pool, func(tx pgx.Tx) {
			seed(tx, records)
			var err error
			if keys, _, merges, err = WaitedOn(ctx, tx, records, testProject, nil, now); err != nil {
				t.Fatalf("read what %s waits on: %v", testProject, err)
			}
		})
		return keys, merges
	}
	t.Run("an unmerged blocker", func(t *testing.T) {
		keys, merges := waitedOn(t, func(tx pgx.Tx, records record.Store) {
			seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "in_progress")
		})
		if !slices.Equal(keys, []string{"OTHER-9"}) || !reflect.DeepEqual(merges, []record.BlockerMerge{{Issue: "OTHER-9"}}) {
			t.Fatalf("keys %v and merges %+v, want OTHER-9 in both, with no stored read", keys, merges)
		}
	})
	t.Run("a merged blocker whose issue has not started", func(t *testing.T) {
		keys, merges := waitedOn(t, func(tx pgx.Tx, records record.Store) {
			seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
			if err := records.PutBlockerMerge(ctx, tx, stored); err != nil {
				t.Fatalf("put the merge read: %v", err)
			}
		})
		if !slices.Equal(keys, []string{"OTHER-9"}) || !reflect.DeepEqual(merges, []record.BlockerMerge{stored}) {
			t.Fatalf("keys %v and merges %+v, want OTHER-9 in both, with its stored read %+v", keys, merges, stored)
		}
	})
	t.Run("a done blocker", func(t *testing.T) {
		keys, merges := waitedOn(t, func(tx pgx.Tx, records record.Store) { seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "done") })
		if len(keys) != 0 || len(merges) != 0 {
			t.Fatalf("keys %v and merges %+v, want neither", keys, merges)
		}
	})
	t.Run("a merged blocker whose issue has started", func(t *testing.T) {
		keys, merges := waitedOn(t, func(tx pgx.Tx, records record.Store) {
			seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
			if err := records.PutBlockerMerge(ctx, tx, stored); err != nil {
				t.Fatalf("put the merge read: %v", err)
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: "LEGION-1", Index: 0, AdmittedAt: now}); err != nil {
				t.Fatalf("put the slot: %v", err)
			}
		})
		if len(keys) != 0 || len(merges) != 0 {
			t.Fatalf("keys %v and merges %+v, want neither", keys, merges)
		}
	})
}

// A decision is read for the issues that wait for a slot alone, and an issue a blocker holds is
// not one of them. So a merge that ends a wait leaves the stored decision behind the line, and the
// judgement says so, which is what has admission read a new one rather than order by the old.
func TestAMergeThatEndsAWaitLeavesTheRankDecisionBehind(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const free, held = "LEGION-1", "LEGION-2"
	issues := []record.Issue{
		{Key: free, Tree: free, Project: testProject, Status: "todo", Phase: phase.Admitted, HandedOver: true},
		{Key: held, Tree: held, Project: testProject, Status: "todo", Phase: phase.Admitted, HandedOver: true},
	}
	decision := record.RankDecision{Project: testProject, Setting: record.BoardRankAlone, ReadAt: now.Add(-time.Minute),
		Bands: []record.RankBand{{Band: "all", Starting: []string{held, free}}}, First: held, Waiting: []string{free},
		ReadSet: record.RankReadSet{Issues: map[string]int64{free: 1, held: 1}, Projects: map[string]int64{testProject: 1}}}
	judge := func(tx pgx.Tx) record.LineFacts {
		t.Helper()
		_, facts, _, _, err := JudgeLine(ctx, tx, records, testProject, issues, nil, record.LineFacts{}, nil, now)
		if err != nil {
			t.Fatalf("judge the line: %v", err)
		}
		return facts
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: free, Project: testProject, Seq: 1, Status: record.Carry("todo")}); err != nil {
			t.Fatal(err)
		}
		seedMergeWaiter(t, tx, records, held, "OTHER-9", "verifying")
		if err := records.PutRankState(ctx, tx, testProject, record.RankState{Decision: &decision}); err != nil {
			t.Fatal(err)
		}
		if facts := judge(tx); !facts.RankCurrent {
			t.Fatalf("the decision is not current (%q) before the merge, want it current", facts.RankReason)
		}
		merged := *readMerge(mergedPull(1))
		if err := records.PutBlockerMerge(ctx, tx, merged); err != nil {
			t.Fatal(err)
		}
		if facts := judge(tx); facts.RankCurrent || facts.RankReason != record.RankReasonWaitingChanged {
			t.Fatalf("after the merge the decision is current %t (%q), want it behind with %q", facts.RankCurrent, facts.RankReason, record.RankReasonWaitingChanged)
		}
	})
}

// knowTrack records what a read of blocker's Dispatch issue and event log found at seq: the issue in
// status, never reopened from done, and attributed no pull request the record does not hold.
func knowTrack(t *testing.T, tx pgx.Tx, records record.Store, blocker string, seq int64, status string) {
	t.Helper()
	if err := records.PutBlockerTrack(context.Background(), tx, record.BlockerTrack{Issue: blocker, Seq: seq, Status: status,
		HistoryKnown: true, AttributionKnown: true}); err != nil {
		t.Fatal(err)
	}
}

// A blocker the daemon records is judged from its own pull_requests rows, which GitHub's events
// keep, with no read: its merge into the issue's default branch ends the wait, an open pull request
// beside it holds the wait, and a reopen of the blocker from done after the merge, timed by its
// event, holds it again. The turn reads no merge of such a blocker once its history and
// attribution are known, and a started issue that accepted the merge as admission judged it keeps
// its slot when a pull request opens on the blocker's branch.
func TestARecordedBlockerIsJudgedFromItsPullRequestRecords(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, started, blocker = "LEGION-1", "LEGION-2", "LEGION-9"
	pull := func(number int, state record.PullRequestState) record.PullRequest {
		pr := record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: number, Branch: "legion/" + blocker, Base: "main", State: state, HeadSHA: "head"}
		if state == record.PullRequestMerged {
			pr.MergedAt = mergedAt
		}
		return pr
	}
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		seedMergeWaiter(t, tx, records, started, blocker, "verifying")
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
			t.Fatal(err)
		}
		recorded := record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying", Phase: phase.Merging, Generation: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
		if err := recordtest.WriteIssue(ctx, tx, records, recorded); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPullRequest(ctx, tx, pull(7, record.PullRequestMerged)); err != nil {
			t.Fatal(err)
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		rows, err := Load(ctx, tx, records, testProject, []string{waiting})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); len(got) != 0 {
			t.Fatalf("with its one pull request merged into main the blocker holds %s on %v, want nothing", waiting, got)
		}
		if keys, _, merges, err := WaitedOn(ctx, tx, records, testProject, nil, now); err != nil || len(merges) != 0 || slices.Contains(keys, blocker) {
			t.Fatalf("the turn reads keys %v and merges %+v (%v), want no read of a blocker the daemon records", keys, merges, err)
		}
		acceptAsAdmissionDoes(t, tx, records, now)
		if err := records.PutPullRequest(ctx, tx, pull(8, record.PullRequestOpen)); err != nil {
			t.Fatal(err)
		}
		rows, err = Load(ctx, tx, records, testProject, []string{waiting, started})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a pull request open beside the merged one the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{}); len(got) != 0 {
			t.Fatalf("the started issue waits on %v, want nothing: it accepted the merge before the pull request opened", got)
		}
	})
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "done")
		recorded := record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "done", Phase: phase.Done, Generation: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
		if err := recordtest.WriteIssue(ctx, tx, records, recorded); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPullRequest(ctx, tx, pull(7, record.PullRequestMerged)); err != nil {
			t.Fatal(err)
		}
		knowTrack(t, tx, records, blocker, 1, "done")
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 2, Status: "in_progress", At: mergedAt.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{waiting})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("after the blocker was reopened from done its earlier merge holds %s on %v, want %s", waiting, got, blocker)
		}
	})
}

// A pull request a recorded blocker links, on another issue's branch, reopened after the blocker's
// merge takes no slot from an issue that started while the blocker had merged: the issue accepted
// the merge as admission judged it, whatever path then records the reopen, while an issue that has
// not started waits again.
func TestALinkedPullRequestReopenedTakesNoSlotFromAStartedIssue(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, started, blocker = "LEGION-1", "LEGION-2", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		seedMergeWaiter(t, tx, records, started, blocker, "verifying")
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
			Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
			t.Fatal(err)
		}
		linked := record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 9, Branch: "legion/LEGION-3", Base: "main", State: record.PullRequestClosed, HeadSHA: "head9"}
		for _, pr := range []record.PullRequest{
			{Issue: blocker, Repo: "acme/widgets", Number: 7, Branch: "legion/" + blocker, Base: "main", State: record.PullRequestMerged, HeadSHA: "head7", MergedAt: mergedAt},
			linked,
		} {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				t.Fatal(err)
			}
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		acceptAsAdmissionDoes(t, tx, records, now)
		linked.State = record.PullRequestOpen
		if err := records.PutPullRequest(ctx, tx, linked); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{waiting, started})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the issue that has not started waits on %v, want %s: the reopened pull request holds it", got, blocker)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{}); len(got) != 0 {
			t.Fatalf("the started issue waits on %v, want nothing: it accepted the merge before the linked pull request reopened", got)
		}
	})
}

// A recorded blocker's linked pull request in another repository counts once the read of the link
// kept that repository's default branch: until then the merge is unread and holds the wait.
func TestARecordedBlockersLinkedMergeCountsOnceItsDefaultBranchIsKept(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
			Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: blocker, Repo: "other/repo", Number: 11, Branch: "work", Base: "trunk",
			State: record.PullRequestMerged, HeadSHA: "head11", MergedAt: mergedAt}); err != nil {
			t.Fatal(err)
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		judge := func() []string {
			rows, err := Load(ctx, tx, records, testProject, []string{waiting})
			if err != nil {
				t.Fatal(err)
			}
			return Unfinished(rows, waiting)
		}
		if got := judge(); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with the linked repository's default branch unread the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		if err := records.PutRepositoryDefaultBranch(ctx, tx, "Other/Repo", "trunk"); err != nil {
			t.Fatal(err)
		}
		if got := judge(); len(got) != 0 {
			t.Fatalf("with the linked repository's default branch kept the blocker holds %s on %v, want nothing", waiting, got)
		}
	})
}

// seedDoneForeignBlocker records started, an issue holding a slot that waits on blocker, an issue
// of another project the daemon does not record, which the mirror shows done at sequence 5 with no
// merge read stored: it merged and closed between two turns.
func seedDoneForeignBlocker(t *testing.T, tx pgx.Tx, records record.Store, started, blocker string, now time.Time) {
	t.Helper()
	ctx := context.Background()
	seedMergeWaiter(t, tx, records, started, blocker, "done")
	if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 5, Status: record.Carry("done")}); err != nil {
		t.Fatal(err)
	}
	if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func mergeReadsOf(t *testing.T, tx pgx.Tx, records record.Store, now time.Time) []string {
	t.Helper()
	_, _, merges, err := WaitedOn(context.Background(), tx, records, testProject, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, merge := range merges {
		keys = append(keys, merge.Issue)
	}
	return keys
}

// The blocker can merge and close between turns, before the daemon reads its merge. Admission
// accepts a later merge read for a started issue, so a subsequent reopen does not take its slot.
func TestADoneBlockerOfAStartedIssueIsReadForItsMerge(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const started, blocker = "LEGION-2", "OTHER-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedDoneForeignBlocker(t, tx, records, started, blocker, now)
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: a started issue lists it done and has accepted no merge of it", got, blocker)
		}
		read := *readMerge(mergedPull(1))
		read.ReadAt = now
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{Merges: []record.BlockerMerge{read}}); err != nil {
			t.Fatal(err)
		}
		acceptAsAdmissionDoes(t, tx, records, now)
		if got := mergeReadsOf(t, tx, records, now); len(got) != 0 {
			t.Fatalf("after the read the turn reads the merges of %v, want none: the started issue accepted it", got)
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 6, Status: record.Carry("in_progress")}); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{started})
		if err != nil {
			t.Fatal(err)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{}); len(got) != 0 {
			t.Fatalf("after the merged blocker's reopen the started issue waits on %v, want nothing", got)
		}
	})
}

// A done blocker whose work never merged is read once for its merge and then no more, and its
// reopen from done takes the started issue's slot, as R14 asks of a blocker that has not merged.
func TestADoneBlockerThatNeverMergedIsReadOnceAndItsReopenTakesTheSlot(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const started, blocker = "LEGION-2", "OTHER-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedDoneForeignBlocker(t, tx, records, started, blocker, now)
		closed := record.BlockerPullRequest{Repo: "other/repo", Number: 2, State: record.PullRequestClosed}
		read := *readMerge(closed)
		read.ReadAt, read.Seq = now, 5
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{Merges: []record.BlockerMerge{read}}); err != nil {
			t.Fatal(err)
		}
		acceptAsAdmissionDoes(t, tx, records, now)
		if got := mergeReadsOf(t, tx, records, now); len(got) != 0 {
			t.Fatalf("after one read the turn reads the merges of %v, want none: the read covers the blocker as it stands", got)
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 6, Status: record.Carry("in_progress")}); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{started})
		if err != nil {
			t.Fatal(err)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{}); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("after the unmerged blocker's reopen the started issue waits on %v, want %s", got, blocker)
		}
	})
}

// A newer read that changes nothing still moves the fence, so a read made between two equal reads
// and written after both changes nothing: here the late read would release the issue that waits,
// though the newest read shows the second pull request open again.
func TestAnUnchangedNewerReadMovesTheFence(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	open := record.BlockerPullRequest{Repo: "other/repo", Number: 2, State: record.PullRequestOpen}
	closed := open
	closed.State = record.PullRequestClosed
	first, late, last := *readMerge(mergedPull(1), open), *readMerge(mergedPull(1), closed), *readMerge(mergedPull(1), open)
	first.ReadAt, late.ReadAt, last.ReadAt = now, now.Add(time.Minute), now.Add(2*time.Minute)
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
		for _, read := range []record.BlockerMerge{first, last, late} {
			if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := Load(ctx, tx, records, testProject, []string{"LEGION-1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := rows["OTHER-9"].Merge; got == nil || !got.ReadAt.Equal(last.ReadAt) {
			t.Fatalf("the stored read = %+v, want the newest read, at %s", got, last.ReadAt)
		}
		if got := Unfinished(rows, "LEGION-1"); !slices.Equal(got, []string{"OTHER-9"}) {
			t.Fatalf("the issue waits on %v, want OTHER-9: the newest read shows a pull request open", got)
		}
	})
}

// seedRecordedMergedBlocker records blocker as an issue the daemon runs, with one pull request
// merged into its default branch at mergedAt, and waiting, a root that waits on it.
func seedRecordedMergedBlocker(t *testing.T, tx pgx.Tx, records record.Store, waiting, blocker string) {
	t.Helper()
	ctx := context.Background()
	seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
	if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
		Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
		t.Fatal(err)
	}
	if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 7, Branch: "legion/" + blocker,
		Base: "main", State: record.PullRequestMerged, HeadSHA: "head7", MergedAt: mergedAt}); err != nil {
		t.Fatal(err)
	}
}

func unfinishedOf(t *testing.T, tx pgx.Tx, records record.Store, waiting string) []string {
	t.Helper()
	rows, err := Load(context.Background(), tx, records, testProject, []string{waiting})
	if err != nil {
		t.Fatal(err)
	}
	return Unfinished(rows, waiting)
}

// A link of a recorded blocker the record holds no pull request of — its read pending, or refused
// — names a pull request whose state is unread, and it holds the wait beside the merged one.
func TestALinkWithNoReadPullRequestHoldsARecordedBlockersWait(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	for _, refused := range []record.LinkRefusal{"", record.LinkRefusedUnreadable} {
		inTx(t, pool, func(tx pgx.Tx) {
			seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
			knowTrack(t, tx, records, blocker, 1, "verifying")
			if err := records.ReplacePullRequestLinks(ctx, tx, blocker, []record.PullRequestLink{{Issue: blocker, Repo: "acme/widgets", Number: 12, Refused: refused}}); err != nil {
				t.Fatal(err)
			}
			if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
				t.Fatalf("with a link refused %q and no pull request read of it, the blocker holds %s on %v, want %s", refused, waiting, got, blocker)
			}
		})
	}
}

// Dispatch's pull requests of a recorded blocker are part of what it must merge: one the record
// holds no row of has an unread state and holds the wait, and once Dispatch moves it off the issue
// it holds nothing. Until a read of the issue says which pull requests Dispatch attributes to it,
// the attribution is unknown and holds the wait, and the turn reads it.
func TestDispatchsPullRequestOfARecordedBlockerHoldsUntilTheRecordHoldsIt(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with Dispatch's pull requests of the blocker unknown it holds %s on %v, want %s", waiting, got, blocker)
		}
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: its attribution and history are unknown", got, blocker)
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		if got := mergeReadsOf(t, tx, records, now); len(got) != 0 {
			t.Fatalf("with its history and attribution known the turn reads the merges of %v, want none", got)
		}
		attributed := intake.DispatchResultChanged{Key: blocker, Seq: 3, Attribution: &intake.PullRequestAttribution{Repo: "other/repo", Number: 20, Reached: true}}
		if _, err := mirror.Apply(ctx, tx, attributed); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a pull request Dispatch attributes and the record holds no row of, the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		left := intake.DispatchResultChanged{Key: blocker, Seq: 4, Attribution: &intake.PullRequestAttribution{Repo: "other/repo", Number: 20}}
		if _, err := mirror.Apply(ctx, tx, left); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("once Dispatch moved the pull request off the blocker, it holds %s on %v, want nothing", waiting, got)
		}
	})
}

// The reopen that voids a recorded blocker's earlier merge is timed by its Dispatch event, not by
// when the daemon applied it: a merge after the reopen counts though the event is applied later.
// A reopen the daemon saw only through a read, with no time, makes the history unknown, which
// holds the wait until a read of the event log times it.
func TestARecordedBlockersReopenIsTimedByItsEvent(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		knowTrack(t, tx, records, blocker, 1, "done")
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 2, Status: "in_progress", At: mergedAt.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("with the merge after the reopen's event the blocker holds %s on %v, want nothing", waiting, got)
		}
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 3, Status: "done", At: mergedAt.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 5, Status: "in_progress"}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a reopen seen only through a read the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
	})
}

// A blocker of this project the daemon does not record is judged from the turn's stored read of
// its merge, and the Dispatch events the mirror applies carry its moves from done: a merge the
// read found counts for nothing once an event has reopened the blocker after it, before the turn
// reads the blocker again.
func TestAnEventsReopenVoidsTheStoredMergeOfAnUnrecordedBlocker(t *testing.T) {
	ctx := context.Background()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	for _, tc := range []struct {
		name     string
		reopened time.Time
		held     bool
	}{
		{name: "a reopen after the merge", reopened: mergedAt.Add(time.Minute), held: true},
		{name: "a reopen before the merge", reopened: mergedAt.Add(-time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			records := record.NewStore()
			mirror := NewMirror(records, testProject)
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, waiting, blocker, "done")
				read := *readMerge(mergedPull(1))
				read.Issue, read.Seq = blocker, 2
				if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
					t.Fatal(err)
				}
				for _, event := range []intake.DispatchIssue{
					{Key: blocker, Seq: 2, Status: "done", At: tc.reopened.Add(-time.Hour)},
					{Key: blocker, Seq: 3, Status: "in_progress", At: tc.reopened},
				} {
					if _, err := mirror.Apply(ctx, tx, event); err != nil {
						t.Fatal(err)
					}
				}
				want := []string{}
				if tc.held {
					want = []string{blocker}
				}
				if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, want) {
					t.Fatalf("with %s the blocker holds %s on %v, want %v", tc.name, waiting, got, want)
				}
			})
		})
	}
}

func TestUnrecordedBlockerReopenedWithoutDoneEventHolds(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "done")
		read := *readMerge(mergedPull(1))
		read.Issue, read.Seq = blocker, 2
		if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 3, Status: "in_progress", At: mergedAt.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("reopened blocker waits = %v, want %s until its history is read", got, blocker)
		}
	})
}

func TestDoneRecordedBlockerWithoutTrackIsReadForStartedDependent(t *testing.T) {
	for _, merged := range []bool{true, false} {
		t.Run(fmt.Sprintf("merged=%t", merged), func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			records := record.NewStore()
			now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
			const started, blocker = "LEGION-2", "LEGION-9"
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, started, blocker, "done")
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
					t.Fatal(err)
				}
				if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "done", Phase: phase.Done, Generation: 1, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", HandedOver: true}); err != nil {
					t.Fatal(err)
				}
				state := record.PullRequestClosed
				pr := record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 7, Branch: "legion/" + blocker, Base: "main", HeadSHA: "head", State: state}
				if merged {
					pr.State, pr.MergedAt = record.PullRequestMerged, mergedAt
				}
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
					t.Fatal(err)
				}
				if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
					t.Fatalf("track reads = %v, want %s", got, blocker)
				}
				knowTrack(t, tx, records, blocker, 1, "done")
				acceptAsAdmissionDoes(t, tx, records, now)
				if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: testProject, Seq: 2, Status: record.Carry("in_progress")}); err != nil {
					t.Fatal(err)
				}
				rows, err := Load(ctx, tx, records, testProject, []string{started})
				if err != nil {
					t.Fatal(err)
				}
				got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{})
				if merged && len(got) != 0 || !merged && !slices.Equal(got, []string{blocker}) {
					t.Fatalf("reopened blocker waits = %v, merged=%t", got, merged)
				}
			})
		})
	}
}

// Dispatch attributes every pull request that names an issue to it, and the read of a recorded
// blocker takes them all: one of them still open holds the wait though the pull request on the
// blocker's own branch merged, and the daemon holds no row of it.
func TestAnOpenPullRequestDispatchAttributesHoldsARecordedBlockersWait(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		if err := records.PutBlockerTrack(ctx, tx, record.BlockerTrack{Issue: blocker, Seq: 1, Status: "verifying", HistoryKnown: true,
			AttributionKnown: true, Attributed: []record.BlockerPullRequest{
				{Repo: "acme/widgets", Number: 8, State: record.PullRequestOpen},
				{Repo: "acme/widgets", Number: 7, State: record.PullRequestMerged},
			}}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a pull request Dispatch attributes still open the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
	})
}

// A pull request Dispatch attributes to a recorded blocker that the record holds no row of is
// judged by what Dispatch says of it until the turn reads it from GitHub: open it holds the wait,
// and merged it holds none, though the branch it merged into is unread. The turn reads such a
// merged pull request, and its read is what proves the merge into the default branch.
func TestAnAttributedPullRequestOutsideTheRecordIsJudgedByDispatchAndTheTurnsRead(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	attributes := func(tx pgx.Tx, seq int64, state record.PullRequestState) {
		t.Helper()
		if err := records.PutBlockerTrack(ctx, tx, record.BlockerTrack{Issue: blocker, Seq: seq, Status: "verifying", HistoryKnown: true,
			AttributionKnown: true, Attributed: []record.BlockerPullRequest{{Repo: "other/repo", Number: 20, State: state}}}); err != nil {
			t.Fatal(err)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		attributes(tx, 1, record.PullRequestOpen)
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with the pull request Dispatch attributes open the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		attributes(tx, 2, record.PullRequestMerged)
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("with that pull request merged the blocker holds %s on %v, want nothing: its own merge into main stands", waiting, got)
		}
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: only a read keeps a pull request outside the record current", got, blocker)
		}
	})
}

// A recorded blocker whose only merge is a pull request Dispatch attributes that the record holds
// no row of waits for the turn's read of that pull request: until the read the branch it merged
// into is unknown, which holds the wait, and the read that finds it merged into the default branch
// of its repository ends it.
func TestTheTurnsReadProvesTheMergeOfAnAttributedPullRequestOutsideTheRecord(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
			Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
			t.Fatal(err)
		}
		if err := records.PutBlockerTrack(ctx, tx, record.BlockerTrack{Issue: blocker, Seq: 1, Status: "verifying", HistoryKnown: true,
			AttributionKnown: true, Attributed: []record.BlockerPullRequest{{Repo: "other/repo", Number: 20, State: record.PullRequestMerged}}}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with the branch its only merge went into unread the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: the pull request it must read is outside the record", got, blocker)
		}
		read := record.BlockerMerge{Issue: blocker, ReadAt: now, PullRequests: []record.BlockerPullRequest{mergedPull(20)}}
		if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("with the turn's read of its merge into the default branch the blocker holds %s on %v, want nothing", waiting, got)
		}
	})
}

func TestTickPrunesUnreferencedBlockerFactsAndOldAcceptances(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
		knowTrack(t, tx, records, "OTHER-9", 1, "verifying")
		knowTrack(t, tx, records, "OTHER-10", 1, "verifying")
		if _, err := tx.Exec(ctx, `insert into blocker_acceptances (dependent, blocker, generation) values
			('LEGION-1', 'OTHER-9', 1), ('LEGION-1', 'OTHER-10', 0), ('LEGION-1', 'OTHER-11', 1)`); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{}); err != nil {
			t.Fatal(err)
		}
		var tracked, old, current int
		if err := tx.QueryRow(ctx, `select
			(select count(*) from blocker_tracks where issue = 'OTHER-10'),
			(select count(*) from blocker_acceptances where dependent = 'LEGION-1' and generation = 0),
			(select count(*) from blocker_acceptances where dependent = 'LEGION-1' and generation = 1)`).Scan(&tracked, &old, &current); err != nil {
			t.Fatal(err)
		}
		if tracked != 0 || old != 0 || current != 2 {
			t.Fatalf("unreferenced tracks=%d, old acceptances=%d, current acceptances=%d", tracked, old, current)
		}
	})
}

func TestUnreferencedIssueEventsDoNotCreateBlockerTracks(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	mirror := NewMirror(record.NewStore(), testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: "LEGION-20", Seq: 1, Status: "in_progress", At: mergedAt}); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from blocker_tracks where issue = 'LEGION-20'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("unreferenced issue has %d blocker tracks, want none", count)
		}
	})
}
