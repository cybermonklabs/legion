package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestALingeringMembersCheckThatClosesInVerifyingSuspendsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		earlyClose string
		ackLast    bool
		keepOlder  bool
		outcome    record.CheckOutcome
		close      func(rig *waitRig)
	}{
		{name: "a pass, then the member's close on its checks", ackLast: true, outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) }},
		{name: "Dispatch preserves leased attempted and other suspensions", ackLast: true, keepOlder: true, outcome: record.CheckRecorded,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) }},
		{name: "a person's ordinary close closes the running check as not run", earlyClose: "ordinary", outcome: record.CheckNotRun,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check passed in production", nil) }},
		{name: "a cancellation closes the running check as not run", earlyClose: "cancelled", outcome: record.CheckNotRun,
			close: func(rig *waitRig) { rig.report(waitChild, 1, "pass", "the check later passed in production", nil) }},
		{name: "a fail", outcome: record.CheckDefect,
			close: func(rig *waitRig) {
				rig.report(waitChild, 1, "fail", "the widget cache serves a stale page in production", nil)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLingeringMemberCheckRig(t)
			if check := rig.check(waitChild); !check.Open() || !check.LookOpen || check.Looks != 1 {
				t.Fatalf("the member's check after the merge = %+v, want look 1 open", check)
			}
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
				t.Fatalf("the member's suspensions while its check is open = %+v, want none: its worker looks in the pod", got)
			}
			if tc.earlyClose != "" {
				close := readLingeringMemberClose(t, rig.issue(waitChild).LastDispatchSeq+1, rig.now, tc.earlyClose, false)
				mustTake(t, "the member's unverified close", rig.fact(close))
				if got := rig.issue(waitChild).ClosedOnChecksAt; got != nil {
					t.Fatalf("the %s close granted verified credit at %s", tc.earlyClose, got)
				}
				if check := rig.check(waitChild); check.Open() || check.LookOpen || check.Outcome != tc.outcome {
					t.Fatalf("the member's check after the %s Dispatch close = %+v, want it closed as %s: a done close closes the issue's open checks",
						tc.earlyClose, check, tc.outcome)
				}
				if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
					t.Fatalf("the member's suspensions after the %s Dispatch close = %+v, want one: no check holds the member's pod", tc.earlyClose, got)
				}
				tc.close(rig)
				if check := rig.check(waitChild); check.Open() || check.Outcome != tc.outcome {
					t.Fatalf("the member's check after a report that came after the %s close = %+v, want it still closed as %s", tc.earlyClose, check, tc.outcome)
				}
				if got := rig.issue(waitChild).Phase; got != phase.Done {
					t.Fatalf("the member after the %s close stands in %s, want %s", tc.earlyClose, got, phase.Done)
				}
				return
			}
			tc.close(rig)
			if check := rig.check(waitChild); check.Open() || check.Outcome != tc.outcome {
				t.Fatalf("the member's check = %+v, want it closed as %s", check, tc.outcome)
			}
			if got := rig.issue(waitChild).Phase; got != phase.Verifying {
				t.Fatalf("the member at its check's close stands in %s, want %s", got, phase.Verifying)
			}
			if closed := superviseRequests(t, rig.pool, "issue_close"); closed[waitChild+"/"+string(claim.RoleTester)] != 0 {
				t.Fatalf("issue_close rows at the check's close = %v, want none of the tester's claim: a check's close ends no claim", closed)
			}
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
				t.Fatalf("the member's suspensions after its check settled = %+v, want one", got)
			}
			if tc.ackLast {
				verifyMemberSuspendAfterClose(t, rig, tc.keepOlder)
			}
		})
	}
}

