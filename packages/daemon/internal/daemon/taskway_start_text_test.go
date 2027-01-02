package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	wordsGone     = "the words of a start no longer hold"
	wordsOver     = "the words of a start end unsent, because its claim is over"
	olderWords    = "Words that an older daemon stored."
	checkFailure  = "the store does not answer"
	guidanceWords = "Use `skill://using-dispatch` for Dispatch procedures."
)

func wireTheChecks(r *retroOutboxRig) {
	checks := &workflowRuntime{pool: r.pool, records: r.records, engine: workflow.New(r.records, workflow.Config{Project: "LEGION",
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)}
	r.sup.deps.StepStands, r.sup.deps.LookHolds, r.sup.deps.WaitTaskCurrent = checks.stepStands, checks.lookHolds, checks.waitTaskCurrent
}

type heldWords struct {
	*retroOutboxRig
	told      *storedMessages
	logs      *syncBuffer
	root      record.Issue
	role      claim.Role
	machine   *supervise.Machine
	token     claim.Token
	ahead     time.Duration
	failCheck atomic.Bool
	planText  func(task string) string
	workspace func(task string) string
}

func newHeldWords(t *testing.T, issues []record.Issue, role claim.Role) *heldWords {
	t.Helper()
	r := newRetroOutboxRig(t, issues)
	wireTheChecks(r)
	w := &heldWords{retroOutboxRig: r, told: &storedMessages{}, logs: &syncBuffer{}, root: issues[len(issues)-1], role: role}
	retroHolds := r.sup.deps.RetroAfterCloseHolds
	r.sup.deps.RetroAfterCloseHolds = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		if w.failCheck.Swap(false) {
			return false, errors.New(checkFailure)
		}
		return retroHolds(ctx, c, d)
	}
	r.sup.deps.TaskText = func(_ context.Context, _ supervise.Claim, d supervise.Delivery) (string, []byte, error) {
		if w.planText == nil {
			return d.Task, d.News, nil
		}
		return w.planText(d.Task), d.News, nil
	}
	r.sup.deps.WorkingCopy = func(_ context.Context, _ supervise.Claim, d supervise.Delivery) (string, []byte, error) {
		if w.workspace == nil {
			return d.Task, d.News, nil
		}
		return w.workspace(d.Task), d.News, nil
	}
	r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
	r.sup.deps.LiftStop = r.st.LiftClaimStop
	r.runner.reportSender = w.told.send
	r.runner.log = slog.New(slog.NewTextHandler(w.logs, nil))
	w.machine, w.token = r.claimOf(w.root, role, supervise.StateQueued)
	return w
}

func (w *heldWords) run(id int64) {
	w.t.Helper()
	ahead := w.ahead
	w.runner.now = func() time.Time { return time.Now().Add(ahead) }
	runLeased(w.t, w.runner, id)
	w.ahead += 10 * time.Minute
}

func (w *heldWords) queue(payload record.SuperviseRequest) int64 {
	w.t.Helper()
	payload.Op, payload.Tree, payload.Role, payload.Generation = "start", w.root.Tree, w.role, w.root.GenerationOf("start", w.role)
	id := enqueueID(w.t, w.pool, w.records, mustOutboxRow(w.t, w.root.Key, payload, time.Now()))
	w.run(id)
	return id
}

func (w *heldWords) start(payload record.SuperviseRequest) int64 {
	w.t.Helper()
	id := w.queue(payload)
	if state := w.machine.Claim().State; state == supervise.StateQueued || len(w.told.sent) != 0 {
		w.t.Fatalf("the claim is %s and was sent %+v; want it launched and nothing sent before it answers", state, w.told.sent)
	}
	readyUp(w.ctx, w.t, w.machine, w.token)
	return id
}

func (w *heldWords) refusedOnce(id int64) {
	w.t.Helper()
	w.told.refuse = errors.New("envoy does not answer")
	w.run(id)
	w.told.refuse = nil
	if _, _, held := rowUnder(w.t, w.pool, id); !held || len(w.told.tries) != 1 {
		w.t.Fatalf("after one refused send the words are held=%t with %d tries; want them kept for their next try", held, len(w.told.tries))
	}
}

func (w *heldWords) said(words ...string) {
	w.t.Helper()
	oneMessage(w.t, w.told.sent, retroAgentSession, words...)
}

func (w *heldWords) endedUnsent(id int64, line string) {
	w.t.Helper()
	if len(w.told.tries) != 0 {
		w.t.Fatalf("the words were tried %d times and sent as %+v; want them ended unsent", len(w.told.tries), w.told.sent)
	}
	wantRowDone(w.t, w.pool, id)
	if logs := w.logs.String(); strings.Count(logs, line) != 1 {
		w.t.Fatalf("the log says %q %d times, want once:\n%s", line, strings.Count(logs, line), logs)
	}
}

func (w *heldWords) inTx(write func(context.Context, pgx.Tx) error) {
	w.t.Helper()
	if err := store.Transact(w.ctx, w.pool, write); err != nil {
		w.t.Fatal(err)
	}
}

func (w *heldWords) runAgain() {
	w.t.Helper()
	again := w.root
	again.Phase, again.Status, again.Generation, again.LingerUntil = phase.Admitted, "todo", w.root.Generation+1, nil
	putOutboxIssue(w.t, w.pool, w.records, again)
}

// restores starts the supervisor again over the stored claims.
func (w *heldWords) restores() {
	w.t.Helper()
	stored, err := testpg.ClaimSnapshot(w.ctx, w.st, "legion")
	if err != nil {
		w.t.Fatalf("read the stored claims: %v", err)
	}
	restarted := newSupervisor(w.ctx, w.st, "legion", "LEGION", w.t.TempDir(), quietLogger())
	restarted.deps = w.sup.deps
	w.t.Cleanup(restarted.stop)
	if _, err := restarted.restore(w.ctx, stored); err != nil {
		w.t.Fatalf("restore the stored claims: %v", err)
	}
	again, found := restarted.Machine(w.token)
	if !found {
		w.t.Fatalf("the restarted daemon holds no claim %s", w.token)
	}
	w.sup, w.runner.supervisor, w.machine = restarted, restarted, again
}

func (w *heldWords) boot() int64 {
	w.t.Helper()
	w.restores()
	engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(w.ctx, w.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
		w.t.Fatalf("apply the boot: %v", err)
	}
	rows, err := w.runner.listDue(w.ctx, w.root.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
	if err != nil || len(rows) != 1 {
		w.t.Fatalf("the boot queued %+v for %s (%v), want the one start of the retro's agent", rows, w.root.Key, err)
	}
	w.run(rows[0].ID)
	readyUp(w.ctx, w.t, w.machine, w.token)
	return rows[0].ID
}

func implementingRoot() record.Issue {
	root := checkRoot()
	root.Phase, root.Status, root.LingerUntil = phase.Implementing, "in_progress", nil
	return root
}

func (w *heldWords) waitTimeCame() record.SuperviseRequest {
	w.t.Helper()
	at := time.Now().UTC().Add(-time.Hour)
	w.inTx(func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := w.records.RunOfClaim(ctx, tx, w.root.Key, w.root.Generation, w.token)
		if err != nil || !found {
			return fmt.Errorf("the implementer's run: found=%t, %w", found, err)
		}
		if err := w.records.PutRunWait(ctx, tx, run.Ref, w.token, record.RunWait{ID: "wait-9", WaitingOn: "the remote check",
			Session: retroAgentSession, DeclaredAt: at, WakeAt: at.Add(time.Minute), TakenEntry: run.Entry.Entry}); err != nil {
			return err
		}
		_, err = w.records.EndRunWait(ctx, tx, run.Ref, "wait-9", record.WaitTimeCame, "wait-due:wait-9", at.Add(time.Minute))
		return err
	})
	return record.SuperviseRequest{WaitID: "wait-9", Task: "The time of your wait wait-9 came.\nYou waited on this: the remote check"}
}

func (w *heldWords) enters(entry int64) {
	w.t.Helper()
	w.inTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, w.records, w.root.Key, claim.RoleImplementer,
			record.RunEntry{Entry: entry, Task: "Implement " + w.root.Key + "."}, time.Time{})
		return err
	})
}

