package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestASecondCancelledDowngradeSkipsTheRetiredUnstartedSuccessor(t *testing.T) {
	t.Parallel()
	checkSecondCancelledDowngrade(t, false)
}

func TestAQueuedReportReissueSurvivesAManualSuspension(t *testing.T) {
	t.Parallel()
	checkSecondCancelledDowngrade(t, true)
}

func checkSecondCancelledDowngrade(t *testing.T, hold bool) {
	t.Helper()
	ctx := t.Context()
	rig, w, client, old, _ := newFreshSessionReportRig(t, false, func(rig *freshSessionRig, w *workflowRuntime) {
		rig.sup.deps.ReportTaskText = w.reportTaskText
		rig.sup.deps.TaskText = w.taskText
	})
	original := rig.machine.Claim()
	client.receipt.Status = report.Returned
	client.receipt.Reason = "The selected head was not delivered."
	producer := &interruptedReissueProducer{
		reissuedReportDispatch: &reissuedReportDispatch{
			freshSessionReportDispatch: client, ordinal: markReissueRunReportable(t, rig, old),
		},
		loseSuccessorReply: true,
	}
	w.dispatch = producer
	rig.runner.reissueRunReport = w.reissueRunReport

	prepareAfterReportReturn(t, rig, w, old, client.receipt)
	if err := w.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	workReissueRows(t, rig)
	if current := rig.machine.Claim(); current.Generation != old.Launch || current.Session != old.Session ||
		current.Locator == nil || current.Locator.Incarnation != original.Locator.Incarnation || len(resumesOf(rig.rt, rig.implementer)) != 0 {
		t.Fatalf("fixture needs the original live process after the interrupted reissue: %+v", current)
	}
	attempted := old
	attempted.Launch++
	var given, verified bool
	err := rig.pool.QueryRow(ctx, `select binding_id::text, bind_started, retired, coalesce(given,false), downgrade_verified
		from workflow_report_launches where run=$1 and launch=$2 and claim=$3 and session=$4`,
		attempted.Run, attempted.Launch, attempted.Claim, attempted.Session).Scan(&attempted.BindingID, &attempted.BindStarted, &attempted.Retired, &given, &verified)
	if err != nil || attempted.BindingID == "" || attempted.BindingID != producer.binding.BindingID || !attempted.BindStarted || attempted.Retired || given || verified {
		t.Fatalf("fixture needs the exact attempted unused successor, got %+v, given=%t verified=%t err=%v", attempted, given, verified, err)
	}

	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatalf("retire the abandoned successor in the second prepare: %v", err)
	}
	if producer.retiredSuccessor != attempted.Launch {
		t.Fatalf("second preparation retired launch %d; want %d", producer.retiredSuccessor, attempted.Launch)
	}
	if err := w.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	replay := record.OutboxRow{Issue: old.Issue, Kind: record.OutboxKindReportRead}
	if err := rig.pool.QueryRow(ctx, `select id, payload from outbox
		where issue=$1 and kind=$2 and payload->>'run'=$3 and payload->>'reissue'='true'`,
		replay.Issue, replay.Kind, old.Run).Scan(&replay.ID, &replay.Payload); err != nil {
		t.Fatalf("find the persisted reissue to replay: %v", err)
	}
	if hold {
		path := "/legion/v1/operator/claims/" + string(rig.implementer) + "/stop"
		if answer := rig.operator(http.MethodPost, path, struct{}{}); answer.Code != http.StatusOK {
			t.Fatalf("manual stop answered %d %s", answer.Code, answer.Body)
		}
		workReissueRows(t, rig)
		held := rig.machine.Claim()
		if !held.HoldsStoppedReportSession() || held.Generation != old.Launch || len(resumesOf(rig.rt, rig.implementer)) != 0 {
			t.Fatalf("reissue changed the original held session: %+v", held)
		}
		var pending bool
		if err := rig.pool.QueryRow(ctx, `select exists(select 1 from outbox where id=$1)`, replay.ID).Scan(&pending); err != nil || !pending {
			t.Fatalf("the reissue for the manually held worker no longer awaits its resume: pending=%t, err %v", pending, err)
		}
		return
	}
	workReissueRows(t, rig)
	current := rig.machine.Claim()
	resumes := resumesOf(rig.rt, rig.implementer)
	if current.Generation != attempted.Launch+1 || current.Session != original.Session || len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != original.Session {
		t.Fatalf("second cancellation left the original work at generation %d; want one same-session resume beyond retired launch %d", current.Generation, attempted.Launch)
	}
	var storedGeneration uint64
	if err := rig.pool.QueryRow(ctx, `select generation from claims where token=$1 and session=$2`, old.Claim, old.Session).Scan(&storedGeneration); err != nil || storedGeneration != current.Generation {
		t.Fatalf("replacement was not durably named: generation %d, err %v", storedGeneration, err)
	}
	before := len(rig.conn.Prompts())
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: rig.implementer, Generation: current.Generation},
		supervise.RequestRegister{Claim: rig.implementer, Generation: current.Generation, Session: original.Session,
			SessionFile: original.SessionFile, PluginContract: api.DaemonAPIDispatchRunReports()},
		supervise.RequestReady{Claim: rig.implementer, Generation: current.Generation, Session: original.Session},
	} {
		rig.must(event)
	}
	testwait.Returns(t, "the replacement's first prompt", rig.machine.Wait)
	if pending := rig.machine.Claim().Pending; pending != nil && pending.Relaunch() {
		rig.must(supervise.StreamTurnStart{Claim: rig.implementer})
		rig.must(supervise.StreamTurnEnd{Claim: rig.implementer})
		rig.must(supervise.StreamPromptResult{Claim: rig.implementer, DeliveryID: pending.ID, AgentInvoked: true})
	}
	workReissueRows(t, rig)
	if err := rig.runner.execute(ctx, replay); err != nil {
		t.Fatalf("replay the delivered outbox row: %v", err)
	}
	testwait.Returns(t, "the replayed reissue delivery", rig.machine.Wait)
	if resumed := len(resumesOf(rig.rt, rig.implementer)); resumed != 1 {
		t.Fatalf("replaying the exact outbox row started another worker: %d resumes", resumed)
	}
	var identities []reportTaskIdentity
	for _, prompt := range rig.conn.Prompts()[before:] {
		_, raw, found := strings.Cut(prompt.Message, "\n\nTask report identity: ")
		if !found {
			continue
		}
		var identity reportTaskIdentity
		if err := json.Unmarshal([]byte(raw), &identity); err != nil || !strings.Contains(prompt.Message, client.receipt.Reason) {
			t.Fatalf("the replacement lacks its exact identity and original return reason: %v", err)
		}
		identities = append(identities, identity)
	}
	if len(identities) != 1 || identities[0].Run != old.Run || identities[0].Launch != current.Generation || identities[0].BindingID != producer.binding.BindingID || identities[0].AfterReceipt != "" {
		t.Fatalf("want exactly one new report identity for the same run; got %+v", identities)
	}
	identity := identities[0]
	var acknowledged bool
	if err := rig.pool.QueryRow(ctx, `select prepared and given and not retired from workflow_report_launches
		where run=$1 and launch=$2 and binding_id=$3 and session=$4`, identity.Run, identity.Launch, identity.BindingID, old.Session).Scan(&acknowledged); err != nil || !acknowledged {
		t.Fatalf("replacement prompt has no exact acknowledged binding: ready=%t, err %v", acknowledged, err)
	}
	receipt, err := producer.SubmitRunReport(ctx, old.Issue, identity.Run, report.Submission{Launch: identity.Launch,
		BindingID: identity.BindingID, Session: original.Session, Facts: client.receipt.Facts})
	if err != nil || receipt.Status != report.Accepted || !receipt.ForLaunch(old.Issue, old.Run, current.Generation, original.Session) {
		t.Fatalf("report under the replacement identity = %+v, %v", receipt, err)
	}
	for _, previous := range []record.ReportLaunch{old, attempted} {
		var retired bool
		if err := rig.pool.QueryRow(ctx, `select retired and downgrade_verified from workflow_report_launches
			where run=$1 and launch=$2 and binding_id=$3`, previous.Run, previous.Launch, previous.BindingID).Scan(&retired); err != nil || !retired {
			t.Fatalf("previous exact launch %d was not durably retired: retired=%t, err %v", previous.Launch, retired, err)
		}
		_, err := producer.SubmitRunReport(ctx, previous.Issue, previous.Run, report.Submission{
			Launch: previous.Launch, BindingID: previous.BindingID, Session: previous.Session, Facts: client.receipt.Facts,
		})
		var refused *dispatch.Error
		if !errors.As(err, &refused) || refused.Status != http.StatusConflict {
			t.Fatalf("the retired launch %d was reportable: %v", previous.Launch, err)
		}
	}
}

type interruptedReissueProducer struct {
	*reissuedReportDispatch
	loseSuccessorReply bool
	retiredSuccessor   uint64
}

func (d *interruptedReissueProducer) BindReportLaunch(ctx context.Context, issue, run string, number uint64, binding report.Binding) error {
	if number == d.retiredSuccessor {
		return &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	}
	if err := d.reissuedReportDispatch.BindReportLaunch(ctx, issue, run, number, binding); err != nil {
		return err
	}
	if d.loseSuccessorReply {
		d.loseSuccessorReply = false
		return errors.New("the replacement binding committed but its reply was lost")
	}
	return nil
}

func (d *interruptedReissueProducer) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, number uint64, obsolete string) (report.Retirement, error) {
	if number == d.launch.Launch {
		return d.reissuedReportDispatch.RetireReportLaunchForDowngrade(ctx, issue, run, number, obsolete)
	}
	if issue != d.launch.Issue || run != d.launch.Run || number != d.number || d.binding.BindingID == "" {
		return report.Retirement{}, fmt.Errorf("retirement does not name the abandoned successor %s/%s/%d", issue, run, number)
	}
	d.retiredSuccessor, d.number, d.binding = number, 0, report.Binding{}
	return report.Retirement{Retired: true}, nil
}
