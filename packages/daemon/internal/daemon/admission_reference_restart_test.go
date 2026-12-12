package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testadmission"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAdmissionReferenceContinuationSurvivesProcessRestart compares one completed, directed
// instance, not an exhaustive or inductive result: one project, capacity one, three labelled P2
// roots and one unlabelled external prerequisite, over six logical hours with a one-hour tick.
// Predetermined planning demands are A 0..3, B 1..4 and C 2..3. A's link to P stands from hour 1;
// P closes at 2. Planning progresses through that wait, as in the unchanged simulator. C waits
// for B's completion at 4, then runs its hour and finishes at 5. Every model slot must close.
//
// The current executable is stopped and waited for, then restarted against the same store and
// Dispatch. The launcher's stop also destroys its private tmux panes: this checks new runtime
// processes, not survival of the old panes. Dispatch/Postgres/NATS are real; the RPC agent and
// loopback GitHub are explicit stand-ins, not real GitHub or Kubernetes. No force admission is used.
func TestAdmissionReferenceContinuationSurvivesProcessRestart(t *testing.T) {
	// Not parallel: releasedDaemon.startBase has fixed 35-second readiness and 25-second stop bounds.
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the real admission restart reference")
	}
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		broker = testnats.URL(t)
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: os.Getenv(testbuild.RootEnv), binary: os.Getenv(admissionDispatchBinaryEnv), natsURL: broker,
	})
	admissionReferenceRestart(t, board, broker, admissionTrace(t, "reference-restart"))
}