func (w *heldWords) thirdEntry() record.SuperviseRequest {
	w.enters(3)
	return record.SuperviseRequest{Phase: phase.Implementing, Entry: 3, Task: "Implement " + w.root.Key + "."}
}

func TestTheWordsOfAStartThatNoLongerHoldEndUnsent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		root   func() record.Issue
		role   claim.Role
		start  func(*heldWords) record.SuperviseRequest
		change func(*heldWords)
	}{
		{"a retro whose issue runs again", checkRoot, claim.RoleImplementer, func(w *heldWords) record.SuperviseRequest {
			return record.SuperviseRequest{RetroRun: w.openRetroAfterClose(w.root, w.token), Task: retroTaskLine(w.root)}
		}, (*heldWords).runAgain},
		{"a retro's wake whose tree runs again", checkRoot, claim.RoleArchitect, func(w *heldWords) record.SuperviseRequest {
			w.openRetroAfterClose(w.root, mustClaimToken(w.t, w.root.Key, claim.RoleImplementer))
			return record.SuperviseRequest{WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: retroWakeTask}
		}, (*heldWords).runAgain},
		{"the time of a wait that was declared again", implementingRoot, claim.RoleImplementer, (*heldWords).waitTimeCame, func(w *heldWords) {
			at := time.Now().UTC()
			w.inTx(func(ctx context.Context, tx pgx.Tx) error {
				run, _, err := w.records.RunOfClaim(ctx, tx, w.root.Key, w.root.Generation, w.token)
				if err != nil {
					return err
				}
				return w.records.PutRunWait(ctx, tx, run.Ref, w.token, record.RunWait{ID: "wait-10", WaitingOn: "the remote check again",
					Session: retroAgentSession, DeclaredAt: at, WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry})
			})
		}},
		{"a step that was entered again", implementingRoot, claim.RoleImplementer, (*heldWords).thirdEntry, func(w *heldWords) { w.enters(4) }},
		{"a step at the same entry of the issue's next generation", implementingRoot, claim.RoleImplementer, (*heldWords).thirdEntry, func(w *heldWords) {
			again := implementingRoot()
			again.Generation = w.root.Generation + 1
			w.runAgain()
			putOutboxIssue(w.t, w.pool, w.records, again)
			w.enters(3)
		}},
		{"a step whose run ended", implementingRoot, claim.RoleImplementer, func(w *heldWords) record.SuperviseRequest {
			var entry int64
			w.inTx(func(ctx context.Context, tx pgx.Tx) error {
				run, _, err := w.records.RunOfClaim(ctx, tx, w.root.Key, w.root.Generation, w.token)
				entry = run.Entry.Entry
				return err
			})
			return record.SuperviseRequest{Phase: phase.Implementing, Entry: max(entry, 1), Task: "Implement " + w.root.Key + "."}
		}, func(w *heldWords) {
			w.inTx(func(ctx context.Context, tx pgx.Tx) error {
				run, _, err := w.records.RunOfClaim(ctx, tx, w.root.Key, w.root.Generation, w.token)
				if err != nil {
					return err
				}
				_, ended, err := w.records.EndRun(ctx, tx, run.Ref, "")
				if err == nil && !ended {
					return errors.New("the implementer's run was not open")
				}
				return err
			})
		}},
	} {
		for when, written := range map[string]bool{"before their text is written": false, "after a send that Envoy refused": true} {
			t.Run(tc.name+", "+when, func(t *testing.T) {
				t.Parallel()
				w := newHeldWords(t, []record.Issue{tc.root()}, tc.role)
				id := w.start(tc.start(w))
				if written {
					w.refusedOnce(id)
					w.told.tries = nil
				}
				tc.change(w)
				w.run(id)
				w.endedUnsent(id, wordsGone)
			})
		}
	}
}

func TestAnOlderStepNeverReachesAWorkerAfterANewerOne(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
	first := w.start(w.thirdEntry())
	w.refusedOnce(first)
	w.enters(4)
	second := w.queue(record.SuperviseRequest{Phase: phase.Implementing, Entry: 4, Task: "Implement " + w.root.Key + " again."})
	w.run(second)
	w.keptUnsent(second, "while the message of the older step waits")
	w.run(first)
	wantRowDone(t, w.pool, first)
	w.run(second)
	w.said("Implement " + w.root.Key + " again.")
	wantRowDone(t, w.pool, second)
}

func TestTheWordsOfAStartWaitWhileACheckOfThemFails(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(w.root, w.token), Task: retroTaskLine(w.root)})
	w.failCheck.Store(true)
	w.run(id)
	if _, kept, held := rowUnder(t, w.pool, id); !held || len(w.told.tries) != 0 || !strings.Contains(kept, checkFailure) {
		t.Fatalf("after a check of the words failed, the row is held=%t (%q) and %d sends were tried; want it kept with the failure and nothing tried",
			held, kept, len(w.told.tries))
	}
	w.run(id)
	w.said("Phase: retro.")
	wantRowDone(t, w.pool, id)
}

func TestTheWordsOfAStartReachTheRetrosAgentThatAProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ written, launchFirst bool }{
		"the text is written and runs before the boot":     {true, false},
		"the text is written and the boot runs before it":  {true, true},
		"the text is not written and the boot runs before": {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			closed := retroClosedChild()
			w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
			id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token), Task: retroTaskLine(closed)})
			if tc.written {
				w.refusedOnce(id)
			}
			w.releaseStops()
			if !tc.launchFirst {
				w.run(id)
				w.keptUnsent(id, "before the boot that starts the claim again")
			}
			booted := w.boot()
			w.run(id)
			w.said("Phase: retro.")
			wantRowDone(t, w.pool, id)
			w.run(booted)
			w.said("Phase: retro.")
			wantRowDone(t, w.pool, booted)
		})
	}
}

func (w *heldWords) personStops() {
	w.t.Helper()
	if err := w.machine.Handle(w.ctx, supervise.RequestStop{Claim: w.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		w.t.Fatalf("a person's stop of the agent: %v", err)
	}
	w.machine.Wait()
	over, err := w.runner.overClaimsOf(w.ctx, w.root.Key)
	if got := w.machine.Claim(); err != nil || got.State != supervise.StateQueued || !over[w.token] {
		w.t.Fatalf("after a person's stop the agent is %s and over=%t (%v); want it queued and over, as a claim of a closed issue is", got.State, over[w.token], err)
	}
}

func (w *heldWords) keptUnsent(id int64, when string) {
	w.t.Helper()
	if _, kept, held := rowUnder(w.t, w.pool, id); !held || len(w.told.sent) != 0 {
		w.t.Fatalf("%s the words are held=%t (%q) and sent as %+v; want them kept", when, held, kept, w.told.sent)
	}
}

func TestAPersonsStopKeepsTheWordsOfARetroForItsNextRun(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token), Task: retroTaskLine(closed)})
	w.refusedOnce(id)
	w.personStops()
	w.run(id)
	w.keptUnsent(id, "after a person's stop of the retro's agent")
	if err := w.machine.Handle(w.ctx, supervise.RequestAskedRetry{Claim: w.token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("a person's retry of the agent: %v", err)
	}
	readyUp(w.ctx, t, w.machine, w.token)
	w.run(id)
	w.said("Phase: retro.")
	wantRowDone(t, w.pool, id)
}

func TestTheWordsOfAStartEndWhenTheirClaimIsOverForGood(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*heldWords){
		"a person's stop":  (*heldWords).personStops,
		"a release's stop": (*heldWords).releaseStops,
	} {
		for when, written := range map[string]bool{"before the text is written": false, "after a send that Envoy refused": true} {
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				closed := retroClosedChild()
				w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
				run := w.openRetroAfterClose(closed, w.token)
				id := w.start(record.SuperviseRequest{RetroRun: run, Task: retroTaskLine(w.root)})
				if written {
					w.refusedOnce(id)
					w.told.tries = nil
				}
				stop(w)
				w.run(id)
				w.keptUnsent(id, "while the retro of the stopped agent is open")
				w.endRetroAfterClose(closed, run, record.RetroOutcomePassed, record.RetroEndReport)
				w.run(id)
				w.endedUnsent(id, wordsOver)
			})
		}
	}
}

