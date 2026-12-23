package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// floorMerge is the merge commit of the checks these tests seed (seedCheck's).
const floorMerge = "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0"

// seedReassessment records key on its open next change 2, which carries production failure 1 at
// floorMerge, the merge it retained (pull request 42), and the tester's assessment of that failure
// at look 2, open, its last look where last: the check record.ProductionCheck.Reassesses binds.
func seedReassessment(t *testing.T, h *harness, key string, last bool) {
	t.Helper()
	wait, err := json.Marshal(record.StoredWait{NextChange: &record.WaitChange{Generation: 2, Since: checkOpenedAt.Add(-time.Hour),
		Reasons: []record.WaitReason{{ID: 1, Kind: record.DefectKindProduction, Text: "production still fails", Head: floorMerge, Since: checkOpenedAt.Add(-time.Hour)}}}})
	if err != nil {
		t.Fatal(err)
	}
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: testProject,
		Title: key, Phase: phase.Planning, Generation: 2, Status: "in_progress", NextChange: 2, NextChanges: 1, NextChangeFollows: 42, NextChangeFollowsRepo: "acme/widgets",
		CloseWait: wait})
	woke := checkOpenedAt.Add(time.Hour)
	check := record.ProductionCheck{
		Issue: key, Project: testProject, Tree: key, Repo: "acme/widgets", Number: 42, MergeSHA: floorMerge,
		OpenedAt: checkOpenedAt, BoundAt: checkOpenedAt.Add(48 * time.Hour), Role: claim.RoleTester, Looks: 2, LookOpen: true, LookWakeAt: &woke,
		LastWakeKind: "result", LastWakeDetail: "c-after", LastWakeAt: &woke, Last: last,
		LookID: checkLookID, LookIDLook: 2, LookIDOpenedAt: checkOpenedAt, Generation: 2, OpenedGeneration: 2, RelookSeq: 5,
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		// PutIssue preserves merge snapshots; only their own writer records one.
		if _, err := records.PutMergeSnapshot(ctx, tx, key, record.Merge{
			Repo: "acme/widgets", Number: 42, SHA: floorMerge, Head: "head-42", Base: "main", MergedAt: checkOpenedAt.Add(-2 * time.Hour),
		}); err != nil {
			return err
		}
		if err := records.PutProductionCheck(ctx, tx, check); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil || !check.Reassesses(*issue) {
			t.Fatalf("the stored check does not reassess its retained merge: check %+v, issue %+v", check, issue)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the assessment of %s: %v", key, err)
	}
}

// During a Dispatch outage, a fail and a retained-merge assessment's last pending are refused
// without changing the open check. A pass still closes it as recorded, an earlier pending ends
// only the look and names its next wake, and an ordinary check's last pending closes it as not_run.
func TestADispatchOutageRefusesOnlyCheckReportsThatNeedItsCursor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		reassessment bool
		last         bool
		verdict      string
		wake         bool
		refuse       bool
		outcome      record.CheckOutcome
	}{
		{name: "an ordinary check's fail", verdict: "fail", refuse: true},
		{name: "an ordinary check's pass", verdict: "pass", outcome: record.CheckRecorded},
		{name: "an ordinary check's earlier pending", verdict: "pending", wake: true},
		{name: "an ordinary check's last pending", last: true, verdict: "pending", outcome: record.CheckNotRun},
		{name: "an assessment's fail", reassessment: true, verdict: "fail", refuse: true},
		{name: "an assessment's pass", reassessment: true, verdict: "pass", outcome: record.CheckRecorded},
		{name: "an assessment's earlier pending", reassessment: true, verdict: "pending", wake: true},
		{name: "an assessment's last pending", reassessment: true, last: true, verdict: "pending", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			if tc.reassessment {
				seedReassessment(t, h, "LEGION-208", tc.last)
			} else {
				seedIssueAt(t, h, "LEGION-208", phase.Done)
				seedCheck(t, h, "LEGION-208", claim.RoleTester, false, tc.last)
			}
			tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
			h.handoffs.readFails = map[string]error{"LEGION-208": errors.New("Dispatch is unavailable")}

			// The workflow uses its real clock: keep the bound ahead unless this is the last look.
			check := recordedCheck(t, h, "LEGION-208")
			now := time.Now().UTC().Truncate(time.Microsecond)
			check.BoundAt = now.Add(2 * time.Hour)
			if tc.last {
				check.BoundAt = now
			}
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutProductionCheck(ctx, tx, check)
			}); err != nil {
				t.Fatalf("set the check's bound: %v", err)
			}
			before := recordedCheck(t, h, "LEGION-208")
			report := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "production reads " + tc.verdict,
				Verdict: tc.verdict, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}
			if tc.wake {
				wake := now.Add(time.Hour)
				report.WakeAt = &wake
			}

			response := h.complete(report)
			if tc.refuse {
				refused(t, response, http.StatusBadGateway, "DISPATCH_READ_FAILED")
				if got := recordedCheck(t, h, "LEGION-208"); !reflect.DeepEqual(got, before) {
					t.Fatalf("the refused report changed the check:\nbefore %+v\nafter %+v", before, got)
				}
				return
			}
			completion(t, response)
			got := recordedCheck(t, h, "LEGION-208")
			if got.LookOpen || got.Looks != before.Looks {
				t.Fatalf("the accepted report left the look = %+v, want look %d ended", got, before.Looks)
			}
			if tc.wake {
				if !got.Open() || got.Outcome != "" || got.WakeAt == nil || !got.WakeAt.Equal(*report.WakeAt) {
					t.Fatalf("the earlier pending left the check = %+v, want it open with no outcome and its next wake at %s", got, *report.WakeAt)
				}
			} else if got.Open() || got.Outcome != tc.outcome || got.WakeAt != nil {
				t.Fatalf("the accepted report left the check = %+v, want it closed as %s with no next wake", got, tc.outcome)
			}
		})
	}
}

