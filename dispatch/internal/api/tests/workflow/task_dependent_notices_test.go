//go:build testhooks

package workflow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/locksteps"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	apidelivery "github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestTaskInputStandingChangesOweNoticesToExactRunningAttempts(t *testing.T) {
	t.Parallel()
	dependent := func(id, input string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{input}}
	}
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), dependent("middle", "join"),
		dependent("direct", "join"), dependent("indirect", "middle"), dependent("unconfirmed", "join"),
		map[string]any{"id": "unrelated", "role": "reviewer"}, apitest.ReviewOfJoin("pass"), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("recheck"))
	source := f.Take(t, "join", f.Team)
	producer := f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	middle := f.Take(t, "middle", f.Team)
	bridge := f.Worker(t, "session-middle")
	f.ReportReview(t, middle, f.ConfirmAt(t, middle, bridge, apitest.TaskWorkflowHead), bridge, "pass")

	want := make(map[string]string)
	for _, task := range []string{"direct", "indirect", "unrelated"} {
		attempt := f.Take(t, task, f.Team)
		session := "session-" + task
		if task == "direct" {
			session = apitest.TourRecipient
		}
		worker := f.Worker(t, session)
		f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
		if task != "unrelated" {
			want[worker.Token] = attempt
		}
	}
	f.Take(t, "unconfirmed", f.Team)
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("notice before standing changed = %+v", notices)
	}

	first := f.Take(t, "pass", f.Team)
	checker := f.Worker(t, "session-attester")
	binding := f.ConfirmAt(t, first, checker, apitest.TaskWorkflowHead)
	receipt := f.ReportReview(t, first, binding, checker, "pass")
	if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), first); !attempt.PassStands || len(attempt.Independent) != 1 {
		t.Fatalf("the initial attestation did not stand independently: %+v", attempt)
	}
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), want, source, apitest.TaskWorkflowHead, "attested", receipt.ID)

	failure := f.Take(t, "fail", f.Team)
	failing := f.Worker(t, "session-failing")
	failed := f.ReportReview(t, failure, f.ConfirmAt(t, failure, failing, apitest.TaskWorkflowHead), failing, "fail")
	produced := apitest.TaskAttemptIn(t, f.Workflow(t), source).Report
	f.TaskWorkflowRig.TakeReturned(t, "join", "", *produced, []string{failed.ID})
	after := f.Workflow(t)
	next := apitest.TaskSlotIn(t, after, "join").Attempt
	if next == "" || next == source || len(after.FailureRounds) != 0 {
		t.Fatalf("the failure did not reopen the source and finish its round: %s to %s, rounds %+v", source, next, after.FailureRounds)
	}
	for session, attempt := range want {
		input := source
		if session == "session-indirect" {
			input = middle
		}
		wantInputs := []workflowstore.AttemptInput{{Attempt: input}}
		if a := apitest.TaskAttemptIn(t, after, attempt); !a.Current || len(a.Launches) != 1 ||
			a.LatestLaunch().Retired || !slices.Equal(a.Inputs, wantInputs) {
			t.Fatalf("noticing a failed input changed its running dependent: %+v", a)
		}
	}
	notices := taskNoticeDeliveries(t, f)
	if len(notices) != 4 {
		t.Fatalf("notices after both changes = %+v, want exactly four", notices)
	}
	assertTaskNoticeDeliveries(t, notices[2:], want, source, apitest.TaskWorkflowHead, "failed", failed.ID)

	apitest.WantStatus(t, "replay the original attestation submission", f.Submit(t, first, binding, checker,
		report.Facts{Summary: "Review pass", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	if notices := taskNoticeDeliveries(t, f); len(notices) != 4 {
		t.Fatalf("replayed report added a dependent notice: %+v", notices)
	}

	f.ReportFor(t, next, f.ConfirmAt(t, next, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "Fixed work", Verdict: "pass", Commit: apitest.LifecycleNextHead})
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	recheck := f.Take(t, "recheck", f.Team)
	revision := f.ReportFor(t, recheck, f.ConfirmAt(t, recheck, checker, apitest.LifecycleNextHead), checker,
		report.Facts{Summary: "Revised work passes", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})
	notices = taskNoticeDeliveries(t, f)
	if len(notices) != 6 {
		t.Fatalf("notices after attesting the revised input = %+v, want two more for the original dependents", notices)
	}
	assertTaskNoticeDeliveries(t, notices[4:], want, next, apitest.LifecycleNextHead, "attested", revision.ID)
	direct := slices.IndexFunc(notices[4:], func(n taskNoticeDelivery) bool {
		return n.Target == "session:"+apitest.TourRecipient
	})
	if direct < 0 {
		t.Fatal("the revised input did not owe the direct dependent a notice")
	}
	post := notices[4+direct].ID
	testserver.RelaySeededIntents(t, f.Served, f.Database, post)
	delivery, err := conversationkit.LoadMessageDeliveryAttemptForTest(t.Context(), f.Database.Pool, post, 1)
	if err != nil || delivery.State != model.DeliveryStateSent || delivery.SessionID != apitest.TourRecipient || delivery.EnvelopeID == nil {
		t.Fatalf("relay delivery of %s = %+v, %v, want a sent envelope for %s", post, delivery, err, apitest.TourRecipient)
	}
}

func TestTaskInputFailureFromCheckSettlementOwesOneNotice(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
	source := f.Take(t, "join", f.Team)
	f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	dependent := f.Take(t, "dependent", f.Team)
	worker := f.Worker(t, "session-dependent")
	f.ConfirmAt(t, dependent, worker, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	proof := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "no", Reason: "no_result", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Test recorded", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "waiting")
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("a pending check sent a notice: %+v", notices)
	}

	(*apidelivery.CheckStateAtReasonForTest(&proof)) = "fail"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	f.RequireStoredDecision(t, receipt.ID, "fail")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, proof)
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), map[string]string{worker.Token: dependent},
		source, apitest.TaskWorkflowHead, "failed", receipt.ID)
}

