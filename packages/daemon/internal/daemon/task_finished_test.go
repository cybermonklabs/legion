package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskFinishedKind = "task-finished"

type taskEndNotice struct {
	Task  string `json:"task"`
	Ended string `json:"ended"`
}

type taskFinishedPayload struct {
	Kind string        `json:"kind"`
	End  taskEndNotice `json:"taskFinished"`
}

func receivedTaskEnds(t *testing.T, published []listenerPublish) []taskEndNotice {
	t.Helper()
	var ends []taskEndNotice
	for _, entry := range published {
		if entry.Payload == "" {
			continue
		}
		var notice taskFinishedPayload
		if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil {
			t.Fatalf("decode notice at %s: %v", entry.DedupeKey, err)
		}
		if notice.Kind == taskFinishedKind {
			ends = append(ends, notice.End)
		}
	}
	return ends
}

// carriedCancellations spells the cancellation each task-finished notice among payloads carries, in
// order: "<plan>/<version>", "<plan>/no version" where it names a plan and no version, or "none".
// It reads the JSON as sent, with a version that stays nil where the field is missing, so a version
// of zero and a missing version read apart.
func carriedCancellations(t *testing.T, payloads ...string) []string {
	t.Helper()
	carried := []string{}
	for _, payload := range payloads {
		var notice struct {
			Kind string `json:"kind"`
			End  struct {
				Cancellation *struct {
					PlanID  string `json:"planId"`
					Version *int64 `json:"version"`
				} `json:"cancellation"`
			} `json:"taskFinished"`
		}
		if err := json.Unmarshal([]byte(payload), &notice); err != nil {
			t.Fatalf("decode the notice payload %s: %v", payload, err)
		}
		if notice.Kind != taskFinishedKind {
			continue
		}
		switch by := notice.End.Cancellation; {
		case by == nil:
			carried = append(carried, "none")
		case by.Version == nil:
			carried = append(carried, by.PlanID+"/no version")
		default:
			carried = append(carried, by.PlanID+"/"+fmt.Sprint(*by.Version))
		}
	}
	return carried
}

func deliveredCancellations(t *testing.T, published []listenerPublish) []string {
	t.Helper()
	payloads := make([]string, 0, len(published))
	for _, entry := range published {
		payloads = append(payloads, entry.Payload)
	}
	return carriedCancellations(t, payloads...)
}

func writtenCancellations(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload::text from outbox_written where kind = $1 and issue = $2 and payload->>'kind' = $3 order by id`,
		string(record.OutboxKindNotice), issue, taskFinishedKind)
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return carriedCancellations(t, payloads...)
}

func carriedOf(notice record.Notice) string {
	if notice.TaskFinished == nil || notice.TaskFinished.Cancellation == nil {
		return "none"
	}
	return notice.TaskFinished.Cancellation.PlanID + "/" + fmt.Sprint(notice.TaskFinished.Cancellation.Version)
}

func namedBy(by *dispatch.WorkflowTaskCancellation) string {
	return by.PlanID + "/" + fmt.Sprint(*by.Version)
}

// sameEnd reports whether end is want, comparing the cancellation each carries by value. Every end
// the daemon queues carries the mark it spent, and an end without one is never want. A want that
// names a mark, another end read back, must match it too; a want built by a test names none, and
// is compared with everything else the end carries.
func sameEnd(end *record.NoticeTaskFinished, want record.NoticeTaskFinished) bool {
	if end == nil || end.Mark == "" {
		return false
	}
	got := *end
	if want.Mark == "" {
		got = endWithoutMark(got)
	}
	return reflect.DeepEqual(got, want)
}

func endWithoutMark(end record.NoticeTaskFinished) record.NoticeTaskFinished {
	end.Mark = ""
	return end
}

// TestOneTaskFinishedPerTaskDoneOrCancelled runs an authored plan through the Dispatch task workflow
// on a real Dispatch. W (work) is an implementer task; R (remove) waits for it and a later plan
// version removes R with a reason, whose notice's first send is interrupted and retried. An
// attesting task (attest) fails W's first round with a report of verdict fail that names W, so W's
// first attempt ends and Dispatch gives W a second attempt: W has not ended, so the architect holds
// no notice of W from W's first pass until W ends, and Dispatch's board reads W passed while the
// attesting task can still fail that pass, then running on its second attempt. The attesting task
// is then removed, and W's second attempt passes, which closes the root, so W's notice, its one done
// end keyed by that second attempt, and the close of the architect's session meet. No notice shows
// the architect an attempt, a launch or a session of a task.
func TestOneTaskFinishedPerTaskDoneOrCancelled(t *testing.T) {
	t.Parallel()
	var holdDone atomic.Bool
	var heldNotice atomic.Int64
	holdDone.Store(true)
	r, client := newTypedPlanRig(t, func(r *tasksRig) {
		r.cfg.Linger = time.Hour
		r.tune = func(o *overrides) {
			o.holdOutbox = func(row record.OutboxRow) bool {
				if !holdDone.Load() || row.Kind != record.OutboxKindNotice {
					return false
				}
				var notice taskFinishedPayload
				if err := json.Unmarshal(row.Payload, &notice); err != nil || notice.Kind != taskFinishedKind || notice.End != (taskEndNotice{"work", "done"}) {
					return false
				}
				heldNotice.CompareAndSwap(0, row.ID)
				return true
			}
		}
	})
	recordOutboxWrites(t, r.st.Pool())
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	rows := func() []record.Notice { return writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) }
	writes := func() int { return len(rows()) }
	read := func() []taskEndNotice { return receivedTaskEnds(t, r.notices.acceptedOn(topic)) }
	const original = `:::plan_task{#work role="implementer" merges="false"}
Do the work.
:::
`
	dependency := "dispatch://" + r.key + "/artifact/plan-md#b-work"
	removed := fmt.Sprintf(`
:::plan_task{#remove role="tester" needs=%q attests=%q}
Check work that no longer needs an independent report.
:::
`, dependency, dependency)
	attesting := fmt.Sprintf(`
:::plan_task{#attest role="reviewer" needs=%q attests=%q}
Review the work and fail it, naming it, where it is wrong.
:::
`, dependency, dependency)
	artifact := r.document("plan.md", original+removed+attesting)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register authored task plan: %d %s", status, body)
	}
	approveTypedPlan(r)
	worker, start := takePlanTask(r, client, "work", claim.RoleImplementer)
	before := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, before, "work"); slot.Attempt != start.Run || slot.Attempt == "" {
		t.Fatalf("the running task has %+v, want the real launch of %s", slot, start.Run)
	}
	if got := rows(); len(got) != 0 {
		t.Fatalf("starting the attempt and launch wrote %+v, want no terminal notice", got)
	}

	const reason = "Remove the extra check from the plan."
	doc := r.upload("plan.md", original+attesting, r.live(artifact).Token)
	request := api.PlanRegisterRequest{
		GrantID: architect.grant(), Issue: r.key, ArtifactID: doc.id, Version: doc.version,
		Cancellations: []report.PlanTaskCancellation{{Task: "remove", Reason: reason}},
	}
	r.notices.refuseFirstOf(topic, noticeSummary(taskFinishedKind, r.key), 1)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", request, false); status != http.StatusOK {
		t.Fatalf("select authored plan version %d: %d %s", doc.version, status, body)
	}
	after := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, after, "remove"); !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason {
		t.Fatalf("Dispatch's cancelled slot is %+v, want remove cancelled with reason %q", slot, reason)
	}
	cancelling := typedPlanSlot(t, after, "remove").Cancellation
	if cancelling == nil || cancelling.PlanID == "" || cancelling.Version == nil {
		t.Fatalf("Dispatch's cancelled slot names the cancelling plan write %+v, want a plan and its version: the daemon tells no cancellation without one", cancelling)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": "Task cancellation recorded"}, http.StatusOK, nil)
	replayTaskIssueEvent(t, r, client, after.Revision, "issue.updated")
	if got := rows(); len(got) != 1 || !strings.HasSuffix(got[0].Reason, reason) {
		t.Fatalf("reconciling the cancelled Dispatch task wrote %+v, want one notice with the authored reason", got)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the cancellation notice to arrive after one interrupted send", func() bool {
		return len(read()) > 0
	})
	want := []taskEndNotice{{"remove", "cancelled"}}
	if got := read(); !slices.Equal(got, want) || writes() != 1 {
		t.Fatalf("cancellation delivered %+v and wrote %d rows, want one %+v", got, writes(), want)
	}
	if got := deliveredCancellations(t, r.notices.acceptedOn(topic)); !slices.Equal(got, []string{namedBy(cancelling)}) {
		t.Fatalf("the delivered cancellation carries %q, want the plan write Dispatch names as the one that cancelled the slot, %s", got, namedBy(cancelling))
	}
	refused := r.notices.refusedOn(topic)
	accepted := r.notices.acceptedOn(topic)
	if len(refused) != 1 || refused[0].DedupeKey == "" || !slices.Contains(accepted, refused[0]) {
		t.Fatalf("interrupted cancellation send = %+v, accepted attempts = %+v; want a successful retry with the same key and bytes", refused, accepted)
	}

	beforeReplay := readTypedPlan(t, client, r.key).Revision
	request.GrantID = architect.grant()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", request, false); status != http.StatusOK {
		t.Fatalf("replay the cancellation write: %d %s", status, body)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": "The original cancellation still stands"}, http.StatusOK, nil)
	replayTaskIssueEvent(t, r, client, beforeReplay, "issue.updated")
	if got := read(); !slices.Equal(got, want) || writes() != 1 {
		t.Fatalf("replaying the cancellation delivered %+v and wrote %d rows, want the first cancellation only", got, writes())
	}
	if replayed := typedPlanSlot(t, readTypedPlan(t, client, r.key), "remove").Cancellation; replayed == nil ||
		replayed.PlanID != cancelling.PlanID || replayed.Version == nil || *replayed.Version != *cancelling.Version {
		t.Fatalf("after the replayed cancellation write Dispatch names the cancelling write %+v, want the first write's %s version %d: "+
			"a replay that named another write would read as a second cancellation", replayed, cancelling.PlanID, *cancelling.Version)
	}
	testTaskNoticeObservationOrder(t, before, after)

	// noWorkNotice fails the test where the daemon has written a notice of the work, which has not
	// ended; when says at which moment.
	noWorkNotice := func(when string) {
		t.Helper()
		got := rows()
		if !slices.ContainsFunc(got, func(notice record.Notice) bool {
			return notice.TaskFinished != nil && notice.TaskFinished.Task == "work"
		}) {
			return
		}
		var ends []record.NoticeTaskFinished
		for _, notice := range got {
			if notice.TaskFinished != nil {
				ends = append(ends, *notice.TaskFinished)
			}
		}
		t.Fatalf("%s the daemon wrote %+v, want no notice of work: it has not ended", when, ends)
	}

	// W's first attempt passes, and the attesting task fails W's first round with a report of
	// verdict fail that names W: W's first attempt ends, and Dispatch gives W a second attempt.
	// Between W's pass and the attesting task's answer, the board reads W passed, and the daemon,
	// once it has read the pass, holds no notice of W.
	tried := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"work.txt": "first try\n"}, "first try at the work")
	passing := readTypedPlan(t, client, r.key).Revision
	submitTypedPlanReport(t, client, worker, start, report.Facts{Summary: "Tried the work.", Commit: tried, Body: `{"summary":"Tried the work."}`})
	worker.endTurn()
	replayTaskIssueEvent(t, r, client, passing, report.Event)
	if passed := readTypedPlan(t, client, r.key); typedPlanSlot(t, passed, "work").State != "passed" ||
		!attestationAttempt(t, passed, start.Run).PassStands {
		t.Fatalf("after the work's first pass and before its attesting task answered the board reads the work's slot %+v and attempt %+v, "+
			"want the pass of %s standing and the slot passed, not done", typedPlanSlot(t, passed, "work"), attestationAttempt(t, passed, start.Run), start.Run)
	}
	noWorkNotice(fmt.Sprintf("after the work's first attempt %s passed and before its attesting task answered", start.Run))
	reviewer, reviewing := takePlanTask(r, client, "attest", claim.RoleReviewer)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), reviewing.Run, []dispatch.WorkflowInput{{Attempt: start.Run, Attests: true}})
	reviewed := readTypedPlan(t, client, r.key).Revision
	failure := submitTypedPlanReport(t, client, reviewer, reviewing, report.Facts{Summary: "The work is wrong; do it again.", Commit: tried,
		Verdict: "fail", FailedTasks: []string{"work"}, Body: "{}"})
	reviewer.endTurn()
	var retried dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to give the work a second attempt", func() bool {
		retried = readTypedPlan(t, client, r.key)
		next := typedPlanSlot(t, retried, "work").Attempt
		return next != "" && next != start.Run
	})
	second := attestationAttempt(t, retried, typedPlanSlot(t, retried, "work").Attempt)
	if firstAttempt := attestationAttempt(t, retried, start.Run); second.Previous != start.Run || !slices.Contains(second.Findings, failure.ID) ||
		firstAttempt.Current || firstAttempt.PassStands {
		t.Fatalf("the failed round left the work's first attempt %+v and its next %+v, want the first ended and the next after it with the finding %s",
			firstAttempt, second, failure.ID)
	}
	if slot := typedPlanSlot(t, retried, "work"); slot.Cancelled || slot.ClosedAt != nil {
		t.Fatalf("the work's slot reads %+v after its failed round, want it running its second attempt", slot)
	}
	replayTaskIssueEvent(t, r, client, reviewed, report.Event)
	noWorkNotice(fmt.Sprintf("after the first attempt %s of work ended and before work ended", start.Run))
	if got := read(); !slices.Equal(got, want) || writes() != 1 {
		t.Fatalf("after the first attempt of work ended the architect received %+v and %d notices were written, want only %+v", got, writes(), want)
	}
	fixer, fixing := takePlanTask(r, client, "work", claim.RoleImplementer)
	if fixing.Run != second.ID || fixer.token != worker.token {
		t.Fatalf("the work's second attempt launched as %+v on %s, want attempt %s on the work's own claim %s",
			fixing, fixer.token, second.ID, worker.token)
	}
	if slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "work"); slot.State != "running" || slot.Attempt != second.ID {
		t.Fatalf("after the work's second attempt launched the board reads the work's slot %+v, want it running attempt %s", slot, second.ID)
	}
	noWorkNotice(fmt.Sprintf("after the work's second attempt %s launched", second.ID))

	// A later plan version removes the attesting task, which reported its failure, so W's second
	// attempt is the last task to end.
	const withdrawn = "The work no longer needs a second review."
	unreviewed := r.upload("plan.md", original, r.live(artifact).Token)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: architect.grant(), Issue: r.key, ArtifactID: unreviewed.id, Version: unreviewed.version,
		Cancellations: []report.PlanTaskCancellation{{Task: "attest", Reason: withdrawn}},
	}, false); status != http.StatusOK {
		t.Fatalf("select authored plan version %d that removes the attesting task: %d %s", unreviewed.version, status, body)
	}
	unattested := readTypedPlan(t, client, r.key)
	attestCancelling := typedPlanSlot(t, unattested, "attest").Cancellation
	if slot := typedPlanSlot(t, unattested, "attest"); !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != withdrawn ||
		attestCancelling == nil || attestCancelling.Version == nil || *attestCancelling.Version != int64(unreviewed.version) {
		t.Fatalf("Dispatch's attesting slot is %+v naming %+v, want it cancelled with reason %q by version %d", slot, attestCancelling, withdrawn, unreviewed.version)
	}
	if slot := typedPlanSlot(t, unattested, "work"); slot.Attempt != second.ID {
		t.Fatalf("removing the attesting task left the work's slot %+v, want its second attempt %s running", slot, second.ID)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": "The review is withdrawn"}, http.StatusOK, nil)
	replayTaskIssueEvent(t, r, client, unattested.Revision, "issue.updated")
	want = append(want, taskEndNotice{"attest", "cancelled"})
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the attesting task's cancellation to arrive", func() bool {
		return len(read()) >= len(want)
	})
	if got := read(); !slices.Equal(got, want) || writes() != 2 {
		t.Fatalf("removing the attesting task delivered %+v and wrote %d rows, want %+v", got, writes(), want)
	}

	var toldAtStop atomic.Bool
	r.rt.HoldStop(func(loc runtime.Locator) {
		if loc.Claim == architect.token {
			for _, entry := range r.notices.acceptedOn(topic) {
				var notice taskFinishedPayload
				if json.Unmarshal([]byte(entry.Payload), &notice) == nil && notice.Kind == taskFinishedKind && notice.End == (taskEndNotice{"work", "done"}) {
					toldAtStop.Store(true)
				}
			}
		}
	})
	const control = "Remove document.md so the check cannot find it on the default branch."
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#document when="default_branch" surface="cli" run="git cat-file -e HEAD:document.md" negative_control=%q}
The default branch contains the published document.
:::
`, control))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	document := r.repo.Commit(t, "main", map[string]string{"document.md": "An independent document check\n"}, "publish the checked document")
	r.git.Run(r.repo.Dir(), "git", "cat-file", "-e", document+":document.md")
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": "document", "verdict": "pass", "commit": document, "observed": "document.md is on the default branch.",
		"negative_control": control,
	}, http.StatusCreated, nil)
	closePath := "/api/v2/issues/" + r.key + "/close"
	var closeState struct {
		dispatch.CloseState
		Blockers []json.RawMessage `json:"blockers"`
	}
	r.person(http.MethodGet, closePath, nil, http.StatusOK, &closeState)
	if closeState.Issue != r.key || closeState.State != "open" || closeState.Blockers == nil || len(closeState.Blockers) != 0 {
		t.Fatalf("the document pass did not leave the open root eligible for verified close: %+v, blockers %s",
			closeState.CloseState, closeState.Blockers)
	}
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"work.txt": "finished\n"}, "finish the work")
	finishing := readTypedPlan(t, client, r.key).Revision
	submitTypedPlanReport(t, client, fixer, fixing, report.Facts{Summary: "Finished the work.", Commit: head, Body: `{"summary":"Finished the work."}`})
	if slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "work"); slot.State != "done" {
		t.Fatalf("after the work's second attempt passed, with no task left to attest it, the board reads the work's slot %+v, want it done", slot)
	}
	replayTaskIssueEvent(t, r, client, finishing, report.Event)
	// W has ended: the daemon writes its done notice, which the outbox holds back for now. The wait
	// ends at that notice or at its bound, and the read after it says which.
	workDone := func() bool {
		return slices.ContainsFunc(rows(), func(notice record.Notice) bool {
			return notice.TaskFinished != nil && notice.TaskFinished.Task == "work" && notice.TaskFinished.Ended == "done"
		})
	}
	testwait.Holds(stepRecordsWait, 50*time.Millisecond, workDone)
	if !workDone() {
		t.Fatalf("after the work's second attempt %s passed and Dispatch read the work done, the daemon wrote %+v, want the work's done notice", second.ID, rows())
	}
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		r.person(http.MethodGet, closePath, nil, http.StatusOK, &closeState)
		return closeState.State == "closed" && closeState.Disposition == "verified"
	}) {
		t.Fatalf("the closing report did not lead to a verified close: %+v, blockers %s, request %+v",
			closeState.CloseState, closeState.Blockers, closeState.Request)
	}
	var waits bool
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the architect close to wait behind the pending done notice", func() bool {
		if storedClaimState(t, r.st.Pool(), architect.token) == supervise.StateQueued {
			t.Fatal("the architect stopped while its closing task's notice was pending")
		}
		if id := heldNotice.Load(); id != 0 {
			waits = closeWaitsForTaskFinished(t, r, id)
		}
		return waits
	})
	if got := read(); !slices.Equal(got, want) {
		t.Fatalf("the listener received %+v while the done notice was held, want %+v", got, want)
	}
	holdDone.Store(false)
	architect.waitState(supervise.StateQueued)
	want = append(want, taskEndNotice{"work", "done"})
	if got := read(); !slices.Equal(got, want) || writes() != 3 || !toldAtStop.Load() {
		t.Fatalf("after the closing report: delivered %+v, wrote %d, done notice seen before stopping=%t, want %+v once before the architect stops", got, writes(), toldAtStop.Load(), want)
	}
	var workEnds []record.NoticeTaskFinished
	for _, notice := range rows() {
		if notice.TaskFinished != nil && notice.TaskFinished.Task == "work" {
			workEnds = append(workEnds, *notice.TaskFinished)
		}
	}
	if len(workEnds) != 1 || workEnds[0].Ended != "done" || !strings.HasSuffix(workEnds[0].Mark, "/"+second.ID) {
		t.Fatalf("the daemon wrote the work's ends %+v, want one done end, keyed by its second attempt %s", workEnds, second.ID)
	}
	if got, carried := deliveredCancellations(t, r.notices.acceptedOn(topic)), []string{namedBy(cancelling), namedBy(attestCancelling), "none"}; !slices.Equal(got, carried) {
		t.Fatalf("the delivered task ends carry %q, want %q: each cancellation its plan write and the done notice none", got, carried)
	}
	architectReadsNoAttemptOrLaunch(t, readTypedPlan(t, client, r.key), rows(), r.notices.acceptedOn(topic),
		worker.session, reviewer.session, start.BindingID, reviewing.BindingID, fixing.BindingID)
}

