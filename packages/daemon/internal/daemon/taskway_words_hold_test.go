package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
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
	wordsEnd      = "the words of a start end unsent, because they no longer hold"
	wordsOver     = "the words of a start end unsent, because its claim is over"
	secondLookID  = "N5YR3SAM8VCW7PXKJD6EMQ4ZHB"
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

func (w *heldWords) boot() {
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
		{"a look that ended", checkRoot, claim.RoleImplementer, func(w *heldWords) record.SuperviseRequest {
			putProductionCheck(w.t, w.pool, w.records, openCheck(w.root, "a1b2c3d4"))
			return record.SuperviseRequest{CheckLook: 1, LookID: checkLookID, Task: "Production check of " + w.root.Key}
		}, func(w *heldWords) {
			check := readProductionCheck(w.t, w.pool, w.records, w.root.Key)
			check.LookOpen = false
			putProductionCheck(w.t, w.pool, w.records, check)
		}},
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
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newHeldWords(t, []record.Issue{tc.root()}, tc.role)
			id := w.start(tc.start(w))
			tc.change(w)
			w.run(id)
			w.endedUnsent(id, wordsEnd)
		})
	}
}

func TestAnOlderLookNeverReachesAWorkerAfterANewerOne(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleImplementer)
	putProductionCheck(t, w.pool, w.records, openCheck(w.root, "a1b2c3d4"))
	first := w.start(record.SuperviseRequest{CheckLook: 1, LookID: checkLookID, Task: "Look 1 of the production check of " + w.root.Key})
	w.refusedOnce(first)
	check := readProductionCheck(t, w.pool, w.records, w.root.Key)
	check.Looks, check.LookID, check.LookIDLook = 2, secondLookID, 2
	putProductionCheck(t, w.pool, w.records, check)
	second := w.queue(record.SuperviseRequest{CheckLook: 2, LookID: secondLookID, Task: "Look 2 of the production check of " + w.root.Key})
	w.run(second)
	w.run(first)
	w.said("Look 2 of")
	wantRowDone(t, w.pool, first)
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
	for _, launchFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "the words run before the boot", true: "the boot runs before the words"}[launchFirst], func(t *testing.T) {
			t.Parallel()
			closed := retroClosedChild()
			w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
			id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token), Task: retroTaskLine(closed)})
			w.refusedOnce(id)
			if err := w.machine.Handle(w.ctx, supervise.RequestEnd{Claim: w.token, ProjectRelease: true,
				Reason: "the project release stops it to delete its pod"}); err != nil {
				t.Fatalf("the release's stop of the agent: %v", err)
			}
			w.machine.Wait()
			if got := w.machine.Claim(); !got.ProjectReleased() {
				t.Fatalf("the agent after the release's stop is %s (release mark %t), want it queued with the release's mark", got.State, got.ProjectReleaseStopped)
			}
			if !launchFirst {
				w.run(id)
				if _, kept, held := rowUnder(t, w.pool, id); !held || len(w.told.sent) != 0 {
					t.Fatalf("before the boot the words are held=%t (%q) and sent as %+v; want them kept for the boot that starts the claim again",
						held, kept, w.told.sent)
				}
			}
			w.boot()
			w.run(id)
			w.said("Phase: retro.")
			wantRowDone(t, w.pool, id)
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

func TestTheWordsOfARetroNameThePlansTextAndTheWorkingCopyOfTheirSend(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token),
		Task: retroTaskLine(closed) + " The plan's text: first."})
	w.refusedOnce(id)
	w.planText = func(task string) string { return strings.Replace(task, "text: first.", "text: second.", 1) }
	w.workspace = func(task string) string {
		return strings.Replace(task, "Working copy: branch ", "Working copy: directory /moved, branch ", 1)
	}
	w.run(id)
	w.said("The plan's text: second.", "Working copy: directory /moved, branch ")
	wantRowDone(t, w.pool, id)
}