func (r *commandArchitect) replaceTheDesign(version int) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.root.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-spec",
			LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(34 + version)}, EverOpened: true}); err != nil {
			return err
		}
		for from := 3; from < version; from++ {
			sections := []record.SectionChange{{Heading: "Replacement design", Change: "changed"}}
			if from <= 4 {
				sections = append(sections, record.SectionChange{Heading: "Retry limits", Change: "changed"})
			}
			if err := r.records.PutDesignChanges(ctx, tx, record.DesignChanges{State: record.DesignChangesRead, ReadAt: time.Now().UTC(), Sections: sections,
				VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: from, To: version}}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *commandArchitect) rowsOf(kind record.OutboxKind) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, "select id from outbox where kind = $1 order by id", kind)
	if err != nil {
		r.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func (r *commandArchitect) runAll(kinds ...record.OutboxKind) {
	r.t.Helper()
	for _, kind := range kinds {
		for _, id := range r.rowsOf(kind) {
			r.run(id)
		}
	}
}

func (r *commandArchitect) boardShows(snapshot dispatch.WorkflowSnapshot) {
	r.runner.dispatch = answeredWaitBoard{snapshot: snapshot,
		Client: &changeSetDispatch{t: r.t, before: func(string, int) (int, error) { return 4, nil }}}
}

func newLaunchingArchitect(t *testing.T, start record.SuperviseRequest) (r *commandArchitect, id int64) {
	t.Helper()
	r = newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.owe(1)
	r.changeTheDesign()
	start.Entry = 1
	id = r.architectStart(start)
	r.run(id)
	if waiting := r.rowsOf(record.OutboxKindAgentMessage); len(waiting) != 1 || supervise.SaidReady(r.architect().Claim().State) {
		t.Fatalf("the architect is %s with %d messages, want it launching with one", r.architect().Claim().State, len(waiting))
	}
	return r, id
}

func (r *commandArchitect) nextBootLooks() {
	r.t.Helper()
	boot := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatchProject: heldTaskProject,
		gatedSteps: r.engine.GatedSteps(), log: quietLogger()}
	if err := boot.queueOwedDesignNews(r.ctx); err != nil {
		r.t.Fatalf("the next boot's look at the owed news: %v", err)
	}
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
}

func (r *commandArchitect) personStops() {
	r.t.Helper()
	if err := r.architect().Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		r.t.Fatalf("a person's stop: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.architect().Wait)
}

func newArchitectWithNews(t *testing.T) (r *commandArchitect, id int64) {
	t.Helper()
	r = newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	id = r.architectStart(record.SuperviseRequest{News: true})
	r.run(id)
	if waiting := r.rowsOf(record.OutboxKindAgentMessage); len(waiting) != 1 || len(r.sent) != 0 {
		t.Fatalf("%d messages wait and %d are sent, want the news stored and not sent", len(waiting), len(r.sent))
	}
	return r, id
}

func TestTheNewsOfTheDesignStartsNoArchitectThatAPersonStopped(t *testing.T) {
	t.Parallel()
	for name, stopped := range map[string]func(*testing.T, func(*commandArchitect)) *commandArchitect{
		"its first words wait": func(t *testing.T, stops func(*commandArchitect)) *commandArchitect {
			r, _ := newLaunchingArchitect(t, record.SuperviseRequest{Task: "Start the tree."})
			stops(r)
			return r
		},
		"news alone waits": func(t *testing.T, stops func(*commandArchitect)) *commandArchitect {
			r, _ := newArchitectWithNews(t)
			stops(r)
			return r
		},
		"nothing waits": func(t *testing.T, stops func(*commandArchitect)) *commandArchitect {
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			stops(r)
			return r
		},
		"its news is sent and the end of the message is late": func(t *testing.T, stops func(*commandArchitect)) *commandArchitect {
			r, id := newArchitectWithNews(t)
			r.runner.failFinish = func(record.OutboxRow) error {
				r.runner.failFinish = nil
				stops(r)
				return nil
			}
			r.run(id)
			wantRowDone(t, r.pool, id)
			return r
		},
	} {
		for design, version := range map[string]int{"the design is the same": 5, "a newer design was approved after the stop": 6} {
			t.Run(name+"/"+design, func(t *testing.T) {
				t.Parallel()
				r := stopped(t, func(r *commandArchitect) {
					r.personStops()
					if version > 5 {
						r.replaceTheDesign(version)
					}
					r.nextBootLooks()
				})
				for range 3 {
					if c := r.architect().Claim(); c.State != supervise.StateQueued || !c.StopHolds() {
						t.Fatalf("the architect that a person stopped is %s and its stop holds=%t, want it queued and stopped", c.State, c.StopHolds())
					}
					if waiting := r.rowsOf(record.OutboxKindAgentMessage); len(waiting) > 1 {
						t.Fatalf("%d messages wait for the stopped architect, want at most one", len(waiting))
					}
					r.runAll(record.OutboxKindAgentMessage)
					r.nextBootLooks()
				}
				r.personStartsAgain()
				if told := r.toldVersion(); told != version || len(r.rowsOf(record.OutboxKindAgentMessage)) != 0 {
					t.Fatalf("after a person started it again the architect was told of version %d in %+v, want %d and no message left", told, r.sent, version)
				}
				if says := r.sentThatSay(map[int]string{5: "Retry limits", 6: "Replacement design"}[version]); len(says) != 1 {
					t.Fatalf("%d messages say what changed in version %d, want one: %+v", len(says), version, r.sent)
				}
			})
		}
	}
}

func (r *commandArchitect) personStartsAgain() {
	r.t.Helper()
	if err := r.architect().Handle(r.ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator}); err != nil {
		r.t.Fatalf("a person's retry: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.architect().Wait)
	r.answerAs("ses-implementer")
	r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
}

func TestAStartOfNewsLiftsNoStop(t *testing.T) {
	t.Parallel()
	for name, stops := range map[string]func(*testing.T, *commandArchitect) (queued func()){
		"the stop was written before the start": func(_ *testing.T, r *commandArchitect) func() {
			r.personStops()
			return nil
		},
		"the stop comes while the start is queued": func(_ *testing.T, r *commandArchitect) func() { return r.personStops },
		"the stop comes before the start is recorded": func(_ *testing.T, r *commandArchitect) func() {
			r.runner.beforeStartRecord = func(context.Context, record.OutboxRow) { r.personStops() }
			return nil
		},
		"the stop cuts the recorded start short": func(t *testing.T, r *commandArchitect) func() {
			if err := r.architect().Handle(r.ctx, supervise.RequestEnd{Claim: r.token, Reason: "its turn is over"}); err != nil {
				t.Fatalf("end the session of the architect: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.architect().Wait)
			r.runner.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				r.personStops()
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + heldTaskRoot}, nil
			}}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			queued := stops(t, r)
			id := r.architectStart(record.SuperviseRequest{News: true})
			if queued != nil {
				queued()
			}
			r.run(id)
			r.runner.beforeStartRecord = nil
			r.runAll(record.OutboxKindDesignChanges)
			if c := r.architect().Claim(); c.State != supervise.StateQueued || !c.StopHolds() {
				t.Fatalf("after a start of news the architect that a person stopped is %s and its stop holds=%t, want it queued and stopped", c.State, c.StopHolds())
			}
			if waiting, starts := r.rowsOf(record.OutboxKindAgentMessage), r.rowsOf(record.OutboxKindSupervise); len(waiting) != 1 || len(starts) != 0 {
				t.Fatalf("the start of news left the messages %v and the starts %v, want its news in one message", waiting, starts)
			}
			r.personStartsAgain()
			oneMessage(t, r.sent, "ses-implementer", "Retry limits")
			if told := r.toldVersion(); told != 5 {
				t.Fatalf("the architect was told of version %d, want 5", told)
			}
		})
	}
}

