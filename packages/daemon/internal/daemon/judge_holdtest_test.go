package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// judgeWords is a rig like newHeldWords whose claim starts in the state given, with wire to set the machine's
// readers before the claim is made.
func judgeWords(t *testing.T, issues []record.Issue, role claim.Role, state supervise.ClaimState, wire func(*heldWords)) *heldWords {
	t.Helper()
	r := newRetroOutboxRig(t, issues)
	wireTheChecks(r)
	w := &heldWords{retroOutboxRig: r, told: &storedMessages{}, logs: &syncBuffer{}, root: issues[len(issues)-1], role: role}
	r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
	r.sup.deps.LiftStop = r.st.LiftClaimStop
	r.runner.reportSender = w.told.send
	r.runner.log = slog.New(slog.NewTextHandler(w.logs, nil))
	if wire != nil {
		wire(w)
	}
	w.machine, w.token = r.claimOf(w.root, role, state)
	return w
}

func (w *heldWords) judgeStop() {
	w.t.Helper()
	if err := w.machine.Handle(w.ctx, supervise.RequestStop{Claim: w.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		w.t.Fatalf("a person's stop: %v", err)
	}
	w.machine.Wait()
	if got := w.machine.Claim().State; got != supervise.StateQueued {
		w.t.Fatalf("after a person's stop the agent is %s, want it queued", got)
	}
}

func (w *heldWords) judgeRetry(fresh bool) {
	w.t.Helper()
	if err := w.machine.Handle(w.ctx, supervise.RequestAskedRetry{Claim: w.token, By: supervise.AskedByOperator, FreshSession: fresh}); err != nil {
		w.t.Fatalf("a person's retry: %v", err)
	}
	testwait.Returns(w.t, "the machine's decisions in flight to end", w.machine.Wait)
	if got := w.machine.Claim().State; got == supervise.StateQueued {
		w.t.Fatal("after a person's retry the agent is still queued, want it launching")
	}
}

func (w *heldWords) judgeRelease() {
	w.t.Helper()
	if err := w.machine.Handle(w.ctx, supervise.RequestEnd{Claim: w.token, ProjectRelease: true, Reason: "the project release stops it"}); err != nil {
		w.t.Fatalf("the release's stop: %v", err)
	}
	w.machine.Wait()
}

func (w *heldWords) judgeUnrecorded(id int64) {
	w.t.Helper()
	w.runner.failFinish = func(record.OutboxRow) error {
		w.runner.failFinish = nil
		return errors.New("the daemon ended after the send")
	}
	w.run(id)
}

func (w *heldWords) judgeEntry(entry int64) {
	w.t.Helper()
	w.inTx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, w.records, w.root.Key, claim.RoleImplementer,
			record.RunEntry{Entry: entry, Task: fmt.Sprintf("Entry %d.", entry)}, time.Time{})
		return err
	})
}

// Question 2 and 3: a retro ends because its issue goes back to todo, and the next close begins another.
func TestJudgeARetroThatEndsAndBeginsAgain(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	for _, newestFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("newest first %t", newestFirst), func(t *testing.T) {
			t.Parallel()
			defer judgeNoPanic(t)
			w := newHeldWords(t, []record.Issue{retroRunningTree(), retroClosedChild()}, claim.RoleImplementer)
			first := w.openRetroAfterClose(w.root, w.token)
			older := w.start(record.SuperviseRequest{RetroRun: first, Task: retroTaskLine(w.root) + " OLD-RETRO"})
			w.refusedOnce(older)
			w.endRetroAfterClose(w.root, first, record.RetroOutcomeStopped, record.RetroEndTodo)
			w.runAgain()
			closed := retroClosedChild()
			closed.Generation = first + 1
			putOutboxIssue(t, w.pool, w.records, closed)
			w.root = closed
			second := w.openRetroAfterClose(w.root, w.token)
			newer := w.queue(record.SuperviseRequest{RetroRun: second, Task: retroTaskLine(w.root) + " NEW-RETRO"})
			if newestFirst {
				w.run(newer)
				w.run(older)
			} else {
				w.run(older)
				w.run(newer)
			}
			w.said("NEW-RETRO")
			wantRowDone(t, w.pool, older)
			wantRowDone(t, w.pool, newer)
		})
	}
}