func newLingeringMemberCheckRig(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	until := rig.now.Add(30 * 24 * time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
	rig.seedChild(waitChild, phase.Merging, "retro")
	takeMergeAndOpenCheck(t, rig, waitChild, waitChildNumber, waitChildMerge, headTwo)
	return rig
}

func TestDispatchChildCloseReplacesSuspensionOnlyWhenVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		disposition     string
		noActor         bool
		stale           bool
		wantVerifiedAt  bool
		wantSuspensions int
	}{
		{name: "verified close and replay", disposition: "verified", wantVerifiedAt: true, wantSuspensions: 1},
		{name: "ordinary close", disposition: "ordinary", wantSuspensions: 2},
		{name: "cancellation", disposition: "cancelled", wantSuspensions: 2},
		{name: "verified payload without an event actor", disposition: "verified", noActor: true, wantSuspensions: 2},
		{name: "stale verified close", disposition: "verified", stale: true, wantSuspensions: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newLingeringMemberCheckRig(t)
			mustTake(t, "the member's check pass", rig.report(waitChild, 1, "pass", "the check passed in production", nil))
			kind := string(record.OutboxKindIssueSuspend)
			before := issueOutboxOf(t, rig.pool, waitChild, kind)
			if len(before) != 1 {
				t.Fatalf("suspensions after the check settled = %+v, want one pending suspension", before)
			}
			seedRunClaim(t, rig.pool, waitChild, claim.RoleImplementer, waitGeneration, "working", "lingering-implementer")
			revision := rig.issue(waitChild).LastDispatchSeq + 1
			if tc.stale {
				rig.observe(intake.DispatchIssue{Key: waitChild, Seq: revision + 1, Type: "issue.updated", Status: "in_progress",
					Title: waitChild, Parent: waitRoot, Rank: "V", ResolvedRepo: waitRepo})
				if got := rig.issue(waitChild).LastDispatchSeq; got != revision+1 {
					t.Fatalf("the newer Dispatch revision = %d, want %d", got, revision+1)
				}
			}
			closedAt := rig.now
			mark := lastOutboxID(t, rig.pool)
			closeFact := readLingeringMemberClose(t, revision, closedAt, tc.disposition, tc.noActor)
			if got := closeFact.VerifiedCloseAt; (got != nil) != (tc.wantVerifiedAt || tc.stale) {
				t.Fatalf("the decoded close has verified time %v, want present = %t", got, tc.wantVerifiedAt || tc.stale)
			}
			mustTake(t, "the decoded Dispatch close", rig.fact(closeFact))
			issue := rig.issue(waitChild)
			if got := issue.ClosedOnChecksAt; (got != nil) != tc.wantVerifiedAt || got != nil && !got.Equal(closedAt) {
				t.Fatalf("the member's verified close time = %v, want %s present = %t", got, closedAt, tc.wantVerifiedAt)
			}
			after := issueOutboxOf(t, rig.pool, waitChild, kind)
			keptOld := slices.ContainsFunc(after, func(row outboxRow) bool { return row.id == before[0].id })
			if len(after) != tc.wantSuspensions || keptOld == tc.wantVerifiedAt {
				t.Fatalf("suspensions after Dispatch = %+v, want %d with prior row %d retained = %t",
					after, tc.wantSuspensions, before[0].id, !tc.wantVerifiedAt)
			}
			if tc.stale {
				rig.stands(waitChild, phase.Verifying, "in_progress") // R47: only the architect uses testing/needs_review
				if got := supervisesSince(t, rig.pool, waitChild, mark); len(got) != 0 {
					t.Fatalf("the stale close queued supervision requests %+v, want none", got)
				}
				return
			}
			rig.stands(waitChild, phase.Done, record.DoneStatus)
			if !tc.wantVerifiedAt {
				return
			}
			memberCloseBeforeSuspend(t, rig, mark)
			replayMark := lastOutboxID(t, rig.pool)
			mustTake(t, "the same close through a second delivery", rig.fact(closeFact))
			if replayed := issueOutboxOf(t, rig.pool, waitChild, kind); len(replayed) != 1 || replayed[0].id != after[0].id {
				t.Fatalf("suspensions after replay = %+v, want replacement row %d unchanged", replayed, after[0].id)
			}
			if got := supervisesSince(t, rig.pool, waitChild, replayMark); len(got) != 0 {
				t.Fatalf("the repeated close queued supervision requests %+v, want none", got)
			}
			if got := rig.issue(waitChild).ClosedOnChecksAt; got == nil || !got.Equal(closedAt) {
				t.Fatalf("the repeated close changed the verified close time to %v, want %s", got, closedAt)
			}
		})
	}
}

func TestALaterUnverifiedChildCloseKeepsNoEarlierVerifiedCredit(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"ordinary", "cancelled", "actorless"} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			rig := newLingeringMemberCheckRig(t)
			mustTake(t, "the production pass", rig.report(waitChild, 1, "pass", "passed", nil))
			verified := readLingeringMemberClose(t, 2, rig.now, "verified", false)
			mustTake(t, "the verified close", rig.fact(verified))
			if got := rig.issue(waitChild).ClosedOnChecksAt; got == nil {
				t.Fatal("the first verified close stored no mark")
			}
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: "issue.updated", Status: "backlog",
				Title: waitChild, Parent: waitRoot, Rank: "V", ResolvedRepo: waitRepo})
			kind, noActor := disposition, false
			if disposition == "actorless" {
				kind, noActor = "verified", true
			}
			ordinary := readLingeringMemberClose(t, 4, rig.now.Add(time.Minute), kind, noActor)
			mustTake(t, "the later unverified close", rig.fact(ordinary))
			if got := rig.issue(waitChild).ClosedOnChecksAt; got != nil {
				t.Fatalf("the later %s close retained verified credit at %s", disposition, got)
			}
			rig.stands(waitChild, phase.Done, record.DoneStatus)
		})
	}
}