func TestTheWordsOfAStartEndWhenTheirClaimIsOverForGood(t *testing.T) {
	t.Parallel()
	retroWords := func(w *heldWords, run uint64) int64 {
		id := w.start(record.SuperviseRequest{RetroRun: run, Task: retroTaskLine(w.root)})
		w.refusedOnce(id)
		return id
	}
	olderWordsAfterTheRetros := func(w *heldWords, run uint64) int64 {
		id := w.start(record.SuperviseRequest{RetroRun: run, Task: retroTaskLine(w.root)})
		w.run(id)
		w.said("Phase: retro.")
		return enqueueID(w.t, w.pool, w.records, mustOutboxRow(w.t, w.root.Key, record.AgentMessage{Role: w.role, Start: true, Text: olderWords}, time.Now()))
	}
	releaseStops := func(w *heldWords) {
		w.t.Helper()
		if err := w.machine.Handle(w.ctx, supervise.RequestEnd{Claim: w.token, ProjectRelease: true,
			Reason: "the project release stops it to delete its pod"}); err != nil {
			w.t.Fatalf("the release's stop of the agent: %v", err)
		}
		w.machine.Wait()
	}
	for _, tc := range []struct {
		name  string
		words func(*heldWords, uint64) int64
		stop  func(*heldWords)
		line  string
	}{
		{"a person's stop after which the retro ended", retroWords, (*heldWords).personStops, wordsEnd},
		{"a person's stop of words an older daemon stored, after which the retro ended", olderWordsAfterTheRetros, (*heldWords).personStops, wordsOver},
		{"a release's stop after which the retro ended", olderWordsAfterTheRetros, releaseStops, wordsOver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closed := retroClosedChild()
			w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
			run := w.openRetroAfterClose(closed, w.token)
			id := tc.words(w, run)
			w.told.sent, w.told.tries = nil, nil
			tc.stop(w)
			w.run(id)
			w.keptUnsent(id, "while the retro of the stopped agent is open")
			w.endRetroAfterClose(closed, run, record.RetroOutcomePassed, record.RetroEndReport)
			w.run(id)
			w.endedUnsent(id, tc.line)
		})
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
					if waiting := r.rowsOf(record.OutboxKindAgentMessage); len(waiting) > 2 {
						t.Fatalf("%d messages wait for the stopped architect, want at most 2", len(waiting))
					}
					r.runAll(record.OutboxKindAgentMessage)
					r.nextBootLooks()
				}
				r.personStartsAgain()
				if told := r.toldVersion(); told != version || len(r.rowsOf(record.OutboxKindAgentMessage)) != 0 {
					t.Fatalf("after a person started it again the architect was told of version %d in %+v, want %d and no message left", told, r.sent, version)
				}
				says := 0
				for _, sent := range r.sent {
					if strings.Contains(sent.Text, map[int]string{5: "Retry limits", 6: "Replacement design"}[version]) {
						says++
					}
				}
				if says != 1 {
					t.Fatalf("%d messages say what changed in version %d, want one: %+v", says, version, r.sent)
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
				if waiting := looks(); len(waiting) != 1 || waiting[0] == first[0] {
					t.Fatalf("after approval %d the messages %v wait for the stopped architect, want one newer than %v", approval+1, waiting, first)
				}
			}
			r.gateMoves()
			if waiting := looks(); len(waiting) != 1 || len(first) != 1 || approvals == 0 && waiting[0] != first[0] {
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

func TestAStoppedArchitectOfTypedWordsIsStartedByNewsAsBefore(t *testing.T) {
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

func TestOneOtherWordInNewsIsAnotherMessage(t *testing.T) {
	t.Parallel()
	childIsBehind := func(r *commandArchitect) { r.toldBefore(r.child.Key, 2) }
	for _, tc := range []struct {
		name                string
		before              func(*commandArchitect)
		between             func(*commandArchitect)
		first, second, gone string
	}{
		{"a task of its issue left acceptance", (*commandArchitect).signsOffTwoTasks, (*commandArchitect).taskLeavesAcceptance,
			"to move it back to implementing or reviewing, with a reason", "to move it back to implementing, with a reason", ""},
		{"the approval counts for a newer version", func(r *commandArchitect) { r.gateMoves(true) }, func(r *commandArchitect) { r.approvalCountsFor(6) },
			"a person approved version 5 of its spec document (artifact-spec), and", "which Dispatch reports current for version 6", ""},
		{"another issue of the tree took its news", func(r *commandArchitect) { r.toldBefore(r.child.Key, 3) },
			func(r *commandArchitect) { r.toldBefore(r.child.Key, 5) }, "First limits", "", ""},
		{"the daemon read what changed for another issue", childIsBehind, func(r *commandArchitect) {
			r.readsChanges(record.DesignChanges{Sections: []record.SectionChange{{Heading: "Second limits", Change: "changed"}}})
		}, "owed news of the approved design", "", ""},
		{"the daemon read that nothing changed for another issue", childIsBehind, func(r *commandArchitect) {
			r.readsChanges(record.DesignChanges{Unchanged: true})
		}, "owed news of the approved design", "", ""},
		{"another issue took its news and the approval counts for a newer version", func(r *commandArchitect) {
			r.gateMoves(true)
			r.toldBefore(r.child.Key, 3)
		}, func(r *commandArchitect) {
			r.toldBefore(r.child.Key, 5)
			r.approvalCountsFor(6)
		}, "First limits", "which Dispatch reports current for version 6", "First limits"},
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
			for range 2 {
				r.runAll(record.OutboxKindAgentMessage)
			}
			tc.between(r)
			r.runAll(record.OutboxKindAgentMessage)
			if len(r.sent) != 3 || !strings.Contains(r.sent[0].Text, tc.first) || r.sent[1].Text != r.sent[0].Text ||
				r.sent[1].IdempotencyKey != r.sent[0].IdempotencyKey {
				t.Fatalf("Envoy got %+v, want %q in one text under one key first", r.sent, tc.first)
			}
			again, another := r.sent[2].Text == r.sent[0].Text, r.sent[2].IdempotencyKey != r.sent[0].IdempotencyKey
			if tc.second == "" && (!again || another) || tc.second != "" && (again || !another || !strings.Contains(r.sent[2].Text, tc.second)) {
				t.Fatalf("the last text has a key of its own=%t, want %q in one that has, and the first text again if that is empty: %+v", another, tc.second, r.sent)
			}
			if tc.gone != "" && strings.Contains(r.sent[2].Text, tc.gone) {
				t.Errorf("the new text still shows %q of the tree as it was at the first send: %q", tc.gone, r.sent[2].Text)
			}
		})
	}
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
			dice, version, current, back := rand.New(rand.NewPCG(seed, 8609)), 5, 5, "implementing or reviewing"
			opened, openings, readBefore := "The design gate of "+r.root.Key+" opened", 0, 0
			var events, read []string
			opens := func(ways ...bool) { r.gateMoves(ways...); openings, readBefore = openings+1, len(read) }
			texts, reads := map[string]string{}, map[string]int{}
			r.runner.reportSender = func(_ context.Context, sent notify.Message) error {
				said, known := texts[sent.IdempotencyKey]
				if !known {
					texts[sent.IdempotencyKey], read = sent.Text, append(read, sent.Text)
					reads[sent.Text]++
					events = append(events, "the agent reads, and the answer is lost: "+sent.Text)
					return errors.New("the answer of Envoy was lost")
				}
				events = append(events, "Envoy answers the repeat")
				if said != sent.Text || read[len(read)-1] != sent.Text {
					t.Errorf("Envoy drops %q, but the agent read %q under its key and %q last", sent.Text, said, read[len(read)-1])
				}
				for _, word := range []string{fmt.Sprintf("version %d", version), "to move it back to " + back + ", with"} {
					if strings.Contains(sent.Text, "which you hold in accepting") && !strings.Contains(sent.Text, word) {
						t.Errorf("the words that count as told do not say %q: %q", word, sent.Text)
					}
				}
				if current > version && strings.Contains(sent.Text, opened) &&
					!strings.Contains(sent.Text, fmt.Sprintf("reports current for version %d", current)) {
					t.Errorf("the words that count as told do not say that the approval counts for version %d: %q", current, sent.Text)
				}
				return nil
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
				{"a task leaves acceptance", func() { r.taskLeavesAcceptance(); back = "implementing" }},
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

func TestAStartBesideWaitingNewsStoresOnlyItsOwnWords(t *testing.T) {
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
	stored, _, held := rowUnder(t, r.pool, id)
	if len(news) != 1 || !held || stored.Kind != record.OutboxKindAgentMessage || !strings.Contains(string(stored.Payload), "Start the tree.") ||
		strings.Contains(string(stored.Payload), "Retry limits") {
		t.Fatalf("beside the messages of news %v the start left %s %s, want a message with its own words alone", news, stored.Kind, stored.Payload)
	}
	r.answerAs("ses-implementer")
	r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	if len(r.sentThatSay("Start the tree.")) != 1 || len(r.sentThatSay("Retry limits")) != 1 || r.toldVersion() != 5 {
		t.Fatalf("the architect was told of version %d in %+v, want its start once and the news once", r.toldVersion(), r.sent)
	}
}

func TestTheArchitectsOwnRetroBesideWaitingNewsStoresOnlyItsOwnWords(t *testing.T) {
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
	payload := record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleImplementer, Claim: r.token,
		Generation: r.root.Generation, Phase: phase.Retro, Entry: 1, Task: "Write the retro."}
	id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, r.root.Key, payload, time.Now()))
	words, err := r.runner.newsForStart(r.ctx, r.root, payload, r.token)
	if err != nil || len(news) != 1 || !strings.Contains(words.task, "Retry limits") {
		t.Fatalf("beside the messages of news %v the start of the owner's retro says %q (%v), want one message and the same news in the start", news, words.task, err)
	}
	start, _, _ := rowUnder(t, r.pool, id)
	r.runner.settle(r.ctx, start, r.runner.queueStartWords(start, payload, &supervise.RequestDeliver{Generation: r.root.Generation, Entry: 1}, words))
	stored, _, held := rowUnder(t, r.pool, id)
	if !held || stored.Kind != record.OutboxKindAgentMessage || !strings.Contains(string(stored.Payload), "Write the retro.") ||
		strings.Contains(string(stored.Payload), "Retry limits") {
		t.Fatalf("the start of the owner's retro left %s %s, want a message with its own words alone: the same agent has one with the news", stored.Kind, stored.Payload)
	}
}

