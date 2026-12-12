package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testadmission"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission compares one completed finite
// instance, not an exhaustive or inductive result. One project has capacity one, labelled P2
// roots A/B, a labelled P0 C ranked behind B, and unlabelled external child X/prerequisite P.
// Over twenty logical hours with hourly ticks, ordinary starts are A 0, B 1 and C 16; their
// completions are 15, 16 and 17. X/P never start. The independent simulator finishes before boot.
//
// Dispatch's HTTP server, Postgres, NATS and the daemon's handlers/outbox are real. stepClaimant
// agents speak the worker protocol and record task confirmation; releaseRuntime/fake.Runtime
// and the loopback step-records GitHub server replace Kubernetes processes and GitHub only.
// Only the pod-start gate's time is driven, after registration; machine, workflow, totals,
// database and periodic idle/outbox time remain real.
// Process restart has its own admissionReferenceRestart comparison; this instance never restarts.
func TestAdmissionReferenceContinuesStartedRunWithoutNewAdmission(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the real admission continuation reference")
	}
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		broker = testnats.URL(t)
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: os.Getenv(testbuild.RootEnv), binary: os.Getenv(admissionDispatchBinaryEnv), natsURL: broker,
	})
	admissionReferenceContinuation(t, board, broker, admissionTrace(t, "reference-continuation"))
}