// R9 and R12: a person stops a worker inside the workflow whose wait's time came; it is started again.
func TestJudgeAWaitsWordsLastThroughAPersonsStop(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
	id := w.start(w.waitTimeCame())
	w.refusedOnce(id)
	w.judgeStop()
	w.run(id)
	w.keptUnsent(id, "while a person's stop holds the worker")
	w.told.tries = nil
	w.judgeRetry(false)
	w.run(id)
	w.run(id)
	w.keptUnsent(id, "while the worker launches again")
	if len(w.told.tries) != 0 {
		t.Fatalf("the words were tried %d times before the worker answered", len(w.told.tries))
	}
	readyUp(w.ctx, t, w.machine, w.token)
	w.run(id)
	w.said("You waited on this: the remote check")
	wantRowDone(t, w.pool, id)
}

// R9: the root architect's wake of a retro, through a person's stop.
func TestJudgeAWakesWordsThroughAPersonsStop(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	for _, hourPast := range []bool{false, true} {
		t.Run(fmt.Sprintf("the hour after the retro passed %t", hourPast), func(t *testing.T) {
			t.Parallel()
			defer judgeNoPanic(t)
			w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleArchitect)
			run := w.openRetroAfterClose(w.root, mustClaimToken(t, w.root.Key, claim.RoleImplementer))
			id := w.start(record.SuperviseRequest{WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: retroWakeTask})
			w.refusedOnce(id)
			w.judgeStop()
			w.run(id)
			w.keptUnsent(id, "while a person's stop holds the root architect")
			w.told.tries = nil
			if hourPast {
				w.endRetroAfterCloseAt(w.root, run, time.Now().Add(-61*time.Minute), record.RetroOutcomePassed, record.RetroEndReport)
				w.run(id)
				w.endedUnsent(id, wordsEnd)
				return
			}
			w.endRetroAfterClose(w.root, run, record.RetroOutcomePassed, record.RetroEndReport)
			w.run(id)
			w.keptUnsent(id, "a moment after the retro ended")
			w.judgeRetry(false)
			readyUp(w.ctx, t, w.machine, w.token)
			w.run(id)
			w.said(retroWakeTask)
			wantRowDone(t, w.pool, id)
		})
	}
}

// R9 and requirement 3: a look's words wait through a person's stop, and a newer look replaces them there.
func TestJudgeALookReplacedWhileAPersonsStopHolds(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	w := newHeldWords(t, []record.Issue{checkRoot()}, claim.RoleImplementer)
	putProductionCheck(t, w.pool, w.records, openCheck(w.root, "a1b2c3d4"))
	first := w.start(record.SuperviseRequest{CheckLook: 1, LookID: checkLookID, Task: "JUDGE-LOOK-1"})
	w.refusedOnce(first)
	w.judgeStop()
	w.run(first)
	w.keptUnsent(first, "while the stopped worker's look is open")
	check := readProductionCheck(t, w.pool, w.records, w.root.Key)
	check.Looks, check.LookID, check.LookIDLook = 2, secondLookID, 2
	putProductionCheck(t, w.pool, w.records, check)
	w.told.tries = nil
	w.run(first)
	w.endedUnsent(first, wordsEnd)
	second := w.queue(record.SuperviseRequest{CheckLook: 2, LookID: secondLookID, Task: "JUDGE-LOOK-2"})
	t.Logf("OBSERVED look: after the start of look 2 the stopped worker is %s", w.machine.Claim().State)
	if w.machine.Claim().State == supervise.StateQueued {
		w.judgeRetry(false)
	}
	readyUp(w.ctx, t, w.machine, w.token)
	w.run(second)
	w.run(second)
	w.said("JUDGE-LOOK-2")
	wantRowDone(t, w.pool, second)
}

// Requirement 4: a look and a wake over a release, in both orders of the message and the next boot.
func TestJudgeALookAndAWakeOverARelease(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	for _, wake := range []bool{false, true} {
		for _, bootFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("wake %t boot first %t", wake, bootFirst), func(t *testing.T) {
				t.Parallel()
				defer judgeNoPanic(t)
				role := claim.RoleImplementer
				if wake {
					role = claim.RoleArchitect
				}
				w := newHeldWords(t, []record.Issue{checkRoot()}, role)
				payload := record.SuperviseRequest{CheckLook: 1, LookID: checkLookID, Task: "JUDGE-RELEASED"}
				if wake {
					w.openRetroAfterClose(w.root, mustClaimToken(t, w.root.Key, claim.RoleImplementer))
					payload = record.SuperviseRequest{WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: "JUDGE-RELEASED"}
				} else {
					putProductionCheck(t, w.pool, w.records, openCheck(w.root, "a1b2c3d4"))
				}
				id := w.start(payload)
				w.refusedOnce(id)
				w.judgeRelease()
				if !bootFirst {
					w.run(id)
					w.keptUnsent(id, "between the release's stop and the next boot")
				}
				w.boot()
				w.run(id)
				w.said("JUDGE-RELEASED")
				wantRowDone(t, w.pool, id)
			})
		}
	}
}