// A tester's failure that its checks trace to an input, with no failed_tasks named, tells the
// running dependents of that input. Control: take the failed inputs only from failed_tasks, and no
// notice is sent.
func TestTaskTracedTesterFailureOwesNoticeToTheFailedInputsDependents(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "pull_request": apitest.SettlementPull},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"left"}})
	producer := f.Worker(t, "session-implementer")
	inputs := map[string]string{}
	for _, task := range []string{"left", "right"} {
		input := f.Take(t, task, f.Team)
		f.ReportFor(t, input, f.ConfirmAt(t, input, producer, apitest.TaskWorkflowHead), producer,
			report.Facts{Summary: "Input " + task, Commit: apitest.TaskWorkflowHead, Body: "{}"})
		inputs[task] = input
	}
	dependent := f.Take(t, "dependent", f.Team)
	worker := f.Worker(t, "session-dependent")
	f.ConfirmAt(t, dependent, worker, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "proof", State: "no", Reason: "fail", Version: 1}))
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Ran the shared pull request", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "fail")
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), map[string]string{worker.Token: dependent},
		inputs["left"], apitest.TaskWorkflowHead, "failed", receipt.ID)
}

func TestTaskAcceptanceDoesNotAnnounceAnAttestation(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "accept", "role": "acceptance", "attests": []string{"join"}},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
	source := f.Take(t, "join", f.Team)
	f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	dependent := f.Take(t, "dependent", f.Team)
	worker := f.Worker(t, "session-dependent")
	f.ConfirmAt(t, dependent, worker, apitest.TaskWorkflowHead)

	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := f.Take(t, "accept", f.Team)
	f.ReportFor(t, accept, f.ConfirmAt(t, accept, owner, apitest.TaskWorkflowHead), owner,
		report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), accept); !a.PassStands {
		t.Fatalf("the acceptance itself did not stand: %+v", a)
	}
	if notices := taskNoticeDeliveries(t, f); len(notices) != 0 {
		t.Fatalf("acceptance announced an independent attestation: %+v", notices)
	}
}

func TestTaskInputPassRevocationOwesNoticeWithoutAFailureReport(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"test"}})
	source := f.Take(t, "join", f.Team)
	f.ReportJoin(t, source, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	attempt := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, tester, apitest.TaskWorkflowHead)
	pass := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, pass)
	receipt := f.ReportFor(t, attempt, binding, tester, report.Facts{Summary: "Test passed", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	f.RequireStoredDecision(t, receipt.ID, "pass")
	dependent := f.Take(t, "dependent", f.Team)
	worker := f.Worker(t, "session-dependent")
	f.ConfirmAt(t, dependent, worker, apitest.TaskWorkflowHead)

	(*apidelivery.CheckStateAtStateForTest(&pass)), (*apidelivery.CheckStateAtReasonForTest(&pass)) = "no", "no_result"
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, pass)
	if a := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); a.PassStands || !a.Current || a.Decision == "fail" {
		t.Fatalf("test report %+v, want a retained result that no longer stands and no failure", a)
	}
	assertTaskNoticeDeliveries(t, taskNoticeDeliveries(t, f), map[string]string{worker.Token: dependent},
		attempt, apitest.TaskWorkflowHead, "lost standing", receipt.ID)
}

