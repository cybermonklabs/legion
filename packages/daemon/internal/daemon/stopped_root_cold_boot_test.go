package daemon

import (
	"encoding/json"
	"testing"

	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestColdBootDoesNotAdmitAnUnrecordedRootAfterASessionTodo(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 3)
	recordOutboxWrites(t, r.pool)
	root := r.create(asPerson, "Check filing deadlines", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(root.Key, "todo")
	park := r.setStatus(root.Key, "backlog")
	moved := r.patch(root.Key, asSession, map[string]any{"status": "todo"})
	lifecycle := r.basisWorkflow(root.Key).Lifecycle
	if lifecycle == nil || lifecycle.Holding == nil || lifecycle.HoldSeq != park.LastSeq || moved.Status != "todo" {
		t.Fatalf("premise: want Todo while the stop at %d still holds, got issue %+v lifecycle %+v", park.LastSeq, moved, lifecycle)
	}
	unlabelledRoot := r.create(asPerson, "Check the archive retention policy", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(unlabelledRoot.Key, "todo")
	removed := r.addLabel(unlabelledRoot.Key, asPerson, "filing")
	r.setStatus(unlabelledRoot.Key, "backlog")
	unlabelledTodo := r.patch(unlabelledRoot.Key, asSession, map[string]any{"status": "todo"})
	relabelled := r.addLabel(unlabelledRoot.Key, asPerson, dispatch.LegionLabel)
	if !(removed.LastSeq < unlabelledTodo.LastSeq && unlabelledTodo.LastSeq < relabelled.LastSeq && relabelled.Status == "todo") {
		t.Fatalf("premise: want label removal, unlabelled Todo, then label restoration at unchanged Todo: %+v %+v %+v", removed, unlabelledTodo, relabelled)
	}
	labelLifecycle := r.basisWorkflow(unlabelledRoot.Key).Lifecycle
	if labelLifecycle == nil || labelLifecycle.Holding == nil || labelLifecycle.Holding.Cause != "label_removed" {
		t.Fatalf("premise: the snapshot must still hold the label stop: %+v", labelLifecycle)
	}
	control := r.create(asPerson, "Review the filing checklist", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(control.Key, "todo")
	r.boot()
	r.admitted(control.Key)
	if got := coldBootRootStarts(t, r, control.Key); len(got) != 1 {
		t.Fatalf("cold boot queued %d architect starts for the eligible control, want 1", len(got))
	}
	if got := coldBootRootStarts(t, r, root.Key); len(got) != 0 {
		t.Errorf("cold boot queued %d architect starts for the history-stopped root %s at Todo %d without a person's resume", len(got), root.Key, moved.LastSeq)
	}
	if local := readIssue(t, r.pool, root.Key); local != nil && local.StoppedBy == "" {
		t.Errorf("the history-stopped root acquired an unstopped local record: %+v", local)
	}
	if got := coldBootRootStarts(t, r, unlabelledRoot.Key); len(got) != 0 {
		t.Fatalf("cold boot queued %d starts despite the label stop shown by Dispatch", len(got))
	}
	if local := readIssue(t, r.pool, unlabelledRoot.Key); local != nil && local.StoppedBy == "" {
		t.Fatalf("the relabelled root acquired an unstopped local record: %+v", local)
	}
}

func TestColdBootFirstArchitectStartKeepsTheOriginalStandingReview(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	recordOutboxWrites(t, r.pool)
	root := r.create(asPerson, "Review the filing schedule", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(root.Key, "todo")
	park := r.setStatus(root.Key, "backlog")
	review := r.approve(root.PrimaryArtifactID)
	approved := r.newestEvent(root.Key, "artifact.approved", nil)
	resumed := r.setStatus(root.Key, "todo")
	lifecycle := r.basisWorkflow(root.Key).Lifecycle
	if lifecycle == nil || lifecycle.Holding != nil || lifecycle.Resumed == nil || lifecycle.Resumed.ClearsSeq != park.LastSeq || lifecycle.Resumed.Seq != resumed.LastSeq {
		t.Fatalf("premise: the person's Todo at %d must clear stop %d: %+v", resumed.LastSeq, park.LastSeq, lifecycle)
	}
	r.boot()
	r.admitted(root.Key)
	starts := coldBootRootStarts(t, r, root.Key)
	if len(starts) != 1 || starts[0].Kept == nil || len(starts[0].Kept.Decisions) != 1 {
		t.Fatalf("the one queued architect start must carry the original approval %s, got %+v", approved.factID(), starts)
	}
	got := starts[0].Kept.Decisions[0]
	if got.Issue != root.Key || got.Ref != dispatch.DocumentRef(root.Key, true, "") || got.Decision != record.DecisionDesignApproved ||
		got.Actor != "user:smoke" || !got.At.Equal(review.CreatedAt) || got.Artifact != root.PrimaryArtifactID ||
		got.Version != review.Version || got.Seq != approved.Seq {
		t.Fatalf("the first architect got approval %+v, want %s version %d at %s by user:smoke, event %s sequence %d",
			got, root.PrimaryArtifactID, review.Version, review.CreatedAt, approved.factID(), approved.Seq)
	}
}

func TestParkedRootKeepsCustodyThroughApprovalAnswerAndSessionTodo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newPersonHandoverRig(t, 2)
	recordOutboxWrites(t, r.pool)
	root := r.create(asPerson, "Review the release checklist", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(root.Key, "todo")
	var ask scratchAsk
	dispatchCallAs(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+root.Key+"/asks",
		map[string]any{"question": "Which region ships first?"}, &ask, asSession)
	if ask.ID == "" {
		t.Fatal("Dispatch did not open the original ask")
	}
	park := r.setStatus(root.Key, "backlog")
	parked := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == park.LastSeq })
	client := dispatch.New(r.baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, r.cfg.Project, nil))
	records := record.NewStore()
	work := &workflowRuntime{dispatch: client, dispatchProject: r.cfg.Project, pool: r.pool, records: records, log: quietLogger()}
	engine := workflow.New(records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: r.pool, dispatch: client, dispatchProject: r.cfg.Project, records: records, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	readFact := func(event scratchEvent) intake.Fact {
		t.Helper()
		raw, found, err := client.IssueEvent(ctx, root.Key, event.ID)
		if err != nil || !found {
			t.Fatalf("read Dispatch event %s: found=%t, err=%v", event.factID(), found, err)
		}
		fact, _, err := intake.DecodeDispatchEvent(r.cfg.Project, root.Key, raw)
		if err != nil || fact == nil {
			t.Fatalf("decode Dispatch event %s: fact=%+v, err=%v", event.factID(), fact, err)
		}
		return fact
	}
	held := func(after, status, askState string) {
		t.Helper()
		if got := coldBootRootStarts(t, r, root.Key); len(got) != 0 {
			t.Errorf("%s queued %d architect starts, want none", after, len(got))
		}
		if got := r.asks(root.Key); len(got) != 1 || got[0].ID != ask.ID || got[0].State != askState {
			t.Errorf("%s left asks %+v, want only the original ask in state %s", after, got, askState)
		}
		var handovers int
		if err := r.pool.QueryRow(ctx, `select count(*) from outbox_written
			where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = 'person-handover'`, root.Key).Scan(&handovers); err != nil {
			t.Fatal(err)
		}
		if got := r.issue(root.Key); handovers != 0 || r.daemonsTodos(root.Key) != 0 || got.Status != status {
			t.Errorf("%s left Dispatch at %s with %d queued approval handovers and %d daemon Todo writes, want %s without a handover",
				after, got.Status, handovers, r.daemonsTodos(root.Key), status)
		}
	}
	held("the park committed before intake", "backlog", "open")
	if r.processed("dispatch", parked.factID()) || readIssue(t, r.pool, root.Key) != nil {
		t.Fatal("the stop reached intake before the approval")
	}

	review := r.approve(root.PrimaryArtifactID)
	approved := r.newestEvent(root.Key, "artifact.approved", nil)
	fact, ok := readFact(approved).(intake.DispatchArtifact)
	if !ok || !fact.PersonApproval() {
		t.Fatalf("Dispatch did not record an approval by the person: %+v", fact)
	}
	prepared, err := work.prepareArtifact(ctx, fact)
	if err != nil {
		t.Fatal(err)
	}
	applyFact(t, r.pool, "dispatch", approved.factID(), prepared, engine)
	if drained, _ := runner.drain(ctx, root.Key, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		t.Fatal("the outbox did not settle after approval")
	}
	held("the primary approval", "backlog", "open")
	if t.Failed() {
		return
	}

	dispatchCallAs(t, r.baseURL, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state",
		map[string]any{"state": "answered", "text": "Start with the east region.", "expected_edited_at": nil}, nil, asPerson)
	answered := r.newestEvent(root.Key, "ask.answered", nil)
	applyFact(t, r.pool, "dispatch", answered.factID(), readFact(answered), engine)
	held("the person's answer", "backlog", "answered")

	moved := r.patch(root.Key, asSession, map[string]any{"status": "todo"})
	read := r.basisWorkflow(root.Key)
	if moved.Status != "todo" || read.Lifecycle == nil || read.Lifecycle.Holding == nil || read.Lifecycle.HoldSeq != park.LastSeq {
		t.Fatalf("the session's Todo should be visible while the stop at %d still holds: %+v, lifecycle %+v", park.LastSeq, moved, read.Lifecycle)
	}
	control := r.create(asPerson, "Check the deployment inventory", map[string]any{"labels": []string{dispatch.LegionLabel}})
	r.setStatus(control.Key, "todo")
	r.boot()
	r.admitted(control.Key)
	held("the session's Todo and cold boot", "todo", "answered")
	if got := r.launches(string(r.architectToken(root.Key))); got != 0 {
		t.Errorf("the launcher started the parked root %d times, want none", got)
	}
	if t.Failed() {
		return
	}

	r.setStatus(root.Key, "backlog")
	resumed := r.setStatus(root.Key, "todo")
	todo := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == resumed.LastSeq })
	r.admitted(root.Key)
	starts := coldBootRootStarts(t, r, root.Key)
	if len(starts) != 1 || starts[0].Kept == nil || len(starts[0].Kept.Decisions) != 1 {
		t.Fatalf("the person's Todo must start one architect with the original review: %+v", starts)
	}
	got := starts[0].Kept.Decisions[0]
	if got.Issue != root.Key || got.Ref != dispatch.DocumentRef(root.Key, true, "") || got.Decision != record.DecisionDesignApproved ||
		got.Actor != "user:smoke" || !got.At.Equal(review.CreatedAt) || got.Artifact != root.PrimaryArtifactID ||
		got.Version != review.Version || got.Seq != approved.Seq {
		t.Fatalf("the architect got %+v, want the original review of %s version %d at %s by user:smoke, sequence %d",
			got, root.PrimaryArtifactID, review.Version, review.CreatedAt, approved.Seq)
	}
	basisDispatchEventHandled(t, r.scratch.natsURL, r.cfg.Project, root.Key, todo)
	for _, event := range []scratchEvent{approved, answered, todo} {
		if _, err := r.apply(ctx, "dispatch", event.factID(), readFact(event)); err != nil {
			t.Fatalf("replay Dispatch event %s: %v", event.factID(), err)
		}
	}
	if starts := coldBootRootStarts(t, r, root.Key); len(starts) != 1 || r.launches(string(r.architectToken(root.Key))) != 1 {
		t.Fatalf("replay did not preserve the single start: %+v", starts)
	}
}

func coldBootRootStarts(t *testing.T, r *personHandoverRig, key string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, raw := range textRows(t, r.pool, `select payload::text from outbox_written where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`, key) {
		var payload record.SuperviseRequest
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("decode the queued start of %s: %v", key, err)
		}
		starts = append(starts, payload)
	}
	return starts
}