// R9: a release stops the agent, then a person stops it too, then the person starts it in a fresh session.
func TestJudgeAReleaseThenAPersonsStopThenAFreshSession(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	closed := retroClosedChild()
	w := newHeldWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer)
	id := w.start(record.SuperviseRequest{RetroRun: w.openRetroAfterClose(closed, w.token), Task: retroTaskLine(closed)})
	w.refusedOnce(id)
	w.judgeRelease()
	w.judgeStop()
	w.run(id)
	w.keptUnsent(id, "after a release's and a person's stop")
	w.judgeRetry(true)
	readyUpAs(w.ctx, t, w.machine, w.token, "ses_fresh")
	w.run(id)
	oneMessage(t, w.told.sent, "ses_fresh", "Phase: retro.", guidanceWords)
	wantRowDone(t, w.pool, id)
}

// Question 2: the agent's launches failed for good; its retro ends with that, or a person starts it again.
func TestJudgeTheWordsOfAFailedAgent(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	for _, retried := range []bool{false, true} {
		t.Run(fmt.Sprintf("a person starts it again %t", retried), func(t *testing.T) {
			t.Parallel()
			defer judgeNoPanic(t)
			closed := retroClosedChild()
			w := judgeWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer, supervise.StateFailed, nil)
			run := w.openRetroAfterClose(closed, w.token)
			id := enqueueID(t, w.pool, w.records, mustOutboxRow(t, closed.Key, record.AgentMessage{Role: w.role, Start: true, Text: "JUDGE-FAILED",
				Holds: &record.StartHolds{Generation: closed.Generation, RetroRun: run}}, time.Now()))
			w.run(id)
			w.keptUnsent(id, "while its agent failed and its retro is open")
			if !retried {
				w.endRetroAfterClose(closed, run, record.RetroOutcomeStopped, record.RetroEndAgentGone)
				w.run(id)
				w.endedUnsent(id, wordsEnd)
				return
			}
			w.judgeRetry(false)
			readyUp(w.ctx, t, w.machine, w.token)
			w.run(id)
			w.said("JUDGE-FAILED")
			wantRowDone(t, w.pool, id)
		})
	}
}

// Question 2: two messages of one agent run at the same time while the first one's check is slow.
func TestJudgeTwoMessagesOfOneAgentAtOnce(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	closed := retroClosedChild()
	w := judgeWords(t, []record.Issue{retroRunningTree(), closed}, claim.RoleImplementer, supervise.StateQueued, func(w *heldWords) {
		holds := w.sup.deps.RetroAfterCloseHolds
		w.sup.deps.RetroAfterCloseHolds = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
			if d.Task == "JUDGE-SLOW" {
				once.Do(func() { close(reached); <-release })
			}
			return holds(ctx, c, d)
		}
	})
	run := w.openRetroAfterClose(closed, w.token)
	if err := w.machine.Handle(w.ctx, supervise.RequestSpawn{Claim: w.token}); err != nil {
		t.Fatal(err)
	}
	readyUp(w.ctx, t, w.machine, w.token)
	var rows []record.OutboxRow
	for _, text := range []string{"JUDGE-SLOW", "JUDGE-OTHER"} {
		id := enqueueID(t, w.pool, w.records, mustOutboxRow(t, closed.Key, record.AgentMessage{Role: w.role, Start: true, Text: text,
			Holds: &record.StartHolds{Generation: closed.Generation, RetroRun: run}}, time.Now()))
		row, _, _ := rowUnder(t, w.pool, id)
		rows = append(rows, row)
	}
	results := make(chan error, 2)
	go func() { results <- w.runner.runRow(w.ctx, rows[0]) }()
	<-reached
	go func() { results <- w.runner.runRow(w.ctx, rows[1]) }()
	time.Sleep(300 * time.Millisecond)
	close(release)
	for range rows {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	kept := 0
	w.ahead += 10 * time.Minute
	for _, row := range rows {
		if _, why, held := rowUnder(t, w.pool, row.ID); held {
			kept++
			t.Logf("OBSERVED busy: row %d is kept: %q", row.ID, why)
		}
		w.run(row.ID)
	}
	t.Logf("OBSERVED busy: %d of 2 rows were kept for another try", kept)
	if len(w.told.sent) != 2 || w.told.sent[0].Text == w.told.sent[1].Text {
		t.Fatalf("the agent was sent %+v, want each message once", w.told.sent)
	}
	for _, row := range rows {
		wantRowDone(t, w.pool, row.ID)
	}
}