type taskNoticeDelivery struct {
	ID     string
	Target string
	Body   string
	Type   string
	Mode   string
}

func taskNoticeDeliveries(t *testing.T, f testserver.TaskSettlementFixture) []taskNoticeDelivery {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `
		select m.id::text, i.target, m.body, event.type, i.delivery
		from delivery_intents i
		join messages m on m.id = i.post_id and m.target = i.target
		join message_deliveries d on d.message_id = m.id and d.attempt = i.attempt and d.state = 'pending'
		join events event on event.id = i.event_id and event.issue_key = m.issue_key
		  and event.payload->>'id' = m.id::text and event.payload->>'target' = i.target
		where m.issue_key = $1 and i.post_kind = 'message' and i.state = 'pending'
		order by event.seq
	`, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[taskNoticeDelivery])
	if err != nil {
		t.Fatal(err)
	}
	return notices
}

func assertTaskNoticeDeliveries(t *testing.T, got []taskNoticeDelivery, want map[string]string, input, revision, status, receipt string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s input notices = %+v, want one durable message per running dependent %v", status, got, want)
	}
	seen := make(map[string]bool)
	for _, notice := range got {
		session, routed := strings.CutPrefix(notice.Target, "session:")
		attempt, expected := want[session]
		if !routed || !expected || seen[session] || notice.Type != "message.created" || notice.Mode != "aside" {
			t.Fatalf("%s input delivered to the wrong recipient or without its source event: %+v", status, notice)
		}
		seen[session] = true
		for _, part := range []string{attempt, input, revision, status, receipt} {
			if !strings.Contains(notice.Body, part) {
				t.Fatalf("notice to %s = %q, want it to include %q", session, notice.Body, part)
			}
		}
	}
}

func TestTaskNoticeMessagesTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := locksteps.NewStoreWriterRig(t)
	for _, tc := range []struct {
		name  string
		issue *string
	}{
		{name: "issue notices", issue: &rig.Issue},
		{name: "direct notices"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := graphstore.LatestEvent
			steps := rig.ObjectNodeSteps("the notice", "messages", "insert into messages (")
			if tc.issue != nil {
				steps = append([]apitest.StoreStep{apitest.OwnerLockStep(store.IssueOwner(*tc.issue))}, steps...)
			} else if err := rig.Database.Pool.QueryRow(ctx, `
				select id from events where issue_key = $1 order by id desc limit 1`, rig.Issue).Scan(&cause); err != nil {
				t.Fatalf("read a committed cause for the direct notices: %v", err)
			}
			writer := apitest.StoreWriter{
				Name:  tc.name,
				Steps: steps,
				Ready: func(t *testing.T, _ context.Context) apitest.StoreWriterRun {
					notices := []legionkit.TaskNoticeMessageForTest{
						*legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{Session: "s1", Body: "First task notice."}),
						*legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{Session: "s2", Body: "Second task notice."}),
					}
					return apitest.StoreWriterRun{Write: func() error {
						appended, err := testserver.WriteTaskNoticeBatch(ctx, rig.CallStore, api.ServerDepsForTest(rig.Direct).Events, tc.issue, cause, notices)
						if err != nil {
							return err
						}
						if len(appended) != len(notices) || appended[0].ID >= appended[1].ID {
							return fmt.Errorf("appended events = %+v, want two events in write order", appended)
						}
						for i, notice := range notices {
							event := appended[i]
							payload, ok := event.Payload.(model.MessageEventPayload)
							if !ok || payload.Target == nil || *payload.Target != "session:"+legionkit.TaskNoticeMessageSessionForTest(&notice) || payload.Body != legionkit.TaskNoticeMessageBodyForTest(&notice) {
								return fmt.Errorf("event %d has payload %+v, want the notice to %s", event.ID, event.Payload, legionkit.TaskNoticeMessageSessionForTest(&notice))
							}
							wantCause := cause
							if wantCause == graphstore.LatestEvent {
								wantCause = event.ID
							}
							var nodeCause int64
							err := rig.Database.Pool.QueryRow(ctx, `
								select source_event from graph_nodes where kind = 'message' and id = $1`,
								payload.ID).Scan(&nodeCause)
							if err != nil || nodeCause != wantCause {
								return fmt.Errorf("notice %s has node cause %d (%v), want %d", payload.ID, nodeCause, err, wantCause)
							}
						}
						return nil
					}}
				},
			}
			apitest.RequireTheWrittenOrderAdmits(t, writer)
			locksteps.RequireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}