func readLingeringMemberClose(t *testing.T, revision int64, closedAt time.Time, disposition string, noActor bool) intake.DispatchIssue {
	t.Helper()
	hint := intake.IssueHint{Issue: waitChild, Revision: revision, Event: 101, Kind: "issue.closed"}
	var requestID any
	actor := map[string]string{"kind": "user", "id": "alice"}
	if disposition != "ordinary" {
		requestID = "ebdda92b-6eba-4bfc-b08e-890681975db9"
	}
	if disposition == "verified" {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(waitChild)}
	}
	event := map[string]any{
		"id": hint.Event, "issue_key": hint.Issue, "seq": hint.Revision, "type": hint.Kind, "notify": false,
		"created_at": closedAt, "actor": actor,
		"payload": map[string]any{
			"key": waitChild, "status": record.DoneStatus, "title": waitChild, "rank": "V",
			"parent": waitRoot, "resolved_repo": waitRepo, "closed_at": closedAt,
			"close": map[string]any{"disposition": disposition, "request_id": requestID, "actor": actor},
		},
	}
	if noActor {
		delete(event, "actor")
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	fact, err := intake.ReadTaskIssueFact(t.Context(), func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
		return raw, key == waitChild && id == hint.Event, nil
	}, hint)
	if err != nil {
		t.Fatalf("read the stored Dispatch close: %v", err)
	}
	closeFact, ok := fact.(intake.DispatchIssue)
	if !ok {
		t.Fatalf("read the stored Dispatch close as %T, want DispatchIssue", fact)
	}
	return closeFact
}

func verifyMemberSuspendAfterClose(t *testing.T, rig *waitRig, keepOlder bool) {
	t.Helper()
	kind := string(record.OutboxKindIssueSuspend)
	before := issueOutboxOf(t, rig.pool, waitChild, kind)[0].id
	var preserved []int64
	if keepOlder {
		preserved = seedSuspensionsThatCannotBeReplaced(t, rig)
	}
	seedRunClaim(t, rig.pool, waitChild, claim.RoleImplementer, waitGeneration, "working", "lingering-implementer")
	mark := lastOutboxID(t, rig.pool)
	verifiedAt := rig.now
	close := readLingeringMemberClose(t, rig.issue(waitChild).LastDispatchSeq+1, verifiedAt, "verified", false)
	mustTake(t, "the member's verified close after pass", rig.fact(close))
	rig.stands(waitChild, phase.Done, record.DoneStatus)
	stop := memberCloseBeforeSuspend(t, rig, mark)
	after := issueOutboxOf(t, rig.pool, waitChild, kind)
	if len(after) != len(preserved)+1 {
		t.Fatalf("the member's suspensions at the end = %+v, want one new row and the preserved rows %v", after, preserved)
	}
	for _, id := range preserved {
		if !slices.ContainsFunc(after, func(row outboxRow) bool { return row.id == id }) {
			t.Fatalf("the closure dropped older suspension %d", id)
		}
	}
	if next := after[len(after)-1].id; stop <= before || next <= stop {
		t.Fatalf("old suspension %d, closure stop %d, new suspension %d; want them in that order", before, stop, next)
	}
}

func memberCloseBeforeSuspend(t *testing.T, rig *waitRig, mark int64) int64 {
	t.Helper()
	supervises := rowsSince(t, rig.pool, waitChild, string(record.OutboxKindSupervise), mark)
	var closes []int64
	for _, row := range supervises {
		request := decodeSupervise(t, row)
		if request.Role != claim.RoleImplementer {
			continue
		}
		switch request.Op {
		case "issue_close":
			closes = append(closes, row.id)
		case "end_session", "tree_close":
			t.Fatalf("the Dispatch close queued an implementer %s at row %d, want issue_close", request.Op, row.id)
		}
	}
	if len(closes) != 1 {
		t.Fatalf("the Dispatch close queued implementer issue_close rows %v, want exactly one", closes)
	}
	suspensions := rowsSince(t, rig.pool, waitChild, string(record.OutboxKindIssueSuspend), mark)
	if len(suspensions) != 1 || suspensions[0].id <= closes[0] {
		t.Fatalf("the Dispatch close queued suspensions %+v, want one after issue_close row %d", suspensions, closes[0])
	}
	return closes[0]
}