// Question 3: a step's words stand only for their own generation and entry.
func TestJudgeAStepsWordsAreForOneEntry(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	for name, change := range map[string]func(*heldWords){
		"nothing changed": nil,
		"the step was entered again": func(w *heldWords) {
			w.judgeEntry(4)
		},
		"the issue's next generation is at the same entry": func(w *heldWords) {
			w.runAgain()
			again := implementingRoot()
			again.Generation = w.root.Generation + 1
			putOutboxIssue(w.t, w.pool, w.records, again)
			w.judgeEntry(3)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer judgeNoPanic(t)
			w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
			w.judgeEntry(3)
			id := w.start(record.SuperviseRequest{Phase: phase.Implementing, Entry: 3, Task: "JUDGE-STEP"})
			w.refusedOnce(id)
			w.told.tries = nil
			if change != nil {
				change(w)
				w.run(id)
				w.endedUnsent(id, wordsEnd)
				return
			}
			w.run(id)
			w.said("JUDGE-STEP")
			wantRowDone(t, w.pool, id)
		})
	}
}

// Question 3: the wait's time came, and then the step was entered again, so the wait is of an older entry.
func TestJudgeAWaitOfAnOlderEntry(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
	id := w.start(w.waitTimeCame())
	w.refusedOnce(id)
	w.told.tries = nil
	w.judgeEntry(7)
	w.run(id)
	w.endedUnsent(id, wordsEnd)
}

// R10: the older message is tried first after its news was replaced. Is the newest news told, once?
func TestJudgeReplacedNewsIsNotLost(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	r := newCommandArchitect(t)
	r.runner.dispatch = judgeBoard{}
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	first := r.architectStart(record.SuperviseRequest{News: true})
	r.run(first)
	r.refuse = errors.New("envoy does not answer")
	r.run(first)
	r.refuse = nil
	judgeReplaceDesign(r)
	r.run(first)
	for range 3 {
		for _, id := range judgeRows(r, record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage) {
			r.run(id)
		}
	}
	oneMessage(t, r.sent, "ses-implementer", "JUDGE-SIX")
	if strings.Contains(r.sent[0].Text, "Retry limits") {
		t.Fatalf("the message also tells the replaced news: %q", r.sent[0].Text)
	}
	if told, left := r.toldVersion(), judgeRows(r, record.OutboxKindAgentMessage); told != 6 || len(left) != 0 {
		t.Fatalf("the architect counts as told of version %d with %d messages left, want 6 and none", told, len(left))
	}
}

const judgePlanWords = " Task text: the text of the task's block, which the owner of the issue wrote in its plan, between the two fence lines below.\n```\n"

type judgeCopy struct {
	*heldWords
	root atomic.Value
}

func newJudgeCopy(t *testing.T) *judgeCopy {
	t.Helper()
	j := &judgeCopy{}
	j.root.Store("/pod-a/")
	j.heldWords = judgeWords(t, []record.Issue{retroRunningTree(), retroClosedChild()}, claim.RoleImplementer, supervise.StateQueued, func(w *heldWords) {
		engine := workflow.New(w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
			WorkspaceDir: func(key string, repo ghrepo.Repository) string {
				return j.root.Load().(string) + repo.String() + "/" + key
			}},
			quietLogger(), workflowtest.Core)
		readers := &workflowRuntime{pool: w.pool, records: w.records, engine: engine}
		w.sup.deps.TaskText = readers.taskText
		w.sup.deps.WorkingCopy = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
			if c.WorkingRepository == nil {
				repo := ghrepo.MustParse("acme/widgets")
				c.WorkingRepository = &repo
			}
			return readers.workingCopy(ctx, c, d)
		}
	})
	j.plan("PLAN-ONE")
	return j
}