// TestAnAttestedPassIsToldDoneOnceItsAttesterPassesIt runs, on a real Dispatch, a plan whose
// attesting task stays in it. W's (work's) pass stands as soon as W reports, but the attesting task
// (attest) can still fail it by name, so Dispatch's board reads W passed and the daemon holds no
// notice of W. The attesting task then passes W's attempt: the board reads W done, and the daemon
// queues exactly one done notice of W, keyed by that attempt.
func TestAnAttestedPassIsToldDoneOnceItsAttesterPassesIt(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t, func(r *tasksRig) { r.cfg.Linger = time.Hour })
	recordOutboxWrites(t, r.st.Pool())
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	read := func() []taskEndNotice { return receivedTaskEnds(t, r.notices.acceptedOn(topic)) }
	ends := func() []record.NoticeTaskFinished {
		var got []record.NoticeTaskFinished
		for _, notice := range writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) {
			if notice.TaskFinished != nil {
				got = append(got, *notice.TaskFinished)
			}
		}
		return got
	}
	dependency := "dispatch://" + r.key + "/artifact/plan-md#b-work"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work role="implementer" merges="false"}
Do the work.
:::

:::plan_task{#attest role="reviewer" needs=%q attests=%q}
Review the work and pass it where it is right.
:::
`, dependency, dependency))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register authored task plan: %d %s", status, body)
	}
	approveTypedPlan(r)
	worker, start := takePlanTask(r, client, "work", claim.RoleImplementer)

	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"work.txt": "the work\n"}, "do the work")
	passing := readTypedPlan(t, client, r.key).Revision
	submitTypedPlanReport(t, client, worker, start, report.Facts{Summary: "Did the work.", Commit: head, Body: `{"summary":"Did the work."}`})
	worker.endTurn()
	replayTaskIssueEvent(t, r, client, passing, report.Event)
	passed := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, passed, "work"); slot.State != "passed" || slot.Attempt != start.Run || !attestationAttempt(t, passed, start.Run).PassStands {
		t.Fatalf("after the work's pass and before its attesting task answered the board reads the work's slot %+v and attempt %+v, "+
			"want the pass of %s standing and the slot passed, not done", slot, attestationAttempt(t, passed, start.Run), start.Run)
	}
	if got := ends(); len(got) != 0 {
		t.Fatalf("after the work's pass of %s and before its attesting task answered the daemon wrote %+v, want no notice: no task has ended", start.Run, got)
	}

	reviewer, reviewing := takePlanTask(r, client, "attest", claim.RoleReviewer)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), reviewing.Run, []dispatch.WorkflowInput{{Attempt: start.Run, Attests: true}})
	reviewed := readTypedPlan(t, client, r.key).Revision
	submitTypedPlanReport(t, client, reviewer, reviewing, report.Facts{Summary: "The work is right.", Commit: head, Verdict: "pass", Body: "{}"})
	reviewer.endTurn()
	attested := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, attested, "work"); slot.State != "done" || slot.Attempt != start.Run || !attestationAttempt(t, attested, reviewing.Run).PassStands {
		t.Fatalf("after the attesting task's pass %s of the work's attempt %s the board reads the work's slot %+v and the attesting attempt %+v, want the work done",
			reviewing.Run, start.Run, slot, attestationAttempt(t, attested, reviewing.Run))
	}
	replayTaskIssueEvent(t, r, client, reviewed, report.Event)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the work's done notice to arrive", func() bool {
		return slices.Contains(read(), taskEndNotice{"work", "done"})
	})
	var workEnds []record.NoticeTaskFinished
	for _, end := range ends() {
		if end.Task == "work" {
			workEnds = append(workEnds, end)
		}
	}
	if len(workEnds) != 1 || workEnds[0].Ended != "done" || !strings.HasSuffix(workEnds[0].Mark, "/"+start.Run) {
		t.Fatalf("after the attesting task passed the work's attempt %s the daemon wrote the work's ends %+v, want one done end, keyed by that attempt", start.Run, workEnds)
	}
	if told := slices.DeleteFunc(read(), func(end taskEndNotice) bool { return end != (taskEndNotice{"work", "done"}) }); len(told) != 1 {
		t.Fatalf("the architect received the work's done notice %d times, want once", len(told))
	}
	architectReadsNoAttemptOrLaunch(t, readTypedPlan(t, client, r.key), writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind),
		r.notices.acceptedOn(topic), worker.session, reviewer.session, start.BindingID, reviewing.BindingID)
}

func closeWaitsForTaskFinished(t *testing.T, r *tasksRig, noticeID int64) bool {
	t.Helper()
	held, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the close held by its task notice", func(ctx context.Context, tx pgx.Tx) ([]record.HeldRow, error) {
		return r.records.HeldRows(ctx, tx, r.cfg.Project, r.key, time.Now().UTC())
	})
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(held, func(row record.HeldRow) bool {
		if row.WaitsOn != noticeID || row.Kind != record.OutboxKindSupervise {
			return false
		}
		payload, err := record.DecodeOutboxPayload(row.OutboxRow)
		if err != nil {
			t.Fatal(err)
		}
		stop, ok := payload.(record.SuperviseRequest)
		return ok && stop.Role == claim.RoleArchitect && (stop.Op == "end_session" || stop.Op == "issue_close")
	})
}

// takePlanTask takes the prompt of plan task id from a worker of role on a typed-plan rig and
// starts its turn. The prompt must name the slot's current attempt of that role and a live launch
// on the worker's own session.
func takePlanTask(r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role) (*stepClaimant, reportTaskIdentity) {
	t := r.t
	t.Helper()
	var worker *stepClaimant
	var identity reportTaskIdentity
	var received shimwire.Prompt
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the "+id+" prompt", func() bool {
		r.attach()
		for _, c := range r.claims {
			if c.issue != r.key || c.role != role {
				continue
			}
			select {
			case p := <-c.prompts:
				text, body, ok := strings.Cut(p.Message, "\n\nTask report identity: ")
				if !ok || !strings.HasPrefix(text, "Work on task ") {
					continue
				}
				var named reportTaskIdentity
				if err := json.Unmarshal([]byte(body), &named); err != nil || named.Run == "" || named.Launch == 0 || named.BindingID != p.DeliveryID {
					t.Fatalf("the %s delivery lacks its launch identity: %+v (%v)", id, p, err)
				}
				view := readTypedPlan(t, client, r.key)
				attempt := attestationAttempt(t, view, named.Run)
				if attempt.Definition.ID != id {
					c.prompts <- p
					continue
				}
				slot := typedPlanSlot(t, view, id)
				if !attempt.Current || slot.Attempt != named.Run || attempt.Definition.Role != string(role) ||
					!slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
						return l.Number == named.Launch && !l.Retired && l.Session == c.session
					}) {
					t.Fatalf("the %s prompt names attempt %+v, want the current attempt of slot %+v launched on %s", id, attempt, slot, c.session)
				}
				worker, identity, received = c, named, p
				return true
			default:
			}
		}
		return false
	})
	if before, begun := worker.begunAt(received); begun {
		worker.awaitTurn(received, before)
	} else {
		worker.startTurn(received)
	}
	return worker, identity
}

func testTaskNoticeObservationOrder(t *testing.T, active, cancelled dispatch.WorkflowSnapshot) {
	t.Helper()
	first := typedPlanSlot(t, active, "remove")
	last := typedPlanSlot(t, cancelled, "remove")
	if first.Key == "" || first.Key != last.Key || first.Cancelled || !last.Cancelled || active.Revision >= cancelled.Revision ||
		last.Cancellation == nil || last.Cancellation.Version == nil {
		t.Fatalf("cannot replay the same slot before and after removal by a named plan write: active %+v at %d, cancelled %+v at %d",
			first, active.Revision, last, cancelled.Revision)
	}
	// restoredSameSlot reads the slot after a plan write restored it: active again and naming no
	// cancelling write, with the reason of its removal kept, as Dispatch's restore keeps it.
	restoredSameSlot := active
	restoredSameSlot.Revision = cancelled.Revision + 1
	restoredSameSlot.Tasks = slices.Clone(active.Tasks)
	restoredSameSlot.Tasks[slices.IndexFunc(restoredSameSlot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == last.Key })].CancelReason = last.CancelReason
	// cancellationReplayed reads the first cancellation again after the restoration, as a replayed or
	// stale wake does: the slot names the same cancelling write, so it is the same end.
	cancellationReplayed := cancelled
	cancellationReplayed.Revision = restoredSameSlot.Revision + 1
	anotherWrite := &dispatch.WorkflowTaskCancellation{PlanID: last.Cancellation.PlanID, Version: new(*last.Cancellation.Version + 2)}
	cancelledAnew := cancelled
	cancelledAnew.Revision = cancellationReplayed.Revision + 1
	cancelledAnew.Tasks = slices.Clone(cancelled.Tasks)
	cancelledAnew.Tasks[slices.IndexFunc(cancelledAnew.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == last.Key })].Cancellation = anotherWrite
	// reconciler starts a new issue worker on its own database, which has recorded Dispatch through
	// revision through. Its read reconciles one wake against view and wants the slot's notice writes.
	reconciler := func(t *testing.T, through int64) (*store.Pool, func(view dispatch.WorkflowSnapshot, at int64, want int) []record.Notice) {
		t.Helper()
		pool, records := isolatedOutboxPool(t), record.NewStore()
		issue := podIssueRecord()
		issue.Key, issue.Tree, issue.Project = active.Issue, active.Issue, active.Project
		issue.LastDispatchSeq = through
		issue.HandedOver = true
		putOutboxIssue(t, pool, records, issue)
		recordOutboxWrites(t, pool)
		w := &workflowRuntime{pool: pool, records: records, dispatchProject: issue.Project, log: quietLogger(), now: time.Now}
		var current dispatch.WorkflowSnapshot
		queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &current}, func(context.Context, dispatch.WorkflowSnapshot) error {
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return pool, func(view dispatch.WorkflowSnapshot, at int64, want int) []record.Notice {
			t.Helper()
			current = view
			if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue.Key, Revision: at, Reload: true}); err != nil {
				t.Fatal(err)
			}
			rows := writtenNotices(t, pool, issue.Key, taskFinishedKind)
			if len(rows) != want {
				t.Fatalf("reconciling wake %d against snapshot %d wrote %+v, want %d notices", at, view.Revision, rows, want)
			}
			return rows
		}
	}
	for _, observed := range []bool{false, true} {
		name := "restored before reconciliation"
		if observed {
			name = "restored after reconciliation"
		}
		t.Run(name, func(t *testing.T) {
			_, read := reconciler(t, cancelledAnew.Revision)
			var firstNotice record.Notice
			want := 0
			if observed {
				want = 1
				firstNotice = read(cancelled, cancelled.Revision, want)[0]
			}
			read(restoredSameSlot, cancelled.Revision, want)
			lastNotice := read(cancellationReplayed, cancellationReplayed.Revision, 1)[0]
			if lastNotice.TaskFinished == nil || lastNotice.TaskFinished.Task != last.ID || lastNotice.TaskFinished.Ended != "cancelled" {
				t.Fatalf("saved notice %+v does not name cancellation of %s", lastNotice, last.ID)
			}
			if got := carriedOf(lastNotice); got != namedBy(last.Cancellation) {
				t.Fatalf("the cancellation's notice carries %s, want the plan write Dispatch names as the one that cancelled the slot, %s", got, namedBy(last.Cancellation))
			}
			if observed && (!sameEnd(firstNotice.TaskFinished, *lastNotice.TaskFinished) || firstNotice.Reason != lastNotice.Reason) {
				t.Fatalf("reading the same cancellation after the restoration replaced its notice: first %+v, last %+v", firstNotice, lastNotice)
			}
			// A later plan write that removes the slot again is a second decision, told although
			// it names the same reason.
			anew := read(cancelledAnew, cancelledAnew.Revision, 2)
			if again := anew[1].TaskFinished; again == nil || again.Task != last.ID || again.Ended != "cancelled" ||
				again.Generation != lastNotice.TaskFinished.Generation || anew[1].Reason != lastNotice.Reason {
				t.Fatalf("the slot cancelled anew by version %d queued %+v after %+v, want the same end and reason told a second time", *anotherWrite.Version, anew[1], lastNotice)
			}
			if got := carriedOf(anew[1]); got != namedBy(anotherWrite) {
				t.Fatalf("the slot cancelled anew by version %d queued a notice carrying %s, want that write, %s: the plan's version at the read or the first write names another decision",
					*anotherWrite.Version, got, namedBy(anotherWrite))
			}
		})
	}
	// Dispatch keeps the slot when it launches the task again: the retry is a new attempt of the same
	// task, so a new attempt alone ends no new task. A second end is a second decision. A retry that
	// another plan write cancels is told as a cancellation of its own, with its own reason; a retry
	// that the same plan write cancels is that one decision read again, and the slot keeps its one
	// notice. Either alone passes with a key on the attempt or on the reason; the pair shows the key
	// follows the cancelling write.
	for _, tc := range []struct {
		name    string
		another bool
	}{
		{name: "cancelled again under a new attempt", another: true},
		{name: "cancelled again under a new attempt by the same plan write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const firstAttempt, retryAttempt = "remove-first-attempt", "remove-retry-attempt"
			retryReason := "Retire the retried check for another reason."
			attempt := func(id, previous string, current bool) dispatch.WorkflowAttempt {
				return dispatch.WorkflowAttempt{ID: id, Task: first.ID, TaskKey: first.Key, Previous: previous, Current: current}
			}
			// heldBy is view at revision with the slot held by the last of attempts and, when reason
			// and by are set, cancelled for that reason by that plan write.
			heldBy := func(view dispatch.WorkflowSnapshot, revision int64, reason *string, by *dispatch.WorkflowTaskCancellation,
				attempts ...dispatch.WorkflowAttempt) dispatch.WorkflowSnapshot {
				view.Revision = revision
				view.Tasks = slices.Clone(view.Tasks)
				slot := &view.Tasks[slices.IndexFunc(view.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == first.Key })]
				slot.Attempt = attempts[len(attempts)-1].ID
				if reason != nil {
					slot.CancelReason = reason
				}
				if by != nil {
					slot.Cancellation = by
				}
				view.Attempts = append(slices.Clone(view.Attempts), attempts...)
				return view
			}
			firstCancelled := heldBy(cancelled, cancelled.Revision, nil, nil, attempt(firstAttempt, "", false))
			// The retry runs on the restored slot, which keeps the first cancellation's reason.
			retried := heldBy(restoredSameSlot, cancelled.Revision+1, nil, nil, attempt(firstAttempt, "", false), attempt(retryAttempt, firstAttempt, true))
			retryCancelled := heldBy(cancelled, cancelled.Revision+2, nil, nil, attempt(firstAttempt, "", false), attempt(retryAttempt, firstAttempt, false))
			want := 1
			if tc.another {
				retryCancelled = heldBy(cancelled, cancelled.Revision+2, &retryReason, anotherWrite,
					attempt(firstAttempt, "", false), attempt(retryAttempt, firstAttempt, false))
				want = 2
			}
			pool, read := reconciler(t, retryCancelled.Revision)
			told := read(firstCancelled, firstCancelled.Revision, 1)[0]
			if told.TaskFinished == nil || told.TaskFinished.Task != last.ID || told.TaskFinished.Ended != "cancelled" ||
				!strings.HasSuffix(told.Reason, *last.CancelReason) {
				t.Fatalf("the first attempt's cancellation queued %+v, want the cancellation of %s with its reason %q", told, last.ID, *last.CancelReason)
			}
			if got := carriedOf(told); got != namedBy(last.Cancellation) {
				t.Fatalf("the first attempt's cancellation carries %s, want the plan write that cancelled it, %s", got, namedBy(last.Cancellation))
			}
			read(retried, retried.Revision, 1)
			read(retryCancelled, retryCancelled.Revision, want)
			read(firstCancelled, firstCancelled.Revision, want)
			read(retryCancelled, retryCancelled.Revision, want)
			pending := noticesIn(t, pool, "outbox", active.Issue, taskFinishedKind)
			if !tc.another {
				if len(pending) != 1 || !reflect.DeepEqual(pending[0], told) || strings.Contains(pending[0].Reason, retryReason) {
					t.Fatalf("after the same plan write cancelled the retry %s the outbox holds %+v, want only the notice of the first attempt's cancellation %+v: "+
						"a new attempt alone is no new end", retryAttempt, pending, told)
				}
				return
			}
			if len(pending) != 2 || !reflect.DeepEqual(pending[0], told) || pending[1].TaskFinished == nil || pending[1].TaskFinished.Task != last.ID ||
				pending[1].TaskFinished.Ended != "cancelled" || !strings.HasSuffix(pending[1].Reason, retryReason) {
				t.Fatalf("after version %d cancelled the retry %s the outbox holds %+v, want the first attempt's cancellation %+v and then the retry's, with its reason %q",
					*anotherWrite.Version, retryAttempt, pending, told, retryReason)
			}
			if got := carriedOf(pending[1]); got != namedBy(anotherWrite) {
				t.Fatalf("the retry's cancellation carries %s, want version %d's write that cancelled it, %s", got, *anotherWrite.Version, namedBy(anotherWrite))
			}
		})
	}
}

func replayTaskIssueEvent(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, after int64, kind string) {
	t.Helper()
	page, err := client.EventsPage(t.Context(), r.key, after)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range page.Events {
		var event struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == kind {
			publishTaskIssueEventAgain(t, r, event.ID, event.Type, raw)
			return
		}
	}
	t.Fatalf("Dispatch's issue log after sequence %d has no %s event to replay", after, kind)
}

// replayTaskIssueEventsAfter replays to the daemon each event of the issue's Dispatch log after
// sequence after, in order, as replayTaskIssueEvent replays one, and returns the type of each. It
// fails the test where the log holds none: a replay of nothing checks nothing.
func replayTaskIssueEventsAfter(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, after int64) []string {
	t.Helper()
	page, err := client.EventsPage(t.Context(), r.key, after)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, raw := range page.Events {
		var event struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		publishTaskIssueEventAgain(t, r, event.ID, event.Type, raw)
		kinds = append(kinds, event.Type)
	}
	if len(kinds) == 0 {
		t.Fatalf("Dispatch's issue log after sequence %d holds no event, so there is nothing to replay", after)
	}
	return kinds
}

// publishTaskIssueEventAgain publishes the Dispatch event id of type kind, whose body is raw, to
// the daemon once more, and returns once the daemon has settled it.
func publishTaskIssueEventAgain(t *testing.T, r *tasksRig, id int64, kind string, raw json.RawMessage) {
	t.Helper()
	topic := "notifications.dispatch.issue." + r.cfg.Project + "." + r.key + "." + kind
	r.publishEnvelope(topic, "dispatch", intake.DispatchEventID(id), string(raw))
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := stream.GetLastMsgForSubject(t.Context(), topic)
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon to settle the replayed "+kind+" event", func() bool {
		consumer, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= replayed.Sequence
	})
}

// taskFinishedPublishes keeps the task-finished notices of published: an architect's topic carries
// its other notices too.
func taskFinishedPublishes(t *testing.T, published []listenerPublish) []listenerPublish {
	t.Helper()
	var kept []listenerPublish
	for _, entry := range published {
		if entry.Payload == "" {
			continue
		}
		var notice taskFinishedPayload
		if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil {
			t.Fatalf("decode notice at %s: %v", entry.DedupeKey, err)
		}
		if notice.Kind == taskFinishedKind {
			kept = append(kept, entry)
		}
	}
	return kept
}

// attemptOrLaunchWord is a word or a field name that would show the architect an attempt, a launch
// or a session of a task.
var attemptOrLaunchWord = regexp.MustCompile(`(?i)attempt|launch|session|binding`)

// architectReadsNoAttemptOrLaunch fails the test where a task-finished notice shows the architect an
// attempt, a launch or a session of a task. The architect reads each notice's message and its
// payload, its reason among them. The one part left out is the payload's taskFinished.mark: it is
// the wire key of the end, which names the attempt or the release that end settled on. Each notice
// the daemon wrote and each task-finished notice the architect's topic accepted is read. None may
// hold an attempt ID, a launch's binding ID or a launch's session that Dispatch's view holds, nor
// any of named, nor a word or a field for an attempt, a launch or a session. A launch number is a
// bare number, which only such a word or field could tell from a version or a generation. It fails
// where it would read no notice or look for no name: a check of nothing is no pass.
func architectReadsNoAttemptOrLaunch(t *testing.T, view dispatch.WorkflowSnapshot, written []record.Notice, published []listenerPublish, named ...string) {
	t.Helper()
	forbidden := slices.Clone(named)
	for _, attempt := range view.Attempts {
		forbidden = append(forbidden, attempt.ID)
		for _, launch := range attempt.Launches {
			forbidden = append(forbidden, launch.BindingID, launch.Session)
		}
	}
	forbidden = slices.DeleteFunc(forbidden, func(name string) bool { return name == "" })
	var shown []string
	for _, notice := range written {
		if notice.TaskFinished == nil {
			t.Fatalf("a written task-finished notice carries no end: %+v", notice)
		}
		end := *notice.TaskFinished
		end.Mark = ""
		notice.TaskFinished = &end
		encoded, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		shown = append(shown, string(encoded))
	}
	accepted := taskFinishedPublishes(t, published)
	for _, entry := range accepted {
		var payload map[string]any
		if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
			t.Fatalf("decode notice at %s: %v", entry.DedupeKey, err)
		}
		if end, ok := payload["taskFinished"].(map[string]any); ok {
			delete(end, "mark")
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		shown = append(shown, entry.Message+"\n"+string(encoded))
	}
	if len(written) == 0 || len(accepted) == 0 || len(forbidden) == 0 {
		t.Fatalf("UNKNOWN: read %d written and %d accepted task-finished notices against %d attempt, launch and session names, so nothing is checked",
			len(written), len(accepted), len(forbidden))
	}
	for _, text := range shown {
		for _, name := range forbidden {
			if strings.Contains(text, name) {
				t.Fatalf("a task-finished notice shows the architect %q, an attempt, a launch or a session of a task: %s", name, text)
			}
		}
		if word := attemptOrLaunchWord.FindString(text); word != "" {
			t.Fatalf("a task-finished notice shows the architect the word %q, which names an attempt, a launch or a session: %s", word, text)
		}
	}
}

func TestASecondWriteOfAnEndTellsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)

	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: issue.LastDispatchSeq,
		Plan: &dispatch.WorkflowPlan{ID: restoredSlotPlan, Generation: 1, Source: "owner", Version: new(2), Tasks: []dispatch.WorkflowTask{{ID: "stay", Role: "implementer"}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "stay", Key: "kept-block", Role: "implementer", Ready: true},
			{ID: "remove", Key: "default/remove", Authored: true, Cancelled: true, ReadinessRevision: 2,
				CancelReason: new("The plan no longer needs the task."), Cancellation: cancelledBy(2)},
			{ID: "suggestion", Key: "default/suggestion", Cancelled: true, Attempt: "superseded"},
		},
	}
	reconcile := func() {
		t.Helper()
		w := &workflowRuntime{pool: pool, records: records, dispatchProject: issue.Project, log: quietLogger(), now: time.Now}
		queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error {
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue.Key, Reload: true}); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	written := writtenNotices(t, pool, issue.Key, taskFinishedKind)
	if len(written) != 1 || written[0].TaskFinished == nil ||
		written[0].TaskFinished.Task != "remove" || written[0].TaskFinished.Ended != "cancelled" || carriedOf(written[0]) != restoredSlotPlan+"/2" {
		t.Fatalf("first reconcile queued %+v, want only the removed task's cancellation, carrying the plan write that removed it", written)
	}
	reconcile()
	if replayed := writtenNotices(t, pool, issue.Key, taskFinishedKind); len(replayed) != 1 ||
		replayed[0].Reason != written[0].Reason || !sameEnd(replayed[0].TaskFinished, *written[0].TaskFinished) {
		t.Fatalf("a new receiver replaying the same terminal fact changed %+v into %+v", written, replayed)
	}

	// This is the same Dispatch slot in a later plan, even when its displayed ID changes. Its
	// cancellation stands as written, and its later completion is a different end of that slot,
	// which the architect is told as well.
	snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, dispatch.WorkflowTask{ID: "renamed", Role: "tester"})
	snapshot.Tasks[1] = dispatch.WorkflowTaskSlot{ID: "renamed", Key: "default/remove", Role: "tester", CompletedWithoutCommit: true}
	reconcile()
	completed := record.NoticeTaskFinished{Task: "renamed", Generation: 1, Ended: "done"}
	got := writtenNotices(t, pool, issue.Key, taskFinishedKind)
	if len(got) != 2 || !sameEnd(got[0].TaskFinished, *written[0].TaskFinished) ||
		!sameEnd(got[1].TaskFinished, completed) {
		t.Fatalf("a later outcome of the same slot wrote %+v, want its first notice %+v kept and its completion %+v added",
			got, written[0], completed)
	}
	reconcile()
	if again := writtenNotices(t, pool, issue.Key, taskFinishedKind); len(again) != 2 {
		t.Fatalf("replaying the completion of the same slot wrote %+v, want the two ends the slot has already told", again)
	}
}

// A done end is queued only where the daemon's finished rule holds and Dispatch's board reads the
// slot done. The work passes while the check that attests it has not attested that pass: the
// finished rule holds, but Dispatch reads the work passed, because the check can still fail it by
// name, so the architect is told nothing. Once the check's pass stands on the work's attempt,
// Dispatch reads both done, and each is told once, under the attempt it settled on. A slot
// Dispatch reads done with no pass of its own, as it reads every slot of a closed issue, is never
// told done. A slot with no state, from a Dispatch older than the state or one that did not
// project it, is told at its pass, as before.
func TestADoneEndWaitsForDispatchToReadTheTaskDone(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	issue.LastDispatchSeq = 12
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer"}
	check := dispatch.WorkflowTask{ID: "check", Role: "reviewer", Needs: []string{"work"}, Attests: []string{"work"}}
	idle := dispatch.WorkflowTask{ID: "idle", Role: "implementer"}
	legacy := dispatch.WorkflowTask{ID: "legacy", Role: "implementer"}
	view := dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: 11,
		Plan: &dispatch.WorkflowPlan{ID: restoredSlotPlan, Generation: 1, Source: "owner", Version: new(1),
			Tasks: []dispatch.WorkflowTask{work, check, idle, legacy}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "work", Key: "work-block", Role: "implementer", State: "passed", Attempt: "run-work"},
			{ID: "check", Key: "check-block", Role: "reviewer", State: "waiting", Ready: true, LaunchReady: true},
			{ID: "idle", Key: "idle-block", Role: "implementer", State: "done"},
			{ID: "legacy", Key: "legacy-block", Role: "implementer", Attempt: "run-legacy"},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "run-work", Task: "work", TaskKey: "work-block", Definition: work, Current: true, PassStands: true},
			{ID: "run-legacy", Task: "legacy", TaskKey: "legacy-block", Definition: legacy, Current: true, PassStands: true},
		},
	}
	// Each mark is spelled out here, not built the way the daemon builds it.
	told := func(read string, want ...record.NoticeTaskFinished) {
		t.Helper()
		got := writtenNotices(t, pool, issue.Key, taskFinishedKind)
		var ends []record.NoticeTaskFinished
		for _, notice := range got {
			if notice.TaskFinished != nil {
				ends = append(ends, *notice.TaskFinished)
			}
		}
		if len(got) != len(want) || slices.ContainsFunc(got, func(notice record.Notice) bool { return notice.TaskFinished == nil }) {
			t.Fatalf("after %s the daemon has written %+v, want %+v", read, ends, want)
		}
		for i := range want {
			if !sameEnd(got[i].TaskFinished, want[i]) {
				t.Fatalf("after %s the daemon has written %+v, want %+v", read, ends, want)
			}
		}
	}
	legacyDone := record.NoticeTaskFinished{Task: "legacy", Generation: 1, Ended: "done", Mark: issue.Key + "/done/legacy-block/run-legacy"}
	reconcileRestoredSlot(t, pool, records, issue, view, view.Revision)
	told("the work's pass that its check has not attested", legacyDone)

	// The check passes with the work's attempt as its attested input, and Dispatch reads both done.
	view.Revision = 12
	view.Tasks[0].State = "done"
	view.Tasks[1] = dispatch.WorkflowTaskSlot{ID: "check", Key: "check-block", Role: "reviewer", State: "done", Attempt: "run-check"}
	view.Attempts = append(view.Attempts, dispatch.WorkflowAttempt{ID: "run-check", Task: "check", TaskKey: "check-block", Definition: check,
		Current: true, PassStands: true, Inputs: []dispatch.WorkflowInput{{Attempt: "run-work", Attests: true}}})
	for _, read := range []string{"the check's pass on the work's attempt", "a replay of the check's pass"} {
		reconcileRestoredSlot(t, pool, records, issue, view, view.Revision)
		told(read, legacyDone,
			record.NoticeTaskFinished{Task: "work", Generation: 1, Ended: "done", Mark: issue.Key + "/done/work-block/run-work"},
			record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "done", Mark: issue.Key + "/done/check-block/run-check"})
	}
}

// The check task's slot keeps this key while version 2 of plan restoredSlotPlan removes the task
// (B2), version 3 restores it unchanged (A3) and version 4 removes it again (B4).
const (
	restoredSlotKey    = "check-block"
	restoredSlotReason = "Drop the extra check from the plan."
	restoredSlotPlan   = "5b2e7c1a-9d43-4f6e-8a10-2c7d9e3f4b61"
)

// cancelledBy names version of restoredSlotPlan as the plan write that cancelled a slot.
func cancelledBy(version int64) *dispatch.WorkflowTaskCancellation {
	return &dispatch.WorkflowTaskCancellation{PlanID: restoredSlotPlan, Version: new(version)}
}

type restoredSlotState int

const (
	restoredSlotActive restoredSlotState = iota
	restoredSlotCancelled
	restoredSlotFinished
)

// restoredSlotRead is Dispatch's workflow of issue at revision, with the check task in state. The
// plan is restoredSlotPlan at version 2, which removed the task, when it is cancelled, and at
// version 3, which restored it, otherwise. A slot that is not cancelled holds no reason here, as in
// a read before any removal; restoredSlotAfterRemoval gives it the reason that a restore keeps.
func restoredSlotRead(issue record.Issue, revision int64, state restoredSlotState) dispatch.WorkflowSnapshot {
	reason := restoredSlotReason
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer"}
	check := dispatch.WorkflowTask{ID: "check", Role: "tester"}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: revision,
		Plan: &dispatch.WorkflowPlan{ID: restoredSlotPlan, Generation: 1, Source: "owner", Version: new(3), Tasks: []dispatch.WorkflowTask{work, check}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "work", Key: "work-block", Role: "implementer"},
			{ID: "check", Key: restoredSlotKey, Role: "tester", Authored: true, Attempt: "run-check"},
		},
		Attempts: []dispatch.WorkflowAttempt{{ID: "run-check", Task: "check", TaskKey: restoredSlotKey, Definition: check, Current: true}},
	}
	switch state {
	case restoredSlotCancelled:
		snapshot.Plan.Tasks, snapshot.Plan.Version = []dispatch.WorkflowTask{work}, new(2)
		snapshot.Tasks[1] = dispatch.WorkflowTaskSlot{ID: "check", Key: restoredSlotKey, Role: "tester", Authored: true, Cancelled: true,
			CancelReason: &reason, Cancellation: cancelledBy(2)}
		snapshot.Attempts[0].Current = false
	case restoredSlotFinished:
		snapshot.Attempts[0].PassStands = true
	}
	return snapshot
}

// restoredSlotAfterRemoval is restoredSlotRead of the check slot, not cancelled, read after version
// 2 removed it and version 3 restored it: as Dispatch's restore does, the slot keeps the reason of
// the removal, and names no cancelling write.
func restoredSlotAfterRemoval(issue record.Issue, revision int64, state restoredSlotState) dispatch.WorkflowSnapshot {
	snapshot := restoredSlotRead(issue, revision, state)
	snapshot.Tasks[1].CancelReason = new(restoredSlotReason)
	return snapshot
}

// reconcileRestoredSlot runs the wake of Dispatch revision at in a new issue worker, which reads view.
func reconcileRestoredSlot(t *testing.T, pool *store.Pool, records record.Store, issue record.Issue, view dispatch.WorkflowSnapshot, at int64) {
	t.Helper()
	w := &workflowRuntime{pool: pool, records: records, dispatchProject: issue.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &view}, func(context.Context, dispatch.WorkflowSnapshot) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue.Key, Revision: at, Reload: true}); err != nil {
		t.Fatalf("reconcile the wake of revision %d against Dispatch's revision %d: %v", at, view.Revision, err)
	}
}

// restoredSlotNoticeSpent reports whether the check slot's task-finished notice of ended is spent:
// "cancelled" is the removal at B2, "cancelled again" the removal at B4, "done" and "stopped" any
// done or stopped end of the slot. Each mark key, or the part of it read, is spelled out here, not
// built the way the daemon builds it: a probe that shares the production expression moves with a
// change to it and can never report one. A done or stopped end of the slot is read by the start
// that every key of that kind of end of the slot shares: two such ends differ only in what follows
// the slot key, the attempt or the release each settled on, and the probe asks whether any is spent.
func restoredSlotNoticeSpent(t *testing.T, pool *store.Pool, records record.Store, issue, ended string) bool {
	t.Helper()
	key := map[string]string{
		"cancelled":       issue + "/check-block/cancellation/5b2e7c1a-9d43-4f6e-8a10-2c7d9e3f4b61/2",
		"cancelled again": issue + "/check-block/cancellation/5b2e7c1a-9d43-4f6e-8a10-2c7d9e3f4b61/4",
	}[ended]
	start := map[string]string{
		"done":    issue + "/done/" + restoredSlotKey,
		"stopped": issue + "/stopped/" + restoredSlotKey,
	}[ended]
	if key == "" && start == "" {
		t.Fatalf("no mark key is spelled out for the end %q", ended)
	}
	spent, err := store.ReadOnly(t.Context(), pool, "read whether the slot's notice is spent", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if key != "" {
			return records.Processed(ctx, tx, "dispatch-task-finished", key)
		}
		var found bool
		err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and starts_with(event_id, $2))`,
			"dispatch-task-finished", start).Scan(&found)
		return found, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return spent
}