func seedSuspensionsThatCannotBeReplaced(t *testing.T, rig *waitRig) []int64 {
	t.Helper()
	current := record.IssueSuspend{Tree: waitRoot, Generation: waitGeneration, TreeGeneration: rig.issue(waitRoot).TreeRun()}
	exact, err := record.NewOutboxRow(waitChild, current, rig.now)
	if err != nil {
		t.Fatal(err)
	}
	current.Generation--
	older, err := record.NewOutboxRow(waitChild, current, rig.now)
	if err != nil {
		t.Fatal(err)
	}
	leased, attempted := exact, exact
	leaseUntil := rig.now.Add(time.Minute)
	leased.LeaseToken, leased.LeaseUntil = "worker-lease", &leaseUntil
	attempted.Attempts = 1
	var ids []int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		for _, row := range []record.OutboxRow{leased, attempted, older} {
			id, err := rig.engine.store.EnqueueID(t.Context(), tx, row)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	return ids
}

func TestALingeringMembersRetroThatEndsInVerifyingStopsItsAgentAndSuspendsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lingers bool
	}{{"lingering tree", true}, {"running tree (control)", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return rig.engine.store.MarkRunStarted(t.Context(), tx, waitChild, waitGeneration, waitRoot, rig.now, true)
			})
			task, ok := storedPlanOf(t, rig, waitChild, waitGeneration).MergingTask()
			if !ok {
				t.Fatal("the member has no merging task")
			}
			onTask(t, rig.pool, rig.engine, waitChild, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				pr, err := rig.engine.pullRequest(ctx, tx, waitRepo, waitChildNumber)
				if err != nil {
					return err
				}
				return rig.engine.giveRetroBesideMerge(ctx, tx, s, pr, false)
			})
			seedRunClaim(t, rig.pool, waitChild, claim.RoleImplementer, waitGeneration, "working", "ses-implementer-"+waitChild)
			if row, found := runRetroOf(t, rig.pool, waitChild, waitGeneration); !found || !row.open() {
				t.Fatalf("premise: the retro beside the merge of %s = %+v (found %t), want it open", waitChild, row, found)
			}
			mark := lastOutboxID(t, rig.pool)
			if tc.lingers {
				mustTake(t, "the root's Dispatch close", rig.fact(intake.DispatchIssue{
					Key: waitRoot, Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
					Title: "root", Rank: "U", ResolvedRepo: waitRepo, PersonActor: "a person",
				}))
				lingering(t, rig.pool, waitRoot)
				if stops := stopsOf(supervisesSince(t, rig.pool, waitChild, mark), claim.RoleImplementer); len(stops) != 0 {
					t.Fatalf("premise: the linger stopped the retro's agent: %+v, want it spared", stops)
				}
			}
			takeMergeAndOpenCheck(t, rig, waitChild, waitChildNumber, waitChildMerge, headTwo)

			checked := lastOutboxID(t, rig.pool)
			mustTake(t, "the production check's pass", rig.report(waitChild, 1, "pass", "the change works in production", nil))
			if check := rig.check(waitChild); check.Open() || check.Outcome != record.CheckRecorded {
				t.Fatalf("the member's production check after its pass = %+v, want it closed as recorded", check)
			}
			rig.stands(waitChild, phase.Verifying, "in_progress") // R47: only the architect uses testing/needs_review
			if got := rowsSince(t, rig.pool, waitChild, string(record.OutboxKindIssueSuspend), checked); len(got) != 0 {
				t.Fatalf("the check closed with a retro open and queued suspensions %+v, want none", got)
			}

			reported := lastOutboxID(t, rig.pool)
			mustTake(t, "the retro's report in verifying", rig.fact(intake.RetroReport{
				Issue: waitChild, Generation: waitGeneration, Task: task,
				Claim:      claim.Token(treeRoleToken(t, waitChild, claim.RoleImplementer)),
				PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan put the tests first."},
			}))
			rig.stands(waitChild, phase.Verifying, "in_progress") // R47: only the architect uses testing/needs_review
			stops := stopsOf(supervisesSince(t, rig.pool, waitChild, reported), claim.RoleImplementer)
			suspensions := rowsSince(t, rig.pool, waitChild, string(record.OutboxKindIssueSuspend), reported)
			if tc.lingers && (len(stops) != 1 || stops[0].Op != "issue_close" || len(suspensions) != 1) {
				t.Fatalf("at the retro's report in a lingering tree: implementer stops %+v, issue_suspend rows %d; want one issue_close and one suspension", stops, len(suspensions))
			}
			if !tc.lingers && (len(stops) != 0 || len(suspensions) != 0) {
				t.Fatalf("at the retro's report in a running tree: implementer stops %+v, issue_suspend rows %d; want none: the run's claims and pod", stops, len(suspensions))
			}

			closed := lastOutboxID(t, rig.pool)
			verifiedAt := rig.now
			close := readLingeringMemberClose(t, rig.issue(waitChild).LastDispatchSeq+1, verifiedAt, "verified", false)
			mustTake(t, "the member's verified close after pass", rig.fact(close))
			rig.stands(waitChild, phase.Done, record.DoneStatus)
			memberCloseBeforeSuspend(t, rig, closed)
			if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
				t.Fatalf("suspensions after the verified Dispatch close = %+v, want one", got)
			}
		})
	}
}
