package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestApprovingARootOnTheBacklogWaitsForThePersonsTodo: a person's approval of a root on the backlog
// is recorded and changes no status (INFRA-9487 R7). Only the person's todo starts the root, and a
// descendant that already runs its own tree keeps running through both.
func TestApprovingARootOnTheBacklogWaitsForThePersonsTodo(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 2)
	r.boot()
	labelled := map[string]any{"labels": []string{"legion"}}
	child := r.create(asSession, "Seed vault humidity", labelled)
	r.admit(child.Key)
	root := r.create(asSession, "Agricultural heritage archive", labelled)
	parked := r.setStatus(root.Key, "backlog")
	basisDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, root.Key,
		r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == parked.LastSeq }))
	linked := r.patch(child.Key, asPerson, map[string]any{"parent": root.Key})
	basisDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, child.Key,
		r.newestEvent(child.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == linked.LastSeq }))
	if linked.Parent == nil || *linked.Parent != root.Key {
		t.Fatalf("Dispatch did not put %s under %s: %+v", child.Key, root.Key, linked)
	}
	records := record.NewStore()
	if err := seedTransact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, child.Key)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("record of admitted child %s is missing", child.Key)
		}
		stored.Parent = record.ParentOf(root.Key)
		return recordtest.WriteIssue(ctx, tx, records, *stored)
	}); err != nil {
		t.Fatalf("store the existing link before approving the parked ancestor: %v", err)
	}
	assertChildRuns := func(stage string) {
		t.Helper()
		state, _ := settled(t, r.d, "read the linked descendant "+stage, func(api.State) bool { return true })
		got := r.record(child.Key)
		if got.Tree != child.Key || got.Parent == nil || *got.Parent != root.Key || got.Generation != 1 ||
			got.Phase != phase.Admitted || got.StoppedBy != "" || !record.InWorkflow(got) ||
			state.Issues[child.Key].Slot == nil || !slices.Contains(state.Admission.Active, child.Key) {
			t.Fatalf("%s: linked descendant record %+v, slot %+v, active %v, want the same admitted root still running",
				stage, got, state.Issues[child.Key].Slot, state.Admission.Active)
		}
	}
	assertChildRuns("before the ancestor's approval")
	assertRootWaits := func(stage string) {
		t.Helper()
		state, _ := settled(t, r.d, "read the root on the backlog "+stage, func(api.State) bool { return true })
		if state.Issues[root.Key].Slot != nil || slices.Contains(state.Admission.Active, root.Key) ||
			r.launches(string(r.architectToken(root.Key))) != 0 {
			t.Fatalf("%s: the backlogged root already holds a slot or an architect: %+v", stage, state)
		}
	}
	assertRootWaits("before its approval")
	r.handovers.hold(root.Key, 1)
	approved := r.approve(root.PrimaryArtifactID)
	basisDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, root.Key,
		r.newestEvent(root.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == approved.Version }))
	r.notQueued(root.Key, "backlog", 0)
	assertRootWaits("after its approval")
	assertChildRuns("after the ancestor's approval")
	resumed := r.setStatus(root.Key, "todo")
	basisDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, root.Key,
		r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == resumed.LastSeq }))
	started := r.launchedArchitect(root.Key)
	if started.ID == "" || started.Generation != 1 {
		t.Fatalf("the architect of the root the person moved to todo holds no first-generation start: %+v", started)
	}
	awaitDispatchStatus(t, r.baseURL, root.Key, "in_progress")
	if got := r.record(root.Key); got.Tree != root.Key || got.Generation != 1 || got.StoppedBy != "" || !record.InWorkflow(got) {
		t.Fatalf("the root the person moved to todo was not admitted into its own running tree: %+v", got)
	}
	assertChildRuns("after the ancestor's start")
}