// admissionReferenceRestart is also callable by the hosted admission proof, with its existing
// scratch Dispatch, broker and evidence sink. It starts no in-process daemon or second consumer.
func admissionReferenceRestart(t *testing.T, board *scratchDispatch, broker string, trace *admissionEvidence) {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the real admission restart reference")
	}
	current, standin, contract := admissionReferenceRestartInputs(t)
	h := newProjectRigOn(t, board, broker, "RR"+randomSuffix(t)[:7], liveRepo, 1)
	h.cfg.Gates.Design = []record.DesignStep{}
	r := &admissionReferenceFixture{personHandoverRig: h, records: record.NewStore(),
		epoch: time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour), family: "admission-continuation"}
	launcher := releasedDaemon{t: t, baseLegion: current, baseStandin: standin, baseContract: contract,
		broker: broker, extraConfig: "gates: {design: off}\n", documents: filepath.Join(t.TempDir(), "gate-documents.json")}
	if dir := os.Getenv(admissionEvidenceEnv); dir != "" {
		launcher.daemonLog = evidenceFile(t, filepath.Join(dir, "reference-restart-daemon.log"))
	}
	seedReleasedRepository(t, &launcher)
	file := func(title string, labelled bool) scratchIssue {
		// Dispatch's force field bypasses duplicate-title refusal, not Legion's admission.
		fields := map[string]any{"priority": 2, "force": true}
		if labelled {
			fields["labels"] = []string{"legion"}
		}
		issue := h.create(asSession, title, fields)
		if issue.Status != "triage" {
			r.fail("scripted-staging", issue.Key, "triage before handover", issue.Status, nil)
		}
		if labelled != slices.Contains(issue.Labels, "legion") || (!labelled && len(issue.Labels) != 0) {
			r.fail("scripted-labels", issue.Key, "legion on the ordinary roots and no labels on P", fmt.Sprint(issue.Labels), nil)
		}
		return issue
	}
	a := file("Atlas restart continuation", true)
	b := file("Birch restart capacity holder", true)
	c := file("Cedar restart queued contender", true)
	p := file("External restart prerequisite", false)
	roots, all := []scratchIssue{a, b, c}, []scratchIssue{a, b, c, p}
	// Freeze real identity facts before any daemon can write a lifecycle status. Future
	// statuses, the prerequisite link and work are prescribed external inputs, not observations.
	sources := admissionReferenceInheritanceSources(r, all...)
	for key, source := range sources {
		if source.Status != "triage" || len(source.BlockedBy) != 0 {
			r.fail("scripted-staging", key, "triage with a complete empty dependency set before launch", fmt.Sprint(source), nil)
		}
		labelled := key != p.Key
		if labelled != slices.Contains(source.Labels, "legion") || (!labelled && len(source.Labels) != 0) {
			r.fail("scripted-labels", key, "legion on the ordinary roots and no labels on P", fmt.Sprint(source.Labels), nil)
		}
	}
	w := admissionReferenceRestartWindow(r, sources, roots, p.Key)
	result, grants, err := testadmission.RunReference(w)
	if err != nil {
		t.Fatalf("run the independent restart admission reference: %v", err)
	}
	at := func(hour int) time.Time { return r.epoch.Add(time.Duration(hour) * time.Hour) }
	wantSpans := [][]sim.SlotSpan{
		{{Taken: at(0), Given: at(1)}, {Taken: at(2), Given: at(3)}},
		{{Taken: at(1), Given: at(4)}},
		{{Taken: at(4), Given: at(5)}},
	}
	for index, root := range roots {
		issue, spans := result.Issues[root.Key], wantSpans[index]
		if !issue.FirstStart.Equal(spans[0].Taken) || !issue.Done.Equal(spans[len(spans)-1].Given) ||
			len(issue.Slots) != len(spans) {
			r.fail("reference-completion", root.Key, fmt.Sprintf("start %s, done %s, closed spans %+v",
				spans[0].Taken, spans[len(spans)-1].Given, spans), fmt.Sprint(issue), nil)
		}
		for i, span := range spans {
			if !issue.Slots[i].Taken.Equal(span.Taken) || !issue.Slots[i].Given.Equal(span.Given) {
				r.fail("reference-completion", root.Key, fmt.Sprintf("closed span %+v", span), fmt.Sprint(issue.Slots[i]), nil)
			}
		}
	}
	var order []string
	for _, grant := range grants {
		order = append(order, grant.Key)
	}
	if !slices.Equal(order, []string{a.Key, b.Key, c.Key}) || !result.Issues[p.Key].FirstStart.IsZero() {
		r.fail("reference-ordinary-runs", "", fmt.Sprint([]string{a.Key, b.Key, c.Key}), fmt.Sprint(order), nil)
	}
	trace.put("restart-raw-dispatch", map[string]any{"hour": 0, "before_launch": true, "issues": sources})
	trace.put("restart-reference-input", w)
	launcher.registerGateDocument(a)
	launcher.registerGateDocument(b)
	stop := launcher.startBase(h)
	defer stop()

	// Later source reads verify the native external script only. They never change w or result.
	verifySources := func(hour int) {
		observed := admissionReferenceInheritanceSources(r, all...)
		for key, source := range observed {
			var links []string
			if hour >= 1 && key == a.Key {
				links = []string{p.Key}
			}
			if !slices.Equal(source.BlockedBy, links) {
				r.fail("scripted-links", key, fmt.Sprint(links), fmt.Sprint(source.BlockedBy), nil)
			}
		}
		if hour < 2 && observed[c.Key].Status != "triage" {
			r.fail("scripted-staging", c.Key, "triage until hour 2", observed[c.Key].Status, nil)
		}
		trace.put("restart-script-dispatch", map[string]any{"hour": hour, "issues": observed})
	}
	applied := func(changed scratchIssue) scratchEvent {
		events := h.issueEvents(changed.Key)
		index := slices.IndexFunc(events, func(e scratchEvent) bool { return e.Seq == changed.LastSeq && factEvent(e.Type) })
		if index < 0 {
			t.Fatalf("the event log of %s has no handled fact at sequence %d: %+v", changed.Key, changed.LastSeq, events)
		}
		event := events[index]
		h.applied(event)
		trace.put("restart-script-applied", map[string]any{"mutation": changed, "processed_event": event})
		return event
	}
	var actual, expected []map[string]bool
	compare := func(at time.Duration, action string) []record.Slot {
		t.Helper()
		r.step, r.action = int(at/time.Hour), action
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		// Exactly one committed slot read, never an expected-holder poll. For a return this
		// follows its processed fact directly; no rank HTTP read or phase wait stands between.
		slots, err := store.ReadOnly(ctx, h.pool, "observe committed restart holders", func(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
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
		expected = append(expected, testadmission.HoldersAt(result, r.epoch.Add(at)))
		if differences := testadmission.CompareHolders(actual, expected); len(differences) != 0 {
			found := differences[0]
			r.fail("holder-transition", found.Issue, found.Expected, found.Actual, nil)
		}
		trace.put("restart-holder-transition", map[string]any{"at": at.String(), "action": action,
			"committed_slots": slots, "reference_holders": expected[len(expected)-1]})
		return slots
	}
	freshRank := func(key string, seq int64) {
		t.Helper()
		// An accepted decision covers the holders before its pass either withholds this
		// candidate or grants its slot. Read both scopes in one snapshot, without naming
		// an expected holder, phase or winner. A later Dispatch status may mark the retained
		// decision unread without undoing its pass. Only ordinary starts need this barrier.
		testwait.Eventually(t, "a committed Dispatch rank decision covering the ordinary-start mutation", func() bool {
			ready := false
			err := store.TransactWith(t.Context(), h.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				state, err := r.records.RankState(ctx, tx, h.cfg.Project)
				if err != nil {
					return err
				}
				if state.Decision == nil || state.Decision.ReadSet.Issues[key] < seq {
					return nil
				}
				issues, err := r.records.LiveIssues(ctx, tx, h.cfg.Project)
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
	planner := func(issue scratchIssue) api.ClaimView {
		t.Helper()
		state, _ := settled(t, h.d, "the initial planner task of "+issue.Key, func(s api.State) bool {
			worker := s.Issues[issue.Key].Workers[claim.RolePlanner].Claim
			return s.Issues[issue.Key].Phase == phase.Planning && worker.Session != "" &&
				worker.Locator != nil && worker.Locator.Incarnation != "" &&
				supervise.SaidReady(supervise.ClaimState(worker.State)) && admissionTaskTaken(t, h.pool, issue.Key, claim.RolePlanner)
		})
		gates, err := store.ReadOnly(t.Context(), h.pool, "read the root's real gate registration", func(ctx context.Context, tx pgx.Tx) (map[string]map[record.DesignStep]record.DesignGate, error) {
			return r.records.Gates(ctx, tx, []string{issue.Key})
		})
		if err != nil {
			t.Fatal(err)
		}
		if gate := gates[issue.Key][record.DesignStepSpec]; gate.ArtifactID != issue.PrimaryArtifactID || gate.LatestVersion != 1 {
			t.Fatalf("%s's root did not register its document: %+v", issue.Key, gate)
		}
		return state.Issues[issue.Key].Workers[claim.RolePlanner].Claim
	}
	permit := func(key string) record.RunPermit {
		t.Helper()
		issue := h.record(key)
		if !record.Continues(issue) || issue.RunPermit.Source != record.RunPermitAdmission {
			r.fail("run-permit", key, "an ordinary current-generation run permit", fmt.Sprint(issue.RunPermit), nil)
		}
		return *issue.RunPermit
	}
	unstarted := func(key string) {
		t.Helper()
		issue, err := store.ReadOnly(t.Context(), h.pool, "read an unstarted contender", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return r.records.Issue(ctx, tx, key)
		})
		if err != nil {
			t.Fatal(err)
		}
		if issue != nil && issue.RunPermit != nil {
			r.fail("forbidden-new-run", key, "no permit before ordinary admission", fmt.Sprint(issue.RunPermit), nil)
		}
		var starts int
		if err := h.pool.QueryRow(t.Context(), `select count(*) from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key).Scan(&starts); err != nil {
			t.Fatal(err)
		}
		if starts != 0 {
			r.fail("forbidden-new-run", key, "no queued or sent supervise start before ordinary admission", fmt.Sprint(starts), nil)
		}
	}

	todoA := h.setStatus(a.Key, "todo")
	applied(todoA)
	verifySources(0)
	freshRank(a.Key, todoA.LastSeq)
	compare(0, "start-A")
	beforeA, permitA := planner(a), permit(a.Key)
	applied(h.patch(a.Key, asPerson, map[string]any{"blocked_by": []string{p.Key}}))
	todoB := h.setStatus(b.Key, "todo")
	applied(todoB)
	verifySources(1)
	freshRank(b.Key, todoB.LastSeq)
	slots := compare(time.Hour, "wait-on-prerequisite-and-start-B")
	beforeB, permitB := planner(b), permit(b.Key)
	if len(slots) != 1 || slots[0].Issue != b.Key {
		r.fail("scripted-holder", b.Key, "B alone before the restart", fmt.Sprint(slots), nil)
	}
	heldB := slots[0]
	keeps := func(slots []record.Slot) {
		t.Helper()
		for key, want := range map[string]record.RunPermit{a.Key: permitA, b.Key: permitB} {
			if got := permit(key); got != want {
				r.fail("run-permit", key, fmt.Sprint(want), fmt.Sprint(got), nil)
			}
		}
		index := slices.IndexFunc(slots, func(slot record.Slot) bool { return slot.Issue == b.Key })
		if index < 0 || slots[index].Index != heldB.Index || !slots[index].AdmittedAt.Equal(heldB.AdmittedAt) {
			r.fail("holder-identity", b.Key, fmt.Sprint(heldB), fmt.Sprint(slots), nil)
		}
	}
	keeps(slots)
	// Both registrations have committed before any process can be relaunched. C alone is
	// registered below, before its future start, so A/B cannot register their documents twice.
	launcher.clearGateDocuments()
	beforeBoot := h.d.state().Daemon
	keeps(compare(90*time.Minute, "before-process-stop"))
	stop() // Signals and waits for this exact OS process, then destroys its private tmux server.
	restartedAt := time.Now()
	stopRestarted := launcher.startBase(h) // The same executable, Postgres DSN, state_dir and Dispatch.
	defer stopRestarted()
	boot := h.d.state().Daemon
	if boot.Boots != beforeBoot.Boots+1 || !boot.StartedAt.After(beforeBoot.StartedAt) {
		r.fail("process-boot", "", fmt.Sprintf("boot %d with a later start", beforeBoot.Boots+1), fmt.Sprint(boot), nil)
	}
	// /healthz starts serving only after the boot's admission pass commits. Compare that
	// committed result and both permits before any expected-state or runtime-readiness wait.
	keeps(compare(105*time.Minute, "after-process-restart"))
	unstarted(c.Key)
	trace.put("restart-boot", map[string]any{"before": beforeBoot, "after": boot})
	launcher.registerGateDocument(c)
	todoC := h.setStatus(c.Key, "todo")
	applied(todoC)
	finishedP := h.setStatus(p.Key, "done")
	verifySources(2)
	endedWait := applied(finishedP)
	// The compiled production-only control must disagree here, immediately: A took a slot in
	// the reference but neither took nor gave one back natively. No expected-winner wait runs.
	slots = compare(2*time.Hour, "finish-prerequisite-after-restart")
	keeps(slots)
	var slotTx, eventTx string
	if err := h.pool.QueryRow(t.Context(), `select s.xmin::text, p.xmin::text from slots s cross join processed_events p
		where s.issue = $1 and p.source = 'dispatch' and p.event_id = $2`, a.Key, endedWait.factID()).Scan(&slotTx, &eventTx); err != nil {
		t.Fatal(err)
	}
	if slotTx != eventTx {
		r.fail("same-pass-return", a.Key, eventTx, slotTx, nil)
	}
	unstarted(c.Key)
	trace.put("restart-same-pass-return", map[string]any{"issue": a.Key, "event": endedWait.factID(), "transaction": slotTx})

	// The initial handshake above is deliberately NOT read again for A/B: it survives a
	// restart and is set only once per entry. Instead require genuinely new process incarnations,
	// with their own ready reports since this restart. These are production observations, not
	// flags manufactured by the fixture. This is the new-relaunch-plus-SaidReady
	// alternative to an operator delivery's supervise/task-confirmed:<claim>:<delivery> receipt.
	fresh, _ := settled(t, h.d, "new A/B planner processes report ready after restart", func(s api.State) bool {
		for key, previous := range map[string]api.ClaimView{a.Key: beforeA, b.Key: beforeB} {
			worker := s.Issues[key].Workers[claim.RolePlanner].Claim
			if worker.Locator == nil || worker.Locator.Incarnation == "" || worker.Locator.Incarnation == previous.Locator.Incarnation ||
				worker.Session == "" || !supervise.SaidReady(supervise.ClaimState(worker.State)) ||
				worker.LastReady == nil || !worker.LastReady.After(restartedAt) {
				return false
			}
		}
		return true
	})
	trace.put("restart-new-runtime-work", map[string]any{"A": fresh.Issues[a.Key].Workers[claim.RolePlanner].Claim,
		"B": fresh.Issues[b.Key].Workers[claim.RolePlanner].Claim})

	for index, issue := range roots {
		hour := index + 3
		applied(h.setStatus(issue.Key, "done"))
		if issue.Key == b.Key {
			freshRank(c.Key, todoC.LastSeq) // C's ordinary start, not A's earlier return.
		}
		slots = compare(time.Duration(hour)*time.Hour, "finish-"+issue.Key)
		if issue.Key == a.Key {
			if got := permit(b.Key); got != permitB || len(slots) != 1 || slots[0].Index != heldB.Index || !slots[0].AdmittedAt.Equal(heldB.AdmittedAt) {
				r.fail("holder-identity", b.Key, fmt.Sprint(heldB), fmt.Sprint(slots), nil)
			}
			unstarted(c.Key)
		}
		if issue.Key == b.Key {
			planner(c) // C's new entry makes its initial task handshake a valid observation.
			permit(c.Key)
		}
		if got := h.record(issue.Key); got.Phase != phase.Done || got.RunPermit != nil {
			r.fail("native-completion", issue.Key, "done with no run permit", fmt.Sprint(got), nil)
		}
	}
	// Native completion does not feed the reference, which completed before the first launch.
	for _, root := range roots {
		if got := h.record(root.Key); got.Phase != phase.Done || got.RunPermit != nil {
			r.fail("native-completion", root.Key, "done with no run permit", fmt.Sprint(got), nil)
		}
	}
	trace.put("restart-reference-completed", result)
}

// admissionReferenceRestartWindow combines immutable raw identities with the prescribed external
// script directly. No native lifecycle status, slot, rank decision, winner or runtime enters it.
// DownSpans alone supplies the boot at 1h45m; no fact falls in the gap.
func admissionReferenceRestartWindow(r *admissionReferenceFixture, sources map[string]admissionReferenceSource, roots []scratchIssue, prerequisite string) window.Window {
	at := func(hour int) time.Time { return r.epoch.Add(time.Duration(hour) * time.Hour) }
	w := window.Window{Format: window.Format, Project: r.cfg.Project, From: at(0), To: at(6),
		TickInterval: window.Duration(time.Hour), GateSteps: []string{},
		Parts: []window.Part{{From: at(0), To: at(6), Release: "directed-fixture", Commit: "0000000", Rule: record.MainRule.Name}},
		Caps:  []window.CapAt{{At: at(-1), Cap: 1}}, Issues: map[string]*window.Issue{},
		DownSpans: []window.Span{{From: r.epoch.Add(90 * time.Minute), To: r.epoch.Add(105 * time.Minute)}}}
	for key, source := range sources {
		issue := &window.Issue{Key: key, Project: r.cfg.Project, Repo: liveRepo, Created: source.CreatedAt,
			Rank:           []window.RankAt{{At: at(0), Rank: source.Rank}},
			Priority:       []window.PriorityAt{{At: at(0), Priority: fmt.Sprintf("P%d", *source.Priority)}},
			Status:         []window.StatusAt{{At: at(0), Status: source.Status}},
			Labels:         []window.LabelsAt{{At: at(0), Labels: append([]string{}, source.Labels...)}},
			BlockedByReads: []window.BlockedByReadAt{{From: at(0), Read: true}}}
		for _, blocker := range source.BlockedBy {
			issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: blocker, From: at(0)})
		}
		w.Issues[key] = issue
	}
	for index, root := range roots {
		start, end, registered := index, index+3, index
		if index == 2 {
			end, registered = 3, 4
		}
		issue := w.Issues[root.Key]
		if index == 0 {
			issue.Status[0].Status = "todo"
			issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: prerequisite, From: at(1)})
			issue.BlockedByReads = append(issue.BlockedByReads, window.BlockedByReadAt{From: at(1), Read: true})
		} else {
			issue.Status = append(issue.Status, window.StatusAt{At: at(start), Status: "todo"})
		}
		// The script registers each real primary document after admission, at A 0, B 1 and
		// C 4. With gates off that registration opens spec without a person's verdict.
		issue.Gates = []window.GateEvent{{At: at(registered), Kind: "registered", Step: string(record.DesignStepSpec),
			Artifact: root.PrimaryArtifactID, Version: 1, Open: true}}
		issue.Timeline.Segments = []window.WorkSegment{{Phase: string(phase.Planning), Role: string(claim.RolePlanner),
			Start: at(start), End: at(end), EndedBy: "move"}}
		issue.Timeline.Leaves = []window.Leave{{At: at(end), Status: "done"}}
	}
	p := w.Issues[prerequisite]
	p.Status = append(p.Status, window.StatusAt{At: at(2), Status: "done"})
	return w
}

// admissionReferenceRestartInputs keeps optional current-build inputs local to this case rather
// than extending testbuild's shared cache or requiring prebuilds for an ordinary named Go test.
func admissionReferenceRestartInputs(t *testing.T) (current, standin, contract string) {
	t.Helper()
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		dir, err := testcheckout.Find()
		if err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(dir, "packages", "daemon", "go.mod")); err == nil {
				root = dir
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				t.Fatalf("no packages/daemon/go.mod above the working directory; set %s to the checkout to build", testbuild.RootEnv)
			}
			dir = parent
		}
	}
	module := filepath.Join(root, "packages", "daemon")
	work := t.TempDir()
	current, standin = os.Getenv(admissionCurrentBinaryEnv), os.Getenv(admissionStandinEnv)
	if current == "" {
		current = filepath.Join(work, "legion")
		rankRun(t, module, "env", "GOFLAGS=", "go", "build", "-p=1", "-o", current, "./cmd/legion")
	}
	if standin == "" {
		standin = filepath.Join(work, "omp-standin")
		rankRun(t, module, "env", "GOFLAGS=", "go", "build", "-p=1", "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	}
	for name, path := range map[string]string{admissionCurrentBinaryEnv: current, admissionStandinEnv: standin} {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			t.Fatalf("%s must name an executable: %s (%v)", name, path, err)
		}
	}
	contracts := strings.Fields(rankRun(t, work, current, "version", "--contracts"))
	if len(contracts) < 2 || contracts[0] != "contract" || contracts[1] != strconv.Itoa(api.DaemonAPIVersion()) {
		t.Fatalf("current executable and restart driver speak different contracts: %v, driver %d", contracts, api.DaemonAPIVersion())
	}
	return current, standin, contracts[1]
}
