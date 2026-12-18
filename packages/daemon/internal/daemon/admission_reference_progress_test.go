package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testadmission"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity compares two completed directed
// instances, not exhaustive search or induction. Each has three P2 runs and capacity one.
// The parent/child window is six hours; the cross-dependency window is four, both with hourly
// ticks and finite prescribed planning demand. The unchanged simulator completes before boot,
// using only raw pre-boot Dispatch sources and the external script, never native progress.
// Dispatch HTTP, Postgres, NATS, the daemon consumer and task confirmations are real; the
// existing step-records workers and fake runtime replace agent processes and GitHub only.
func TestAdmissionReferenceCompletesAcyclicWorkAtFiniteCapacity(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the real admission progress reference")
	}
	for _, instance := range []string{"parent-child-chain", "cross-dependency-chain"} {
		t.Run(instance, func(t *testing.T) {
			broker := os.Getenv(liveNATSURLEnv)
			if broker == "" {
				broker = testnats.URL(t)
			}
			board := startScratchDispatchOn(t, scratchDispatchOptions{
				root: os.Getenv(testbuild.RootEnv), binary: os.Getenv(admissionDispatchBinaryEnv), natsURL: broker,
			})
			admissionReferenceProgress(t, board, broker, admissionTrace(t, "reference-progress-"+instance), instance)
		})
	}
}