func (j *judgeCopy) plan(text string) {
	j.t.Helper()
	run := int64(j.heldWords.root.Generation)
	for _, statement := range []string{
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, $2, 1, 'owner', 'plan-' || $3::text, 'architect', now()) on conflict do nothing`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state) values ($1, $2, 'a', 1, $3, 'done')
			on conflict (issue, generation, task) do update set block_text = excluded.block_text`,
	} {
		if _, err := j.pool.Exec(j.ctx, statement, j.heldWords.root.Key, run, text); err != nil {
			j.t.Fatalf("write the plan's text of %s: %v", j.heldWords.root.Key, err)
		}
	}
}

func (j *judgeCopy) retro() int64 {
	j.t.Helper()
	closed := j.heldWords.root
	return j.start(record.SuperviseRequest{RetroRun: j.openRetroAfterClose(closed, j.token),
		Task: retroTaskLine(closed) + judgePlanWords + "PLAN-ONE\n```\n"})
}

// R13 and R14 with the daemon's own readers of the plan and the working copy, over the end of a daemon.
func TestJudgeTheRealReadersAndTheKeyOverTheEndOfADaemon(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	j := newJudgeCopy(t)
	id := j.retro()
	j.judgeUnrecorded(id)
	j.judgeRelease()
	j.boot()
	j.judgeUnrecorded(id)
	sent := j.told.sent
	if len(sent) != 2 || sent[0].Text != sent[1].Text || sent[0].IdempotencyKey != sent[1].IdempotencyKey {
		t.Fatalf("before and after the end of the daemon the agent was sent %+v, want the same words under one key", sent)
	}
	for _, word := range []string{"PLAN-ONE", "directory /pod-a/", guidanceWords} {
		if !strings.Contains(sent[0].Text, word) {
			t.Fatalf("the words are %q, want them to say %q", sent[0].Text, word)
		}
	}
	j.plan("PLAN-TWO")
	j.judgeUnrecorded(id)
	j.root.Store("/pod-b/")
	j.run(id)
	wantRowDone(t, j.pool, id)
	sent = j.told.sent
	if len(sent) != 4 || !strings.Contains(sent[2].Text, "PLAN-TWO") || strings.Contains(sent[2].Text, "PLAN-ONE") ||
		!strings.Contains(sent[3].Text, "directory /pod-b/") {
		t.Fatalf("after the changes the agent was sent %+v, want the second plan's text and then the new directory", sent[2:])
	}
	if sent[2].IdempotencyKey == sent[0].IdempotencyKey || sent[3].IdempotencyKey == sent[2].IdempotencyKey || sent[3].IdempotencyKey == sent[0].IdempotencyKey {
		t.Fatalf("the keys are %q, %q, %q; want one for each change", sent[0].IdempotencyKey, sent[2].IdempotencyKey, sent[3].IdempotencyKey)
	}
	t.Logf("OBSERVED key: %q then %q (%d characters)", sent[0].IdempotencyKey, sent[3].IdempotencyKey, len(sent[3].IdempotencyKey))
}

// R14: the words change and change back, each time with a send that was not recorded.
func TestJudgeWordsThatChangeBack(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	j := newJudgeCopy(t)
	id := j.retro()
	j.judgeUnrecorded(id)
	j.plan("PLAN-TWO")
	j.judgeUnrecorded(id)
	j.plan("PLAN-ONE")
	j.run(id)
	wantRowDone(t, j.pool, id)
	sent := j.told.sent
	if len(sent) != 3 || sent[0].Text != sent[2].Text {
		t.Fatalf("the agent was sent %+v, want the first words, the second and the first again", sent)
	}
	if sent[0].IdempotencyKey == sent[2].IdempotencyKey {
		t.Fatalf("the last words go out under the key of the first, %s, so Envoy drops them and the agent last read %q", sent[2].IdempotencyKey, sent[1].Text)
	}
}