func TestTheNewsOfManyApprovalsWaitsInOneMessage(t *testing.T) {
	t.Parallel()
	for name, approvals := range map[string]int{"the design and its gate stay as they are": 0, "each approval opens the gate again": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			looks := func() []int64 {
				for range 3 {
					r.runAll(record.OutboxKindDesignChanges, record.OutboxKindAgentMessage)
				}
				return r.rowsOf(record.OutboxKindAgentMessage)
			}
			r.personStops()
			r.gateMoves(true)
			first := looks()
			for approval := range approvals {
				r.replaceTheDesign(6 + approval)
				r.gateMoves(false, true)
				if waiting := looks(); !slices.Equal(waiting, first) {
					t.Fatalf("after approval %d the messages %v wait for the stopped architect, want the first %v alone", approval+1, waiting, first)
				}
			}
			r.gateMoves()
			if waiting := looks(); len(first) != 1 || !slices.Equal(waiting, first) {
				t.Fatalf("the messages %v wait for the stopped architect, first %v, want one", waiting, first)
			}
			r.personStartsAgain()
			if told, left := r.toldVersion(), r.rowsOf(record.OutboxKindAgentMessage); told != 5+approvals || len(r.sent) != 1 || len(left) != 0 {
				t.Fatalf("after a person started it again the architect was told of version %d in %d messages and %v wait, want version %d in one: %+v",
					told, len(r.sent), left, 5+approvals, r.sent)
			}
		})
	}
}

func TestAStoppedArchitectOfTypedWordsIsNotStartedByNews(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.sup.deps.TaskByCommand = func(supervise.Claim) bool { return false }
	r.boardShows(answeredWait(r.root.Key))
	r.changeTheDesign()
	r.personStops()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return record.QueueDesignNews(ctx, r.records, tx, r.root.Tree, r.runner.now().UTC())
	})
	r.runAll(record.OutboxKindDesignChanges)
	if starts, messages := r.rowsOf(record.OutboxKindSupervise), r.rowsOf(record.OutboxKindAgentMessage); len(starts) != 1 || len(messages) != 0 {
		t.Fatalf("the news of an architect of typed words left the starts %v and the messages %v, want one start", starts, messages)
	}
	r.runAll(record.OutboxKindSupervise)
	if c := r.architect().Claim(); c.State != supervise.StateQueued || !c.StopHolds() {
		t.Fatalf("after that start ran the architect that a person stopped is %s and its stop holds=%t, want it queued and stopped", c.State, c.StopHolds())
	}
}

func TestAnOpeningBetweenASendAndItsEndReachesTheArchitect(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	r.gateMoves(true)
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	r.runner.failFinish = func(record.OutboxRow) error {
		r.runner.failFinish = nil
		r.gateMoves(false, true)
		r.runAll(record.OutboxKindDesignChanges)
		return nil
	}
	r.runAll(record.OutboxKindAgentMessage)
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	var owed bool
	if err := r.pool.QueryRow(r.ctx, "select opening_owed from design_news_told where issue = $1 and audience = $2", r.root.Key,
		string(record.AudienceArchitect)).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if owed || len(r.sent) != 2 {
		t.Fatalf("the gate opened again before the end of the message that said its opening: still owed=%t after %d messages, want it said in a second one", owed, len(r.sent))
	}
}

func (r *commandArchitect) gateMoves(ways ...bool) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) (err error) {
		for _, opens := range ways {
			err = errors.Join(err, r.records.SettleOpening(ctx, tx, r.root.Key, record.AudienceArchitect, "", opens))
		}
		return errors.Join(err, record.QueueDesignNews(ctx, r.records, tx, r.root.Tree, r.runner.now().UTC()))
	})
}

func (r *commandArchitect) openingOwed() (owed bool) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, "select opening_owed from design_news_told where issue = $1 and audience = $2", r.root.Key,
		string(record.AudienceArchitect)).Scan(&owed); err != nil {
		r.t.Fatal(err)
	}
	return owed
}

func (r *commandArchitect) sentThatSay(word string) (says []notify.Message) {
	for _, sent := range r.sent {
		if strings.Contains(sent.Text, word) {
			says = append(says, sent)
		}
	}
	return says
}

func TestNewsWhoseSendHadNoAnswerIsRepeatedUnderOneKey(t *testing.T) {
	t.Parallel()
	for first, start := range map[string]record.SuperviseRequest{
		"the first message is of news alone": {News: true},
		"the first message has a task too":   {Entry: 1, Task: "Start the tree."},
	} {
		for when, looksFirst := range map[string]bool{"the daemon looks before the send": true, "the daemon looks after the send": false} {
			t.Run(first+", "+when, func(t *testing.T) {
				t.Parallel()
				r := newCommandArchitect(t)
				r.boardShows(answeredWait(r.root.Key))
				r.takeTheImplementersTask()
				r.startTheImplementersProcess()
				if start.Entry > 0 {
					r.owe(start.Entry)
				}
				r.changeTheDesign()
				r.gateMoves(true)
				id := r.architectStart(start)
				r.run(id)
				r.gateMoves(false, true)
				looks := func() {
					r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
					if waiting := r.rowsOf(record.OutboxKindAgentMessage); len(waiting) > 1 {
						t.Fatalf("the messages %v wait for one agent, want at most one", waiting)
					}
				}
				if looksFirst {
					looks()
				}
				r.loses = 1
				for range 4 {
					r.runAll(record.OutboxKindAgentMessage)
					looks()
				}
				owed := r.openingOwed()
				if left := r.rowsOf(record.OutboxKindAgentMessage); owed || r.toldVersion() != 5 || len(left) != 0 {
					t.Fatalf("the opening is owed=%t, the architect was told of version %d and the messages %v wait, want it told of all and none left", owed, r.toldVersion(), left)
				}
				if len(r.sent) != 2 || r.sent[0].Text != r.sent[1].Text || r.sent[0].IdempotencyKey != r.sent[1].IdempotencyKey ||
					!strings.Contains(r.sent[0].Text, "Retry limits") || !strings.Contains(r.sent[0].Text, start.Task) {
					t.Fatalf("after a send without an answer Envoy got %+v, want the same text twice under one key", r.sent)
				}
			})
		}
	}
}