func admissionReferenceProgress(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence, instance string) {
	t.Helper()
	r := newAdmissionProject(t, board, broker, 1, trace, func(c *config.Config) {
		c.Gates.Design = []record.DesignStep{}
	})
	ref := &admissionReferenceFixture{personHandoverRig: r.board, records: r.records,
		epoch: time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour), family: "admission-bounded-progress"}
	parentChild := instance == "parent-child-chain"
	names := []string{"Front dependent", "Middle prerequisite", "End prerequisite"}
	if parentChild {
		names = []string{"Parent root", "Child midpoint", "Grandchild endpoint"}
	}
	issues := make([]scratchIssue, len(names))
	for index, name := range names {
		issues[index] = r.file(name, "")
		fields := map[string]any{"priority": 2}
		if parentChild && index > 0 {
			fields["labels"] = []string{}
			if index == 2 {
				fields["status"] = "backlog"
			}
		}
		// No daemon exists yet. Both descendants retain their immutable, unparented
		// identities until the scripted parent edits and releases at hours 1 and 2.
		r.board.patch(issues[index].Key, asPerson, fields)
	}
	if !parentChild {
		r.board.patch(issues[0].Key, asPerson, map[string]any{"blocked_by": []string{issues[1].Key}})
		r.board.patch(issues[1].Key, asPerson, map[string]any{"blocked_by": []string{issues[2].Key}})
	}
	sources := admissionReferenceInheritanceSources(ref, issues...)
	for index, issue := range issues {
		source := sources[issue.Key]
		status, labelled := "triage", true
		var blockers []string
		if parentChild && index > 0 {
			labelled = false
			if index == 2 {
				status = "backlog"
			}
		} else if !parentChild && index < 2 {
			blockers = []string{issues[index+1].Key}
		}
		if source.Status != status || source.Parent != nil || source.PrimaryArtifactID == "" ||
			labelled != slices.Contains(source.Labels, "legion") || (!labelled && len(source.Labels) != 0) ||
			!slices.Equal(source.BlockedBy, blockers) {
			ref.fail("scripted-source", issue.Key,
				fmt.Sprintf("P2, %s, labelled=%t, unparented, primary artifact and complete blocked_by %v", status, labelled, blockers), fmt.Sprint(source), nil)
		}
	}
	w := admissionReferenceProgressWindow(ref, sources, issues, parentChild)
	result, grants, err := testadmission.RunReference(w)
	if err != nil {
		ref.fail("reference-run", "", "a completed independent simulator run", err.Error(), nil)
	}
	at := func(hour int) time.Time { return ref.epoch.Add(time.Duration(hour) * time.Hour) }
	wantSpans := [][]sim.SlotSpan{
		{{Taken: at(2), Given: at(3)}},
		{{Taken: at(1), Given: at(2)}},
		{{Taken: at(0), Given: at(1)}},
	}
	order := []int{2, 1, 0}
	horizon := 4
	if parentChild {
		wantSpans = [][]sim.SlotSpan{
			{{Taken: at(0), Given: at(1)}, {Taken: at(4), Given: at(5)}},
			{{Taken: at(1), Given: at(2)}, {Taken: at(3), Given: at(4)}},
			{{Taken: at(2), Given: at(3)}},
		}
		order, horizon = []int{0, 1, 2}, 6
	}
	for index, issue := range issues {
		got, spans := result.Issues[issue.Key], wantSpans[index]
		if !got.FirstStart.Equal(spans[0].Taken) || !got.Done.Equal(spans[len(spans)-1].Given) || !slices.Equal(got.Slots, spans) {
			ref.fail("reference-completion", issue.Key, fmt.Sprintf("exact closed spans %+v and completion %s", spans, spans[len(spans)-1].Given), fmt.Sprint(got), nil)
		}
	}
	if len(grants) != len(issues) {
		ref.fail("reference-ordinary-runs", "", "exactly three ordinary starts", fmt.Sprint(grants), nil)
	}
	for index, which := range order {
		if grant := grants[index]; grant.Key != issues[which].Key || !grant.At.Equal(wantSpans[which][0].Taken) {
			ref.fail("reference-ordinary-runs", issues[which].Key,
				fmt.Sprintf("ordinary start at %s in position %d", wantSpans[which][0].Taken, index), fmt.Sprint(grant), nil)
		}
	}
	trace.put("progress-raw-dispatch", map[string]any{"before_boot": true, "instance": instance, "issues": sources})
	trace.put("progress-reference-input", w)
	trace.put("progress-reference-completed", result)
	r.bootProof()
	defer r.d.stop()

	var actual, expected []map[string]bool
	compare := func(hour int, action string) {
		t.Helper()
		ref.begin(hour, action)
		// Read committed physical rows once, before any expected phase, holder or task wait.
		slots, err := store.ReadOnly(t.Context(), r.st.Pool(), "observe committed bounded-progress holders", func(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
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
		expected = append(expected, testadmission.HoldersAt(result, at(hour)))
		if differences := testadmission.CompareHolders(actual, expected); len(differences) != 0 {
			found := differences[0]
			ref.fail("holder-transition", found.Issue, found.Expected, found.Actual, nil)
		}
		trace.put("progress-holder-transition", map[string]any{"hour": hour, "action": action,
			"committed_slots": slots, "reference_holders": expected[len(expected)-1]})
	}
	freshRank := func(key string, inputs, completed map[string]int64) {
		t.Helper()
		// RankState.Decision is written only by an accepted read. Its retained answer may
		// already be unread after its own start's status write, so Unread=nil is no barrier.
		// begin captures freshFrom before each producer, on fetchDeliveryRank's real clock.
		// The read set covers the requested line/holders and unfinished dependents, so a
		// completed trigger may be absent. Require a fresh request and every todo sequence;
		// reject an older sequence for any completed trigger still present.
		testwait.Eventually(t, "a fresh accepted rank decision covering the ordinary start and any present completed inputs", func() bool {
			ready := false
			err := store.TransactWith(t.Context(), r.st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				state, err := r.records.RankState(ctx, tx, r.cfg.Project)
				if err != nil || state.Decision == nil || state.Decision.RequestedAt.Before(ref.freshFrom) {
					return err
				}
				for input, seq := range inputs {
					if state.Decision.ReadSet.Issues[input] < seq {
						return nil
					}
				}
				for input, seq := range completed {
					if readSeq, present := state.Decision.ReadSet.Issues[input]; present && readSeq < seq {
						return nil
					}
				}
				live, err := r.records.LiveIssues(ctx, tx, r.cfg.Project)
				if err != nil {
					return err
				}
				slots, err := r.records.Slots(ctx, tx)
				if err != nil {
					return err
				}
				slots = record.OwnSlots(live, slots)
				ready = state.Decision.CoversHolders(slots)
				if !ready {
					// An accepted answer covers the pre-grant holders, not necessarily
					// the newly started issue. No other holder may be omitted.
					if index := slices.IndexFunc(slots, func(slot record.Slot) bool { return slot.Issue == key }); index >= 0 {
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
	register := func(issue scratchIssue, architect *stepClaimant) {
		t.Helper()
		code, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
			GrantID: architect.grant(), Issue: issue.Key, ArtifactID: issue.PrimaryArtifactID, Version: 1}, false)
		if code != http.StatusOK {
			ref.fail("gate-registration", issue.Key, "the real primary artifact at version 1 registered with gates off", fmt.Sprintf("%d %s", code, body), nil)
		}
		gates, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the gates-off spec registration", func(ctx context.Context, tx pgx.Tx) (map[string]map[record.DesignStep]record.DesignGate, error) {
			return r.records.Gates(ctx, tx, []string{issue.Key})
		})
		if err != nil {
			t.Fatal(err)
		}
		if gate := gates[issue.Key][record.DesignStepSpec]; gate.ArtifactID != issue.PrimaryArtifactID || gate.LatestVersion != 1 || !record.GateOpen(gate) {
			ref.fail("gate-registration", issue.Key, "its primary artifact/version 1 open without a human approval", fmt.Sprint(gate), nil)
		}
	}
	planner := func(issue scratchIssue) {
		t.Helper()
		r.on(issue.Key)
		r.take(claim.RolePlanner).endTurn()
	}
	end := func(issue scratchIssue) scratchEvent {
		t.Helper()
		// Unlike endByPerson, do not wait for phase.Done before comparing the slot effect.
		changed := r.board.patch(issue.Key, asPerson, map[string]any{"status": "done"})
		return r.applied(issue.Key, changed.LastSeq)
	}
	finished := func(issue scratchIssue) {
		t.Helper()
		r.waitPhaseOf(issue.Key, phase.Done)
		if got := recordOf(t, r.st.Pool(), r.records, issue.Key); got.RunPermit != nil {
			ref.fail("native-completion", issue.Key, "done with no run permit", fmt.Sprint(got), nil)
		}
	}

	if parentChild {
		root, child, grandchild := issues[0], issues[1], issues[2]
		ref.begin(0, "start-parent-root")
		todo := r.patch(root.Key, map[string]any{"status": "todo"})
		freshRank(root.Key, map[string]int64{root.Key: todo.LastSeq}, nil)
		compare(0, "start-parent-root")
		rootPermit := r.permit(root.Key)
		rootArchitect := r.architect(root)
		register(root, rootArchitect)
		planner(root)
		release := func(hour int, action string, parent, child scratchIssue, architect *stepClaimant) {
			t.Helper()
			ref.begin(hour, action)
			parented := r.patch(child.Key, map[string]any{"parent": parent.Key, "labels": []string{"legion"}})
			r.release(architect, child)
			// The HTTP answer is not its event barrier. Ignore every old backlog event,
			// then wait for the new todo fact before the accepted-read barrier.
			event := r.board.newestEvent(child.Key, "issue.updated", func(e scratchEvent) bool {
				return e.Seq > parented.LastSeq && e.status() == "todo"
			})
			r.board.applied(event)
			freshRank(child.Key, map[string]int64{child.Key: event.Seq}, nil)
			compare(hour, action)
		}
		release(1, "release-first-child", root, child, rootArchitect)
		r.waitPhaseOf(root.Key, phase.AwaitingChildren)
		r.keepsPermit(root.Key, rootPermit)
		childPermit := r.permit(child.Key)
		childArchitect := r.workerOf(child.Key, claim.RoleArchitect)
		planner(child)
		release(2, "release-grandchild", child, grandchild, childArchitect)
		r.waitPhaseOf(child.Key, phase.AwaitingChildren)
		r.keepsPermit(root.Key, rootPermit)
		r.keepsPermit(child.Key, childPermit)
		r.permit(grandchild.Key)
		planner(grandchild)

		grandchildDone := end(grandchild)
		// Existing ancestors need no new rank. The processed done fact is the return
		// boundary, and samePass checks the physical row and fact have equal xmin.
		compare(3, "finish-grandchild-and-return-child")
		r.samePass(child.Key, grandchildDone)
		finished(grandchild)
		r.waitPhaseOf(child.Key, phase.Planning)
		r.keepsPermit(root.Key, rootPermit)
		r.keepsPermit(child.Key, childPermit)
		planner(child)
		childDone := end(child)
		compare(4, "finish-child-and-return-root")
		r.samePass(root.Key, childDone)
		finished(child)
		r.waitPhaseOf(root.Key, phase.Planning)
		r.keepsPermit(root.Key, rootPermit)
		planner(root)
		end(root)
		compare(5, "finish-parent-root")
		finished(root)
	} else {
		front, middle, endpoint := issues[0], issues[1], issues[2]
		todos := make(map[string]int64, len(issues))
		ref.begin(0, "start-cross-dependency-end")
		// Apply each producer before the next, but compare once after the complete
		// initial wave. No contender can run before the endpoint's final todo write.
		for _, issue := range issues {
			changed := r.patch(issue.Key, map[string]any{"status": "todo"})
			todos[issue.Key] = changed.LastSeq
		}
		freshRank(endpoint.Key, todos, nil)
		compare(0, "start-cross-dependency-end")
		unchangedGraph := func(action string) {
			t.Helper()
			for _, issue := range issues {
				got := ref.source(issue.Key).BlockedBy
				if got == nil || !slices.Equal(got, sources[issue.Key].BlockedBy) {
					ref.fail("refused-graph-mutation", issue.Key, fmt.Sprint(sources[issue.Key].BlockedBy), fmt.Sprint(got), map[string]string{"probe": action})
				}
			}
		}
		for _, probe := range []struct {
			action, code string
			blocker      string
		}{
			{action: "dependency-cycle", code: "DEPENDENCY_CYCLE", blocker: front.Key},
			{action: "self-link", code: "BLOCKED_BY_INPUT", blocker: endpoint.Key},
		} {
			ref.begin(0, probe.action)
			code, answer := dispatchAnswerAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+endpoint.Key,
				map[string]any{"blocked_by": []string{probe.blocker}}, asPerson)
			if code < 400 || !strings.Contains(string(answer), `"code":"`+probe.code+`"`) ||
				(probe.action == "dependency-cycle" && !strings.Contains(string(answer), endpoint.Key)) {
				ref.fail("dependency-refusal", endpoint.Key, probe.code, fmt.Sprintf("%d %s", code, answer), nil)
			}
			unchangedGraph(probe.action)
			trace.put("progress-"+probe.action+"-refused", jsonAnswer(code, answer))
		}
		for index, issue := range []scratchIssue{endpoint, middle, front} {
			r.permit(issue.Key)
			architect := r.architect(issue)
			register(issue, architect)
			planner(issue)
			action := "finish-cross-dependency-" + []string{"end", "middle", "front"}[index]
			ref.begin(index+1, action)
			done := end(issue)
			if index < 2 {
				next := issues[1-index]
				freshRank(next.Key, map[string]int64{next.Key: todos[next.Key]}, map[string]int64{issue.Key: done.Seq})
			}
			compare(index+1, action)
			finished(issue)
		}
	}
	compare(horizon, "completed-window")
	for _, issue := range issues {
		if got := recordOf(t, r.st.Pool(), r.records, issue.Key); got.Phase != phase.Done || got.RunPermit != nil {
			ref.fail("native-completion", issue.Key, "every started run done with no run permit", fmt.Sprint(got), nil)
		}
	}
}

// admissionReferenceProgressWindow describes external actions and finite demand only. In the
// parent chain, the recorded ENDs at 2,3,3 move with paused work to simulated completion 5,4,3;
// adding done StatusAt entries at those ENDs would incorrectly finish the waiting ancestors.
func admissionReferenceProgressWindow(r *admissionReferenceFixture, sources map[string]admissionReferenceSource, issues []scratchIssue, parentChild bool) window.Window {
	at := func(hour int) time.Time { return r.epoch.Add(time.Duration(hour) * time.Hour) }
	horizon := 4
	if parentChild {
		horizon = 6
	}
	w := window.Window{Format: window.Format, Project: r.cfg.Project, From: at(0), To: at(horizon),
		TickInterval: window.Duration(time.Hour), GateSteps: []string{},
		Parts: []window.Part{{From: at(0), To: at(horizon), Release: "directed-fixture", Commit: "0000000", Rule: record.MainRule.Name}},
		Caps:  []window.CapAt{{At: at(-1), Cap: 1}}, Issues: map[string]*window.Issue{}}
	for index, native := range issues {
		source := sources[native.Key]
		issue := &window.Issue{Key: native.Key, Project: r.cfg.Project, Repo: liveRepo, Created: source.CreatedAt,
			Rank:           []window.RankAt{{At: at(-1), Rank: source.Rank}},
			Priority:       []window.PriorityAt{{At: at(-1), Priority: fmt.Sprintf("P%d", *source.Priority)}},
			Status:         []window.StatusAt{{At: at(-1), Status: source.Status}},
			Labels:         []window.LabelsAt{{At: at(-1), Labels: append([]string{}, source.Labels...)}},
			BlockedByReads: []window.BlockedByReadAt{{From: at(0), Read: true}}}
		for _, blocker := range source.BlockedBy {
			issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: blocker, From: at(0)})
		}
		start, end, registered := 0, 1, 2-index
		if parentChild {
			start, end, registered = index, 3, 0
			if index == 0 {
				end = 2
			} else {
				issue.Parents = []window.ParentLink{{Parent: issues[index-1].Key, From: at(index)}}
				issue.Labels = append(issue.Labels, window.LabelsAt{At: at(index), Labels: []string{"legion"}})
			}
		}
		issue.Status = append(issue.Status, window.StatusAt{At: at(start), Status: "todo"})
		if !parentChild || index == 0 {
			// Even gates-off defaults to spec in gateAt. These are actual native
			// registrations of primary version 1, not invented human approvals.
			issue.Gates = []window.GateEvent{
				{At: at(registered), Kind: "registered", Step: string(record.DesignStepSpec), Artifact: native.PrimaryArtifactID, Version: 1},
				{At: at(registered), Kind: "opened", Step: string(record.DesignStepSpec), Artifact: native.PrimaryArtifactID, Version: 1, Open: true},
			}
		}
		issue.Timeline.Segments = []window.WorkSegment{{Phase: string(phase.Planning), Role: string(claim.RolePlanner),
			Start: at(start), End: at(end), EndedBy: "move"}}
		issue.Timeline.Leaves = []window.Leave{{At: at(end), Status: "done"}}
		w.Issues[native.Key] = issue
	}
	return w
}
