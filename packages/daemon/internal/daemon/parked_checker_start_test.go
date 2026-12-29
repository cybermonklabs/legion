package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestALookStartQueuedBeforeAParkOfAVerifyingIssueStartsNoChecker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resume bool
	}{
		{name: "the start of the look"},
		{name: "the boot's restart of the look a project release stopped", resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records, issue := isolatedOutboxPool(t), record.NewStore(), checkRoot()
			issue.Phase, issue.Status, issue.LingerUntil = phase.Verifying, "backlog", nil
			putOutboxIssue(t, pool, records, issue)
			check := openCheck(issue, "a1b2c3d4")
			check.Generation = issue.Generation
			putProductionCheck(t, pool, records, check)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			machine, _ := queuedImplementer(t, sup, issue)
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issue.Key}, nil
				}}}
			payload := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Generation: issue.Generation,
				CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID()}
			if tc.resume {
				payload.RuleResume = true
			} else {
				payload.Task = "Production check of " + issue.Key
			}
			start := mustOutboxRow(t, issue.Key, payload, time.Now())
			start.ID = 58
			if err := runner.execute(t.Context(), start); err != nil {
				t.Fatalf("%s of %s, queued before the controller parked it in backlog = %v, want finished without acting", tc.name, issue.Key, err)
			}
			if got := machine.Claim(); got.LastStartRow == start.ID || got.Pending != nil || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("the checker of %s after %s, parked in backlog while verifying = %s with last start %d, pending %+v and %d resumes, want no start and no task: after a park nothing new starts for the issue (R45)",
					issue.Key, tc.name, got.State, got.LastStartRow, got.Pending, len(rt.CallsOf("Resume")))
			}
		})
	}
}

func TestALookStartWhoseIssueIsParkedWhileItStoresItsClaimStartsNoChecker(t *testing.T) {
	t.Parallel()
	pool, records, issue := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	issue.Phase, issue.Status, issue.LingerUntil = phase.Verifying, "testing", nil
	putOutboxIssue(t, pool, records, issue)
	check := openCheck(issue, "a1b2c3d4")
	check.Generation = issue.Generation
	putProductionCheck(t, pool, records, check)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	parked := false
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(ctx context.Context, _ workspace.Request) (workspace.Workspace, error) {
			if _, err := pool.Exec(ctx, `update issues set status = 'backlog' where key = $1`, issue.Key); err != nil {
				return workspace.Workspace{}, err
			}
			parked = true
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issue.Key}, nil
		}}}
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Generation: issue.Generation,
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(), Task: "Production check of " + issue.Key}, time.Now())
	start.ID = 58
	if err := runner.execute(t.Context(), start); err != nil {
		t.Fatalf("the look start of %s, parked while it stored its claim = %v, want finished without acting", issue.Key, err)
	}
	machine, found := sup.Machine(mustClaimToken(t, issue.Key, check.Role))
	if !parked || !found {
		t.Fatalf("the controller parked %s while the start stored its claim: %t; the claim is stored: %t; want both", issue.Key, parked, found)
	}
	if got := machine.Claim(); got.LastStartRow == start.ID || len(rt.CallsOf("Spawn")) != 0 || len(rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the checker of %s after a park that committed while its start stored the claim = %s with last start %d, %d spawns and %d resumes, want no start: the second look at the stored issue sees the park",
			issue.Key, got.State, got.LastStartRow, len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")))
	}
}

func TestAListedStatusOutOfAParkIsAppliedWithTheSessionThatWroteIt(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	parked := checkRoot()
	parked.Phase, parked.Status, parked.DispatchStatus, parked.LastDispatchSeq, parked.LingerUntil = phase.Verifying, "backlog", "backlog", 2, nil
	putOutboxIssue(t, pool, records, parked)
	written := json.RawMessage(fmt.Sprintf(`{"id":3,"issue_key":%q,"seq":3,"type":"issue.updated","actor":{"kind":"session","id":"ses-outside"},`+
		`"payload":{"key":%q,"status":"in_progress","changed":["status"]}}`, parked.Key, parked.Key))
	client := &eventLogDispatch{logs: map[string][]json.RawMessage{parked.Key: {written}}}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, log: quietLogger()}
	change, err := w.listedWrite(context.Background(), parked, intake.DispatchIssue{Key: parked.Key, Seq: 3, Status: "in_progress"}, false)
	if err != nil {
		t.Fatalf("the listed write of %s's in_progress: %v", parked.Key, err)
	}
	if change == nil || change.Actor.Kind != "session" || change.Actor.ID != "ses-outside" || client.logReads[parked.Key] != 1 {
		t.Fatalf("the listed write of %s's in_progress out of its park = %+v after %d reads of its event log, want the session ses-outside that wrote it, read once",
			parked.Key, change, client.logReads[parked.Key])
	}
}