func TestALookThatIsNotFinishedDoesNotStandForTheNextOne(t *testing.T) {
	t.Parallel()
	r, id := newArchitectWithNews(t)
	r.gateMoves(true)
	look := claimedRow(t, r.runner, r.rowsOf(record.OutboxKindDesignChanges)[0])
	if err := r.runner.execute(r.ctx, look); err != nil || len(r.rowsOf(record.OutboxKindSupervise)) != 0 {
		t.Fatalf("the look beside a waiting message ended with %v and queued the starts %v, want none", err, r.rowsOf(record.OutboxKindSupervise))
	}
	r.run(id)
	oneMessage(t, r.sent, "ses-implementer", "Retry limits")
	r.runner.settle(r.ctx, look, nil)
	if left := r.rowsOf(record.OutboxKindDesignChanges); len(left) != 1 || left[0] == look.ID {
		t.Fatalf("after the older look %d ended the looks %v wait, want a new one", look.ID, left)
	}
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	if says := r.sentThatSay("The design gate of"); len(r.sent) != 1 || len(says) != 1 || r.openingOwed() {
		t.Fatalf("the opening that came beside the waiting message is owed=%t after %+v, want it told once", r.openingOwed(), r.sent)
	}
}

func TestNewsOutlivesTheWordsThatEnvoyRefusesForGood(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		start record.SuperviseRequest
		sent  int
	}{
		"the words of the start are too long":  {record.SuperviseRequest{Entry: 1, Task: "Start the tree."}, 1},
		"the message has nothing but the news": {record.SuperviseRequest{News: true}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			if tc.start.Entry > 0 {
				r.owe(tc.start.Entry)
			}
			r.changeTheDesign()
			id := r.architectStart(tc.start)
			r.run(id)
			r.gateMoves()
			r.runAll(record.OutboxKindDesignChanges)
			r.refuse = notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge}
			r.run(id)
			wantRowDone(t, r.pool, id)
			r.refuse = nil
			for range 3 {
				r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			looks := r.rowsOf(record.OutboxKindDesignChanges)
			if says := r.sentThatSay("Retry limits"); len(says) != tc.sent || len(r.sent) != tc.sent || len(looks) != 0 {
				t.Fatalf("after the refusal the agent got %+v and the looks %v wait, want the news %d times and no look", r.sent, looks, tc.sent)
			}
		})
	}
}