// The task was active when the daemon first read it, so it did not end: the daemon tells no
// cancellation and keeps the slot's one notice for the task's real end.
func TestASlotRestoredBeforeTheFirstReadTellsOnlyItsFinish(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	removed := restoredSlotRead(issue, 11, restoredSlotCancelled)
	restored := restoredSlotAfterRemoval(issue, 12, restoredSlotActive)
	finished := restoredSlotAfterRemoval(issue, 13, restoredSlotFinished)
	issue.LastDispatchSeq = finished.Revision
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)

	// Dispatch restored the identical slot (A3) before the daemon read the removal (B2), so the
	// wakes of both revisions read the restored slot. Dispatch clears the cancelling plan write on
	// restore; the daemon reads that write only on a cancelled slot, so a restored slot that still
	// named it would tell nothing either, and the restoration needs no code of its own.
	reconcileRestoredSlot(t, pool, records, issue, restored, removed.Revision)
	reconcileRestoredSlot(t, pool, records, issue, restored, restored.Revision)
	stale := restoredSlotAfterRemoval(issue, restored.Revision, restoredSlotActive)
	stale.Tasks[1].Cancellation = cancelledBy(2)
	reconcileRestoredSlot(t, pool, records, issue, stale, restored.Revision)
	if got := writtenNotices(t, pool, issue.Key, taskFinishedKind); len(got) != 0 {
		t.Fatalf("the wakes of the removal and the restoration wrote %+v, want no notice: the task is active", got)
	}
	if restoredSlotNoticeSpent(t, pool, records, issue.Key, "cancelled") || restoredSlotNoticeSpent(t, pool, records, issue.Key, "done") {
		t.Fatal("the wakes of the removal and the restoration spent one of the slot's notices before the task ended")
	}

	reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
	reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
	want := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "done"}
	if got := writtenNotices(t, pool, issue.Key, taskFinishedKind); len(got) != 1 ||
		!sameEnd(got[0].TaskFinished, want) || got[0].Reason != "Task check of "+issue.Key+" is done." {
		t.Fatalf("the restored task's finish wrote %+v, want one notice, of %+v", got, want)
	}
	// The finish spends the slot's done mark, which the probe above read as unspent, so that probe
	// can see a spent mark.
	if !restoredSlotNoticeSpent(t, pool, records, issue.Key, "done") {
		t.Fatal("the finish's notice left the slot's done mark unspent, so the probe for an early spend cannot see one")
	}
}