// Question 4, an agent of today: the person's answer is no longer owed when the architect's turn ends.
func TestJudgeATypedArchitectGetsOnlyACurrentAnswer(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	for name, change := range map[string]func(*dispatch.WorkflowSnapshot){
		"nothing changed":               func(*dispatch.WorkflowSnapshot) {},
		"the architect acknowledged it": func(s *dispatch.WorkflowSnapshot) { s.People.Waits[0].AcknowledgedEventID = new(int64(50)) },
		"the architect declared another wait": func(s *dispatch.WorkflowSnapshot) {
			s.People.Waits[0].ID = "wait-2"
			s.People.Waits[0].Declared.EventID = 60
		},
		"the person's ask was changed after it": func(s *dispatch.WorkflowSnapshot) { s.People.Asks[0].Revision = 3 },
		"the person answered again":             func(s *dispatch.WorkflowSnapshot) { s.People.Waits[0].Answered.EventID = 47 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer judgeNoPanic(t)
			r := newHeldTaskRig(t, func(rig *heldTaskRig) {
				rig.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
					return (&workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, dispatch: rig.runner.dispatch}).waitTaskCurrent(ctx, c, id)
				}
			})
			m, _ := r.sup.Machine(r.token)
			if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), claim.RoleImplementer, "the next task has another role"); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
			r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
			if err := m.StartTaskProcess(r.ctx, "", nil); err != nil {
				t.Fatal(err)
			}
			answerLaunch(t, r.ctx, m, r.token, "ses-implementer")
			if c := m.Claim(); m.TakesTasksByCommand() || c.Role != claim.RoleImplementer {
				t.Fatalf("the architect's claim is %s as %s, want a typed one as the implementer", c.State, c.Role)
			}
			board := answeredWait(r.root.Key)
			r.runner.dispatch = answeredWaitBoard{snapshot: board}
			r.conn.SetStreaming(true)
			if err := m.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
				t.Fatal(err)
			}
			id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, r.root.Key, record.SuperviseRequest{Op: "start", Tree: r.root.Tree, Role: claim.RoleArchitect,
				Generation: r.root.Generation, WaitID: personWaits(board, time.Now())[0].deliveryID(), Task: "JUDGE-ANSWER"}, time.Now()))
			runLeased(t, r.runner, id)
			if p := m.Claim().Pending; p == nil || len(r.conn.Prompts()) != 0 {
				t.Fatalf("during the architect's turn it holds %+v and was typed %d prompts, want the answer held", p, len(r.conn.Prompts()))
			}
			changed := answeredWait(r.root.Key)
			change(&changed)
			r.runner.dispatch = answeredWaitBoard{snapshot: changed}
			r.conn.SetStreaming(false)
			endTurn(r.ctx, t, m, r.token)
			testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
			typed := func() bool {
				for _, p := range r.conn.Prompts() {
					if p.DeliveryID == fmt.Sprintf("outbox:%d", id) {
						return true
					}
				}
				return false
			}
			if name == "nothing changed" {
				testwait.Eventually(t, "the person's answer typed to the architect", typed)
				return
			}
			if typed() || m.Claim().Pending != nil {
				t.Fatalf("the answer was typed=%t and the claim holds %+v, want it dropped", typed(), m.Claim().Pending)
			}
		})
	}
}

// Question 4: who else could take the person's answer?
func TestJudgeWhoseAnswerItIs(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	r := newCommandArchitect(t)
	board := answeredWait(r.root.Key)
	reader := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: answeredWaitBoard{snapshot: board}}
	id := personWaits(board, time.Now())[0].deliveryID()
	for _, tc := range []struct {
		name string
		c    supervise.Claim
		want bool
	}{
		{"the root's architect", supervise.Claim{Token: r.token, Issue: r.root.Key, Role: claim.RoleArchitect}, true},
		{"the root's architect on an implementer's task", supervise.Claim{Token: r.token, Issue: r.root.Key, Role: claim.RoleImplementer}, true},
		{"the root's implementer", supervise.Claim{Token: mustClaimToken(t, r.root.Key, claim.RoleImplementer), Issue: r.root.Key, Role: claim.RoleImplementer}, false},
		{"the root's reviewer on an implementer's task", supervise.Claim{Token: mustClaimToken(t, r.root.Key, claim.RoleReviewer), Issue: r.root.Key, Role: claim.RoleImplementer}, false},
		{"the child's architect on an implementer's task", supervise.Claim{Token: mustClaimToken(t, r.child.Key, claim.RoleArchitect), Issue: r.child.Key, Role: claim.RoleImplementer}, false},
	} {
		tc.c.Project = "legion"
		if got, err := reader.waitTaskCurrent(r.ctx, tc.c, id); err != nil || got != tc.want {
			t.Errorf("%s: the answer counts as its own=%t (%v), want %t", tc.name, got, err, tc.want)
		}
	}
}