func (r *commandArchitect) toldBefore(issue string, version int) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, agent, versions, opening_owed, told_at)
			values ($1, $2, '', jsonb_build_object('spec', $3::int), false, now())
			on conflict (issue, audience, agent) do update set versions = excluded.versions`, issue, string(record.AudienceHolder), version)
		return errors.Join(err, r.records.PutDesignChanges(ctx, tx, record.DesignChanges{State: record.DesignChangesRead, ReadAt: time.Now().UTC(),
			VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 3, To: 5}, Sections: []record.SectionChange{{Heading: "First limits", Change: "changed"}}}))
	})
}

func (r *commandArchitect) signsOffTwoTasks() {
	r.t.Helper()
	r.root.Phase = phase.Accepting
	r.put(r.root)
	version := record.PlanVersion{Issue: r.root.Key, Generation: r.root.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: r.token, GivenAt: time.Now().UTC().Add(-time.Hour)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for id, line := range map[string][]string{"a": {"implementer", "reviewer", "acceptance:owner", "tester"}, "b": {"implementer", "acceptance:owner", "tester"}} {
		tasks = append(tasks, record.PlanTask{Issue: r.root.Key, Generation: r.root.Generation, Task: id, PlanVersion: 2, BlockText: "Build " + id + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: slices.Index(line, "acceptance:owner") + 1}})
		for i, word := range line {
			role, agent, _ := strings.Cut(word, ":")
			steps = append(steps, record.PlanStep{Issue: r.root.Key, Generation: r.root.Generation, Task: id, Position: i + 1, Role: role, AgentKey: agent,
				Type: planwords.BuiltinRoles()[role].Type})
		}
	}
	slices.SortFunc(tasks, func(a, b record.PlanTask) int { return strings.Compare(a.Task, b.Task) })
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		open, err := r.records.OpenRuns(ctx, tx, []string{r.root.Key})
		for _, run := range open {
			_, _, ends := r.records.EndRun(ctx, tx, run.Ref, "")
			err = errors.Join(err, ends)
		}
		return errors.Join(err, r.records.DeletePlan(ctx, tx, r.root.Key, r.root.Generation),
			r.records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)))
	})
	r.toldBefore(r.root.Key, 4)
}

func (r *commandArchitect) taskLeavesAcceptance() {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MoveTask(ctx, tx, storedTaskID(r.t, tx, r.records, r.root.Key, r.root.Generation, "a"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 4}, record.TaskRunning)
	})
}

func (r *commandArchitect) approvalCountsFor(version int) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.root.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-spec", LatestVersion: version,
			ApprovedVersion: new(5), ApprovedMark: record.EventMark{Seq: 30}, EverOpened: true, Verdict: &record.GateVerdict{Version: version, Current: true}})
	})
}

func (r *commandArchitect) readsChanges(changes record.DesignChanges) {
	r.t.Helper()
	changes.VersionPair = record.VersionPair{ArtifactID: "artifact-spec", From: 2, To: 5}
	changes.State, changes.ReadAt = record.DesignChangesRead, time.Now().UTC()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error { return r.records.PutDesignChanges(ctx, tx, changes) })
}

func (r *commandArchitect) rests() {
	r.t.Helper()
	if err := r.architect().Handle(r.ctx, supervise.RequestEnd{Claim: r.token, Reason: "its turn is over"}); err != nil {
		r.t.Fatalf("end the session of the architect: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.architect().Wait)
}

func newArchitectAtRest(t *testing.T) *commandArchitect {
	t.Helper()
	r := newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	r.rests()
	return r
}

func TestAStartByCommandWritesNoNewsItself(t *testing.T) {
	t.Parallel()
	r := newArchitectAtRest(t)
	start := record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleArchitect, Generation: r.root.Generation, News: true}
	news, finished, err := r.runner.startNewsOf(r.ctx, record.OutboxRow{}, r.root, start, record.Run{}, r.architect(), true, r.token)
	if err != nil || finished || news.task != "" || news.news != nil {
		t.Fatalf("a start of news by command has %+v, finished %t (%v); want it to go on, with no text of the news", news, finished, err)
	}
	start.News, start.Entry, start.Task = false, 1, "Start the tree."
	for _, byCommand := range []bool{false, true} {
		r.sup.deps.TaskByCommand = func(supervise.Claim) bool { return byCommand }
		news, finished, err := r.runner.startNewsOf(r.ctx, record.OutboxRow{}, r.root, start, record.Run{}, nil, false, r.token)
		if err != nil || finished || (news.task == start.Task) != byCommand || (news.news == nil) != byCommand {
			t.Fatalf("the first start of an agent, by command %t, has %+v, finished %t (%v); want its news in a typed task alone", byCommand, news, finished, err)
		}
	}
}

func TestAStartOfNewsHearsAnApprovalUntilItsAgentIsReady(t *testing.T) {
	t.Parallel()
	r := newArchitectAtRest(t)
	r.replaceTheDesign(4)
	id := r.architectStart(record.SuperviseRequest{News: true})
	r.runner.failFinish = func(record.OutboxRow) error {
		r.runner.failFinish = nil
		r.replaceTheDesign(6)
		r.gateMoves()
		r.runAll(record.OutboxKindDesignChanges)
		return nil
	}
	r.run(id)
	r.answerAs("ses-implementer")
	for range 2 {
		r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	}
	oneMessage(t, r.sent, "ses-implementer", "Replacement design")
	if left := r.rowsOf(record.OutboxKindAgentMessage); r.toldVersion() != 6 || len(left) != 0 {
		t.Fatalf("the architect was told of version %d and the messages %v wait, want version 6 and none", r.toldVersion(), left)
	}
}

func TestTheNewsOfARunningAgentWaitsInOneMessageAfterItsRoleLeftTheSetting(t *testing.T) {
	t.Parallel()
	r, first := newArchitectWithNews(t)
	r.settingEnds.Store(1)
	for version := 6; version <= 8; version++ {
		r.replaceTheDesign(version)
		r.gateMoves()
		r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
		if waiting := r.rowsOf(record.OutboxKindAgentMessage); !slices.Equal(waiting, []int64{first}) {
			t.Fatalf("after version %d was approved the messages %v wait for an agent that still runs by command, want %d alone", version, waiting, first)
		}
	}
	r.run(first)
	oneMessage(t, r.sent, "ses-implementer", "Replacement design")
	if told := r.toldVersion(); told != 8 {
		t.Fatalf("the architect was told of version %d, want 8", told)
	}
}

func TestAStartWhoseAgentTurnsToTypedWordsRunsAgain(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]record.SuperviseRequest{
		"a start of news alone":       {News: true},
		"a start with words and news": {Entry: 1, Task: "Start the tree."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newArchitectAtRest(t)
			id := r.architectStart(start)
			r.settingEnds.Store(2)
			r.run(id)
			if _, kept, held := rowUnder(t, r.pool, id); !held || !strings.Contains(kept, "no longer gets its tasks by command") || r.architect().Claim().Pending != nil {
				t.Fatalf("the start is held=%t (%q) and gave the task %+v, want it kept and nothing given", held, kept, r.architect().Claim().Pending)
			}
			r.run(id)
			if given := r.architect().Claim().Pending; given == nil || !strings.Contains(given.Task, "Retry limits") || !strings.Contains(given.Task, start.Task) {
				t.Fatalf("the next try gave the task %+v, want %q and the news in typed words", given, start.Task)
			}
		})
	}
}

func TestAStartOfNewsByCommandEndsWhereNoClaimHoldsItsRole(t *testing.T) {
	t.Parallel()
	r := newArchitectAtRest(t)
	root := r.root
	root.Phase = phase.Implementing
	r.put(root)
	if token := mustClaimToken(t, root.Key, claim.RoleImplementer); !r.runner.claimByCommand(supervise.Claim{Token: token, Role: claim.RoleImplementer}) {
		t.Fatalf("%s gets its tasks typed, so this start would not ask for its claim", token)
	}
	var logs strings.Builder
	r.runner.log = slog.New(slog.NewTextHandler(&logs, nil))
	id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
		Generation: root.Generation, Phase: root.Phase, News: true}, time.Now()))
	r.run(id)
	if _, kept, held := rowUnder(t, r.pool, id); held || !strings.Contains(logs.String(), "no claim holds the role") {
		t.Fatalf("the start of news for a role that no claim holds waits=%t (%q), want it finished for that reason; the log:\n%s", held, kept, logs.String())
	}
}

func TestNewsStartsAnAgentAtRestThatAMessageWaitsFor(t *testing.T) {
	t.Parallel()
	r, id := newArchitectWithNews(t)
	r.rests()
	r.replaceTheDesign(6)
	r.gateMoves()
	r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	if state := r.architect().Claim().State; supervise.RunsNothingState(state) {
		t.Fatalf("after an approval the agent at rest with message %d is %s, want it started", id, state)
	}
	r.answerAs("ses-implementer")
	for range 2 {
		r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	}
	oneMessage(t, r.sent, "ses-implementer", "Replacement design")
	if left := r.rowsOf(record.OutboxKindAgentMessage); len(left) != 0 {
		t.Fatalf("the messages %v wait after the news was said, want none", left)
	}
}

const acceptanceByCommand = "report the acceptance of LEGION-310 as the end of its task's text says: " +
	"`pass`, or `fail` with the input tasks that need repair in `failed_tasks`, with a reason"

func toolWordIn(text string) string {
	for _, word := range []string{"sign_off", "request_backward_move", "to move it back to"} {
		if strings.Contains(text, word) {
			return word
		}
	}
	return ""
}

func TestAnAgentReadsEachPieceOfNewsOnceInItsNewestWords(t *testing.T) {
	t.Parallel()
	for seed := range uint64(16) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			r.signsOffTwoTasks()
			r.toldBefore(r.child.Key, 3)
			dice, version, current, left := rand.New(rand.NewPCG(seed, 8609)), 5, 5, false
			opened, openings, readBefore := "The design gate of "+r.root.Key+" opened", 0, 0
			var events, read []string
			opens := func(ways ...bool) { r.gateMoves(ways...); openings, readBefore = openings+1, len(read) }
			texts, reads := map[string]string{}, map[string]int{}
			r.runner.reportSender = func(_ context.Context, sent notify.Message) error {
				if said, known := texts[sent.IdempotencyKey]; known {
					events = append(events, "Envoy answers the repeat")
					if said != sent.Text || read[len(read)-1] != sent.Text {
						t.Errorf("Envoy drops %q, but the agent read %q under its key and %q last", sent.Text, said, read[len(read)-1])
					}
					return nil
				}
				texts[sent.IdempotencyKey], read = sent.Text, append(read, sent.Text)
				reads[sent.Text]++
				events = append(events, "the agent reads, and the answer is lost: "+sent.Text)
				for _, word := range []string{fmt.Sprintf("version %d", version), acceptanceByCommand} {
					if strings.Contains(sent.Text, "which you hold in accepting") && !strings.Contains(sent.Text, word) {
						t.Errorf("the words that count as told do not say %q: %q", word, sent.Text)
					}
				}
				if word := toolWordIn(sent.Text); word != "" {
					t.Errorf("an agent by command reads %q, a word of the legion tool: %q", word, sent.Text)
				}
				atTester := strings.Contains(sent.Text, "- "+r.root.Key+", in testing: owed ")
				if (atTester || strings.Contains(sent.Text, "- "+r.root.Key+", in accepting: owed ")) && atTester != left {
					t.Errorf("a task left acceptance=%t, and the words that count as told say otherwise: %q", left, sent.Text)
				}
				if current > version && strings.Contains(sent.Text, opened) &&
					!strings.Contains(sent.Text, fmt.Sprintf("reports current for version %d", current)) {
					t.Errorf("the words that count as told do not say that the approval counts for version %d: %q", current, sent.Text)
				}
				return errors.New("the answer of Envoy was lost")
			}
			opens(true)
			if start := (record.SuperviseRequest{Entry: 1, Task: "Start the tree."}); dice.IntN(2) == 0 {
				r.owe(start.Entry)
				r.run(r.architectStart(start))
			}
			moves := []struct {
				name string
				make func()
			}{
				{"a newer version is approved", func() {
					version = max(version, current) + 1
					current = version
					r.replaceTheDesign(version)
					opens(false, true)
				}},
				{"the approval counts for a newer version", func() {
					current++
					r.inTx(func(ctx context.Context, tx pgx.Tx) error {
						return r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.root.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-spec", LatestVersion: current,
							ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(34 + version)}, EverOpened: true,
							Verdict: &record.GateVerdict{Version: current, Current: true}})
					})
				}},
				{"the gate closes and opens again", func() { opens(false, true) }},
				{"a task leaves acceptance", func() { r.taskLeavesAcceptance(); left = true }},
				{"another issue takes its news", func() { r.toldBefore(r.child.Key, version) }},
				{"the daemon looks", func() { r.gateMoves(); r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise) }},
			}
			for range 24 {
				move := moves[dice.IntN(len(moves))]
				events = append(events, move.name)
				move.make()
				if dice.IntN(2) == 0 {
					r.runAll(record.OutboxKindAgentMessage)
				}
			}
			for range 8 {
				r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			var toldOfItsStep int
			if err := r.pool.QueryRow(r.ctx, "select (versions ->> 'spec')::int from design_news_told where issue = $1 and audience = $2", r.root.Key,
				string(record.AudienceHolder)).Scan(&toldOfItsStep); err != nil {
				t.Fatal(err)
			}
			waiting := append(r.rowsOf(record.OutboxKindAgentMessage), r.rowsOf(record.OutboxKindSupervise)...)
			if told, owed := r.toldVersion(), r.openingOwed(); told != version || toldOfItsStep != version || owed || len(waiting) != 0 {
				t.Errorf("the architect was told of version %d, of version %d for its step, is owed an opening=%t and %v wait; want version %d and nothing owed", told, toldOfItsStep, owed, waiting, version)
			}
			for text, times := range reads {
				if times > openings {
					t.Errorf("the agent read one text %d times in %d openings of the gate: %q", times, openings, text)
				}
			}
			if !slices.ContainsFunc(read[readBefore:], func(text string) bool { return strings.Contains(text, opened) }) {
				t.Errorf("the agent read %d texts after the last opening of the gate and none says it", len(read[readBefore:]))
			}
			if len(read) == 0 || t.Failed() {
				t.Fatalf("the agent read %d texts in this order of events:\n%s", len(read), strings.Join(events, "\n"))
			}
		})
	}
}

func TestALaunchingArchitectHasOneMessageOfTheApprovedDesign(t *testing.T) {
	t.Parallel()
	r, id := newLaunchingArchitect(t, record.SuperviseRequest{Task: "Start the tree."})
	for version := 5; version <= 7; version++ {
		if version > 5 {
			r.replaceTheDesign(version)
		}
		for try := range 3 {
			r.gateMoves()
			r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			if waiting := r.rowsOf(record.OutboxKindAgentMessage); !slices.Equal(waiting, []int64{id}) {
				t.Fatalf("after try %d with version %d approved the messages %v wait, want the start's %d alone", try+1, version, waiting, id)
			}
		}
	}
	r.answerAs("ses-implementer")
	r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	oneMessage(t, r.sent, "ses-implementer", "Start the tree.", "Replacement design")
	if told := r.toldVersion(); told != 7 {
		t.Fatalf("the architect was told of version %d, want 7", told)
	}
}

func (r *commandArchitect) launchesRunOut() {
	r.t.Helper()
	noPod := errors.New("the pod did not start")
	r.sup.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: noPod})
	gone := supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *r.architect().Claim().Locator, Kind: runtime.Gone, At: time.Now()}}
	if err := r.architect().Handle(r.ctx, gone); !errors.Is(err, noPod) {
		r.t.Fatalf("the end of the architect's process: %v, want its relaunch refused", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.architect().Wait)
	if state := r.architect().Claim().State; !record.ClaimEnded(state) {
		r.t.Fatalf("the architect is %s after its launches ran out, want its claim ended", state)
	}
}

func TestNewsOfAFailedArchitectReachesItAfterAPersonsRetry(t *testing.T) {
	t.Parallel()
	answered := personWaits(answeredWait(heldTaskRoot), time.Now())
	for name, tc := range map[string]struct {
		start   *record.SuperviseRequest
		between func(*commandArchitect)
		version int
		says    string
	}{
		"nothing changed": {&record.SuperviseRequest{News: true}, func(*commandArchitect) {}, 5, "Retry limits"},
		"a newer version was approved": {&record.SuperviseRequest{News: true},
			func(r *commandArchitect) { r.replaceTheDesign(6) }, 6, "Replacement design"},
		"its other words no longer hold": {&record.SuperviseRequest{Entry: 1, WaitID: answered[0].deliveryID(), Task: waitWords + " ended by answer."},
			func(r *commandArchitect) {
				r.boardShows(dispatch.WorkflowSnapshot{Issue: r.root.Key, Project: heldTaskProject, Open: true, Status: "in_progress"})
			}, 5, "Retry limits"},
		"no message waits when the version is approved": {nil, func(r *commandArchitect) { r.replaceTheDesign(6) }, 6, "Replacement design"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			if tc.start != nil {
				if tc.start.Entry > 0 {
					r.owe(tc.start.Entry)
				}
				r.run(r.architectStart(*tc.start))
			}
			r.launchesRunOut()
			tc.between(r)
			r.gateMoves()
			for range 3 {
				r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			if state := r.architect().Claim().State; len(r.tries) != 0 || !record.ClaimEnded(state) {
				t.Fatalf("the failed architect is %s and got %+v, want it failed and nothing sent", state, r.sent)
			}
			r.personStartsAgain()
			if told, left := r.toldVersion(), r.rowsOf(record.OutboxKindAgentMessage); told != tc.version || len(left) != 0 {
				t.Fatalf("after a person's retry the architect was told of version %d in %+v and %v wait, want version %d and none", told, r.sent, left, tc.version)
			}
			oneMessage(t, r.sent, "ses-implementer", tc.says)
		})
	}
}

func TestAnOpeningAfterAFailedFinishReachesTheAgent(t *testing.T) {
	t.Parallel()
	news, task := record.SuperviseRequest{News: true}, record.SuperviseRequest{Entry: 1, Task: "Start the tree."}
	for name, tc := range map[string]struct {
		start record.SuperviseRequest
		moves []bool
		reads int
	}{
		"news alone, the gate stays as it was":             {news, nil, 1},
		"news alone, the gate closes and opens again":      {news, []bool{false, true}, 2},
		"a task and news, the gate stays as it was":        {task, nil, 1},
		"a task and news, the gate closes and opens again": {task, []bool{false, true}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			r.gateMoves(true)
			if tc.start.Entry > 0 {
				r.owe(tc.start.Entry)
			}
			id := r.architectStart(tc.start)
			r.run(id)
			r.finishFailsOnce()
			r.run(id)
			r.gateMoves(tc.moves...)
			r.run(id)
			wantRowDone(t, r.pool, id)
			for range 3 {
				r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			texts := map[string]string{}
			for _, sent := range r.sent {
				if said, known := texts[sent.IdempotencyKey]; known && said != sent.Text {
					t.Errorf("Envoy drops %q, because the agent read %q under its key", sent.Text, said)
				}
				if !strings.Contains(sent.Text, "The design gate of "+r.root.Key+" opened") {
					t.Errorf("the agent is not told of an opening in %q", sent.Text)
				}
				texts[sent.IdempotencyKey] = sent.Text
			}
			if len(texts) != tc.reads || r.openingOwed() {
				t.Fatalf("the agent reads %d messages that tell of an opening, and one is still owed=%t: %+v; want %d and none", len(texts), r.openingOwed(), r.sent, tc.reads)
			}
		})
	}
}

func TestTheWordsOfAWaitHoldWhileItsAgentLaunches(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
	id := w.queue(w.waitTimeCame())
	if got := w.machine.Claim(); got.State == supervise.StateQueued || supervise.SaidReady(got.State) {
		t.Fatalf("after its start the agent is %s, want it launching", got.State)
	}
	w.run(id)
	w.keptUnsent(id, "while the agent launches")
	if len(w.told.tries) != 0 {
		t.Fatalf("the words were tried %d times while the agent launched, want none", len(w.told.tries))
	}
	readyUp(w.ctx, t, w.machine, w.token)
	w.run(id)
	w.said("You waited on this: the remote check")
	wantRowDone(t, w.pool, id)
}

func TestTheWordsAnOlderDaemonStoredAreSentAsBefore(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleImplementer)
	run := w.openRetroAfterClose(w.root, w.token)
	id := w.start(record.SuperviseRequest{RetroRun: run, Task: retroTaskLine(w.root)})
	w.endRetroAfterClose(w.root, run, record.RetroOutcomePassed, record.RetroEndReport)
	older := enqueueID(t, w.pool, w.records, mustOutboxRow(t, w.root.Key, record.AgentMessage{Role: w.role, Start: true, Text: olderWords}, time.Now()))
	w.run(older)
	w.said(olderWords)
	w.run(id)
	w.said(olderWords)
	wantRowDone(t, w.pool, older)
	wantRowDone(t, w.pool, id)
}

func TestTheWordsOfARetroByCommandCarryItsStepGuidance(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(w.root, w.token), Task: retroTaskLine(w.root)})
	w.run(id)
	w.said("Phase: retro.", guidanceWords)
	wantRowDone(t, w.pool, id)
}

func (w *heldWords) releaseStops() {
	w.t.Helper()
	if err := w.machine.Handle(w.ctx, supervise.RequestEnd{Claim: w.token, ProjectRelease: true,
		Reason: "the project release stops it to delete its pod"}); err != nil {
		w.t.Fatalf("the release's stop of the agent: %v", err)
	}
	w.machine.Wait()
	if got := w.machine.Claim(); !got.ProjectReleased() {
		w.t.Fatalf("the agent after the release's stop is %s (release mark %t), want it queued with the release's mark", got.State, got.ProjectReleaseStopped)
	}
}

func TestTheTextOfAStartIsWrittenWhenItsAgentIsReadyAndNeverAgain(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token),
		Task: retroTaskLine(closed) + " The plan's text: first."})
	reads := 0
	now := func(text, directory string) {
		w.planText = func(task string) string {
			reads++
			return strings.Replace(task, "text: first.", "text: "+text+".", 1)
		}
		w.workspace = func(task string) string {
			reads++
			return strings.Replace(task, "Working copy: branch ", "Working copy: directory "+directory+", branch ", 1)
		}
	}
	now("second", "/moved")
	w.refusedOnce(id)
	now("third", "/moved-again")
	w.run(id)
	w.said("The plan's text: second.", "Working copy: directory /moved, branch ")
	wantRowDone(t, w.pool, id)
	if keys := w.told.tries; len(keys) != 2 || keys[0] != keys[1] {
		t.Fatalf("the two tries of one text have the keys %v, want one", keys)
	}
	if reads != 2 {
		t.Fatalf("the plan's text and the working copy were read %d times for two tries of one text, want each once", reads)
	}
}

func TestOneOtherWordInTheTreeLeavesAWrittenTextAlone(t *testing.T) {
	t.Parallel()
	childIsBehind := func(r *commandArchitect) { r.toldBefore(r.child.Key, 2) }
	for _, tc := range []struct {
		name    string
		before  func(*commandArchitect)
		between func(*commandArchitect)
		says    string
	}{
		{"a task of its issue left acceptance", (*commandArchitect).signsOffTwoTasks, (*commandArchitect).taskLeavesAcceptance,
			acceptanceByCommand},
		{"the approval counts for a newer version", func(r *commandArchitect) { r.gateMoves(true) }, func(r *commandArchitect) { r.approvalCountsFor(6) },
			"a person approved version 5 of its spec document (artifact-spec), and"},
		{"another issue of the tree took its news", func(r *commandArchitect) { r.toldBefore(r.child.Key, 3) },
			func(r *commandArchitect) { r.toldBefore(r.child.Key, 5) }, "First limits"},
		{"the daemon read what changed for another issue", childIsBehind, func(r *commandArchitect) {
			r.readsChanges(record.DesignChanges{Sections: []record.SectionChange{{Heading: "Second limits", Change: "changed"}}})
		}, "owed news of the approved design"},
		{"the daemon read that nothing changed for another issue", childIsBehind, func(r *commandArchitect) {
			r.readsChanges(record.DesignChanges{Unchanged: true})
		}, "owed news of the approved design"},
		{"another issue took its news and the approval counts for a newer version", func(r *commandArchitect) {
			r.gateMoves(true)
			r.toldBefore(r.child.Key, 3)
		}, func(r *commandArchitect) {
			r.toldBefore(r.child.Key, 5)
			r.approvalCountsFor(6)
		}, "First limits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			tc.before(r)
			r.run(r.architectStart(record.SuperviseRequest{News: true}))
			r.loses = 2
			r.runAll(record.OutboxKindAgentMessage)
			tc.between(r)
			for range 3 {
				r.runAll(record.OutboxKindAgentMessage)
			}
			if len(r.sent) != 3 || !strings.Contains(r.sent[0].Text, tc.says) {
				t.Fatalf("Envoy got %+v, want a text that says %q three times", r.sent, tc.says)
			}
			if word := toolWordIn(r.sent[0].Text); word != "" {
				t.Fatalf("an agent by command reads %q, a word of the legion tool: %q", word, r.sent[0].Text)
			}
			for _, again := range r.sent[1:] {
				if again.Text != r.sent[0].Text || again.IdempotencyKey != r.sent[0].IdempotencyKey {
					t.Fatalf("a repeat is %+v, want the first text under its key: %+v", again, r.sent[0])
				}
			}
		})
	}
}

func TestNothingIsComposedForAMessageThatWaitsForAnEarlierOne(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
	retro := record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token), Task: retroTaskLine(closed)}
	first := w.start(retro)
	w.refusedOnce(first)
	reads := 0
	w.planText = func(task string) string {
		reads++
		return task
	}
	second := w.queue(retro)
	for range 2 {
		w.run(second)
	}
	if _, kept, held := rowUnder(t, w.pool, second); reads != 0 || !held || !strings.Contains(kept, "wait for an earlier message") {
		t.Fatalf("while an earlier message waits, the later one is held=%t (%q) and the plan's text was read %d times, want it kept and nothing read", held, kept, reads)
	}
	w.run(first)
	w.run(second)
	if reads != 1 || len(w.told.sent) != 2 {
		t.Fatalf("after the earlier message was sent the plan's text was read %d times and Envoy has %+v, want one read and both messages", reads, w.told.sent)
	}
	wantRowDone(t, w.pool, second)
}

func TestAStartBesideWaitingNewsSaysEachThingOnce(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	r.personStops()
	r.gateMoves()
	r.runAll(record.OutboxKindDesignChanges)
	news := r.rowsOf(record.OutboxKindAgentMessage)
	r.owe(1)
	id := r.architectStart(record.SuperviseRequest{Entry: 1, Task: "Start the tree."})
	r.run(id)
	if stored, _, held := rowUnder(t, r.pool, id); len(news) != 1 || !held || stored.Kind != record.OutboxKindAgentMessage {
		t.Fatalf("beside the messages of news %v the start left %s, want a message of its own", news, stored.Kind)
	}
	r.answerAs("ses-implementer")
	r.run(id)
	if len(r.tries) != 0 {
		t.Fatalf("the later message was tried %d times while an earlier one waits, want none", len(r.tries))
	}
	for range 2 {
		r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	}
	if left := r.rowsOf(record.OutboxKindAgentMessage); len(r.sentThatSay("Start the tree.")) != 1 || len(r.sentThatSay("Retry limits")) != 1 ||
		r.toldVersion() != 5 || len(left) != 0 {
		t.Fatalf("the architect was told of version %d in %+v and %v wait, want its start once and the news once", r.toldVersion(), r.sent, left)
	}
}

func TestTheNewsOfAnAgentWaitsInOneMessageUnderEachOfItsNames(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	r.personStops()
	message, err := r.runner.startMessage(r.root.Key, record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleImplementer, Claim: r.token,
		Generation: r.root.Generation, Phase: phase.Retro, Entry: 1, Task: "Write the retro."}, r.token)
	if err != nil {
		t.Fatal(err)
	}
	retro := enqueueID(t, r.pool, r.records, message)
	r.gateMoves()
	r.runAll(record.OutboxKindDesignChanges)
	if waiting := r.rowsOf(record.OutboxKindAgentMessage); !slices.Equal(waiting, []int64{retro}) {
		t.Fatalf("the messages %v wait for one agent, want the retro's %d alone, because it says the news too", waiting, retro)
	}
	r.personStartsAgain()
	oneMessage(t, r.sent, "ses-implementer", "Retry limits")
}

func TestAnOpeningBesideAWaitingMessageIsSaidInIt(t *testing.T) {
	t.Parallel()
	r, id := newArchitectWithNews(t)
	r.gateMoves(true)
	look := claimedRow(t, r.runner, r.rowsOf(record.OutboxKindDesignChanges)[0])
	if err := r.runner.execute(r.ctx, look); err != nil || len(r.rowsOf(record.OutboxKindSupervise)) != 0 {
		t.Fatalf("the look beside a waiting message ended with %v and queued the starts %v, want none", err, r.rowsOf(record.OutboxKindSupervise))
	}
	r.run(id)
	r.runner.settle(r.ctx, look, nil)
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	oneMessage(t, r.sent, "ses-implementer", "Retry limits", "The design gate of "+r.root.Key+" opened")
	if r.openingOwed() {
		t.Fatal("the opening that the message said is still owed")
	}
}

func TestTheNewsOfAStartOutlivesItsWords(t *testing.T) {
	t.Parallel()
	answered := personWaits(answeredWait(heldTaskRoot), time.Now())
	r, id := newLaunchingArchitect(t, record.SuperviseRequest{WaitID: answered[0].deliveryID(), Task: waitWords + " ended by answer."})
	r.boardShows(dispatch.WorkflowSnapshot{Issue: r.root.Key, Project: heldTaskProject, Open: true, Status: "in_progress"})
	r.run(id)
	if _, _, held := rowUnder(t, r.pool, id); !held || len(r.tries) != 0 {
		t.Fatalf("while the architect launches its message is held=%t after %d tries, want it kept", held, len(r.tries))
	}
	r.answerAs("ses-implementer")
	r.run(id)
	if sent := oneMessage(t, r.sent, "ses-implementer", "Retry limits"); strings.Contains(sent.Text, waitWords) {
		t.Fatalf("the message still says words that no longer hold: %q", sent.Text)
	}
	wantRowDone(t, r.pool, id)
}

func TestAnApprovalWhileAStartWithNothingToSayEndsReachesTheArchitect(t *testing.T) {
	t.Parallel()
	for end := range 2 {
		t.Run(map[int]string{0: "the start row ends", 1: "its message ends"}[end], func(t *testing.T) {
			t.Parallel()
			r, first := newArchitectWithNews(t)
			r.run(first)
			oneMessage(t, r.sent, "ses-implementer", "Retry limits")
			nothing := r.architectStart(record.SuperviseRequest{News: true})
			for range end {
				r.run(nothing)
			}
			r.runner.failFinish = func(record.OutboxRow) error {
				r.runner.failFinish = nil
				r.replaceTheDesign(6)
				r.gateMoves()
				r.runAll(record.OutboxKindDesignChanges)
				return nil
			}
			r.run(nothing)
			for range 3 {
				r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			if told := r.toldVersion(); told != 6 || len(r.sent) != 2 || len(r.sentThatSay("Replacement design")) != 1 {
				t.Fatalf("the architect was told of version %d in %+v, want version 6 once", told, r.sent)
			}
		})
	}
}

func (r *commandArchitect) finishFailsOnce() {
	r.runner.failFinish = func(record.OutboxRow) error {
		r.runner.failFinish = nil
		return errors.New("the daemon ended after the send")
	}
}

func TestNewsAfterAWrittenTextIsAMessageOfItsOwn(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(*commandArchitect){
		"Envoy refused the first send":  func(r *commandArchitect) { r.refuse = errors.New("envoy does not answer") },
		"the first send was not booked": (*commandArchitect).finishFailsOnce,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, first := newArchitectWithNews(t)
			fails(r)
			r.run(first)
			r.refuse = nil
			if told := r.toldVersion(); told != 5 || len(r.tries) != 1 {
				t.Fatalf("the written text was tried %d times and counts as told of version %d, want one try and version 5", len(r.tries), told)
			}
			r.replaceTheDesign(6)
			second := r.architectStart(record.SuperviseRequest{News: true})
			r.run(second)
			r.run(second)
			if len(r.tries) != 1 {
				t.Fatalf("the newer news was tried while the older text waits: %d tries", len(r.tries))
			}
			r.run(first)
			wantRowDone(t, r.pool, first)
			r.run(second)
			wantRowDone(t, r.pool, second)
			r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			last := len(r.sent) - 1
			if last < 1 || strings.Contains(r.sent[last-1].Text, "Replacement design") || !strings.Contains(r.sent[last-1].Text, "Retry limits") {
				t.Fatalf("the agent got %+v, want version 5 and then version 6", r.sent)
			}
			oneMessage(t, r.sent[last:], "ses-implementer", "Replacement design")
			for _, again := range r.sent[:last] {
				if again.Text != r.sent[0].Text || again.IdempotencyKey != r.sent[0].IdempotencyKey {
					t.Errorf("a repeat is %+v, want the first text under its key: %+v", again, r.sent[0])
				}
			}
			if told := r.toldVersion(); told != 6 {
				t.Fatalf("the architect counts as told of version %d, want 6", told)
			}
		})
	}
}