func TestALaunchingArchitectHasOneMessageOfTheApprovedDesign(t *testing.T) {
	t.Parallel()
	r, _ := newLaunchingArchitect(t, record.SuperviseRequest{Task: "Start the tree."})
	for version := 5; version <= 7; version++ {
		if version > 5 {
			r.replaceTheDesign(version)
		}
		for try := range 3 {
			r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			if waiting := r.rowsOf(record.OutboxKindAgentMessage); len(waiting) != 1 {
				t.Fatalf("after try %d with version %d approved %d messages wait, want one", try+1, version, len(waiting))
			}
		}
	}
	r.answerAs("ses-implementer")
	r.runAll(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	if len(r.sent) != 2 || !strings.Contains(r.sent[0].Text, "Start the tree.") || strings.Contains(r.sent[0].Text, "Replacement design") ||
		!strings.Contains(r.sent[1].Text, "Replacement design") || r.toldVersion() != 7 {
		t.Fatalf("the architect was told of version %d in %+v, want its start and then one message of version 7", r.toldVersion(), r.sent)
	}
}

func TestNewsOfWordsThatEndUnsentIsLookedAtAgain(t *testing.T) {
	t.Parallel()
	answered := personWaits(answeredWait(heldTaskRoot), time.Now())
	r, id := newLaunchingArchitect(t, record.SuperviseRequest{WaitID: answered[0].deliveryID(), Task: waitWords + " ended by answer."})
	r.boardShows(dispatch.WorkflowSnapshot{Issue: r.root.Key, Project: heldTaskProject, Open: true, Status: "in_progress"})
	r.run(id)
	wantRowDone(t, r.pool, id)
	if looks := r.rowsOf(record.OutboxKindDesignChanges); len(r.tries) != 0 || len(looks) != 1 {
		t.Fatalf("the words were tried %d times and left %d looks at the owed news, want them ended unsent and one look", len(r.tries), len(looks))
	}
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	r.answerAs("ses-implementer")
	r.runAll(record.OutboxKindAgentMessage)
	oneMessage(t, r.sent, "ses-implementer", "Retry limits")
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
		start   record.SuperviseRequest
		between func(*commandArchitect)
		version int
		says    string
	}{
		"nothing changed": {record.SuperviseRequest{News: true}, func(*commandArchitect) {}, 5, "Retry limits"},
		"a newer version was approved": {record.SuperviseRequest{News: true},
			func(r *commandArchitect) { r.replaceTheDesign(6) }, 6, "Replacement design"},
		"its other words no longer hold": {record.SuperviseRequest{Entry: 1, WaitID: answered[0].deliveryID(), Task: waitWords + " ended by answer."},
			func(r *commandArchitect) {
				r.boardShows(dispatch.WorkflowSnapshot{Issue: r.root.Key, Project: heldTaskProject, Open: true, Status: "in_progress"})
			}, 5, "Retry limits"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.boardShows(answeredWait(r.root.Key))
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			if tc.start.Entry > 0 {
				r.owe(tc.start.Entry)
			}
			r.changeTheDesign()
			r.run(r.architectStart(tc.start))
			r.launchesRunOut()
			tc.between(r)
			r.gateMoves()
			for range 3 {
				r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			if len(r.tries) != 0 || !record.ClaimEnded(r.architect().Claim().State) {
				t.Fatalf("the failed architect is %s and got %+v, want its claim ended and nothing sent", r.architect().Claim().State, r.sent)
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
			moves := func(ways ...bool) {
				r.inTx(func(ctx context.Context, tx pgx.Tx) (err error) {
					for _, opens := range ways {
						err = errors.Join(err, r.records.SettleOpening(ctx, tx, r.root.Key, record.AudienceArchitect, "", opens))
					}
					return err
				})
			}
			moves(true)
			if tc.start.Entry > 0 {
				r.owe(tc.start.Entry)
			}
			id := r.architectStart(tc.start)
			r.run(id)
			r.runner.failFinish = func(record.OutboxRow) error {
				r.runner.failFinish = nil
				return errors.New("the daemon ended after the send")
			}
			r.run(id)
			moves(tc.moves...)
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

func TestWordsThatChangedAfterAFailedFinishReachTheAgent(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token),
		Task: retroTaskLine(closed) + " The plan's text: first."})
	finishFails := func() {
		w.runner.failFinish = func(record.OutboxRow) error {
			w.runner.failFinish = nil
			return errors.New("the daemon ended after the send")
		}
		w.run(id)
	}
	finishFails()
	finishFails()
	if sent := w.told.sent; len(sent) != 2 || sent[0].Text != sent[1].Text || sent[0].IdempotencyKey != sent[1].IdempotencyKey {
		t.Fatalf("after a finish that failed the agent was sent %+v, want the same words twice under one key", sent)
	}
	w.planText = func(task string) string { return strings.Replace(task, "text: first.", "text: second.", 1) }
	w.run(id)
	wantRowDone(t, w.pool, id)
	if len(w.told.sent) != 3 {
		t.Fatalf("the agent has %d messages, want the words again with the plan's text as it is now", len(w.told.sent))
	}
	last := oneMessage(t, w.told.sent[2:], retroAgentSession, "The plan's text: second.")
	if last.IdempotencyKey == w.told.sent[0].IdempotencyKey {
		t.Fatalf("the changed words went out under the key %q of the words before, so Envoy drops them as a repeat", last.IdempotencyKey)
	}
}

func TestNewsReplacedAfterAFailedFinishIsQueuedAnew(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	id := r.architectStart(record.SuperviseRequest{News: true})
	r.run(id)
	r.runner.failFinish = func(record.OutboxRow) error {
		r.runner.failFinish = nil
		return errors.New("the daemon ended after the send")
	}
	r.run(id)
	r.replaceTheDesign(6)
	r.run(id)
	wantRowDone(t, r.pool, id)
	oneMessage(t, r.sent, "ses-implementer", "Retry limits")
	queued := len(r.rowsOf(record.OutboxKindDesignChanges))
	if told := r.toldVersion(); told != 4 || queued == 0 {
		t.Fatalf("the architect counts as told of version %d with %d looks at the newer news queued, want 4 and at least one", told, queued)
	}
}

func TestAnOlderDesignMessageNeverFollowsItsReplacement(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	logs := &syncBuffer{}
	r.runner.log = slog.New(slog.NewTextHandler(logs, nil))
	r.boardShows(answeredWait(r.root.Key))
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	first := r.architectStart(record.SuperviseRequest{News: true})
	r.run(first)
	if row, _, held := rowUnder(t, r.pool, first); !held || row.Kind != record.OutboxKindAgentMessage {
		t.Fatalf("the first start is held=%t as %s, want its words stored", held, row.Kind)
	}
	r.refuse = errors.New("envoy does not answer")
	r.run(first)
	r.refuse = nil
	if len(r.tries) != 1 || len(r.sent) != 0 {
		t.Fatalf("the first words were tried %d times and sent %d times, want one refused try", len(r.tries), len(r.sent))
	}
	r.replaceTheDesign(6)
	second := r.architectStart(record.SuperviseRequest{News: true})
	r.run(second)
	wantRowDone(t, r.pool, second)
	r.run(first)
	wantRowDone(t, r.pool, first)
	r.runAll(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	oneMessage(t, r.sent, "ses-implementer", "Replacement design")
	if said := logs.String(); strings.Count(said, wordsEnd) != 1 || !strings.Contains(said, "news of the approved design") {
		t.Fatalf("the log says %q %d times, want once with why the news no longer stands:\n%s", wordsEnd, strings.Count(said, wordsEnd), said)
	}
}

func TestAPersonsAnswerIsForTheArchitectThatWaited(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.boardShows(answeredWait(r.root.Key))
	id := personWaits(answeredWait(r.root.Key), time.Now())[0].deliveryID()
	for _, tc := range []struct {
		issue  string
		waiter claim.Role
		works  claim.Role
		want   bool
	}{
		{r.root.Key, claim.RoleArchitect, claim.RoleArchitect, true},
		{r.root.Key, claim.RoleArchitect, claim.RoleImplementer, true},
		{r.root.Key, claim.RoleImplementer, claim.RoleImplementer, false},
		{r.root.Key, claim.RoleReviewer, claim.RoleImplementer, false},
		{r.child.Key, claim.RoleArchitect, claim.RoleImplementer, false},
	} {
		got, err := r.sup.deps.WaitTaskCurrent(r.ctx, supervise.Claim{Project: "legion", Issue: tc.issue, Role: tc.works,
			Token: mustClaimToken(t, tc.issue, tc.waiter)}, id)
		if err != nil || got != tc.want {
			t.Errorf("the answer for %s's architect is current for its %s that works as %s: %t (%v), want %t", r.root.Key, tc.waiter, tc.works, got, err, tc.want)
		}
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
	twin := mustOutboxRow(t, w.root.Key, record.AgentMessage{Role: w.role, Start: true, Text: "Words of the ended retro."}, time.Now())
	twin.Payload = fmt.Appendf(nil, `{"role":%q,"session":"","start":true,"text":"Words of the ended retro.","holds":{"retroRun":%d}}`, w.role, run)
	twinID := enqueueID(t, w.pool, w.records, twin)
	for _, row := range []int64{id, older, twinID} {
		w.run(row)
	}
	for _, row := range []int64{id, older, twinID} {
		if stored, kept, held := rowUnder(t, w.pool, row); held {
			t.Errorf("row %d is still queued as %s (%q) with payload %s, want it done", row, stored.Kind, kept, stored.Payload)
		}
	}
	if len(w.told.sent) != 1 || w.told.sent[0].Text != olderWords {
		t.Fatalf("the agent was sent %+v, want only the words an older daemon stored, since the retro of the others ended", w.told.sent)
	}
}

func TestTheWordsOfARetroByCommandCarryItsStepGuidance(t *testing.T) {
	t.Parallel()
	w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(w.root, w.token), Task: retroTaskLine(w.root)})
	w.run(id)
	w.said("Phase: retro.", guidanceWords)
	wantRowDone(t, w.pool, id)
}

func TestAPersonsAnswerReachesATypedArchitectThatWorksAnotherRolesTask(t *testing.T) {
	t.Parallel()
	r := newHeldTaskRig(t, func(rig *heldTaskRig) {
		rig.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
			return (&workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, dispatch: rig.runner.dispatch}).waitTaskCurrent(ctx, c, id)
		}
	})
	m, found := r.sup.Machine(r.token)
	if !found {
		t.Fatal("the architect has no claim")
	}
	if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), claim.RoleImplementer, "the next task has another role"); err != nil {
		t.Fatalf("end the architect's session for its implementer task: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := m.StartTaskProcess(r.ctx, "", nil); err != nil {
		t.Fatalf("start the process of the implementer's task: %v", err)
	}
	answerLaunch(t, r.ctx, m, r.token, "ses-implementer")
	if c := m.Claim(); m.TakesTasksByCommand() || c.Role != claim.RoleImplementer || !supervise.SaidReady(c.State) {
		t.Fatalf("the architect's claim is %s as %s, by command %t; want it ready for typed tasks of the implementer", c.State, c.Role, m.TakesTasksByCommand())
	}
	r.runner.dispatch = answeredWaitBoard{snapshot: answeredWait(r.root.Key)}
	waits := personWaits(answeredWait(r.root.Key), time.Now())
	if len(waits) != 1 {
		t.Fatalf("the board shows %d ended waits, want one", len(waits))
	}
	id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, r.root.Key, record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleArchitect,
		Generation: r.root.Generation, WaitID: waits[0].deliveryID(), Task: waitWords + " ended by answer."}, time.Now()))
	runLeased(t, r.runner, id)
	testwait.Eventually(t, "the person's answer typed to the architect", func() bool {
		return slices.ContainsFunc(r.conn.Prompts(), func(p fake.Prompt) bool { return p.DeliveryID == fmt.Sprintf("outbox:%d", id) })
	})
}