// A cancellation the daemon committed before Dispatch restored its slot stays as it was written.
// Its first send fails; the restoration and the replays of the removal leave its one row, which
// then arrives once, with the key and bytes of its first send. The restored task then runs to a
// pass, whose completion reaches the architect after it under a key of its own, and replaying that
// wake adds nothing.
func TestACancellationReadBeforeItsSlotIsRestoredArrivesOnceAsFirstSent(t *testing.T) {
	t.Parallel()
	d := newArchitectDelivery(t, 13)
	pool, records, issue, listener, topic := d.pool, d.records, d.issue, d.listener, d.topic
	removed := restoredSlotRead(issue, 11, restoredSlotCancelled)
	restored := restoredSlotRerun(issue, 12, false)
	finished := restoredSlotRerun(issue, 13, true)
	run, rows, pending := d.run, d.rows, d.pending
	want := restoredSlotCancelledEnd(2)
	wantReason := "Task check of " + issue.Key + " is cancelled. " + restoredSlotReason

	// The daemon reads the removal (B2) and commits its cancellation. A lost acknowledgement
	// replays the wake while Dispatch still shows B2.
	reconcileRestoredSlot(t, pool, records, issue, removed, removed.Revision)
	reconcileRestoredSlot(t, pool, records, issue, removed, removed.Revision)
	written := rows()
	if len(written) != 1 || !sameEnd(written[0].TaskFinished, want) || written[0].Reason != wantReason {
		t.Fatalf("reading the removal twice wrote %+v, want one notice of %+v with reason %q", written, want, wantReason)
	}
	var id int64
	var createdAt time.Time
	if err := pool.QueryRow(t.Context(), `select id, created_at from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		issue.Key, string(record.OutboxKindNotice), taskFinishedKind).Scan(&id, &createdAt); err != nil {
		t.Fatalf("read the cancellation's outbox row: %v", err)
	}
	firstKey := record.OutboxPublishKey(id, createdAt)

	listener.refuseFirstOf(topic, noticeSummary(record.TaskFinishedNotice, issue.Key), 1)
	d.clock = time.Now().UTC()
	run("for the cancellation's first send")
	refused := listener.refusedOn(topic)
	if accepted := listener.acceptedOn(topic); len(refused) != 1 || len(accepted) != 0 || refused[0].DedupeKey != firstKey {
		t.Fatalf("the first send was refused as %+v and accepted as %+v, want one refused send under %s", refused, accepted, firstKey)
	}

	// Dispatch restores the identical slot (A3). The daemon reads it, and the wake of the removal
	// is replayed against it.
	reconcileRestoredSlot(t, pool, records, issue, restored, restored.Revision)
	reconcileRestoredSlot(t, pool, records, issue, restored, removed.Revision)
	if got := rows(); len(got) != 1 || !sameEnd(got[0].TaskFinished, want) || got[0].Reason != wantReason {
		t.Fatalf("the restoration and the replayed removal changed the written notices from %+v to %+v", written, got)
	}
	if left := pending(); left != 1 {
		t.Fatalf("%d task-finished rows wait after the restoration, want the committed cancellation's one row", left)
	}

	d.clock = d.clock.Add(fault.BackoffMost + time.Second)
	run("to retry the cancellation")
	run("once more after the retry")
	accepted := listener.acceptedOn(topic)
	if len(accepted) != 1 {
		t.Fatalf("the architect received %+v, want the cancellation once", accepted)
	}
	if got := accepted[0]; got.DedupeKey != firstKey || got.Payload != refused[0].Payload || got.Message != refused[0].Message {
		t.Fatalf("the cancellation arrived as %+v after its first send %+v, want the first send's key %s and bytes", got, refused[0], firstKey)
	}
	var delivered record.Notice
	if err := json.Unmarshal([]byte(accepted[0].Payload), &delivered); err != nil {
		t.Fatal(err)
	}
	if !sameEnd(delivered.TaskFinished, want) || delivered.Reason != wantReason {
		t.Fatalf("the architect received %+v, want the cancellation of %+v with reason %q", delivered, want, wantReason)
	}
	if got := carriedCancellations(t, accepted[0].Payload); !slices.Equal(got, []string{restoredSlotPlan + "/2"}) {
		t.Fatalf("the delivered cancellation carries %q, want %s/2, the plan write that removed the task", got, restoredSlotPlan)
	}
	if left := pending(); left != 0 || len(rows()) != 1 {
		t.Fatalf("%d task-finished rows wait and %d were written after the delivery, want none waiting and one written", left, len(rows()))
	}

	// The restored task runs to a standing pass. Its completion is a different end of the same
	// slot, so it is queued behind the cancellation and reaches the architect as well.
	reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
	reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
	wantDone := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "done"}
	wantDoneReason := "Task check of " + issue.Key + " is done."
	if got := rows(); len(got) != 2 || !sameEnd(got[1].TaskFinished, wantDone) || got[1].Reason != wantDoneReason {
		t.Fatalf("the completion of the restored task wrote %+v, want the cancellation and then %+v", got, wantDone)
	}
	d.clock = d.clock.Add(fault.BackoffMost + time.Second)
	run("to deliver the completion")
	run("once more after the completion")
	accepted = listener.acceptedOn(topic)
	if len(accepted) != 2 {
		t.Fatalf("the architect received %+v, want the cancellation and the completion: the completion was never delivered", accepted)
	}
	var arrived record.Notice
	if err := json.Unmarshal([]byte(accepted[1].Payload), &arrived); err != nil {
		t.Fatal(err)
	}
	if !sameEnd(arrived.TaskFinished, wantDone) || arrived.Reason != wantDoneReason ||
		accepted[1].DedupeKey == "" || accepted[1].DedupeKey == firstKey {
		t.Fatalf("the completion arrived as %+v under key %q, want %+v under a key of its own, not the cancellation's %s",
			arrived, accepted[1].DedupeKey, wantDone, firstKey)
	}
	if got := carriedCancellations(t, accepted[1].Payload); !slices.Equal(got, []string{"none"}) {
		t.Fatalf("the delivered completion carries the cancellation %q, want none: only a cancelled end names a plan write", got)
	}
	if accepted[0].DedupeKey != firstKey || accepted[0].Payload != refused[0].Payload {
		t.Fatalf("the completion changed what the architect holds of the cancellation into %+v, want its first send %+v", accepted[0], refused[0])
	}

	reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
	d.clock = d.clock.Add(fault.BackoffMost + time.Second)
	run("after the completion's wake was replayed")
	if got, left := listener.acceptedOn(topic), pending(); len(got) != 2 || left != 0 || len(rows()) != 2 {
		t.Fatalf("replaying the completion left the architect with %+v, %d rows waiting and %d written, want two received, none waiting and two written",
			got, left, len(rows()))
	}
}

// architectDelivery is an isolated issue that has recorded Dispatch through, whose working
// architect's session a real notice listener holds, with an outbox that delivers to that listener on
// a clock the test moves.
type architectDelivery struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	issue    record.Issue
	listener *noticeListener
	topic    string
	runner   *outbox
	clock    time.Time
}

func newArchitectDelivery(t *testing.T, through int64) *architectDelivery {
	t.Helper()
	d := &architectDelivery{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(), issue: podIssueRecord(),
		listener: newNoticeListener(), clock: time.Now().UTC()}
	d.issue.HandedOver = true
	d.issue.LastDispatchSeq = through
	putOutboxIssue(t, d.pool, d.records, d.issue)
	recordOutboxWrites(t, d.pool)
	const session = "ses_architect"
	architects, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := mustClaimToken(t, d.issue.Key, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, architects, t.Context(), supervise.Claim{
		Token: architect, Project: "legion", Tree: d.issue.Tree, Issue: d.issue.Key, Role: claim.RoleArchitect,
		State: supervise.StateWorking, Session: session,
	}); err != nil {
		t.Fatalf("create the working architect: %v", err)
	}
	d.listener.holds(string(architect), session)
	server := httptest.NewServer(d.listener)
	t.Cleanup(server.Close)
	now := func() time.Time { return d.clock }
	d.runner = &outbox{pool: d.pool, records: d.records, dispatchProject: d.issue.Project, project: "legion", log: quietLogger(),
		notices: notify.New(server.URL, ""), supervisor: architects, now: now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	d.topic = architectTopic(t, d.issue.Key)
	return d
}

// read runs the wake of Dispatch revision at in a new issue worker, which reads view.
func (d *architectDelivery) read(view dispatch.WorkflowSnapshot, at int64) {
	d.t.Helper()
	reconcileRestoredSlot(d.t, d.pool, d.records, d.issue, view, at)
}

func (d *architectDelivery) run(what string) {
	d.t.Helper()
	if err := d.runner.RunOnce(d.t.Context()); err != nil {
		d.t.Fatalf("run the outbox %s: %v", what, err)
	}
}

func (d *architectDelivery) rows() []record.Notice {
	d.t.Helper()
	return writtenNotices(d.t, d.pool, d.issue.Key, taskFinishedKind)
}

func (d *architectDelivery) pending() int {
	d.t.Helper()
	var count int
	if err := d.pool.QueryRow(d.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		d.issue.Key, string(record.OutboxKindNotice), taskFinishedKind).Scan(&count); err != nil {
		d.t.Fatalf("count the pending task-finished rows: %v", err)
	}
	return count
}

// Two cancellations of one slot around its restoration are two decisions, each the plan write that
// removed the task, so the architect is told both: also where both name the same reason and the two
// notices read the same. Every write is real, on a real Dispatch: the daemon reads each wake from
// Dispatch, reconciles it and delivers to the architect's listener. Version 2 removes the check for
// one reason, version 3 restores it unchanged, so it waits again for the work it checks, and version
// 4 removes it again, in one arm for the same reason and in the other for another reason. A key
// that cannot tell two decisions apart passes the second arm alone. Dispatch keeps a task's slot
// only across an unbroken run of its block in the plan document (docs.AddVersionTaskIdentities), and
// the architect's register_plan selects every task block of the document, so each removal keeps the
// check's block in the document and selects the plan without it through Dispatch's plan route, the
// write register_plan itself makes; version 3 is the architect's register_plan of the whole
// document. The second cancellation's first send is refused. A replay of version 4's write, a replay
// of the wake of each cancellation and a later plan edit (version 5) that cancels nothing add
// nothing, and the second arrives once, under the key of its first send, beside the first under a
// key of its own.
func TestASlotCancelledAgainAfterItsRestorationTellsBothCancellations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason string }{
		{name: "for the same reason", reason: restoredSlotReason},
		{name: "for another reason", reason: "Drop the check again: the plan no longer tests the widget."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, client := newTypedPlanRig(t)
			recordOutboxWrites(t, r.st.Pool())
			architect := r.worker(claim.RoleArchitect)
			topic := notify.RoleTopicPrefix + string(architect.token)
			rows := func() []record.Notice { return writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) }
			const work = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nDo the work.\n:::\n"
			dependency := "dispatch://" + r.key + "/artifact/plan-md#b-work"
			check := fmt.Sprintf("\n:::plan_task{#check role=\"tester\" needs=%q attests=%q}\nCheck the work.\n:::\n", dependency, dependency)
			artifact := r.document("plan.md", work+check)
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register the authored task plan: %d %s", status, body)
			}
			approveTypedPlan(r)
			// wake moves the issue after Dispatch revision after and replays that event to the daemon,
			// which returns once the daemon has settled it: a plan write moves no issue's sequence.
			wake := func(after int64, title string) {
				t.Helper()
				r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": title}, http.StatusOK, nil)
				replayTaskIssueEvent(t, r, client, after, "issue.updated")
			}
			// selected reads Dispatch's workflow after the write of version, fails the test unless
			// Dispatch selects that version, and has the daemon read the write's wake.
			selected := func(version int) dispatch.WorkflowSnapshot {
				t.Helper()
				view := readTypedPlan(t, client, r.key)
				if view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != version {
					t.Fatalf("after the write of version %d Dispatch selects %+v", version, view.Plan)
				}
				wake(view.Revision, fmt.Sprintf("Plan version %d is selected", version))
				return view
			}
			// register has the architect register body, which holds the block of every task, as the
			// next version of the plan through the daemon's register_plan, and returns the version and
			// Dispatch's workflow after the write, once the daemon has read the write's wake.
			register := func(body string) (int, dispatch.WorkflowSnapshot) {
				t.Helper()
				doc := r.upload("plan.md", body, r.live(artifact).Token)
				request := api.PlanRegisterRequest{GrantID: architect.grant(), Issue: r.key, ArtifactID: doc.id, Version: doc.version}
				if status, answer := r.d.request(http.MethodPost, "/legion/v1/plans/register", request, false); status != http.StatusOK {
					t.Fatalf("register the authored plan version %d: %d %s", doc.version, status, answer)
				}
				return doc.version, selected(doc.version)
			}
			// withoutCheck uploads body, which keeps the check's block, as the next version of the
			// document and selects that version as the plan with the work task alone, cancelling what
			// cancellations name, through Dispatch's plan route as register_plan writes it: the same
			// plan, generation and group, the work task as Dispatch holds it, and the architect's plan
			// attempt where one holds the plan. It returns the write, the version and Dispatch's
			// workflow after the write, once the daemon has read the write's wake.
			withoutCheck := func(body string, cancellations ...report.PlanTaskCancellation) (dispatch.TaskPlanWrite, int, dispatch.WorkflowSnapshot) {
				t.Helper()
				current := readTypedPlan(t, client, r.key)
				var kept []dispatch.WorkflowTask
				for _, task := range current.Plan.Tasks {
					if task.ID != "work" {
						continue
					}
					task.DependencyInputs = nil
					if task.Needs == nil {
						task.Needs = []string{}
					}
					kept = append(kept, task)
				}
				if len(kept) != 1 {
					t.Fatalf("the selected plan %+v holds no work task to keep", current.Plan)
				}
				doc := r.upload("plan.md", body, r.live(artifact).Token)
				write := dispatch.TaskPlanWrite{Generation: uint64(current.Plan.Generation), Source: "owner", Group: current.Plan.Group,
					PlanDocument: &dispatch.PlanDocument{ArtifactID: doc.id, Version: doc.version}, Tasks: kept, Cancellations: cancellations}
				if held := current.PlanTask; held != nil && held.Attempt != "" {
					write.PlanAttempt, write.ArchitectSession = held.Attempt, architect.session
				}
				if plan, err := client.PutTaskPlan(t.Context(), r.key, current.Plan.ID, write); err != nil || plan.Version == nil || *plan.Version != doc.version {
					t.Fatalf("select version %d of the plan without the check: %+v, %v", doc.version, plan, err)
				}
				return write, doc.version, selected(doc.version)
			}
			// removal is the slot of the check task in view, cancelled for reason by version of the plan.
			removal := func(view dispatch.WorkflowSnapshot, version int, reason string) dispatch.WorkflowTaskSlot {
				t.Helper()
				slot := typedPlanSlot(t, view, "check")
				if !slot.Cancelled || slot.CancelReason == nil || *slot.CancelReason != reason || slot.Cancellation == nil ||
					slot.Cancellation.PlanID != view.Plan.ID || slot.Cancellation.Version == nil || *slot.Cancellation.Version != int64(version) {
					t.Fatalf("after version %d Dispatch's check slot is %+v naming %+v, want it cancelled for %q by version %d of plan %s",
						version, slot, slot.Cancellation, reason, version, view.Plan.ID)
				}
				return slot
			}
			// ends keeps the task-finished notices of published: the architect's topic carries its
			// catch-up notices too.
			ends := func(published []listenerPublish) []listenerPublish {
				t.Helper()
				var kept []listenerPublish
				for _, entry := range published {
					if entry.Payload == "" {
						continue
					}
					var notice taskFinishedPayload
					if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil {
						t.Fatalf("decode notice at %s: %v", entry.DedupeKey, err)
					}
					if notice.Kind == taskFinishedKind {
						kept = append(kept, entry)
					}
				}
				return kept
			}
			delivered := func(what string, want int) []listenerPublish {
				t.Helper()
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, what, func() bool {
					return len(ends(r.notices.acceptedOn(topic))) >= want
				})
				return ends(r.notices.acceptedOn(topic))
			}

			// Version 2 removes the check, which waits for the work it checks.
			if slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "check"); slot.Cancelled || slot.Ready || slot.Attempt != "" {
				t.Fatalf("the registered check slot reads %+v, want it waiting for the work it checks", slot)
			}
			_, first, removed := withoutCheck(work+check+"\nVersion 2 leaves the check out of the plan.\n",
				report.PlanTaskCancellation{Task: "check", Reason: restoredSlotReason})
			firstSlot := removal(removed, first, restoredSlotReason)
			if got := rows(); len(got) != 1 {
				t.Fatalf("the first cancellation wrote %+v, want one notice", got)
			}
			told := delivered("the first cancellation to arrive", 1)

			// Version 3, the architect's register_plan of the whole document, restores the slot
			// unchanged. Dispatch clears the cancelling write, and the restoration's wake tells nothing.
			restoredVersion, restored := register(work + check)
			if slot := typedPlanSlot(t, restored, "check"); slot.Cancelled || slot.Cancellation != nil || slot.Key != firstSlot.Key {
				t.Fatalf("after version %d Dispatch's check slot is %+v, want the slot %s restored and naming no cancelling write",
					restoredVersion, slot, firstSlot.Key)
			}
			if got := rows(); len(got) != 1 {
				t.Fatalf("the restoration wrote %+v, want the first cancellation's one notice: the task waits again", got)
			}

			// Version 4 removes the restored slot again. Its notice's first send is refused.
			r.notices.refuseFirstOf(topic, noticeSummary(taskFinishedKind, r.key), 1)
			again, second, recancelled := withoutCheck(work+check+"\nVersion 4 leaves the check out of the plan again.\n",
				report.PlanTaskCancellation{Task: "check", Reason: tc.reason})
			if got := rows(); len(got) != 2 {
				t.Fatalf("the slot cancelled a second time, by version %d after version %d restored it, wrote %d notice(s), %+v; want 2, one for each plan write that cancelled it",
					second, restoredVersion, len(got), got)
			}
			secondSlot := removal(recancelled, second, tc.reason)
			if secondSlot.Key != firstSlot.Key {
				t.Fatalf("version %d cancelled the slot %s, want the slot %s that version %d cancelled and version %d restored",
					second, secondSlot.Key, firstSlot.Key, first, restoredVersion)
			}
			delivered("the second cancellation to arrive after its refused send", 2)

			// A replay of version 4's write, a replay of the wake of each cancellation, and a later
			// plan edit that cancels nothing: none is a new end.
			if plan, err := client.PutTaskPlan(t.Context(), r.key, recancelled.Plan.ID, again); err != nil || plan.Version == nil || *plan.Version != second {
				t.Fatalf("replay the write of version %d: %+v, %v", second, plan, err)
			}
			replayTaskIssueEvent(t, r, client, removed.Revision, "issue.updated")
			replayTaskIssueEvent(t, r, client, recancelled.Revision, "issue.updated")
			_, edit, edited := withoutCheck(work + check + "\nThe work no longer needs a separate check.\n")
			if slot := typedPlanSlot(t, edited, "check"); !slot.Cancelled || slot.Cancellation == nil || namedBy(slot.Cancellation) != namedBy(secondSlot.Cancellation) {
				t.Fatalf("after the plan edit of version %d Dispatch's check slot is %+v naming %+v, want it still cancelled by version %d",
					edit, slot, slot.Cancellation, second)
			}
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the outbox to hold no task-finished row of "+r.key, func() bool {
				return len(noticesIn(t, r.st.Pool(), "outbox", r.key, taskFinishedKind)) == 0
			})

			plan := removed.Plan.ID
			cancelled := []record.NoticeTaskFinished{
				{Task: "check", Generation: uint64(removed.Plan.Generation), Ended: "cancelled",
					Cancellation: &record.NoticeCancellation{PlanID: plan, Version: int64(first)}},
				{Task: "check", Generation: uint64(recancelled.Plan.Generation), Ended: "cancelled",
					Cancellation: &record.NoticeCancellation{PlanID: plan, Version: int64(second)}},
			}
			reasons := []string{
				"Task check of " + r.key + " is cancelled. " + restoredSlotReason,
				"Task check of " + r.key + " is cancelled. " + tc.reason,
			}
			written := rows()
			if len(written) != 2 {
				t.Fatalf("after the replays and the plan edit the daemon has written %+v, want the two cancellations alone", written)
			}
			for i, row := range written {
				if !sameEnd(row.TaskFinished, cancelled[i]) || row.Reason != reasons[i] {
					t.Fatalf("notice %d of the slot's cancellations is %+v, want %+v with reason %q", i, row, cancelled[i], reasons[i])
				}
			}
			accepted := ends(r.notices.acceptedOn(topic))
			refused := ends(r.notices.refusedOn(topic))
			if len(accepted) != 2 || len(refused) != 1 || accepted[0] != told[0] || accepted[1].DedupeKey != refused[0].DedupeKey ||
				accepted[1].Payload != refused[0].Payload || accepted[1].DedupeKey == accepted[0].DedupeKey {
				t.Fatalf("the architect received %+v after the refused send %+v, want the first cancellation as first sent, %+v, then the second "+
					"under the key and bytes of its refused send, a key that is not the first's", accepted, refused, told[0])
			}
			for i, publish := range accepted {
				var notice record.Notice
				if err := json.Unmarshal([]byte(publish.Payload), &notice); err != nil {
					t.Fatal(err)
				}
				if !sameEnd(notice.TaskFinished, cancelled[i]) || notice.Reason != reasons[i] {
					t.Fatalf("delivered notice %d is %+v, want %+v with reason %q", i, notice, cancelled[i], reasons[i])
				}
				t.Logf("delivered %d: dedupe_key %q message %q payload %s", i, publish.DedupeKey, publish.Message, publish.Payload)
			}
			wantCarried := []string{fmt.Sprintf("%s/%d", plan, first), fmt.Sprintf("%s/%d", plan, second)}
			if got := deliveredCancellations(t, accepted); !slices.Equal(got, wantCarried) {
				t.Fatalf("the two delivered cancellations carry %q, want %q: each the plan write that removed the task that time", got, wantCarried)
			}
			if got := []string{namedBy(firstSlot.Cancellation), namedBy(secondSlot.Cancellation)}; !slices.Equal(got, wantCarried) {
				t.Fatalf("Dispatch names the writes that cancelled the slot %q, want %q", got, wantCarried)
			}
			// The marks are spelled out here, not built the way the daemon builds them.
			for _, version := range []int{first, second} {
				mark := r.key + "/" + firstSlot.Key + "/cancellation/" + plan + "/" + fmt.Sprint(version)
				spent, err := store.ReadOnly(t.Context(), r.st.Pool(), "read a cancellation's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return r.records.Processed(ctx, tx, "dispatch-task-finished", mark)
				})
				if err != nil || !spent {
					t.Fatalf("the mark %s of the cancellation by version %d is spent=%t (%v), want it spent, so a replay of that wake tells nothing", mark, version, spent, err)
				}
			}
			architectReadsNoAttemptOrLaunch(t, readTypedPlan(t, client, r.key), written, r.notices.acceptedOn(topic), architect.session)
		})
	}
}

// restoredSlotCancelledEnd is the end of the check task cancelled by version of restoredSlotPlan,
// at plan generation 1.
func restoredSlotCancelledEnd(version int64) record.NoticeTaskFinished {
	return record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "cancelled",
		Cancellation: &record.NoticeCancellation{PlanID: restoredSlotPlan, Version: version}}
}

// A cancellation the daemon first reads after a later plan edit carries the plan write that cancelled
// the slot, not the plan's version at the read: the edit (version 5) decided nothing about the slot,
// which Dispatch still names as removed by version 4. The notice the architect receives and the mark
// the daemon spends both name version 4, as a read before the edit would have.
func TestACancellationFirstReadAfterALaterPlanEditCarriesTheWriteThatCancelledIt(t *testing.T) {
	t.Parallel()
	d := newArchitectDelivery(t, 14)
	edited := restoredSlotRecancelled(d.issue, 14, restoredSlotReason)
	edited.Plan.Generation, edited.Plan.Version = 2, new(5)
	d.read(edited, edited.Revision)
	d.read(edited, edited.Revision)
	d.clock = time.Now().UTC()
	d.run("for the cancellation")
	want := restoredSlotCancelledEnd(4)
	want.Generation = 2
	if rows := d.rows(); len(rows) != 1 || !sameEnd(rows[0].TaskFinished, want) {
		carried := make([]string, 0, len(rows))
		for _, row := range rows {
			carried = append(carried, carriedOf(row))
		}
		t.Fatalf("the cancellation first read under plan version 5 wrote %d notice(s) carrying %q, want one notice carrying %s/4, %+v: "+
			"it carries the write that cancelled the slot, not the plan's version at the read", len(rows), carried, restoredSlotPlan, want)
	}
	if got := deliveredCancellations(t, d.listener.acceptedOn(d.topic)); !slices.Equal(got, []string{restoredSlotPlan + "/4"}) {
		t.Fatalf("the architect received the cancellation carrying %q, want %s/4, the plan write that removed the task", got, restoredSlotPlan)
	}
	if !restoredSlotNoticeSpent(t, d.pool, d.records, d.issue.Key, "cancelled again") {
		t.Fatal("the cancellation's mark under version 4 is unspent, so another read of the slot would tell it again")
	}
}

// A default plan's own version is zero, and a cancellation by that version is as real as any other:
// the architect is told it once. An authored removal that names no reason is told too, keyed by the
// plan write that removed it: the reason is the notice's text, not its trigger. A cancelled slot that
// names no plan write, or one with no version or a plan that is no UUID, is told nothing, and the
// daemon spends no notice mark for it: any key it gave that slot would be made up. Each such slot is
// warned of once, and again only once Dispatch has cancelled it anew. A superseded default suggestion
// is no cancellation decision and is neither told nor warned of.
func TestACancellationByVersionZeroIsToldAndOneNamingNoPlanWriteIsWarnedOf(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)
	logs := &syncBuffer{}
	const plan = "0c6f1e2d-7a8b-4c9d-8e0f-1a2b3c4d5e6f"
	reason := "The default plan no longer checks the widget."
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: issue.LastDispatchSeq,
		Plan: &dispatch.WorkflowPlan{ID: plan, Generation: 1, Source: "default", Version: new(0), Tasks: []dispatch.WorkflowTask{{ID: "stay", Role: "implementer"}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "stay", Key: "default/stay", Role: "implementer", Ready: true},
			{ID: "check", Key: "default/check", Role: "tester", Cancelled: true, ReadinessRevision: 2,
				CancelReason: &reason, Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: plan, Version: new(int64(0))}},
			{ID: "unnamed", Key: "unnamed-block", Role: "tester", Authored: true, Cancelled: true, ReadinessRevision: 3},
			{ID: "unversioned", Key: "unversioned-block", Role: "tester", Authored: true, Cancelled: true, ReadinessRevision: 3,
				CancelReason: &reason, Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: plan}},
			{ID: "misnamed", Key: "misnamed-block", Role: "tester", Authored: true, Cancelled: true, ReadinessRevision: 3,
				CancelReason: &reason, Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: "plan-7", Version: new(int64(7))}},
			{ID: "suggestion", Key: "default/suggestion", Role: "tester", Cancelled: true, ReadinessRevision: 2},
			// An authored plan removed this task and named no reason: the end is told all the same,
			// keyed by the plan write that removed it. The reason is the notice's text, not its trigger.
			{ID: "reasonless", Key: "reasonless-block", Role: "tester", Authored: true, Cancelled: true, ReadinessRevision: 3,
				Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: plan, Version: new(int64(3))}},
		},
	}
	reconcile := func() {
		t.Helper()
		w := &workflowRuntime{pool: pool, records: records, dispatchProject: issue.Project, log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now}
		queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error {
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue.Key, Reload: true}); err != nil {
			t.Fatal(err)
		}
	}
	// marks lists the notice marks spent for the issue. The one wanted is spelled out here.
	marks := func() []string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `select event_id from processed_events where source = 'dispatch-task-finished' and event_id like $1 order by event_id`,
			issue.Key+"/%")
		if err != nil {
			t.Fatal(err)
		}
		spent, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return spent
	}
	warned := func() map[string]int {
		t.Helper()
		slots := map[string]int{}
		for _, line := range linesOf(t, logs, taskCancellationUnidentifiedLine) {
			if line["level"] != "WARN" || line["issue"] != issue.Key {
				t.Fatalf("the warning for a cancellation naming no plan write is %v, want a WARN of %s", line, issue.Key)
			}
			slots[fmt.Sprint(line["slot"])]++
		}
		return slots
	}

	reconcile()
	reconcile()
	want := []record.NoticeTaskFinished{
		{Task: "check", Generation: 1, Ended: "cancelled", Cancellation: &record.NoticeCancellation{PlanID: plan, Version: 0}},
		{Task: "reasonless", Generation: 1, Ended: "cancelled", Cancellation: &record.NoticeCancellation{PlanID: plan, Version: 3}},
	}
	wantReasons := []string{"Task check of " + issue.Key + " is cancelled. " + reason, "Task reasonless of " + issue.Key + " is cancelled."}
	got := writtenNotices(t, pool, issue.Key, taskFinishedKind)
	if len(got) != len(want) {
		t.Fatalf("two reads of the cancellations wrote %+v, want the cancellation by version 0 of the default plan and the reasonless removal by version 3, %+v", got, want)
	}
	for i, notice := range got {
		if !sameEnd(notice.TaskFinished, want[i]) || notice.Reason != wantReasons[i] {
			t.Fatalf("notice %d is %+v carrying %s, want %+v carrying %s/%d with reason %q", i, notice, carriedOf(notice), want[i],
				want[i].Cancellation.PlanID, want[i].Cancellation.Version, wantReasons[i])
		}
	}
	if got, wantCarried := writtenCancellations(t, pool, issue.Key), []string{plan + "/0", plan + "/3"}; !slices.Equal(got, wantCarried) {
		t.Fatalf("the stored notices carry %q, want %q: version 0 is written as a version, and only a missing object names no write", got, wantCarried)
	}
	if got, wantMarks := marks(), []string{
		issue.Key + "/default/check/cancellation/0c6f1e2d-7a8b-4c9d-8e0f-1a2b3c4d5e6f/0",
		issue.Key + "/reasonless-block/cancellation/0c6f1e2d-7a8b-4c9d-8e0f-1a2b3c4d5e6f/3",
	}; !slices.Equal(got, wantMarks) {
		t.Fatalf("the notice marks spent are %q, want only %q: a slot that names no plan write has no key", got, wantMarks)
	}
	wantWarned := map[string]int{"unnamed-block": 1, "unversioned-block": 1, "misnamed-block": 1}
	if got := warned(); !reflect.DeepEqual(got, wantWarned) {
		t.Fatalf("two reads warned of %v, want %v: each slot naming no plan write once, and the default suggestion not at all", got, wantWarned)
	}
	if line := linesOf(t, logs, taskCancellationUnidentifiedLine); !slices.ContainsFunc(line, func(line map[string]any) bool {
		return line["slot"] == "unversioned-block" && line["plan_id"] == plan && line["version"] == "absent"
	}) {
		t.Fatalf("the warnings %v do not name the plan of unversioned-block and its absent version", line)
	}

	// Dispatch restores unnamed and cancels it again, still naming no plan write: one more warning.
	snapshot.Tasks[2].ReadinessRevision = 5
	reconcile()
	wantWarned["unnamed-block"] = 2
	if got := warned(); !reflect.DeepEqual(got, wantWarned) || len(writtenNotices(t, pool, issue.Key, taskFinishedKind)) != len(want) {
		t.Fatalf("the slot cancelled anew without a plan write warned %v and wrote %+v, want %v and no new notice",
			got, writtenNotices(t, pool, issue.Key, taskFinishedKind), wantWarned)
	}
}

// A Dispatch from before its cancellation migration (20261229185330) names no plan write for any
// cancelled slot, so the daemon reads each cancellation as unidentified and tells it to no one.
// That migration later gives a slot the plan write that cancelled it, and changes neither the slot's
// cancelled state nor its readiness revision. A cancellation that the first read of the issue after
// the deploy found so is then the one that read already passed over, as it passes over every
// cancellation it finds: it is not told, and its mark is spent so no later read tells it. A
// cancellation that a later read first found without its plan write, as a Dispatch pod from before
// the migration can serve it, is new since the deploy, and it is told once Dispatch names its write.
// So is a slot the daemon reads cancelled for the first time after the migration, and a slot that
// Dispatch restores and cancels again, at a readiness revision of its own.
func TestACancellationReadBeforeDispatchNamedItsWriteIsNotToldOnceDispatchNamesIt(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordTaskEndsToldFrom(ctx, tx, issue.Project, time.Now())
	}); err != nil {
		t.Fatalf("record that this release tells the task ends of %s: %v", issue.Project, err)
	}
	logs := &syncBuffer{}
	const plan = "5b2e7c1a-9d43-4f6e-8a10-2c7d9e3f4b61"
	reason := "The plan no longer needs a second check."
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue.Key, Project: issue.Project, Open: true, Status: "in_progress", Labeled: true, Revision: issue.LastDispatchSeq,
		Plan: &dispatch.WorkflowPlan{ID: plan, Generation: 1, Source: "owner", Version: new(4), Tasks: []dispatch.WorkflowTask{{ID: "stay", Role: "implementer"}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "stay", Key: "stay-block", Role: "implementer", Authored: true, Ready: true},
			{ID: "check", Key: "check-block", Role: "tester", Authored: true, Cancelled: true, ReadinessRevision: 3, CancelReason: &reason},
		},
	}
	reconcile := func() {
		t.Helper()
		w := &workflowRuntime{pool: pool, records: records, dispatchProject: issue.Project, log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now}
		queue, err := newTaskIssueQueue(w, nativeRecoverySnapshots{snapshot: &snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error {
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue.Key, Reload: true}); err != nil {
			t.Fatal(err)
		}
	}
	told := func() []string {
		t.Helper()
		var ends []string
		for _, notice := range writtenNotices(t, pool, issue.Key, taskFinishedKind) {
			ends = append(ends, notice.TaskFinished.Task+" "+carriedOf(notice))
		}
		return ends
	}

	reconcile()
	if ends, warned := told(), linesOf(t, logs, taskCancellationUnidentifiedLine); len(ends) != 0 || len(warned) != 1 {
		t.Fatalf("the first read of a cancellation that names no plan write told %q and warned %d times, want nothing told and one warning: the case's premise", ends, len(warned))
	}

	// After the first read, late is cancelled and read as Dispatch's pod from before the migration
	// serves it: without its plan write.
	snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "late", Key: "late-block", Role: "tester", Authored: true,
		Cancelled: true, ReadinessRevision: 5, CancelReason: &reason})
	reconcile()
	if ends, warned := told(), linesOf(t, logs, taskCancellationUnidentifiedLine); len(ends) != 0 || len(warned) != 2 {
		t.Fatalf("a later read of a new cancellation that names no plan write told %q and warned %d times, want nothing told and two warnings", ends, len(warned))
	}

	// Dispatch's migration names the plan writes that cancelled check and late, at the readiness
	// revisions the daemon read; fresh is a slot the daemon reads cancelled for the first time after it.
	snapshot.Tasks[1].Cancellation = &dispatch.WorkflowTaskCancellation{PlanID: plan, Version: new(int64(2))}
	snapshot.Tasks[2].Cancellation = &dispatch.WorkflowTaskCancellation{PlanID: plan, Version: new(int64(3))}
	snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "fresh", Key: "fresh-block", Role: "tester", Authored: true,
		Cancelled: true, ReadinessRevision: 4, CancelReason: &reason, Cancellation: &dispatch.WorkflowTaskCancellation{PlanID: plan, Version: new(int64(4))}})
	reconcile()
	reconcile()
	if ends := told(); !slices.Equal(ends, []string{"late " + plan + "/3", "fresh " + plan + "/4"}) {
		t.Fatalf("once Dispatch named the plan writes of the cancellations the daemon had read without one, the reads told %q, want late, %s/3, and fresh, %s/4: "+
			"the cancellation of check that the first read passed over is not new, and the one of late came after that read", ends, plan, plan)
	}
	if passed := linesOf(t, logs, taskCancellationNamedLateLine); len(passed) != 1 || fmt.Sprint(passed[0]["ends"]) != "1" {
		t.Fatalf("the reads logged %v, want one line that passes over one cancellation, the one of check", passed)
	}
	if !restoredSlotNoticeSpent(t, pool, records, issue.Key, "cancelled") {
		t.Fatal("the mark of the cancellation of check is unspent, so a later read could still tell it")
	}

	// Dispatch restores check and cancels it again: a new cancellation, at a readiness revision of its own.
	snapshot.Tasks[1].ReadinessRevision = 6
	snapshot.Tasks[1].Cancellation = &dispatch.WorkflowTaskCancellation{PlanID: plan, Version: new(int64(5))}
	reconcile()
	if ends := told(); !slices.Equal(ends, []string{"late " + plan + "/3", "fresh " + plan + "/4", "check " + plan + "/5"}) {
		t.Fatalf("after Dispatch restored check and cancelled it again the reads told %q, want that new cancellation told after late and fresh", ends)
	}
}

// restoredSlotRerun is Dispatch's workflow of issue at revision after a restored slot ran again.
// Restoring a cancelled slot clears the slot's attempt, so the task runs under a new attempt of the
// same slot key, which holds the standing pass when passed is set. The slot keeps the reason of the
// removal that the restore undid.
func restoredSlotRerun(issue record.Issue, revision int64, passed bool) dispatch.WorkflowSnapshot {
	const rerun = "run-check-again"
	snapshot := restoredSlotAfterRemoval(issue, revision, restoredSlotActive)
	snapshot.Attempts[0].Current = false
	snapshot.Tasks[1].Attempt = rerun
	snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{
		ID: rerun, Task: "check", TaskKey: restoredSlotKey, Previous: snapshot.Attempts[0].ID,
		Definition: snapshot.Attempts[0].Definition, Current: true, PassStands: passed,
	})
	return snapshot
}

// restoredSlotRecancelled is Dispatch's workflow of issue at revision after version 4 of
// restoredSlotPlan removed the restored check task again, for reason (B4). The slot keeps its key,
// and its rerun attempt is no longer current.
func restoredSlotRecancelled(issue record.Issue, revision int64, reason string) dispatch.WorkflowSnapshot {
	snapshot := restoredSlotRerun(issue, revision, false)
	snapshot.Plan.Tasks = snapshot.Plan.Tasks[:1]
	snapshot.Plan.Version = new(4)
	snapshot.Tasks[1] = dispatch.WorkflowTaskSlot{ID: "check", Key: restoredSlotKey, Role: "tester", Authored: true, Cancelled: true,
		CancelReason: &reason, Cancellation: cancelledBy(4)}
	snapshot.Attempts[1].Current = false
	return snapshot
}

// A cancellation the architect was told does not silence the completion of the same slot. Dispatch
// restores a removed slot under its own key, where the task runs again and passes, so one slot key
// carries two contradicting ends. The architect is told both, each naming its own outcome. Where
// the daemon never read the removal, the restoration leaves nothing to contradict, and the
// completion alone is told.
func TestACancelledSlotRestoredAndFinishedTellsItsCompletionToo(t *testing.T) {
	t.Parallel()
	cancelled := restoredSlotCancelledEnd(2)
	done := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "done"}
	for _, observed := range []bool{true, false} {
		name := "cancellation read before the restoration"
		if !observed {
			name = "restored before the first read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			issue := podIssueRecord()
			issue.HandedOver = true
			removed := restoredSlotRead(issue, 11, restoredSlotCancelled)
			restored := restoredSlotRerun(issue, 12, false)
			finished := restoredSlotRerun(issue, 13, true)
			issue.LastDispatchSeq = finished.Revision
			putOutboxIssue(t, pool, records, issue)
			recordOutboxWrites(t, pool)

			// The daemon reads the wake of the removal (B2). It sees the removal itself only where
			// Dispatch had not yet restored the slot.
			read := removed
			if !observed {
				read = restored
			}
			reconcileRestoredSlot(t, pool, records, issue, read, removed.Revision)
			want := 0
			if observed {
				want = 1
			}
			told := writtenNotices(t, pool, issue.Key, taskFinishedKind)
			if len(told) != want || observed && !sameEnd(told[0].TaskFinished, cancelled) {
				t.Fatalf("reading the wake of the removal wrote %+v, want %d notices of %+v", told, want, cancelled)
			}
			if restoredSlotNoticeSpent(t, pool, records, issue.Key, "cancelled") != observed {
				t.Fatalf("the wake of the removal left the slot's cancelled mark spent=%t, want %t: nothing below reads a mark this run wrote",
					!observed, observed)
			}

			// Dispatch restores the identical slot (A3), where the task runs again under a new
			// attempt of the same slot key.
			reconcileRestoredSlot(t, pool, records, issue, restored, restored.Revision)
			if got := writtenNotices(t, pool, issue.Key, taskFinishedKind); len(got) != want {
				t.Fatalf("the restoration alone wrote %+v, want the %d notices already told: the task is running again", got, want)
			}
			if settled := slices.IndexFunc(selectedTaskSettlements(finished), func(end selectedTaskSettlement) bool {
				return end.slot.Key == restoredSlotKey && end.Finished && !end.Cancelled
			}); settled < 0 {
				t.Fatalf("the restored slot settles as %+v, want it finished and not cancelled: with no such end this test measures nothing",
					selectedTaskSettlements(finished))
			}

			// The rerun passes. Its end contradicts any cancellation already told, so it is told too.
			reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
			reconcileRestoredSlot(t, pool, records, issue, finished, finished.Revision)
			got := writtenNotices(t, pool, issue.Key, taskFinishedKind)
			if len(got) != want+1 || !sameEnd(got[want].TaskFinished, done) ||
				got[want].Reason != "Task check of "+issue.Key+" is done." {
				t.Fatalf("the restored task's completion left the architect with %+v, want %d notices and then the completion %+v: the completion was never delivered",
					got, want, done)
			}
			if observed && (!sameEnd(got[0].TaskFinished, cancelled) ||
				got[0].Reason != "Task check of "+issue.Key+" is cancelled. "+restoredSlotReason) {
				t.Fatalf("the completion changed the cancellation already told into %+v, want %+v with its reason %q", got[0], cancelled, restoredSlotReason)
			}
			if !restoredSlotNoticeSpent(t, pool, records, issue.Key, "done") {
				t.Fatal("the completion left the slot's done mark unspent, so a replay would tell it again")
			}
		})
	}
}

// TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead runs, on a real Dispatch,
// the task (check) that a plan version removes, a later version restores unchanged, and that then
// runs and passes. The check reviews and attests the work (work) it waits for. Version 2 removes the
// check for a reason and version 3 restores it, each through Dispatch's plan route with the check's
// block kept in the document, so Dispatch keeps the check's slot; Dispatch's restore clears the
// slot's cancelling write, and the check then runs under an attempt of the same slot key. Each
// upload and each plan write reaches the daemon through Dispatch's outbox some time after it
// returns, so the test wakes the daemon itself and waits for it to settle.
//
// Where the daemon reads the removal before the restoration, the architect is told the
// cancellation, and later the completion, and the cancellation stands as first sent. Where
// Dispatch restores the slot before the daemon ever reads the removal, because the daemon is down
// across both writes, the daemon never sees the check cancelled, and the completion alone is told.
// In both arms the work is told done once, when the check passes it; the architect's topic accepts
// each notice; and a replay of each wake, and of the check's pass, adds nothing.
func TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		readRemoval bool
	}{
		{name: "the daemon reads the removal before the restoration", readRemoval: true},
		{name: "Dispatch restores the slot before the daemon reads the removal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, client := newTypedPlanRig(t, func(r *tasksRig) { r.cfg.Linger = time.Hour })
			recordOutboxWrites(t, r.st.Pool())
			architect := r.worker(claim.RoleArchitect)
			topic := notify.RoleTopicPrefix + string(architect.token)
			rows := func() []record.Notice { return writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) }
			accepted := func() []listenerPublish { return taskFinishedPublishes(t, r.notices.acceptedOn(topic)) }
			const work = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nDo the work.\n:::\n"
			dependency := "dispatch://" + r.key + "/artifact/plan-md#b-work"
			check := fmt.Sprintf("\n:::plan_task{#check role=\"reviewer\" needs=%q attests=%q}\nCheck the work.\n:::\n", dependency, dependency)
			artifact := r.document("plan.md", work+check)
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register the authored task plan: %d %s", status, body)
			}
			approveTypedPlan(r)
			worker, start := takePlanTask(r, client, "work", claim.RoleImplementer)
			registered := readTypedPlan(t, client, r.key)
			waiting := typedPlanSlot(t, registered, "check")
			if waiting.Key == "" || waiting.Cancelled || waiting.Ready || waiting.Attempt != "" {
				t.Fatalf("the registered check slot reads %+v, want it waiting for the work it checks", waiting)
			}
			workKey := typedPlanSlot(t, registered, "work").Key
			// The tasks of version 1, as Dispatch holds them; each later write selects some of them.
			definitions := registered.Plan.Tasks

			// wake moves the issue after Dispatch revision after and replays that event to the daemon,
			// which returns once the daemon has settled it.
			wake := func(after int64, title string) {
				t.Helper()
				r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": title}, http.StatusOK, nil)
				replayTaskIssueEvent(t, r, client, after, "issue.updated")
			}
			// selectTasks uploads body, which keeps the check's block, as the next version of the
			// document, and selects that version as the plan with the tasks of version 1 that keep
			// keeps, cancelling what cancellations name. It writes through Dispatch's plan route as
			// register_plan writes it: the same plan, generation and group, and the architect's plan
			// attempt where one holds the plan. It returns the version and Dispatch's workflow after
			// the write. It does not wait for the daemon: Dispatch's outbox wakes it later.
			selectTasks := func(body string, keep func(dispatch.WorkflowTask) bool, cancellations ...report.PlanTaskCancellation) (int, dispatch.WorkflowSnapshot) {
				t.Helper()
				current := readTypedPlan(t, client, r.key)
				var tasks []dispatch.WorkflowTask
				for _, task := range definitions {
					if !keep(task) {
						continue
					}
					task.DependencyInputs = nil
					if task.Needs == nil {
						task.Needs = []string{}
					}
					tasks = append(tasks, task)
				}
				doc := r.upload("plan.md", body, r.live(artifact).Token)
				write := dispatch.TaskPlanWrite{Generation: uint64(current.Plan.Generation), Source: "owner", Group: current.Plan.Group,
					PlanDocument: &dispatch.PlanDocument{ArtifactID: doc.id, Version: doc.version}, Tasks: tasks, Cancellations: cancellations}
				if held := current.PlanTask; held != nil && held.Attempt != "" {
					write.PlanAttempt, write.ArchitectSession = held.Attempt, architect.session
				}
				if plan, err := client.PutTaskPlan(t.Context(), r.key, current.Plan.ID, write); err != nil || plan.Version == nil || *plan.Version != doc.version {
					t.Fatalf("select version %d of the plan with %d task(s): %+v, %v", doc.version, len(tasks), plan, err)
				}
				view := readTypedPlan(t, client, r.key)
				if view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != doc.version {
					t.Fatalf("after the write of version %d Dispatch selects %+v", doc.version, view.Plan)
				}
				return doc.version, view
			}
			// spent reads whether the notice mark is spent. Each mark is spelled out here, not built
			// the way the daemon builds it.
			spent := func(mark string) bool {
				t.Helper()
				spent, err := store.ReadOnly(t.Context(), r.st.Pool(), "read a notice mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return r.records.Processed(ctx, tx, "dispatch-task-finished", mark)
				})
				if err != nil {
					t.Fatalf("read the mark %s: %v", mark, err)
				}
				return spent
			}

			// Version 2 removes the waiting check for a reason, and version 3 restores it unchanged.
			removeCheck := func() (int, dispatch.WorkflowSnapshot) {
				return selectTasks(work+check+"\nVersion 2 leaves the check out of the plan.\n",
					func(task dispatch.WorkflowTask) bool { return task.ID == "work" },
					report.PlanTaskCancellation{Task: "check", Reason: restoredSlotReason})
			}
			restoreCheck := func() (int, dispatch.WorkflowSnapshot) {
				return selectTasks(work+check, func(dispatch.WorkflowTask) bool { return true })
			}
			var removedVersion, restoredVersion int
			var removed, restored dispatch.WorkflowSnapshot
			if tc.readRemoval {
				removedVersion, removed = removeCheck()
			} else {
				// Dispatch removes the check and restores it while the daemon is down. Each plan
				// write and each document upload wakes the daemon through Dispatch's outbox after
				// the write has returned, so with the daemon up a wake could land between the two
				// writes. The daemon boots after the restoration and reads Dispatch as it is then.
				r.d.stop()
				removedVersion, removed = removeCheck()
				restoredVersion, restored = restoreCheck()
				rebindHeldPorts(t, &r.cfg)
				r.boot()
				for _, c := range r.claims {
					c.reconnect()
				}
			}
			if slot := typedPlanSlot(t, removed, "check"); slot.Key != waiting.Key || !slot.Cancelled || slot.CancelReason == nil ||
				*slot.CancelReason != restoredSlotReason || slot.Cancellation == nil || slot.Cancellation.PlanID != removed.Plan.ID ||
				slot.Cancellation.Version == nil || *slot.Cancellation.Version != int64(removedVersion) {
				t.Fatalf("after version %d Dispatch's check slot reads %+v naming %+v, want the slot %s cancelled for %q by version %d of plan %s",
					removedVersion, slot, slot.Cancellation, waiting.Key, restoredSlotReason, removedVersion, removed.Plan.ID)
			}
			cancellationMark := r.key + "/" + waiting.Key + "/cancellation/" + removed.Plan.ID + "/" + fmt.Sprint(removedVersion)
			cancelledEnd := record.NoticeTaskFinished{Task: "check", Generation: uint64(removed.Plan.Generation), Ended: "cancelled",
				Cancellation: &record.NoticeCancellation{PlanID: removed.Plan.ID, Version: int64(removedVersion)}, Mark: cancellationMark}
			cancelledReason := "Task check of " + r.key + " is cancelled. " + restoredSlotReason
			told := 0
			var firstSend listenerPublish
			if tc.readRemoval {
				// The daemon reads the removal, and the architect is told the cancellation. A replay
				// of the removal's wake adds nothing.
				wake(removed.Revision, "The check is removed")
				told = 1
				// The mark is read with the check's other ends, below.
				if got := rows(); len(got) != told || !sameEnd(got[0].TaskFinished, endWithoutMark(cancelledEnd)) || got[0].Reason != cancelledReason {
					t.Fatalf("the daemon's read of the removal wrote %+v, want one notice of %+v with reason %q", got, cancelledEnd, cancelledReason)
				}
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the cancellation to reach the architect", func() bool {
					return len(accepted()) >= told
				})
				firstSend = accepted()[0]
				replayTaskIssueEvent(t, r, client, removed.Revision, "issue.updated")
				if got := rows(); len(got) != told {
					t.Fatalf("a replay of the removal's wake left %+v written, want the one cancellation", got)
				}
				restoredVersion, restored = restoreCheck()
			}

			// Version 3 restored the check unchanged: the same slot, which waits again for the work,
			// names no cancelling write and keeps the reason of version 2's removal.
			if slot := typedPlanSlot(t, restored, "check"); slot.Key != waiting.Key || slot.Cancelled || slot.Cancellation != nil ||
				slot.CancelReason == nil || *slot.CancelReason != restoredSlotReason || slot.Ready || slot.Attempt != "" {
				t.Fatalf("after version %d Dispatch's check slot reads %+v, want the slot %s restored, waiting, naming no cancelling write and keeping the reason %q",
					restoredVersion, slot, waiting.Key, restoredSlotReason)
			}
			// The wake's replay returns once the daemon has settled every event before it, the
			// plan writes' own among them. Where the daemon was not to read the removal, a notice or
			// a spent cancellation mark here says it did, and the arm would run the other one.
			wake(restored.Revision, "The check is restored")
			if got := rows(); len(got) != told || !tc.readRemoval && spent(cancellationMark) {
				t.Fatalf("the daemon's read of the restoration left %+v written, and the cancellation's mark %s is spent=%t; want %d notice(s), and the mark unspent where the daemon was not to read the removal",
					got, cancellationMark, spent(cancellationMark), told)
			}

			// The work passes. The check can still fail that pass, so Dispatch reads the work passed,
			// and no task has ended.
			head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"work.txt": "the work\n"}, "do the work")
			passing := readTypedPlan(t, client, r.key).Revision
			submitTypedPlanReport(t, client, worker, start, report.Facts{Summary: "Did the work.", Commit: head, Body: `{"summary":"Did the work."}`})
			worker.endTurn()
			replayTaskIssueEvent(t, r, client, passing, report.Event)
			if slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "work"); slot.State != "passed" {
				t.Fatalf("after the work's pass the board reads the work's slot %+v, want it passed while the restored check can still fail it", slot)
			}
			if got := rows(); len(got) != told {
				t.Fatalf("after the work's pass the daemon has written %+v, want %d notice(s): no task has ended", got, told)
			}

			// The restored check runs on the slot it had and passes the work.
			checker, checking := takePlanTask(r, client, "check", claim.RoleReviewer)
			running := readTypedPlan(t, client, r.key)
			if slot := typedPlanSlot(t, running, "check"); slot.Key != waiting.Key || slot.Attempt != checking.Run {
				t.Fatalf("the restored check runs as %+v, want the slot %s running attempt %s", slot, waiting.Key, checking.Run)
			}
			requireAttestationInputs(t, running, checking.Run, []dispatch.WorkflowInput{{Attempt: start.Run, Attests: true}})
			checked := running.Revision
			submitTypedPlanReport(t, client, checker, checking, report.Facts{Summary: "The work is right.", Commit: head, Verdict: "pass", Body: "{}"})
			checker.endTurn()
			passed := readTypedPlan(t, client, r.key)
			if workSlot, checkSlot := typedPlanSlot(t, passed, "work"), typedPlanSlot(t, passed, "check"); workSlot.State != "done" ||
				checkSlot.State != "done" || checkSlot.Key != waiting.Key {
				t.Fatalf("after the check's pass the board reads the work %+v and the check %+v, want both done", workSlot, checkSlot)
			}
			replayTaskIssueEvent(t, r, client, checked, report.Event)
			// The wait ends once the architect's topic holds both ends, or at its bound; the reads
			// after it say which.
			testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool { return len(accepted()) >= told+2 })

			// Each end the daemon read, told once.
			doneEnd := func(task, key, attempt string) record.NoticeTaskFinished {
				return record.NoticeTaskFinished{Task: task, Generation: uint64(passed.Plan.Generation), Ended: "done",
					Mark: r.key + "/done/" + key + "/" + attempt}
			}
			wantCheck := []record.NoticeTaskFinished{doneEnd("check", waiting.Key, checking.Run)}
			wantReasons := []string{"Task check of " + r.key + " is done."}
			if tc.readRemoval {
				wantCheck = append([]record.NoticeTaskFinished{cancelledEnd}, wantCheck...)
				wantReasons = append([]string{cancelledReason}, wantReasons...)
			}
			wantWork := doneEnd("work", workKey, start.Run)
			endsTold := func(when string) {
				t.Helper()
				written := rows()
				var checkEnds, workEnds []record.Notice
				for _, notice := range written {
					switch {
					case notice.TaskFinished == nil:
						t.Fatalf("%s a task-finished notice carries no end: %+v", when, notice)
					case notice.TaskFinished.Task == "check":
						checkEnds = append(checkEnds, notice)
					case notice.TaskFinished.Task == "work":
						workEnds = append(workEnds, notice)
					}
				}
				if len(written) != len(wantCheck)+1 || len(checkEnds) != len(wantCheck) || len(workEnds) != 1 {
					t.Fatalf("%s the daemon has written %+v, want the check's ends %+v and the work's one done end %+v", when, written, wantCheck, wantWork)
				}
				for i, notice := range checkEnds {
					if !sameEnd(notice.TaskFinished, wantCheck[i]) || notice.Reason != wantReasons[i] {
						t.Fatalf("%s the check's end %d is %+v with reason %q, want %+v with reason %q",
							when, i, *notice.TaskFinished, notice.Reason, wantCheck[i], wantReasons[i])
					}
				}
				if !sameEnd(workEnds[0].TaskFinished, wantWork) || workEnds[0].Reason != "Task work of "+r.key+" is done." {
					t.Fatalf("%s the work's end is %+v, want %+v", when, *workEnds[0].TaskFinished, wantWork)
				}
				arrived := accepted()
				if len(arrived) != len(written) {
					t.Fatalf("%s the architect's topic accepted %d task-finished notices, %+v, want the %d written", when, len(arrived), arrived, len(written))
				}
				keys := map[string]bool{}
				var got, want []string
				for _, publish := range arrived {
					var notice record.Notice
					if err := json.Unmarshal([]byte(publish.Payload), &notice); err != nil {
						t.Fatal(err)
					}
					got = append(got, notice.TaskFinished.Task+"/"+notice.TaskFinished.Ended+"/"+notice.TaskFinished.Mark)
					keys[publish.DedupeKey] = true
				}
				for _, end := range append(slices.Clone(wantCheck), wantWork) {
					want = append(want, end.Task+"/"+end.Ended+"/"+end.Mark)
				}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) || len(keys) != len(arrived) {
					t.Fatalf("%s the architect's topic accepted the ends %q under %d keys, want %q, each under a key of its own", when, got, len(keys), want)
				}
				if tc.readRemoval && (arrived[0].DedupeKey != firstSend.DedupeKey || arrived[0].Payload != firstSend.Payload) {
					t.Fatalf("%s the architect holds the cancellation as %+v, want it as first sent, %+v", when, arrived[0], firstSend)
				}
			}
			endsTold("after the check's pass")
			if !spent(wantCheck[len(wantCheck)-1].Mark) || spent(cancellationMark) != tc.readRemoval {
				t.Fatalf("the check's done mark is spent=%t and its cancellation's mark %s spent=%t, want the done mark spent and the cancellation's spent=%t",
					spent(wantCheck[len(wantCheck)-1].Mark), cancellationMark, spent(cancellationMark), tc.readRemoval)
			}

			// A replay of the check's pass, of the wake after the removal and of the restoration's
			// wake: none is a new end.
			replayTaskIssueEvent(t, r, client, checked, report.Event)
			replayTaskIssueEvent(t, r, client, removed.Revision, "issue.updated")
			replayTaskIssueEvent(t, r, client, restored.Revision, "issue.updated")
			endsTold("after the replays")
			if spent(cancellationMark) != tc.readRemoval {
				t.Fatalf("after the replays the cancellation's mark %s is spent=%t, want %t", cancellationMark, spent(cancellationMark), tc.readRemoval)
			}
			architectReadsNoAttemptOrLaunch(t, readTypedPlan(t, client, r.key), rows(), r.notices.acceptedOn(topic),
				worker.session, checker.session, start.BindingID, checking.BindingID)
		})
	}
}

// restoredSlotClosed is Dispatch's workflow of issue at revision with the check slot closed and
// released, which is what both a stop and a release of a task that ran leave behind. passed gives
// the slot the selected result of a run of its own, and withoutCommit marks the one completion that
// still reads as finished while its slot is closed.
func restoredSlotClosed(issue record.Issue, revision int64, passed, withoutCommit bool) dispatch.WorkflowSnapshot {
	closed := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	snapshot := restoredSlotRead(issue, revision, restoredSlotActive)
	snapshot.Tasks[1].ClosedAt = &closed
	snapshot.Tasks[1].ReleaseID = "release-of-the-check"
	snapshot.Tasks[1].CompletedWithoutCommit = withoutCommit
	snapshot.Attempts[0].PassStands = passed
	if !passed && !withoutCommit {
		// A stop before the first launch leaves the slot holding no attempt at all.
		snapshot.Tasks[1].Attempt = ""
		snapshot.Attempts = nil
	}
	return snapshot
}

// closedSlotRig seeds an isolated issue that has recorded Dispatch through, and returns it with a
// reader of one wake against a view and a reader of the ends told so far.
func closedSlotRig(t *testing.T, through int64) (record.Issue, func(dispatch.WorkflowSnapshot), func() []record.NoticeTaskFinished) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := podIssueRecord()
	issue.HandedOver = true
	issue.LastDispatchSeq = through
	putOutboxIssue(t, pool, records, issue)
	recordOutboxWrites(t, pool)
	read := func(view dispatch.WorkflowSnapshot) {
		t.Helper()
		reconcileRestoredSlot(t, pool, records, issue, view, view.Revision)
	}
	told := func() []record.NoticeTaskFinished {
		t.Helper()
		var ends []record.NoticeTaskFinished
		for _, notice := range writtenNotices(t, pool, issue.Key, taskFinishedKind) {
			if notice.TaskFinished == nil || notice.TaskFinished.Mark == "" {
				t.Fatalf("a task-finished notice carries no end or no mark: %+v", notice)
			}
			ends = append(ends, endWithoutMark(*notice.TaskFinished))
		}
		return ends
	}
	return issue, read, told
}

// A stop closes the slot and cancels nothing, so a stopped task is an end of its own. The two
// closed slots that are not stops keep the one end they already have.
func TestAStoppedTaskIsToldAndAReleasedOneIsNotToldTwice(t *testing.T) {
	t.Parallel()
	stopped := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "stopped"}
	done := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "done"}

	t.Run("a stop is told once", func(t *testing.T) {
		t.Parallel()
		issue, read, told := closedSlotRig(t, 11)
		stop := restoredSlotClosed(issue, 11, false, false)
		read(stop)
		read(stop)
		if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{stopped}) {
			t.Fatalf("the stopped task told %+v, want one %+v", got, stopped)
		}
	})

	// The bound the owner asked to keep: CompletedWithoutCommit is the one way a closed slot still
	// reads as finished, so a condition of ClosedAt alone would add a false stop beside its done.
	t.Run("a completion without a commit that is released is told once", func(t *testing.T) {
		t.Parallel()
		issue, read, told := closedSlotRig(t, 11)
		released := restoredSlotClosed(issue, 11, false, true)
		read(released)
		read(released)
		if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{done}) {
			t.Fatalf("the completion without a commit told %+v, want its one %+v and no stop", got, done)
		}
	})

	// The case a closed and unfinished slot alone gets wrong: a release sets ClosedAt, which makes
	// Finished false again for a task that passed with a commit and was already told done.
	t.Run("a completion that is released is told once", func(t *testing.T) {
		t.Parallel()
		issue, read, told := closedSlotRig(t, 12)
		finished := restoredSlotRead(issue, 11, restoredSlotFinished)
		read(finished)
		if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{done}) {
			t.Fatalf("the completion told %+v, want one %+v before its release", got, done)
		}
		released := restoredSlotClosed(issue, 12, true, false)
		read(released)
		read(released)
		if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{done}) {
			t.Fatalf("releasing the completed task told %+v, want its one %+v: the release is no stop", got, done)
		}
	})

	t.Run("a stopped slot restored and completed tells both ends", func(t *testing.T) {
		t.Parallel()
		issue, read, told := closedSlotRig(t, 13)
		read(restoredSlotClosed(issue, 11, false, false))
		read(restoredSlotRerun(issue, 12, false))
		read(restoredSlotRerun(issue, 13, true))
		read(restoredSlotRerun(issue, 13, true))
		if got := told(); !slices.Equal(got, []record.NoticeTaskFinished{stopped, done}) {
			t.Fatalf("the restored task's completion told %+v, want the stop %+v and then the completion %+v", got, stopped, done)
		}
	})
}

// A task whose slot is a child issue ends when the child closes done, and that end is named by the
// child and the issue.closed event that closed it (WorkflowTaskSlot.ChildClosedSeq). A person who
// reopens the child and closes it again ends the task a second time, and the architect is told
// both. A slot bound to another child that closes at the same sequence ends a second time too:
// Dispatch counts the events of each issue apart. A replay tells nothing: the same read again, and
// a stale read of the first closure after the second. The marks are spelled out here, not built the
// way the daemon builds them. A Dispatch that names no closing event gives one mark for every
// closure of the child, so the second closure is not told: the second subtest keeps that fallback
// in view, and it is why Dispatch deploys first.
func TestAChildReopenedAndClosedAgainIsASecondEnd(t *testing.T) {
	t.Parallel()
	done := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: "done"}
	childSlot := func(issue record.Issue, revision int64, child dispatch.WorkflowIssueState, closedSeq *int64) dispatch.WorkflowSnapshot {
		snapshot := restoredSlotRead(issue, revision, restoredSlotActive)
		snapshot.Tasks[1].Attempt = ""
		snapshot.Attempts = nil
		snapshot.Tasks[1].Child, snapshot.Tasks[1].ChildClosedSeq = &child, closedSeq
		return snapshot
	}
	closed := func(child string) dispatch.WorkflowIssueState {
		return dispatch.WorkflowIssueState{Issue: child, Status: record.DoneStatus, Open: false}
	}
	open := func(child string) dispatch.WorkflowIssueState {
		return dispatch.WorkflowIssueState{Issue: child, Status: "in_progress", Open: true}
	}
	for _, tc := range []struct {
		name                    string
		firstChild, secondChild string
		first, second           *int64
		marks                   func(issue string) []string
	}{
		{name: "Dispatch names the closing event", firstChild: "LEGION-9", secondChild: "LEGION-9", first: new(int64(7)), second: new(int64(9)),
			marks: func(issue string) []string {
				return []string{issue + "/done/" + restoredSlotKey + "/child-LEGION-9@7", issue + "/done/" + restoredSlotKey + "/child-LEGION-9@9"}
			}},
		{name: "Dispatch names no closing event", firstChild: "LEGION-9", secondChild: "LEGION-9", marks: func(issue string) []string {
			return []string{issue + "/done/" + restoredSlotKey + "/child-LEGION-9"}
		}},
		{name: "the slot is bound to another child closed at the same sequence", firstChild: "LEGION-9", secondChild: "LEGION-10",
			first: new(int64(7)), second: new(int64(7)), marks: func(issue string) []string {
				return []string{issue + "/done/" + restoredSlotKey + "/child-LEGION-9@7", issue + "/done/" + restoredSlotKey + "/child-LEGION-10@7"}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			issue := podIssueRecord()
			issue.HandedOver = true
			issue.LastDispatchSeq = 14
			putOutboxIssue(t, pool, records, issue)
			recordOutboxWrites(t, pool)
			read := func(view dispatch.WorkflowSnapshot) {
				t.Helper()
				reconcileRestoredSlot(t, pool, records, issue, view, view.Revision)
			}
			read(childSlot(issue, 11, closed(tc.firstChild), tc.first))
			read(childSlot(issue, 11, closed(tc.firstChild), tc.first))
			read(childSlot(issue, 12, open(tc.secondChild), nil))
			read(childSlot(issue, 13, closed(tc.secondChild), tc.second))
			read(childSlot(issue, 13, closed(tc.secondChild), tc.second))
			read(childSlot(issue, 11, closed(tc.firstChild), tc.first))
			var told []record.NoticeTaskFinished
			var marks []string
			for _, notice := range writtenNotices(t, pool, issue.Key, taskFinishedKind) {
				if notice.TaskFinished == nil {
					t.Fatalf("a task-finished notice carries no end: %+v", notice)
				}
				told = append(told, endWithoutMark(*notice.TaskFinished))
				marks = append(marks, notice.TaskFinished.Mark)
			}
			want := tc.marks(issue.Key)
			if !slices.Equal(marks, want) || len(told) != len(want) || slices.ContainsFunc(told, func(end record.NoticeTaskFinished) bool { return end != done }) {
				t.Fatalf("the child's closures told %+v under the marks %q, want %d done ends under %q", told, marks, len(want), want)
			}
		})
	}
}

// A slot that ends, is removed, is restored, runs again and ends the same way a second time has two
// ends of one kind, and the architect is told both: done, cancelled, done, or stopped, cancelled,
// stopped. Dispatch's restore clears the attempt and the release an end settled on, so the second
// end settles on a new one. A replay of an end tells nothing: the same read again, a stale read of
// the first end or of the removal after the second end, and a later plan edit that still shows the
// second end. The two notices of one kind read alike and are still two, under keys of their own.
// A key of the outcome and the slot alone swallows the second end; a key that also took in the
// revision or the plan version would tell the plan edit as a new end.
func TestASecondEndOfTheSameKindAfterARestoreIsToldAndItsReplayIsNot(t *testing.T) {
	t.Parallel()
	rerunStopped := func(issue record.Issue, revision int64) dispatch.WorkflowSnapshot {
		snapshot := restoredSlotRerun(issue, revision, false)
		closed := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
		snapshot.Tasks[1].ClosedAt, snapshot.Tasks[1].ReleaseID = &closed, "release-of-the-rerun"
		return snapshot
	}
	for _, tc := range []struct {
		ended         string
		first, second func(record.Issue, int64) dispatch.WorkflowSnapshot
	}{
		{
			ended: "done",
			first: func(issue record.Issue, revision int64) dispatch.WorkflowSnapshot {
				return restoredSlotRead(issue, revision, restoredSlotFinished)
			},
			second: func(issue record.Issue, revision int64) dispatch.WorkflowSnapshot {
				return restoredSlotRerun(issue, revision, true)
			},
		},
		{
			ended: "stopped",
			first: func(issue record.Issue, revision int64) dispatch.WorkflowSnapshot {
				return restoredSlotClosed(issue, revision, false, false)
			},
			second: rerunStopped,
		},
	} {
		t.Run("a second "+tc.ended, func(t *testing.T) {
			t.Parallel()
			d := newArchitectDelivery(t, 15)
			issue := d.issue
			// The first end, under version 1 of the plan; version 2 removes the task (B2) and
			// version 3 restores it, where it runs under a new attempt and ends again.
			first := tc.first(issue, 11)
			first.Plan.Version = new(1)
			removed := restoredSlotRead(issue, 12, restoredSlotCancelled)
			restored := restoredSlotRerun(issue, 13, false)
			second := tc.second(issue, 14)
			// A later plan edit (version 5) with a launch of another task still shows the second end.
			edited := tc.second(issue, 15)
			edited.Plan.Version = new(5)
			edited.Tasks[0].Attempt = "run-work"
			edited.Attempts = append(edited.Attempts, dispatch.WorkflowAttempt{ID: "run-work", Task: "work", TaskKey: "work-block", Current: true,
				Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "ses_worker"}}})
			end := record.NoticeTaskFinished{Task: "check", Generation: 1, Ended: tc.ended}
			wants := []record.NoticeTaskFinished{end, restoredSlotCancelledEnd(2), end}
			reasons := []string{
				"Task check of " + issue.Key + " is " + tc.ended + ".",
				"Task check of " + issue.Key + " is cancelled. " + restoredSlotReason,
				"Task check of " + issue.Key + " is " + tc.ended + ".",
			}
			deliver := func(what string) {
				t.Helper()
				d.clock = time.Now().UTC().Add(fault.BackoffMost + time.Second)
				d.run(what)
				d.run(what + ", once more")
			}
			told := func(stage string, want int) {
				t.Helper()
				if rows, accepted := d.rows(), d.listener.acceptedOn(d.topic); len(rows) != want || len(accepted) != want || d.pending() != 0 {
					t.Fatalf("%s the daemon wrote %d notices of the slot, %+v, and the architect received %d with %d waiting; want %d written and received, none waiting",
						stage, len(rows), rows, len(accepted), d.pending(), want)
				}
			}

			d.read(first, first.Revision)
			d.read(first, first.Revision)
			deliver("for the first " + tc.ended)
			told("after the first "+tc.ended+", read twice,", 1)

			d.read(removed, removed.Revision)
			d.read(removed, removed.Revision)
			deliver("for the cancellation")
			told("after the removal, read twice,", 2)

			d.read(restored, restored.Revision)
			if rows := d.rows(); len(rows) != 2 {
				t.Fatalf("the restoration wrote %+v, want the two notices already told: the task is running again", rows)
			}

			// The second end of the same kind settles on what the restore cleared, so it is an end of
			// its own. Under a key of the outcome and the slot alone this read writes nothing.
			d.read(second, second.Revision)
			d.read(second, second.Revision)
			if rows := d.rows(); len(rows) != 3 {
				t.Fatalf("the second %s of the restored slot left %d notices of the slot written, %+v; want 3, the second %s told as well",
					tc.ended, len(rows), rows, tc.ended)
			}

			// Replays of each end tell nothing: a stale read of the first end and of the removal, the
			// second end read again, and the later plan edit that still shows it.
			d.read(first, first.Revision)
			d.read(removed, removed.Revision)
			d.read(second, second.Revision)
			d.read(edited, edited.Revision)
			deliver("after the replays")
			told("after the replays", 3)

			rows, accepted := d.rows(), d.listener.acceptedOn(d.topic)
			for i, row := range rows {
				if !sameEnd(row.TaskFinished, wants[i]) || row.Reason != reasons[i] {
					t.Fatalf("notice %d of the slot is %+v, want %+v with reason %q", i, row, wants[i], reasons[i])
				}
			}
			// Each notice carries the mark its end spent, which the way back that parks it undelivered
			// leaves spent and names. Three ends are three marks.
			marks := map[string]bool{}
			for i, row := range rows {
				mark := row.TaskFinished.Mark
				spent, err := store.ReadOnly(context.Background(), d.pool, "read the mark of a notice", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return d.records.Processed(ctx, tx, "dispatch-task-finished", mark)
				})
				if err != nil || !spent {
					t.Fatalf("notice %d carries the mark %q, spent=%t (%v), want the mark its end spent", i, mark, spent, err)
				}
				marks[mark] = true
			}
			if len(marks) != 3 {
				t.Fatalf("the three notices carry %d marks, %v; want one mark each", len(marks), marks)
			}
			keys := map[string]bool{}
			for i, publish := range accepted {
				var notice record.Notice
				if err := json.Unmarshal([]byte(publish.Payload), &notice); err != nil {
					t.Fatal(err)
				}
				if !sameEnd(notice.TaskFinished, wants[i]) || notice.Reason != reasons[i] {
					t.Fatalf("delivered notice %d is %+v, want %+v with reason %q", i, notice, wants[i], reasons[i])
				}
				keys[publish.DedupeKey] = true
				t.Logf("delivered %d: dedupe_key %q payload %s", i, publish.DedupeKey, publish.Payload)
			}
			if len(keys) != 3 {
				t.Fatalf("the three notices arrived under %d keys, %v; want one key each: the two %s ends read alike and are still two",
					len(keys), keys, tc.ended)
			}
		})
	}
}

// The way back of the first-attempt column parks each task end still queued, which the release
// before cannot read, and leaves the mark that end spent spent. This rolls back over a done end no
// session has taken and rolls forward again. By then the root has finished: a task end is the last
// thing a tree tells its architect, so the root that rolls forward over it is often done. The
// roll-forward puts the end's row back as it was, under its own id, and reads of the snapshot that
// still shows the end queue nothing more, since its mark is still spent. The architect takes the end
// once from that row. A rollback delays the end and does not lose it. A further read tells nothing.
func TestATaskEndTheWayBackParksIsDeliveredOnceAfterTheRollForwardOverItsDoneRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := newArchitectDelivery(t, 12)
	servesProjectOf(d.pool, d.issue.Key)
	finished := restoredSlotRead(d.issue, 11, restoredSlotFinished)
	d.read(finished, finished.Revision)
	queued := d.rows()
	if len(queued) != 1 || queued[0].TaskFinished == nil || queued[0].TaskFinished.Mark == "" || d.pending() != 1 {
		t.Fatalf("the done end wrote %+v with %d queued, want one notice that carries its mark, still queued", queued, d.pending())
	}
	mark := queued[0].TaskFinished.Mark
	spent := func() bool {
		t.Helper()
		return taskEndMarkSpent(t, d.pool, d.records, mark)
	}
	if !spent() {
		t.Fatalf("the done end's mark %s is not spent, want it spent with its notice", mark)
	}
	ids := writtenTaskEndIDs(t, d.pool, d.issue.Key)
	if len(ids) != 1 {
		t.Fatalf("the done end wrote the rows %v, want one", ids)
	}
	before := outboxRowWhole(t, d.pool, ids[0])

	warned := parkedWarnings(runFirstAttemptWayBack(t, d.pool))
	if parked := parkedRowWhole(t, d.pool, ids[0]); len(warned) != 1 || d.pending() != 0 || parked != before || !spent() {
		t.Errorf("after the way back it warned %q, %d task ends are queued, the parked row reads %q and the mark %s is spent=%t; want one warning, the end parked whole as %s and its mark spent",
			warned, d.pending(), parked, mark, spent(), before)
	}
	rollForwardOverFirstAttempt(t, d.pool)
	if back := outboxRowWhole(t, d.pool, ids[0]); back != before {
		t.Errorf("the roll-forward put the end's row back as %q, want it as it was parked, %s", back, before)
	}
	if _, err := d.pool.Exec(ctx, `update issues set phase = $2 where key = $1`, d.issue.Key, string(phase.Done)); err != nil {
		t.Fatalf("finish the root %s: %v", d.issue.Key, err)
	}
	root, err := store.ReadOnly(ctx, d.pool, "read the root", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return d.records.Issue(ctx, tx, d.issue.Key)
	})
	if err != nil || root == nil || root.Phase != phase.Done {
		t.Fatalf("the root %s reads %+v (%v), want it in phase %s before the roll-forward's read", d.issue.Key, root, err, phase.Done)
	}

	d.read(finished, finished.Revision)
	d.read(finished, finished.Revision)
	if written := writtenTaskEndIDs(t, d.pool, d.issue.Key); !slices.Equal(written, ids) || d.pending() != 1 || !spent() {
		t.Fatalf("after the roll-forward two reads left the rows %v written with %d queued and the mark spent=%t, want only the row %d, put back, queued under its spent mark",
			written, d.pending(), spent(), ids[0])
	}
	d.clock = time.Now().UTC().Add(fault.BackoffMost + time.Second)
	d.run("after the roll-forward")
	accepted := d.listener.acceptedOn(d.topic)
	if len(accepted) != 1 || d.pending() != 0 {
		t.Fatalf("after the roll-forward the architect received %d notices with %d waiting, want the end taken once", len(accepted), d.pending())
	}
	var arrived record.Notice
	if err := json.Unmarshal([]byte(accepted[0].Payload), &arrived); err != nil {
		t.Fatal(err)
	}
	if !sameEnd(arrived.TaskFinished, *queued[0].TaskFinished) {
		t.Fatalf("the architect received %+v, want the end %+v", arrived.TaskFinished, *queued[0].TaskFinished)
	}
	d.read(finished, finished.Revision)
	if written := writtenTaskEndIDs(t, d.pool, d.issue.Key); !slices.Equal(written, ids) || d.pending() != 0 {
		t.Fatalf("a read after the end was taken left the rows %v written with %d queued, want nothing more", written, d.pending())
	}
}

// An architect is told the stop of a running task of its plan. Legion no longer stops a task for its
// architect, so a person stops it as Dispatch lets one: a close of the task's release, naming the
// attempt and its team run. The task has launched and runs on a live launch of its own worker when
// the person stops it. The stop closes the slot under a release and cancels nothing, so this end
// exists only because a stopped task is an end of its own: one notice, keyed by that release, which
// the architect's topic accepts. A replay of each Dispatch event since the stop, and a later wake of
// the issue, tell nothing more.
func TestAnArchitectIsToldTheTaskAPersonStopped(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	recordOutboxWrites(t, r.st.Pool())
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	const task = "document"
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	rows := func() []record.Notice { return writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) }
	accepted := func() []listenerPublish { return taskFinishedPublishes(t, r.notices.acceptedOn(topic)) }

	worker, start := takePlanTask(r, client, task, claim.RoleImplementer)
	running := readTypedPlan(t, client, r.key)
	slot := typedPlanSlot(t, running, task)
	attempt := attestationAttempt(t, running, start.Run)
	if slot.Attempt != start.Run || slot.ClosedAt != nil || slot.Cancelled || !attempt.Current ||
		!slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == start.Launch && !launch.Retired && launch.Session == worker.session
		}) {
		t.Fatalf("before the stop the task's slot reads %+v and its attempt %+v, want it running attempt %s on the live launch %d of %s",
			slot, attempt, start.Run, start.Launch, worker.session)
	}
	if got := rows(); len(got) != 0 {
		t.Fatalf("the task's launch wrote %+v, want no notice: the task has not ended", got)
	}

	r.person(http.MethodPost, "/api/v2/issues/"+r.key+"/tasks/"+url.PathEscape(slot.Key)+"/release/close",
		dispatch.TaskReleaseClose{TeamRun: attempt.TeamRun, Attempt: start.Run}, http.StatusOK, nil)
	stopped := readTypedPlan(t, client, r.key)
	closed := typedPlanSlot(t, stopped, task)
	if closed.Key != slot.Key || closed.ClosedAt == nil || closed.ReleaseID == "" || closed.Cancelled || closed.Cancellation != nil ||
		closed.CompletedWithoutCommit || taskResultStands(stopped, closed.Key) {
		t.Fatalf("the stopped slot reads %+v, want the slot %s closed under a release, not cancelled and with no result: this test observes no stop otherwise",
			closed, slot.Key)
	}

	// The stop's own Dispatch event wakes the daemon. The wait ends at the first notice on the
	// architect's topic, or at its bound, and the read after it says which.
	testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool { return len(accepted()) > 0 })
	// The mark is spelled out here, not built the way the daemon builds it.
	mark := r.key + "/stopped/" + closed.Key + "/" + closed.ReleaseID
	want := record.NoticeTaskFinished{Task: task, Generation: uint64(stopped.Plan.Generation), Ended: "stopped", Mark: mark}
	wantReason := "Task " + task + " of " + r.key + " is stopped."
	told := func(when string) {
		t.Helper()
		written := rows()
		if len(written) != 1 || !sameEnd(written[0].TaskFinished, want) || written[0].Reason != wantReason {
			t.Fatalf("%s the daemon wrote %+v, want exactly one notice of %+v, keyed by the release %s, with reason %q",
				when, written, want, closed.ReleaseID, wantReason)
		}
		arrived := accepted()
		if len(arrived) != 1 {
			t.Fatalf("%s the architect's topic accepted %+v, want the stop's one notice", when, arrived)
		}
		var delivered record.Notice
		if err := json.Unmarshal([]byte(arrived[0].Payload), &delivered); err != nil {
			t.Fatal(err)
		}
		if !sameEnd(delivered.TaskFinished, want) || delivered.Reason != wantReason || arrived[0].DedupeKey == "" {
			t.Fatalf("%s the architect's topic accepted %+v under key %q, want %+v with reason %q",
				when, delivered, arrived[0].DedupeKey, want, wantReason)
		}
	}
	told("after the stop")
	spent, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the stop's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, "dispatch-task-finished", mark)
	})
	if err != nil || !spent {
		t.Fatalf("the stop's mark %s is spent=%t (%v), want it spent with its notice", mark, spent, err)
	}

	// A replay of each event since the stop, the stop's own among them, and a later wake of the
	// issue: neither is a new end.
	replayed := replayTaskIssueEventsAfter(t, r, client, running.Revision)
	if !slices.Contains(replayed, report.TaskChangedEvent) {
		t.Fatalf("the events replayed since the stop are %q, want the stop's own %s among them", replayed, report.TaskChangedEvent)
	}
	later := readTypedPlan(t, client, r.key).Revision
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": "The stop is recorded"}, http.StatusOK, nil)
	replayTaskIssueEvent(t, r, client, later, "issue.updated")
	told(fmt.Sprintf("after the replays of %q and a later wake", replayed))
	architectReadsNoAttemptOrLaunch(t, readTypedPlan(t, client, r.key), rows(), r.notices.acceptedOn(topic), worker.session, start.BindingID)
}

// An authored plan version that removes a task and names no reason for it is a cancellation all the
// same. Dispatch names the removing plan write on the slot, and the architect is told the end under
// that write, on its topic: the reason is the notice's text, not its trigger. Every other
// cancellation fixture here names a reason, so without this case a key that came from the reason
// record rather than from the removing write would silence such a removal and no test would see it.
// The notice is read before the write Dispatch names, so such a key fails at the notice itself.
func TestAnAuthoredRemovalThatNamesNoReasonIsTold(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	recordOutboxWrites(t, r.st.Pool())
	architect := r.worker(claim.RoleArchitect)
	const kept = ":::plan_task{#keep role=\"implementer\" merges=\"false\"}\nKeep the widget.\n:::\n"
	const dropped = ":::plan_task{#drop role=\"implementer\" merges=\"false\"}\nDocument the widget's retired flag.\n:::\n"
	artifact := r.document("plan.md", kept+dropped)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the authored task plan: %d %s", status, body)
	}
	approveTypedPlan(r)
	before := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, before, "drop"); slot.Cancelled || slot.Cancellation != nil {
		t.Fatalf("the registered slot reads %+v, want it live and naming no cancelling write", slot)
	}
	doc := r.upload("plan.md", kept, r.live(artifact).Token)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: architect.grant(), Issue: r.key, ArtifactID: doc.id, Version: doc.version,
	}, false); status != http.StatusOK {
		t.Fatalf("select the authored plan version %d that removes drop with no cancellation: %d %s", doc.version, status, body)
	}
	after := readTypedPlan(t, client, r.key)
	slot := typedPlanSlot(t, after, "drop")
	if !slot.Cancelled || slot.CancelReason != nil {
		t.Fatalf("Dispatch's slot of the removed task reads %+v, want it cancelled with no reason: this test observes no reasonless removal otherwise", slot)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": "The removal is recorded"}, http.StatusOK, nil)
	replayTaskIssueEvent(t, r, client, after.Revision, "issue.updated")
	rows := func() []record.Notice { return writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) }
	// The notice is read before the plan write Dispatch names: a removal recorded with no identity
	// would fail here, at the notice it no longer sends, and the write it names is in the message.
	testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool { return len(rows()) > 0 })
	if got := rows(); len(got) != 1 || got[0].TaskFinished == nil || got[0].TaskFinished.Task != "drop" || got[0].TaskFinished.Ended != "cancelled" ||
		got[0].Reason != "Task drop of "+r.key+" is cancelled." {
		t.Fatalf("the reasonless removal of drop wrote %+v, want one cancelled notice of drop with no reason after its sentence; Dispatch names the removing write %+v",
			got, slot.Cancellation)
	}
	if slot.Cancellation == nil || slot.Cancellation.Version == nil || *slot.Cancellation.Version < 0 {
		t.Fatalf("Dispatch names the plan write that removed drop as %+v, want its plan and version: the daemon tells a removal no notice without them", slot.Cancellation)
	}
	if _, err := uuid.Parse(slot.Cancellation.PlanID); err != nil {
		t.Fatalf("Dispatch names the removing plan as %q, not a plan ID (%v): the daemon tells a removal no notice under it", slot.Cancellation.PlanID, err)
	}
	want := record.NoticeTaskFinished{Task: "drop", Generation: uint64(after.Plan.Generation), Ended: "cancelled",
		Cancellation: &record.NoticeCancellation{PlanID: slot.Cancellation.PlanID, Version: *slot.Cancellation.Version}}
	if got := rows(); !sameEnd(got[0].TaskFinished, want) {
		t.Fatalf("the reasonless removal of drop wrote %+v, want the notice of %+v, carrying the removing write", got[0].TaskFinished, want)
	}
	if got := writtenCancellations(t, r.st.Pool(), r.key); !slices.Equal(got, []string{namedBy(slot.Cancellation)}) {
		t.Fatalf("the reasonless removal's stored notice carries %q, want the removing plan write %s", got, namedBy(slot.Cancellation))
	}
	key := r.key + "/" + slot.Key + "/cancellation/" + slot.Cancellation.PlanID + "/" + fmt.Sprint(*slot.Cancellation.Version)
	spent, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the reasonless removal's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, "dispatch-task-finished", key)
	})
	if err != nil || !spent {
		t.Fatalf("the notice's mark under the removing write, %s, is spent=%t (%v), want it spent", key, spent, err)
	}
	topic := notify.RoleTopicPrefix + string(architect.token)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the reasonless removal's notice to reach the architect", func() bool {
		return len(taskFinishedPublishes(t, r.notices.acceptedOn(topic))) > 0
	})
	if got := receivedTaskEnds(t, r.notices.acceptedOn(topic)); !slices.Equal(got, []taskEndNotice{{"drop", "cancelled"}}) {
		t.Fatalf("the architect's topic accepted %+v, want the reasonless removal's one notice", got)
	}
	architectReadsNoAttemptOrLaunch(t, readTypedPlan(t, client, r.key), rows(), r.notices.acceptedOn(topic), architect.session)
}

func TestDelegatedTaskSettlesOnlyAfterTheChildsVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, result string
		finished     bool
	}{
		{name: "cancelled"},
		{name: "verified", result: `,"delegated_result":{"issue":"LEGION-2","evidence":"37"}`, finished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var slot dispatch.WorkflowTaskSlot
			err := json.Unmarshal([]byte(`{"id":"delegate","key":"delegate","child_closed_seq":7,"child":{"issue":"LEGION-2","status":"done","open":false}`+tc.result+`}`), &slot)
			if err != nil {
				t.Fatal(err)
			}
			done := selectedTaskWork(dispatch.WorkflowSnapshot{
				Plan:  &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "delegate", Role: "implementer", ChildIssue: "LEGION-2"}}},
				Tasks: []dispatch.WorkflowTaskSlot{slot},
			})
			if len(done) != 1 || done[0].Finished != tc.finished {
				t.Fatalf("the daemon reads the %s close as %+v, want finished=%t", tc.name, done, tc.finished)
			}
		})
	}
}