// admissionReferenceContinuation also runs on the hosted proof's existing Dispatch and broker.
// Its one immutable window contains raw pre-boot sources and prescribed work, never a native
// lifecycle observation, rank answer, chosen winner, slot or measured duration.
func admissionReferenceContinuation(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence) {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the real admission continuation reference")
	}
	r := newAdmissionProject(t, board, broker, 1, trace, func(c *config.Config) {
		c.Gates.Design = []record.DesignStep{record.DesignStepSpec}
		c.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
		c.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
	})
	var podRuntime *releaseRuntime
	gateClock := newWaveClock()
	baseTune := r.tune
	r.tune = func(o *overrides) {
		baseTune(o)
		podRuntime = &releaseRuntime{Runtime: r.rt, image: runtime.PodImageConfigured}
		o.runtime = fakeRuntime(podRuntime, r.built).runtime
		o.clock = supervise.RealClock{}
		o.idleTick, o.outboxSweep = 100*time.Millisecond, 100*time.Millisecond
		// Only the pod-start gate uses driven time. Moving the machines' clock would also
		// move workflow deadlines and enqueue work ahead of the real outbox's clock.
		baseSupervising := o.supervising
		o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			if baseSupervising != nil {
				baseSupervising(sup, apply)
			}
			sup.deps.PodStarts = supervise.NewPodStarts(gateClock)
		}
	}
	ref := &admissionReferenceFixture{personHandoverRig: r.board, records: r.records,
		epoch: time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour), family: "admission-continuation"}
	a, b, c := r.file("Atlas reference continuation", ""), r.file("Birch reference occupant", ""), r.file("Cedar reference contender", "")
	x, p := r.file("Xenon external child", ""), r.file("External prerequisite", "")
	roots, all := []scratchIssue{a, b, c}, []scratchIssue{a, b, c, x, p}
	// No daemon exists yet. The raw board move, including B ahead of numeric P0 C, is read
	// back below rather than replaced with a rank manufactured by the comparison.
	for _, issue := range all {
		fields := map[string]any{"priority": 2}
		switch issue.Key {
		case c.Key:
			fields["priority"] = 0
		case x.Key:
			fields["labels"], fields["status"] = []string{}, "backlog"
		case p.Key:
			fields["labels"], fields["status"] = []string{}, "in_progress"
		}
		r.board.patch(issue.Key, asPerson, fields)
	}
	r.board.patch(b.Key, asPerson, map[string]any{"rank": map[string]string{"before": c.Key}})
	r.board.patch(a.Key, asPerson, map[string]any{"rank": map[string]string{"before": b.Key}})
	sources := make(map[string]admissionReferenceSource, len(all))
	for _, issue := range all {
		source := ref.source(issue.Key)
		priority, status, labelled := 2, "triage", true
		switch issue.Key {
		case c.Key:
			priority = 0
		case x.Key:
			status, labelled = "backlog", false
		case p.Key:
			status, labelled = "in_progress", false
		}
		if source.Priority == nil || *source.Priority != priority || source.Status != status ||
			source.BlockedBy == nil || len(source.BlockedBy) != 0 || source.Parent != nil ||
			labelled != slices.Contains(source.Labels, "legion") || (!labelled && len(source.Labels) != 0) {
			ref.fail("scripted-source", issue.Key, fmt.Sprintf("P%d, %s, labelled=%t, no parent and a complete empty dependency set", priority, status, labelled), fmt.Sprint(source), nil)
		}
		sources[issue.Key] = source
	}
	if sources[a.Key].Rank >= sources[b.Key].Rank || sources[b.Key].Rank >= sources[c.Key].Rank {
		ref.fail("scripted-board", c.Key, "raw board rank A < B < C, despite C's P0", fmt.Sprint(sources), nil)
	}
	w := admissionReferenceContinuationWindow(ref, sources, roots, x.Key, p.Key)
	result, grants, err := testadmission.RunReference(w)
	if err != nil {
		t.Fatalf("run the independent continuation admission reference: %v", err)
	}
	at := func(hour int) time.Time { return ref.epoch.Add(time.Duration(hour) * time.Hour) }
	wantSpans := [][]sim.SlotSpan{
		{{Taken: at(0), Given: at(1)}, {Taken: at(2), Given: at(3)}, {Taken: at(4), Given: at(6)},
			{Taken: at(7), Given: at(8)}, {Taken: at(9), Given: at(15)}},
		{{Taken: at(1), Given: at(16)}},
		{{Taken: at(16), Given: at(17)}},
	}
	for index, root := range roots {
		got, spans := result.Issues[root.Key], wantSpans[index]
		if !got.FirstStart.Equal(spans[0].Taken) || !got.Done.Equal(spans[len(spans)-1].Given) || !slices.Equal(got.Slots, spans) {
			ref.fail("reference-completion", root.Key, fmt.Sprintf("start %s, done %s, exact closed spans %+v", spans[0].Taken, spans[len(spans)-1].Given, spans), fmt.Sprint(got), nil)
		}
	}
	var order []string
	for index, grant := range grants {
		order = append(order, grant.Key)
		if index >= len(roots) || !grant.At.Equal(wantSpans[index][0].Taken) {
			ref.fail("reference-ordinary-runs", grant.Key, "exactly A at 0, B at 1 and C at 16", fmt.Sprint(grants), nil)
		}
	}
	if !slices.Equal(order, []string{a.Key, b.Key, c.Key}) {
		ref.fail("reference-ordinary-runs", "", fmt.Sprint([]string{a.Key, b.Key, c.Key}), fmt.Sprint(order), nil)
	}
	for _, key := range []string{x.Key, p.Key} {
		if got := result.Issues[key]; !got.FirstStart.IsZero() || !got.Done.IsZero() || len(got.Slots) != 0 {
			ref.fail("reference-external-issue", key, "no ordinary start, completion or slot", fmt.Sprint(got), nil)
		}
	}
	trace.put("continuation-raw-dispatch", map[string]any{"before_boot": true, "issues": sources})
	trace.put("continuation-reference-input", w)
	trace.put("continuation-reference-completed", result)
	r.bootProof()
	defer r.d.stop()

	var actual, expected []map[string]bool
	compare := func(when time.Duration, action string) []record.Slot {
		t.Helper()
		ref.step, ref.action = int(when/time.Hour), action
		// One committed read, not a poll for a holder, phase or winner. In particular, a
		// wait-ending fact is followed by this read before any native recovery can be awaited.
		slots, err := store.ReadOnly(t.Context(), r.st.Pool(), "observe committed continuation holders", func(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
			return r.records.Slots(ctx, tx)
		})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, slot := range slots {
			got[slot.Issue] = true
		}
		actual = append(actual, got)
		expected = append(expected, testadmission.HoldersAt(result, ref.epoch.Add(when)))
		if differences := testadmission.CompareHolders(actual, expected); len(differences) != 0 {
			found := differences[0]
			ref.fail("holder-transition", found.Issue, found.Expected, found.Actual, nil)
		}
		trace.put("continuation-holder-transition", map[string]any{"at": when.String(), "action": action,
			"committed_slots": slots, "reference_holders": expected[len(expected)-1]})
		return slots
	}
	freshRank := func(key string, seq int64) {
		t.Helper()
		// Only an ordinary start uses this barrier. The accepted decision and current holder
		// scope are read together; a later status may make the retained decision unread.
		testwait.Eventually(t, "an accepted rank decision covering the ordinary-start mutation", func() bool {
			ready := false
			err := store.TransactWith(t.Context(), r.st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				state, err := r.records.RankState(ctx, tx, r.cfg.Project)
				if err != nil || state.Decision == nil || state.Decision.ReadSet.Issues[key] < seq {
					return err
				}
				issues, err := r.records.LiveIssues(ctx, tx, r.cfg.Project)
				if err != nil {
					return err
				}
				slots, err := r.records.Slots(ctx, tx)
				if err != nil {
					return err
				}
				slots = record.OwnSlots(issues, slots)
				ready = state.Decision.CoversHolders(slots)
				if !ready {
					index := slices.IndexFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
					if index >= 0 {
						ready = state.Decision.CoversHolders(slices.Delete(slots, index, index+1))
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			return ready
		})
	}
	unstarted := func(keys ...string) {
		t.Helper()
		for _, key := range keys {
			issue, err := store.ReadOnly(t.Context(), r.st.Pool(), "read an unstarted external issue or contender", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
				return r.records.Issue(ctx, tx, key)
			})
			if err != nil {
				t.Fatal(err)
			}
			if issue != nil {
				r.forbidden(key)
				continue
			}
			// Triage and unlabelled external issues need not have a workflow record.
			// The existing forbidden leaf requires one; still inspect their launch history.
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key {
					ref.fail("forbidden-new-run", key, "no runtime start", call.Method, nil)
				}
			}
			var starts int
			if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key).Scan(&starts); err != nil {
				t.Fatal(err)
			}
			if starts != 0 {
				ref.fail("forbidden-new-run", key, "no queued or sent supervise start", fmt.Sprint(starts), nil)
			}
		}
	}
	// workerOf and attach register the actual launch and say ready before returning. The
	// machine's unlock has then armed its full settle in PodStarts. Read the gate's own
	// completion record, not an admission holder or a copied settle duration.
	settle := func(worker *stepClaimant) {
		t.Helper()
		launch := lastLaunch(t, r.rt, worker.token)
		if worker.bootToken != launch.BootToken || r.d.claim(worker.token).Generation != launch.Generation {
			t.Fatalf("settle %s: the recording agent is not attached to the current launch", worker.token)
		}
		const startedLine = "supervise: started a role's process in its issue pod"
		const endedLine = "supervise: a role's session load in its issue pod ended"
		testwait.Eventually(t, fmt.Sprintf("the registered load of %s at generation %d ends", worker.token, launch.Generation), func() bool {
			logs := r.logs.String()
			ended := loggedMessages(t, logs, endedLine)
			for _, line := range ended {
				if line["claim"] != string(worker.token) || line["generation"] != float64(launch.Generation) {
					continue
				}
				_, registered := line["registered"]
				if line["endedBy"] != "registration" || !registered || line["releasedByBound"] == true {
					t.Fatalf("the current load of %s did not finish its registration settle: %+v", worker.token, line)
				}
				return true
			}
			started := false
			for _, line := range loggedMessages(t, logs, startedLine) {
				if slices.ContainsFunc(ended, func(end map[string]any) bool {
					return end["claim"] == line["claim"] && end["generation"] == line["generation"]
				}) {
					continue
				}
				if line["claim"] == string(worker.token) && line["generation"] == float64(launch.Generation) {
					started = true
					continue
				}
				// Do not drive an unregistered load's bound to release another role. All
				// earlier loads must have ended before this registered one is driven.
				t.Fatalf("refuse to advance the pod-start clock past another unfinished load: %+v", line)
			}
			if !started {
				return false
			}
			// fireNext uses the actual earliest deadline and preserves every callback due
			// there. Stop driving as soon as the current generation's completion is logged.
			if !gateClock.fireNext() {
				t.Fatalf("the registered load of %s has no armed pod-start deadline", worker.token)
			}
			return false
		})
	}
	architect := func(issue scratchIssue) *stepClaimant {
		t.Helper()
		worker := r.architect(issue)
		settle(worker)
		return worker
	}
	take := func(role claim.Role) *stepClaimant {
		t.Helper()
		worker := r.take(role)
		settle(worker)
		return worker
	}
	token := r.tokenOf(a.Key, claim.RoleArchitect)
	pod := sandbox.SandboxName(token)
	podRuntime.sandboxName = pod
	r.rt.ScriptSpawn(fake.SpawnResult{Locator: admissionPodLocator(token, pod, 1)})
	r.rt.ScriptPodRepository(token, liveRepo)
	r.rt.ScriptIssuePod(a.Key, "admission-pod-1")
	todoA := r.patch(a.Key, map[string]any{"status": "todo"})
	freshRank(a.Key, todoA.LastSeq)
	compare(0, "start-A")
	arch := architect(a)
	permitA := r.permit(a.Key)
	unstarted(b.Key, c.Key, x.Key, p.Key)

	// Both contenders stand in the real line before A's question returns its slot.
	todoB := r.patch(b.Key, map[string]any{"status": "todo"})
	todoC := r.patch(c.Key, map[string]any{"status": "todo"})
	ask := r.question(arch, a.Key)
	opened := r.board.newestEvent(a.Key, "ask.opened", nil)
	r.board.applied(opened)
	freshRank(b.Key, todoB.LastSeq)
	compare(time.Hour, "ask-person-and-start-B")
	r.waitingForPerson(a.Key)
	architect(b)
	permitB := r.permit(b.Key)
	heldB, callsB := *r.d.state().Issues[b.Key].Slot, len(r.rt.Calls())
	r.on(a.Key)
	keeps := func() {
		t.Helper()
		r.keepsPermit(a.Key, permitA)
		r.keepsPermit(b.Key, permitB)
		r.unchangedHolder(b.Key, heldB, callsB)
		unstarted(c.Key, x.Key, p.Key)
	}
	keeps()

	r.signals.bind(signals.Idle)
	beforeAnswer := arch.workedAlone()
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "Use the western region.", "expected_edited_at": nil}, nil)
	answered := r.board.newestEvent(a.Key, "ask.answered", nil)
	r.board.applied(answered)
	compare(2*time.Hour, "answer-person-ask")
	r.samePass(a.Key, answered)
	r.waitPhaseOf(a.Key, phase.Admitted)
	arch.awaitAlone(beforeAnswer + 1)
	keeps()

	r.gate(a, arch, true)
	// Opening an approval ask does not yield the turn. gate's human-handoff comment does.
	approvalHandoff := r.board.newestEvent(a.Key, "comment.created", nil)
	r.board.applied(approvalHandoff)
	compare(3*time.Hour, "request-spec-approval")
	r.waitingForPerson(a.Key)
	keeps()
	r.board.approve(a.PrimaryArtifactID)
	approved := r.board.newestEvent(a.Key, "artifact.approved", nil)
	r.board.applied(approved)
	compare(4*time.Hour, "approve-spec-gate")
	r.samePass(a.Key, approved)
	r.waitPhaseOf(a.Key, phase.Planning)
	keeps()
	r.finishStep(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	compare(5*time.Hour, "finish-planning")
	keeps()
	settle(r.worker(claim.RolePlanner))

	// X existed outside this tree at boot. A real parent edit and the architect's release,
	// not a write of A's phase, put A in awaiting_children while X remains unlabelled.
	r.patch(x.Key, map[string]any{"parent": a.Key})
	r.release(arch, x)
	xReleased := r.board.issue(x.Key)
	r.applied(x.Key, xReleased.LastSeq)
	compare(6*time.Hour, "parent-and-release-external-child")
	r.waitPhaseOf(a.Key, phase.AwaitingChildren)
	keeps()
	xDone := r.board.patch(x.Key, asPerson, map[string]any{"status": "done"})
	childFinished := r.applied(x.Key, xDone.LastSeq)
	compare(7*time.Hour, "finish-external-child")
	r.samePass(a.Key, childFinished)
	r.waitPhaseOf(a.Key, phase.Implementing)
	imp := take(claim.RoleImplementer)
	keeps()

	r.patch(a.Key, map[string]any{"blocked_by": []string{p.Key}})
	compare(8*time.Hour, "link-external-prerequisite")
	keeps()
	pDone := r.board.patch(p.Key, asPerson, map[string]any{"status": "done"})
	prerequisiteFinished := r.applied(p.Key, pDone.LastSeq)
	compare(9*time.Hour, "finish-external-prerequisite")
	r.samePass(a.Key, prerequisiteFinished)
	r.waitPhaseOf(a.Key, phase.Implementing)
	keeps()
	r.github.open(claim.IssueBranch(a.Key), r.number)
	r.finish(imp, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	compare(10*time.Hour, "finish-implementing")
	keeps()
	r.finishStep(claim.RoleTester, "test", testCompletion, phase.Reviewing)
	compare(11*time.Hour, "finish-testing")
	keeps()
	settle(r.worker(claim.RoleTester))
	r.reviewStep(phase.Accepting)
	compare(12*time.Hour, "approve-review")
	keeps()
	settle(r.worker(claim.RoleReviewer))
	heldA := *r.d.state().Issues[a.Key].Slot
	code, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: arch.grant(), Issue: a.Key, To: phase.Implementing, Reason: "Acceptance requires one additional invariant."}, false)
	if code != http.StatusOK {
		t.Fatalf("send-back: %d %s", code, body)
	}
	compare(13*time.Hour, "acceptance-backward-to-implementing")
	r.waitPhaseOf(a.Key, phase.Implementing)
	r.unchangedHolder(a.Key, heldA, len(r.rt.Calls()))
	keeps()
	imp = take(claim.RoleImplementer)
	imp.endTurn()
	imp.waitState(supervise.StateIdle)
	compare(13*time.Hour+30*time.Minute, "idle-turn-gap")
	keeps()

	// Only this fixture's quiet observations are backdated. The real periodic tick must
	// mark the release, run its workspace check and call ReleaseIssue through the outbox.
	admissionWait(t, "the periodic idle producer releases A's pod", func() bool {
		if _, err := r.st.Pool().Exec(t.Context(), `update claims set updated_at = now() - interval '30 minutes',
			activity_at = now() - interval '25 minutes', activity_background = false, activity_kinds = '',
			activity_next_reminder_at = null where issue = $1`, a.Key); err != nil {
			t.Fatal(err)
		}
		if _, err := r.st.Pool().Exec(t.Context(), `insert into listener_reports(project, ready_at) values ($1, now())
			on conflict(project) do update set ready_at = excluded.ready_at`, r.project); err != nil {
			t.Fatal(err)
		}
		var releasing bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from issue_releases where issue = $1)`, a.Key).Scan(&releasing); err != nil {
			t.Fatal(err)
		}
		for _, worker := range []*stepClaimant{arch, imp} {
			held := r.d.claim(worker.token)
			if held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
				return false
			}
		}
		return !releasing
	})
	if !slices.Contains(podRuntime.teardownsAsked(), "ReleaseIssue") {
		t.Fatal("the periodic idle tick never reached the actual ReleaseIssue runtime boundary")
	}
	compare(14*time.Hour, "periodic-idle-release")
	r.unchangedHolder(a.Key, heldA, len(r.rt.Calls()))
	keeps()

	// Reattach existing recording agents to the launches the real resume/phase producers make.
	// This is neither a daemon restart nor a direct restoration of a slot or run permit.
	reattach := func(worker *stepClaimant) {
		t.Helper()
		testwait.Eventually(t, "a new runtime launch of "+string(worker.token), func() bool {
			return lastLaunch(t, r.rt, worker.token).BootToken != worker.bootToken
		})
		worker.relaunched()
		settle(worker)
	}
	resume := func(worker *stepClaimant) {
		t.Helper()
		r.rt.ScriptResume(fake.SpawnResult{Locator: admissionPodLocator(worker.token, pod, r.d.claim(worker.token).Generation+1)})
		code, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(worker.token)+"/resume", nil, true)
		if code != http.StatusOK && code != http.StatusAccepted {
			t.Fatalf("operator resume %s: %d %s", worker.token, code, body)
		}
		compare(14*time.Hour, "operator-resume-"+string(worker.role))
		r.unchangedHolder(a.Key, heldA, len(r.rt.Calls()))
		keeps()
		reattach(worker)
	}
	beforeWake := arch.workedAlone()
	resume(arch)
	arch.awaitAlone(beforeWake + 1)
	resume(imp)
	imp = take(claim.RoleImplementer)
	archLaunch, impLaunch := lastLaunch(t, r.rt, arch.token), lastLaunch(t, r.rt, imp.token)
	trace.put("continuation-idle-wake", map[string]any{
		"architect":   map[string]any{"claim": arch.token, "generation": archLaunch.Generation},
		"implementer": map[string]any{"claim": imp.token, "generation": impLaunch.Generation},
		"permit":      permitA, "slot": heldA})
	r.finish(imp, "implement", api.HandoffCompleteRequest{Summary: "revised", Commit: stepRecordsHead}, phase.Testing)
	compare(14*time.Hour+15*time.Minute, "finish-revised-implementation")
	keeps()
	reattach(r.worker(claim.RoleTester))
	r.finishStep(claim.RoleTester, "test", testCompletion, phase.Reviewing)
	compare(14*time.Hour+30*time.Minute, "finish-revised-testing")
	keeps()
	reattach(r.worker(claim.RoleReviewer))
	r.reviewStep(phase.Accepting)
	compare(14*time.Hour+45*time.Minute, "approve-revised-review")
	keeps()
	r.accept()
	r.finishStep(claim.RoleImplementer, "", r.retroCompletion(&stepRecordsRating), phase.Merging)
	merger := take(claim.RoleMerger)
	merger.endTurn()
	r.merge()
	r.waitPhaseOf(a.Key, phase.Done)
	compare(15*time.Hour, "accept-and-merge-A")
	if got := recordOf(t, r.st.Pool(), r.records, a.Key); got.RunPermit != nil {
		ref.fail("native-completion", a.Key, "done with no run permit", fmt.Sprint(got), nil)
	}
	r.keepsPermit(b.Key, permitB)
	r.unchangedHolder(b.Key, heldB, callsB)
	unstarted(c.Key, x.Key, p.Key)
	r.signals.bind("")
	r.pulse(c, "clear signals while B still fills the ceiling")
	compare(15*time.Hour, "clear-signals-with-B-holding")
	unstarted(c.Key, x.Key, p.Key)
	r.endByPerson(b)
	freshRank(c.Key, todoC.LastSeq)
	compare(16*time.Hour, "finish-B-and-start-C")
	architect(c)
	r.permit(c.Key)
	r.endByPerson(c)
	compare(17*time.Hour, "finish-C")
	for _, root := range roots {
		if got := recordOf(t, r.st.Pool(), r.records, root.Key); got.Phase != phase.Done || got.RunPermit != nil {
			ref.fail("native-completion", root.Key, "done with no run permit", fmt.Sprint(got), nil)
		}
	}
	unstarted(x.Key, p.Key)
	compare(20*time.Hour, "completed-window")
}

// admissionReferenceContinuationWindow prescribes work independently of the handler run. The
// four-hour implementation demand at 5..9 is paused by X at 6..7, so it actually ends at 10;
// the recorded 9..10 gap before testing absorbs that delay. Link wait 8..9 does not stop work.
// The fixed 13:30..14:00 turn gap keeps A's same slot; all work and every leave are finite.
func admissionReferenceContinuationWindow(r *admissionReferenceFixture, sources map[string]admissionReferenceSource, roots []scratchIssue, child, prerequisite string) window.Window {
	at := func(hour int) time.Time { return r.epoch.Add(time.Duration(hour) * time.Hour) }
	w := window.Window{Format: window.Format, Project: r.cfg.Project, From: at(0), To: at(20),
		TickInterval: window.Duration(time.Hour), GateSteps: []string{string(record.DesignStepSpec)},
		Parts: []window.Part{{From: at(0), To: at(20), Release: "directed-fixture", Commit: "0000000", Rule: record.MainRule.Name}},
		Caps:  []window.CapAt{{At: at(-1), Cap: 1}}, Issues: map[string]*window.Issue{}}
	for key, source := range sources {
		issue := &window.Issue{Key: key, Project: r.cfg.Project, Repo: liveRepo, Created: source.CreatedAt,
			Rank:           []window.RankAt{{At: at(-1), Rank: source.Rank}},
			Priority:       []window.PriorityAt{{At: at(-1), Priority: fmt.Sprintf("P%d", *source.Priority)}},
			Status:         []window.StatusAt{{At: at(-1), Status: source.Status}},
			Labels:         []window.LabelsAt{{At: at(-1), Labels: append([]string{}, source.Labels...)}},
			BlockedByReads: []window.BlockedByReadAt{{From: at(0), Read: true}}}
		for _, blocker := range source.BlockedBy {
			issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: blocker, From: at(0)})
		}
		w.Issues[key] = issue
	}
	a, b, c := w.Issues[roots[0].Key], w.Issues[roots[1].Key], w.Issues[roots[2].Key]
	a.Status = append(a.Status, window.StatusAt{At: at(0), Status: "todo"})
	for _, issue := range []*window.Issue{b, c} {
		issue.Status = append(issue.Status, window.StatusAt{At: at(1), Status: "todo"})
	}
	a.Asks = []window.Ask{
		{ID: "person-question", Kind: "question", Opened: at(1), Answered: at(2), State: "answered"},
		{ID: "spec-approval", Kind: "approval", Artifact: roots[0].PrimaryArtifactID, Opened: at(3), Answered: at(4), State: "answered"},
	}
	a.Gates = []window.GateEvent{
		{At: at(3), Kind: "registered", Step: string(record.DesignStepSpec), Artifact: roots[0].PrimaryArtifactID, Version: 1},
		{At: at(4), Kind: "opened", Step: string(record.DesignStepSpec), Artifact: roots[0].PrimaryArtifactID, Version: 1, Open: true},
	}
	a.BlockedBy = append(a.BlockedBy, window.BlockLink{Blocker: prerequisite, From: at(8)})
	a.BlockedByReads = append(a.BlockedByReads, window.BlockedByReadAt{From: at(8), Read: true})
	x, p := w.Issues[child], w.Issues[prerequisite]
	x.Parents = []window.ParentLink{{Parent: a.Key, From: at(6)}}
	x.Status = append(x.Status, window.StatusAt{At: at(6), Status: "todo"}, window.StatusAt{At: at(7), Status: "done"})
	p.Status = append(p.Status, window.StatusAt{At: at(9), Status: "done"})
	a.Timeline.Waits = []window.Wait{
		{Kind: window.WaitPerson, Start: at(1), End: at(2), Ask: "person-question"},
		{Kind: window.WaitPerson, Start: at(3), End: at(4), Ask: "spec-approval", Artifact: roots[0].PrimaryArtifactID, Version: 1},
		{Kind: window.WaitChildren, Start: at(6), End: at(7), On: []string{child}, EndedBy: window.EndedByChildDone},
		{Kind: window.WaitLink, Start: at(8), End: at(9), On: []string{prerequisite}, EndedBy: window.EndedByBlockerDone},
	}
	segment := func(atPhase phase.Phase, role claim.Role, start, end time.Duration) window.WorkSegment {
		return window.WorkSegment{Phase: string(atPhase), Role: string(role), Start: r.epoch.Add(start), End: r.epoch.Add(end), EndedBy: "move"}
	}
	a.Timeline.Segments = []window.WorkSegment{
		segment(phase.Admitted, claim.RoleArchitect, 0, time.Hour),
		segment(phase.AwaitingPerson, "", time.Hour, 2*time.Hour),
		segment(phase.Admitted, claim.RoleArchitect, 2*time.Hour, 3*time.Hour),
		segment(phase.AwaitingPerson, "", 3*time.Hour, 4*time.Hour),
		segment(phase.Planning, claim.RolePlanner, 4*time.Hour, 5*time.Hour),
		segment(phase.Implementing, claim.RoleImplementer, 5*time.Hour, 9*time.Hour),
		segment(phase.Testing, claim.RoleTester, 10*time.Hour, 11*time.Hour),
		segment(phase.Reviewing, claim.RoleReviewer, 11*time.Hour, 12*time.Hour),
		segment(phase.Accepting, claim.RoleArchitect, 12*time.Hour, 13*time.Hour),
		segment(phase.Implementing, claim.RoleImplementer, 13*time.Hour, 13*time.Hour+30*time.Minute),
		segment(phase.Implementing, claim.RoleImplementer, 14*time.Hour, 14*time.Hour+15*time.Minute),
		segment(phase.Testing, claim.RoleTester, 14*time.Hour+15*time.Minute, 14*time.Hour+30*time.Minute),
		segment(phase.Reviewing, claim.RoleReviewer, 14*time.Hour+30*time.Minute, 14*time.Hour+45*time.Minute),
		segment(phase.Accepting, claim.RoleArchitect, 14*time.Hour+45*time.Minute, 15*time.Hour),
		segment(phase.Merging, claim.RoleMerger, 15*time.Hour, 15*time.Hour),
	}
	for i := range a.Timeline.Segments {
		work := &a.Timeline.Segments[i]
		if work.Phase == string(phase.Reviewing) {
			work.Outcome = string(raw.TriggerReviewApproved)
		}
		if work.Phase == string(phase.Merging) {
			work.Outcome = string(raw.TriggerPullRequestMerged)
		}
		if work.Phase != string(phase.AwaitingPerson) && work.Start.Before(work.End) {
			a.Timeline.Turns = append(a.Timeline.Turns, window.Turn{Role: work.Role, Start: work.Start, End: work.End, EndedBy: "agent_end"})
		}
	}
	a.Timeline.Moves = []window.PhaseMove{{At: at(13), From: string(phase.Accepting), To: string(phase.Implementing),
		Trigger: string(raw.TriggerBackward), Cause: raw.CauseSendBack}}
	a.Timeline.Leaves = []window.Leave{{At: at(15), Status: "done"}}
	b.Timeline.Segments = []window.WorkSegment{segment(phase.Admitted, claim.RoleArchitect, time.Hour, 16*time.Hour)}
	b.Timeline.Leaves = []window.Leave{{At: at(16), Status: "done"}}
	// C's one hour of prescribed demand moves from its arrival at 1 to its ordinary start at 16.
	c.Timeline.Segments = []window.WorkSegment{segment(phase.Admitted, claim.RoleArchitect, time.Hour, 2*time.Hour)}
	c.Timeline.Leaves = []window.Leave{{At: at(2), Status: "done"}}
	return w
}