func TestARunningTaskContinuesThroughALaterSpecDraftAndApproval(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	artifact := r.document("plan.md", ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nImplement the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the task plan = %d %s, want 200", status, body)
	}
	before := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, before, "a"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("the first implementation did not wait for its approval: slot %+v, attempts %+v", slot, before.Attempts)
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleImplementer {
			t.Fatalf("an implementer started before the first approval: %+v", call)
		}
	}
	approveTypedPlan(r)
	head := r.repo.Head(t, "main")
	worker, start := takeTypedPlanTask(r, "a")
	worker.waitState(supervise.StateWorking)
	slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "a")
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, start.Run)
	if err != nil || !found || saved.BindingID != start.BindingID || saved.Session != worker.session {
		t.Fatalf("the running task has no matching saved launch: %+v, found %t, error %v", saved, found, err)
	}
	running := attestationTask{worker: worker, start: start, saved: saved}
	calls := len(r.rt.Calls())
	assertRunning := func(stage string) {
		t.Helper()
		view := readTypedPlan(t, client, r.key)
		slot := typedPlanSlot(t, view, "a")
		attempt := attestationAttempt(t, view, running.start.Run)
		if slot.Attempt != running.start.Run || slot.TeamRun != running.saved.TeamRun || slot.Cancelled || slot.ClosedAt != nil ||
			!attempt.Current || attempt.Report != nil || len(attempt.Launches) != 1 {
			t.Fatalf("%s replaced or closed the running attempt: slot %+v, attempt %+v", stage, slot, attempt)
		}
		launch := attempt.Launches[0]
		if launch.Number != running.start.Launch || launch.Session != running.worker.session ||
			launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
			t.Fatalf("%s retired or replaced the running launch: %+v", stage, launch)
		}
		saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, running.start.Run)
		if err != nil || !found || saved.Launch != running.saved.Launch || saved.BindingID != running.saved.BindingID ||
			saved.Session != running.saved.Session || saved.ProcessGeneration != running.saved.ProcessGeneration ||
			saved.EndedAt != nil || saved.ExecutionEndedAt != nil || saved.ScopeEnd != nil {
			t.Fatalf("%s ended or replaced the daemon's task launch: %+v, found %t, error %v", stage, saved, found, err)
		}
		worker, found, err := r.st.ReadClaim(t.Context(), running.worker.token)
		if err != nil || !found || worker.State != supervise.StateWorking || worker.Session != running.worker.session {
			t.Fatalf("%s interrupted the worker: state %s, session %s, found %t, error %v", stage, worker.State, worker.Session, found, err)
		}
		for _, call := range r.rt.Calls()[calls:] {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == running.worker.token ||
				call.Method == "Stop" && call.Locator.Claim == running.worker.token ||
				call.Method == "Release" && call.Released.Claim == running.worker.token {
				t.Fatalf("%s restarted or stopped the original worker: %+v", stage, call)
			}
		}
	}
	assertRunning("the first approval")
	spec := r.specs[r.key]
	var edited struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", map[string]any{"ops": []map[string]string{
		insertAtEnd("\n:::requirement{#later}\nThe widget also supports queued imports.\n:::\n"),
	}}, http.StatusOK, &edited)
	if edited.Version.Number != 2 {
		t.Fatalf("the later draft is version %d, want 2", edited.Version.Number)
	}
	handled := func(kind string) {
		t.Helper()
		var events []scratchEvent
		r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/events", nil, http.StatusOK, &events)
		at := slices.IndexFunc(events, func(e scratchEvent) bool {
			if e.Type != kind {
				return false
			}
			var payload struct {
				ArtifactID string          `json:"artifact_id"`
				Version    json.RawMessage `json:"version"`
			}
			if err := json.Unmarshal(e.Payload, &payload); err != nil || payload.ArtifactID != spec {
				return false
			}
			if kind == "artifact.version" {
				var version struct {
					Number int `json:"number"`
				}
				return json.Unmarshal(payload.Version, &version) == nil && version.Number == 2
			}
			var version int
			return json.Unmarshal(payload.Version, &version) == nil && version == 2
		})
		if at < 0 {
			t.Fatalf("Dispatch recorded no %s for Spec v2: %+v", kind, events)
		}
		basisDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, r.key, events[at])
	}
	handled("artifact.version")
	var reviews []scratchReview
	r.person(http.MethodGet, "/api/v1/artifacts/"+spec+"/reviews", nil, http.StatusOK, &reviews)
	if len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("the later draft must remain unapproved while the first approval stands: %+v", reviews)
	}
	assertRunning("the later unapproved draft")
	var approved scratchReview
	r.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, &approved)
	if approved.Version != 2 || approved.State != "approved" {
		t.Fatalf("the later approval did not approve Spec v2: %+v", approved)
	}
	handled("artifact.approved")
	assertRunning("the later approval")
	running.submit(t, client, report.Facts{Summary: "Implemented the original widget task.", Commit: head, Body: "{}"})
}

func basisDispatchEventHandled(t *testing.T, natsURL, project, issue string, event scratchEvent) {
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	subject := dispatchSubject(project+"."+issue, event.Type)
	var sequence uint64
	testwait.Eventually(t, fmt.Sprintf("Dispatch event %s on %s", event.factID(), subject), func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() {
			return false
		}
		sequence = message.Sequence
		return true
	})
	dispatchHandled(t, js, project, sequence)
}