// A closing report whose issue's position Dispatch does not give is refused DISPATCH_READ_FAILED
// and records nothing: a read that fails, an issue Dispatch does not answer, and an answer at
// position 0, which would carry the unknown floor of an older fact. The same report sent again
// once Dispatch answers is recorded with the position it then reads.
func TestAClosingCheckReportWithNoDispatchPositionRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fault func(*statusRecorder)
	}{
		{name: "a read that fails", fault: func(r *statusRecorder) {
			r.readFails = map[string]error{"LEGION-208": errors.New("connection reset by peer")}
		}},
		{name: "an issue Dispatch does not answer", fault: func(r *statusRecorder) { r.issues = map[string]dispatch.Issue{} }},
		{name: "an answer at position 0", fault: func(r *statusRecorder) {
			r.issues = map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "in_progress"}}
		}},
		{name: "an answer at a negative position", fault: func(r *statusRecorder) {
			r.issues = map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "in_progress", LastSeq: -1}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := &factRecorder{}
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, func(o *Options) { o.Handlers = append([]intake.Handler{facts}, o.Handlers...) })
			seedReassessment(t, h, "LEGION-208", true)
			tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
			before := recordedCheck(t, h, "LEGION-208")
			tc.fault(h.handoffs)
			for _, verdict := range []string{"fail", "pending"} {
				refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "production reads " + verdict, Verdict: verdict,
					CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusBadGateway, "DISPATCH_READ_FAILED")
				if got := recordedCheck(t, h, "LEGION-208"); !reflect.DeepEqual(got, before) {
					t.Fatalf("the refused %s report changed the check:\nbefore %+v\nafter %+v", verdict, before, got)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts after the refused reports = %#v, want none", got)
			}

			h.handoffs.readFails = nil
			h.handoffs.issues = map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "in_progress", LastSeq: 57}}
			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "production reads fail", Verdict: "fail",
				CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
			if got := lastCheckReport(t, facts); got.Verdict != "fail" || got.ResultFloor != 57 {
				t.Fatalf("the report sent again = %+v, want the fail carrying floor 57", got)
			}
			if got := recordedCheck(t, h, "LEGION-208"); got.Open() || got.LookOpen || got.Looks != before.Looks ||
				got.Outcome != record.CheckDefect || got.ResultFloor != 57 {
				t.Fatalf("the persisted check after the retry = %+v, want the same look closed as defect with floor 57", got)
			}
		})
	}
}

// The read of the position runs after the route's own fences and before the report applies, so
// the check can move while it runs. Where a new look starts during the read, the engine's fence
// refuses the resumed report of the earlier look (CHECK_LOOK_NOT_OPEN), and the check keeps its
// new look, open, with no floor and no outcome.
func TestACheckReportWhoseLookMovedDuringItsReadIsRefusedWhenItApplies(t *testing.T) {
	t.Parallel()
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	h.handoffs.issues = map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "done", LastSeq: 63}}
	read := func(ctx context.Context) (check *record.ProductionCheck) {
		t.Helper()
		if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			check, err = record.NewStore().ProductionCheckAt(ctx, tx, "LEGION-208", checkOpenedAt)
			return err
		}); err != nil || check == nil {
			t.Fatalf("read the check of LEGION-208: %v (%v)", check, err)
		}
		return check
	}
	h.handoffs.beforeRead = func(ctx context.Context, issue string) {
		check := read(ctx)
		check.Looks, check.LookIDLook, check.LookID = 3, 3, "SEEDEDLOOKIDOFLOOKTHREEABC"
		if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(ctx, tx, *check)
		}); err != nil {
			t.Errorf("start look 3 during the read of %s: %v", issue, err)
		}
	}

	refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "production still fails", Verdict: "fail",
		CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "CHECK_LOOK_NOT_OPEN")
	if got := read(context.Background()); !got.Open() || !got.LookOpen || got.Looks != 3 || got.ResultFloor != 0 || got.Outcome != "" {
		t.Fatalf("the check after the refused report = %+v, want look 3 open with no floor and no outcome", got)
	}
	if !slices.Equal(h.handoffs.reads, []string{"issue:LEGION-208"}) {
		t.Fatalf("Dispatch reads = %q, want the one read the report made", h.handoffs.reads)
	}
}
