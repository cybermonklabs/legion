package supervise

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A claim's task reaches its worker as a value the worker takes. The record queues the task under
// a number (queue), writes the claim's value in the task bucket under
// that number (TaskValues, taskvalue.go), and the worker, once its host is idle, asks to take the
// number it was handed (RequestTake). The answer is decided here, from the record: accepted with
// the text to run, refused naming the hold that stands, or dropped with the value deleted. The
// holds, the drops, the adoption of the working copy and the telling of the workflow all happen
// in that answer, and the task's turn is the first turn that starts after it (turnStarted). The
// task is finished by the turn-outcome report that names its number.

// takesTasks reports whether takes are enabled and the plugin meets their contract.
func takesTasks(pluginContract, takeContract int) bool {
	return takeContract != 0 && pluginContract >= takeContract
}

// takeClaim reports whether the claim's recorded plugin contract can take tasks.
func (m *Machine) takeClaim() bool {
	return takesTasks(m.claim.PluginContract, m.deps.TaskTakeContract)
}

// queuesTake uses the recorded session as proof that an agent has registered on the claim.
// A claim whose agent registered at contract 0 keeps queuing push rows until it forgets
// that session (forgetSession). With takes enabled, it then numbers the next task; a
// registration below the take contract converts that row back to push.
func (m *Machine) queuesTake() bool {
	return m.takeClaim() || (m.deps.TaskTakeContract != 0 && m.claim.PluginContract == 0 &&
		m.claim.Session == "")
}

// keepsTakeBookkeeping reports whether the take model keeps this claim's turn count and
// connection view. A take claim keeps them even while it holds a push row, so a take row that
// follows on the same process finds its count and view as they stand. It gates that bookkeeping
// alone: a rule of main's push path that the take model changes is gated on onTakePath.
func (m *Machine) keepsTakeBookkeeping() bool {
	return pendingNumber(m.claim.Pending) != 0 || m.takeClaim()
}

// onTakePath reports whether the take model's rule stands in place of main's push rule for the
// claim: it holds a numbered row (a take row), or it holds no row and its plugin takes tasks, so
// the next row it queues is numbered (queue, queuesTake). A push row (Number == 0) stays on main's
// push path for its whole life, on a claim whose plugin takes tasks too, so this is false for it
// where keepsTakeBookkeeping is true.
func (m *Machine) onTakePath() bool {
	p := m.claim.Pending
	return pendingNumber(p) != 0 || (p == nil && m.takeClaim())
}

// startsOnTakePath reports whether a start frame goes to the take path's startOfTurn: the claim
// holds a numbered row, or an earlier take's report awaits its start (Machine.reportedAhead)
// and the claim is onTakePath. A push row keeps main's start rule even with such a report.
func (m *Machine) startsOnTakePath() bool {
	return pendingNumber(m.claim.Pending) != 0 || (m.reportedAhead.task != 0 && m.onTakePath())
}

// The origins of a task: the source that queued it (Delivery.Origin). A request names its own
// (RequestDeliver.Origin); one that names none is read as originOf says. OriginSilence is the
// silence repair's (workflow's repairSilence), whichever task it writes — the work of an owed
// entry or the phase's resume task — so its writes are counted apart from a resume's: the repair
// is the backstop of a worker whose own report does not explain its quiet, not a relaunch's
// resume. OriginNews is a task queued for news of the approved design
// alone (RequestDeliver.NewsOnly, the daemon's news-only start), whose writes are counted apart
// too: it hands the worker no work of its phase, only what changed in the design it stands on, so
// its writes are neither a phase start's nor a notice's.
const (
	OriginPhaseStart      = "phase-start"
	OriginResume          = "resume"
	OriginSilence         = "silence"
	OriginWake            = "wake"
	OriginNotice          = "notice"
	OriginNews            = "news"
	OriginOperator        = "operator"
	OriginCheckLook       = "check-look"
	OriginControllerStart = "controller-start"
)

// originOf is the origin a queued task is recorded under: the request's own, or, for a request
// that names none, the news origin where the request is for news alone (RequestDeliver.NewsOnly),
// a phase start where it names a phase, and the operator's otherwise. This also reads rows
// written before the origin was recorded.
func originOf(request RequestDeliver) string {
	switch {
	case request.Origin != "":
		return request.Origin
	case request.NewsOnly:
		return OriginNews
	case request.Phase != "":
		return OriginPhaseStart
	default:
		return OriginOperator
	}
}

// RequestTake is the worker asking to take the task Number, the one its value at this revision
// names, because its host is idle. It is answered through Machine.Take, which answers every take
// (TakeAnswer). Generation and Session are fenced as RequestTaskSeen's are.
type RequestTake struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Number     uint64
	Revision   TaskRevision
	// t is the take Machine.Take is answering, which the take's rows decide it in (taking).
	t *taking
}

// TakeAdopted is what a take made of the working copy outside the machine's lock (Machine.Take),
// posted back with its outcome: the start of the working copy at the issue's branch the task owed
// (Delivery.StartAt) and the adoption, in that order (prepareWorkingCopy). Err is nil where each
// step the take made went through, and the first failure otherwise. Number and Generation are the
// task and the launch the adoption was made for, so an adoption that outlived either answers the
// take refused rather than accepting a task the claim no longer holds that way.
//
// Started is what the runtime answered when this take started the working copy at the issue's
// branch, nil for a take that started nothing; the take's row keeps it on the pending delivery
// where the claim still holds the task at the launch the take was made for (keepTakeStarted),
// since the working copy moved.
type TakeAdopted struct {
	Claim      claim.Token
	Generation uint64
	Number     uint64
	Started    *runtime.StartedAt
	Err        error
	// t is the take the adoption was made for, which its rows answer (taking).
	t *taking
}

func (RequestTake) isEvent() {}
func (TakeAdopted) isEvent() {}

// TakeOutcome is how a take was answered.
type TakeOutcome string

const (
	// TakeOutcomeAccepted is a take the claim's worker may run: the answer carries the text.
	TakeOutcomeAccepted TakeOutcome = "accepted"
	// TakeOutcomeRefused is a take a hold refused: the answer names it, and the value is written
	// again once no hold stands (offer).
	TakeOutcomeRefused TakeOutcome = "refused"
	// TakeOutcomeDropped is a take of a task the record no longer owes the claim: its value is
	// deleted.
	TakeOutcomeDropped TakeOutcome = "dropped"
)

// The holds a take is refused by, by name.
const (
	// HoldIssueInTurn is another role of the claim's issue in a turn, or holding an accepted take
	// whose turn has not ended, while this task would adopt the working copy they share.
	HoldIssueInTurn = "issue-in-turn"
	// HoldSuspension is a suspension held over the claim (holdSuspension).
	HoldSuspension = "suspension"
	// HoldUpdateRound is an update round the claim has answered (answeredOpenRound).
	HoldUpdateRound = "update-round"
	// HoldLaunchWaits is a launch the wake pacing holds over the claim's process (launchWaits).
	HoldLaunchWaits = "launch-waits"
	// HoldProcessGone means the runtime last reported the claim's process gone.
	HoldProcessGone = "process-gone"
	// HoldStalePlugin is a plugin stale enough that the daemon refuses the claim's every `legion`
	// call (staleRefusesClaim).
	HoldStalePlugin = "stale-plugin"
	// HoldRootHears is a root architect's task whose root has no architect to hear it (rootHears).
	HoldRootHears = "root-hears"
	// HoldProviderError is the wait a provider error armed for the task (waitsForProviderError).
	HoldProviderError = "provider-error"
	// HoldSessionNotHeld is a claim recording a session it does not hold, or one the store did not
	// answer the hold of (holdRecorded): another claim recorded a name of it first, or two did.
	HoldSessionNotHeld = "session-not-held"
	// HoldProjectPaused is the project's pause holding the claim (pauseHolds): while the project
	// is paused no task is taken by any role but the controller.
	HoldProjectPaused = "project-paused"
	// HoldAdoption is a working copy the shim did not adopt, or a role identity the daemon could
	// not mint for it (adopt). It is also a start of the working copy at the issue's branch that
	// did not go through (Delivery.StartAt): one the shim refused or the transport lost, or one
	// whose issue mark the daemon's store could not read before it or write after it
	// (branchStarted, markBranchStarted).
	HoldAdoption = "adoption"
	// HoldNotOwed is a number the claim's record does not owe it: it records nothing.
	HoldNotOwed = "not-owed"
	// HoldInTurn is a claim in a turn: its own, or the turn of this very task, already started. It
	// is also a merge forward on the pull request of the task the claim's agent holds, owed to a
	// role and not landed, which a task that adopts the working copy waits for whatever role takes
	// it (Deps.MergeForwardOwed): the merge runs in turns of the asked role that no take started,
	// and writes that working copy between them.
	HoldInTurn = "in-turn"
	// HoldNotReady is a claim whose agent has not said it is ready.
	HoldNotReady = "not-ready"
	// HoldDeliveryWaits is a delivery the daemon holds outside the claim's record.
	HoldDeliveryWaits = "delivery-waits"
	// HoldReviewHead waits for a reviewer launched at the record's current head.
	HoldReviewHead = "review-head"
	// HoldAdoptionBackground waits for the issue's background activity to settle.
	HoldAdoptionBackground = "adoption-background"
	// HoldLook waits for the record to answer whether the production check look still holds.
	HoldLook = "look"
)

// TakeAnswer is a take's answer: its outcome, the text an accepted take runs, and the hold a
// refused one names.
type TakeAnswer struct {
	Outcome TakeOutcome
	Text    string
	Hold    string
}

// The lines of a task's way through the claim are pinned so operators can match the messages
// exactly. What differs between the call sites belongs in the attributes:
//
//   - taskSeenLine is every seen report that moves the revision the claim records seen (taskSeen):
//     the number and that revision with its epoch;
//   - takeAnsweredLine is every answer to a take: the number, the revision it was asked at, the
//     outcome, the hold a refusal names, and whether it repeats an accepted answer from the record
//     (answerAgain), which a reading counts as no second take;
//   - valueWrittenLine is every write of the claim's value (putValue): the number, the task's
//     origin, whether the claim had finished the last task written to it in the session it runs
//     (Claim.finishedLastTask), that session, the write's epoch and revision, and its cause;
//   - valueDeletedLine is every delete of it (deleteValue), with the number and the cause;
//   - takenBackLine is every take that goes while its task stays pending, with the cause, which
//     is what opens a new time the record owes the number;
//   - taskFinishedLine is every finish of a task (finishTask), naming what finished it.
const (
	taskSeenLine     = "supervise: a task value was reported seen"
	takeAnsweredLine = "supervise: a take was answered"
	valueWrittenLine = "supervise: a task value was written"
	valueDeletedLine = "supervise: a task value was deleted"
	takenBackLine    = "supervise: a task was taken back"
	taskFinishedLine = "supervise: a task was finished"
)

// takeUndecidedLine is a take the daemon failed to decide or record (undecided), at Warn, with the
// number, the revision it was asked at and the failure. It is pinned as the lines above are: an
// operator reads it for a take that had no answer.
const takeUndecidedLine = "supervise: a take could not be decided or recorded; it is refused at its revision, and the value is written again under its number once the task is free to take"

// finishedByReport names the turn-outcome report that finished the task in taskFinishedLine.
const finishedByReport = "report"

// The causes a take-back is logged under (takenBackLine): a provider error's turn
// (takeProviderErrored), and a retirement and a suspension that keep the task (retire, suspended,
// takeBackUnstarted). The second wait's take-back is logged under its wait's name
// (WaitTurnStart), and a death's or a forced stop's under the sentence its own Warn line gives
// (interrupted). A compaction takes no take back: it is Oh My Pi's handoff, which aborts no turn
// (compactStart).
const (
	takenBackProviderError = "provider-error"
	takenBackRetired       = "retired"
	takenBackSuspended     = "suspended"
)

// taking is a take being answered (Machine.Take): the request, what the take's rows decided of it
// — the answer, or the start and the adoption of the working copy the answer waits on — and the
// failure its decision ended in. The take's two events carry it (RequestTake.t, TakeAdopted.t), so
// a row writes what it decided on the take it decides, and Machine.Take returns it from there.
// done closes when the answer is in, so a second take of the same claim that arrives meanwhile
// waits for it and gets the same answer.
type taking struct {
	request RequestTake
	answer  TakeAnswer
	adopt   *adoption
	err     error
	done    chan struct{}
}

// adoption is what a take makes of the working copy before it is answered (prepareWorkingCopy):
// the start of it at the issue's branch the task owes (Delivery.StartAt), the issue's mark of that
// start, and the adoption, captured under the machine's lock so each acts on the claim the holds
// were decided against.
type adoption struct {
	// d is the pending delivery as the holds were decided against: its number, its start at the
	// issue's branch, and its task branch (Delivery.Branch), where "" adopts the issue's own
	// working copy.
	d          Delivery
	generation uint64
	token      claim.Token
	issue      string
	role       claim.Role
	loc        *runtime.Locator
	// adopts is whether the take hands the working copy the role's App identity (adopts). A task
	// that adopts nothing still comes here where it starts the working copy at its issue's branch,
	// or writes the issue's mark of a start it ran at an earlier take.
	adopts bool
	// holder is the claim the hooks of the issue's mark are asked with (Deps.BranchStarted,
	// Deps.MarkBranchStarted), as startSend takes it; only a task with a start sets it.
	holder Claim
}

// Take answers a take of the claim's task. The answer comes from the record and is applied in
// the same decision (take), save for the one part that is no decision of the machine's own: what
// the take makes of the working copy, a start of it at the issue's branch that a task of a next
// change owes and the adoption a phase task makes for its role (prepareWorkingCopy). That runs
// with the machine's lock let go, because a shim's start or adoption can take seconds or its whole
// command timeout, and every other event of the claim would wait behind it. Its outcome comes back
// as an event of its own (TakeAdopted), where the generation and the number are fenced again and
// the take is accepted or refused. Every take returns an answer with an outcome, an error, or both
// where the decision failed after its answer (answerTake).
//
// The issue's roles share one working copy, so a take that starts or adopts it holds the issue's
// lock from the in-turn check to its answer (Deps.LockIssue): two roles cannot both pass the check
// and both move it. The lock is taken before the machine's own, and never the other way round, so
// no machine waits on an issue while holding its claim.
//
// A second take of this claim that arrives while one is being answered waits for that answer.
// One of the same number, epoch and revision from the same process — a worker sending again a
// take that had no answer in time — is answered from it, accepted text or refusal alike, and
// starts no second adoption; any other is decided afresh once the first is done, a relaunched
// process's take of the same revision among them.
func (m *Machine) Take(ctx context.Context, request RequestTake) (TakeAnswer, error) {
	for {
		m.mu.Lock()
		inFlight := m.taking
		if inFlight == nil {
			break
		}
		m.mu.Unlock()
		select {
		case <-inFlight.done:
		case <-ctx.Done():
			return TakeAnswer{}, ctx.Err()
		}
		if sameTake(inFlight.request, request) {
			return inFlight.answer, inFlight.err
		}
	}
	t := &taking{done: make(chan struct{})}
	request.t = t
	t.request = request
	m.taking = t
	issue := m.claim.Issue
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.taking = nil
		if t.adopt != nil && m.rereadOwed == "" {
			// The first decision failed after scheduling adoption. No outcome event will clear it.
			m.publish()
		}
		m.mu.Unlock()
		close(t.done)
	}()
	if m.deps.LockIssue != nil && issue != "" {
		unlock := m.deps.LockIssue(issue)
		defer unlock()
	}
	t.err = m.answerTake(ctx, t)
	return t.answer, t.err
}

// sameTake is whether two takes are the one ask: the same number at the same revision of the
// same epoch, from the same process — the same launch generation and session. A relaunched
// process reads the same revision its predecessor asked at, since nothing is written at a
// relaunch, so a take of the new process can meet the old one's still in flight (waiting on the
// issue's lock, or in its own adoption): it is not that ask, and the old one's answer — the
// fence's refusal of a generation the claim has left, or an adoption made for it — is not its
// answer. It waits for the old one and is decided afresh, so what it asked is recorded.
func sameTake(a, b RequestTake) bool {
	return a.Number == b.Number && a.Revision == b.Revision &&
		a.Generation == b.Generation && a.Session == b.Session
}

// answerTake decides the take, makes the start and the adoption of the working copy it waits on,
// and leaves its answer in t. A decision that fails after the take was answered leaves that answer
// beside its error: the worker's take was answered, and the failure is the rest of the decision's
// — a retirement the refused adoption's charge made that the tree lifecycle refused, a claim write
// the store did not take. That failure is logged here, since the caller answers the worker and has
// nothing of its own to do with it. One that fails before any answer leaves none, and leaves the
// take refused at its revision, so the value is written again for the worker to ask at
// (undecided).
//
// Every take ends in an answer or in an error. Each row of the take's two events answers it,
// sends it to its adoption, or fails (take, takeInTurn, takeNotReady, adopted, adoptedTooLate),
// and a take that reaches no row fails in Handle: a fence's refusal, or a state that refuses the
// request.
func (m *Machine) answerTake(ctx context.Context, t *taking) error {
	err := m.Handle(ctx, t.request)
	if a := t.adopt; err == nil && a != nil {
		started, adoptErr := m.prepareWorkingCopy(ctx, *a)
		// The answer is the claim's whatever became of ctx: a caller that hung up still leaves the
		// adoption's outcome to record.
		err = m.Handle(context.WithoutCancel(ctx), TakeAdopted{Claim: a.token, Generation: a.generation, Number: a.d.Number,
			Started: started, Err: adoptErr, t: t})
	}
	if err != nil && t.answer.Outcome != "" {
		m.log.Warn("supervise: the decision a take was answered in failed after its answer",
			"task", t.request.Number, "outcome", string(t.answer.Outcome), "error", err)
	}
	return err
}

// takeAnswer is the answer this decision made to a take: an acceptance it applied, a refusal or a
// drop. Its line says it is no repeat, so it identifies the original decision. Every take row
// ends here or in answerAgain, so every answer is logged once.
func (m *Machine) takeAnswer(take RequestTake, answer TakeAnswer) {
	m.answerAs(take, answer, false)
}

// answerAgain is the answer to a take of a number the record holds accepted and unfinished, before
// its turn starts or after: a take sent again after its answer was lost, answered the text the
// record kept and applying nothing (answeredFromRecord). Its line says it repeats (repeat), so a
// reading of the log counts the number taken once for the take that applied it.
func (m *Machine) answerAgain(take RequestTake, answer TakeAnswer) {
	m.answerAs(take, answer, true)
}

// answerAs is takeAnswer and answerAgain's one body: it records the answer on the take (taking) and
// writes the take's line (takeAnsweredLine), repeat saying which of the two it is.
func (m *Machine) answerAs(take RequestTake, answer TakeAnswer, repeat bool) {
	take.t.answer = answer
	m.log.Info(takeAnsweredLine, "task", take.Number, "revision", take.Revision.Revision, "outcome", string(answer.Outcome),
		"hold", answer.Hold, "repeat", repeat)
}

// refuseTake answers a take refused by hold, recording the refusal at the take's revision.
func (m *Machine) refuseTake(ctx context.Context, take RequestTake, hold string) error {
	if m.claim.recordTake(take, TakeRefused) {
		// These holds can end at the ready of a replacement process. Its
		// registration clears the old worker's refusal, not the owed offer.
		switch hold {
		case HoldLaunchWaits, HoldProcessGone, HoldStalePlugin, HoldDeliveryWaits, HoldReviewHead:
			if m.claim.sawLatestWrite() {
				m.valueUnwritten = true
			}
		}
		if err := m.persist(ctx); err != nil {
			return err
		}
	}
	m.takeAnswer(take, TakeAnswer{Outcome: TakeOutcomeRefused, Hold: hold})
	return nil
}

// undecided is a take row's failure before any answer: a read or a write of the record that the
// holds, the drops and the root's narrowing make (takeable), the write of an accepted take
// (accept), the write of the worker's word that a claim a restart restored working is idle
// (takeInTurn). The take route answers such a take with a coded failure (internal/api's
// taskRefusal, CLAIM_WRITE_FAILED), and no worker sends a take again after an answer that carries
// a code: the worker asks again only at a newer revision of the value. The record still owes the
// task, so it records the take refused at its revision, as it does for a hold. The next offer
// writes the value again under its number where the task is free to take: at the claim's next
// chance, the sweep's observation at the latest, once the store answers the reads takeable makes.
// That newer revision is the worker's signal to ask again. Neither wait charges the
// worker meanwhile: the first waits only on a revision no take came at (firstWaitNow), and no
// take stands accepted for the second (secondWaitNow).
//
// A row that answered before it failed is no such take (answerTake), and neither is a take
// of a number the claim no longer holds pending and untaken, nor one at a revision the worker has
// since replaced (recordTake). A refusal records itself before its write (refuseTake), so a
// failure there leaves the take refused already, and the hold's end writes the value. The
// machine remembers the number (Machine.rewrite), so the write is logged under the cause it is
// (TaskValueTakeFailed).
//
// The refusal is written with the claim, unless a claim write is owed already: the failed write
// that owes it — the accept's, or takeInTurn's — is made again from memory, refusal included, by
// this decision's own settle (accept leaves the delivery unsaved) or the next decision's repair,
// so a write here would only wait out a second claim-write deadline under the issue's lock.
func (m *Machine) undecided(ctx context.Context, request RequestTake, err error) error {
	if err == nil || request.t.answer.Outcome != "" {
		return err
	}
	p := m.claim.Pending
	if p == nil || p.Number != request.Number || p.taken() || !m.claim.recordTake(request, TakeRefused) {
		return err
	}
	m.rewrite = valueRewrite{number: p.Number, cause: TaskValueTakeFailed}
	m.log.Warn(takeUndecidedLine, "task", p.Number, "revision", request.Revision.Revision, "error", err)
	if m.owedWrite != nil {
		return err
	}
	return errors.Join(err, m.persist(ctx))
}

// recordTake records what came of a take at its revision (Claim.TaskTakeState), and reports
// whether it changed the claim. A take at a revision newer than the one the worker last reported
// seeing is the worker's word that it saw that one, so it is recorded as seen too; one at an older
// revision of the same epoch is an ask the worker has since replaced, and records nothing.
func (c *Claim) recordTake(take RequestTake, state TakeState) bool {
	switch {
	case take.Revision.after(c.TaskSeenRevision):
		c.TaskSeenRevision = take.Revision
	case take.Revision.before(c.TaskSeenRevision):
		return false
	}
	if c.TaskTakeState == state {
		return false
	}
	c.TaskTakeState = state
	return true
}

// take is a take reaching a claim that is ready or idle, the one state a worker asks from. It
// runs the holds, the three drops and the root's narrowing, in that order (takeable), and then the
// start and the adoption of the working copy, which go back to Machine.Take to make; a take that
// neither starts nor adopts it is accepted here.
//
// Four takes are answered before any of that, from the record alone. A number the claim's record
// does not owe it — no task pending, another one pending — is refused not-owed and records
// nothing. So is a number whose take's report came and whose finish the store refused (takePhase,
// waitFinish): no run of the task is owed, and handed its text again — by the same process
// sending its take again after a lost answer, or by a process relaunched after a let-go — the
// worker would run the task again; it charges nobody, and the end-frame bound's finish deletes
// the value. A number the claim holds as its accepted, unfinished take, before the take's turn
// starts or after, is a take sent again after its answer was lost: it is answered the same text,
// which the record kept (Delivery.TakenText), and applies nothing a second time — no adoption,
// no write, no telling. A run that started meanwhile and was given to the take (turnStarted) may
// be a run no take started, and the worker that asks again holds no text to run, so a refusal
// in-turn there would leave the text never run; the report of that run,
// which names no task, then gives the take back its turn (notTheTakesTurn). And a number taken
// whose take kept no text — a take a migration filled from an earlier release, which answered
// none — is refused in-turn.
func take(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestTake)
	if m.answeredFromRecord(request) {
		return nil
	}
	return m.undecided(ctx, request, m.takePending(ctx, request))
}

// answeredFromRecord answers the four takes the record alone decides (take), and reports whether
// it answered this one.
func (m *Machine) answeredFromRecord(request RequestTake) bool {
	p := m.claim.Pending
	switch {
	case request.Number == 0 || p == nil || p.Number != request.Number || m.takePhase() == waitFinish:
		m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeRefused, Hold: HoldNotOwed})
	case p.taken() && p.TakenText != "":
		m.answerAgain(request, TakeAnswer{Outcome: TakeOutcomeAccepted, Text: p.TakenText})
	case p.taken():
		m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeRefused, Hold: HoldInTurn})
	default:
		return false
	}
	return true
}

// takePending decides a take of the pending task, which no take has been accepted for: a hold or
// a drop answers it here, a start or an adoption of the working copy sends it back to
// Machine.Take, and anything else accepts it. Its contract is that the caller holds such a task,
// which every caller has asked first (answeredFromRecord answers a take of any other, no task
// pending among them): it answers the take on every path, so a nil check returning nothing would
// leave the worker unanswered and hide the caller's fault.
//
// A task with a start at its issue's branch (Delivery.StartAt) goes back to Machine.Take whatever
// adopts answers, as its send starts the working copy where no App adopts (startSend): to start
// the working copy at the branch, or, where an earlier take of it ran that start
// (StartAt.Started), to write the issue's mark of it again before its turn (prepareWorkingCopy).
// What that step acts on is captured here, under the lock, the claim the mark's hooks are asked
// with among it, as startSend captures its own.
func (m *Machine) takePending(ctx context.Context, request RequestTake) error {
	m.claim.recordTake(request, TakeMade)
	hold, dropped, err := m.takeable(ctx, false)
	switch {
	case err != nil:
		return err
	case dropped:
		m.claim.recordTake(request, TakeRefused)
		if err := m.persist(ctx); err != nil {
			return err
		}
		m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeDropped})
		return nil
	case hold != "":
		return m.refuseTake(ctx, request, hold)
	}
	p := m.claim.Pending
	if adopts := m.adopts(*p); adopts || p.StartAt.Set() {
		a := &adoption{d: *p, generation: m.claim.Generation, token: m.claim.Token, issue: m.claim.Issue,
			role: m.claim.Role, loc: m.claim.Locator, adopts: adopts}
		if p.StartAt.Set() {
			a.holder = m.current()
		}
		request.t.adopt = a
		return nil
	}
	return m.accept(ctx, request)
}

// takeInTurn is a take reaching a working claim. An untaken task is refused in-turn unless the
// claim still waits for an answer about work an earlier daemon may have left running (askFirst).
// For example, a restart can restore the claim working after it cut off a compaction. The worker
// asks only when its host is idle, so the take says that the old work is over. The claim goes
// idle and answers the take as any idle claim would.
//
// A claim restored ready or idle owing an unconfirmed push task can carry askFirst into a
// compaction this daemon starts. That compaction still owns the working claim, so a new take is
// refused in-turn. The task is offered once both the compaction and any turn started under it
// have ended. If the process is judged gone, the compaction loses the claim instead and its
// answer makes no offer.
func takeInTurn(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestTake)
	if m.answeredFromRecord(request) {
		return nil
	}
	if !m.askFirst || m.compacting != nil {
		return m.refuseTake(ctx, request, HoldInTurn)
	}
	m.log.Info("supervise: a take reached a claim a restart restored working; the worker's take says its host is idle, so the turn the store recorded is over",
		"task", request.Number)
	m.clearLostCompaction()
	m.claim.State = StateIdle
	// The claim's working is over, so the forgotten compaction it was read as is too
	// (Machine.restoredHandoff): the next start is a ready claim's.
	m.askFirst, m.restoredHandoff = false, false
	err := m.persist(ctx)
	if err == nil {
		err = m.takePending(ctx, request)
	}
	return m.undecided(ctx, request, err)
}

// takeNotReady is a take reaching a claim whose agent has not said it is ready: refused
// not-ready, and written again at the ready (finishReady, offer).
func takeNotReady(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestTake)
	if m.answeredFromRecord(request) {
		return nil
	}
	return m.refuseTake(ctx, request, HoldNotReady)
}

// adopted is what a take made of the working copy, back with its outcome. The claim may have
// moved while the start and the adoption ran with the lock let go — a death, a suspension, a newer
// task — so the take is decided again against the claim as it stands: a task that is no longer
// the one the adoption was made for is refused not-owed, a hold that stands now refuses it by
// name, a failed start or adoption refuses it with the adoption's own hold, and anything else
// accepts it. A start that ran is kept first where the claim still holds the task at the launch
// the take was made for (keepTakeStarted), so an accepted take's text begins with what moved
// (Delivery.message).
//
// A failed adoption is recorded on the delivery and charged where the shim refused it
// (refusedAdoption).
func adopted(m *Machine, ctx context.Context, ev Event) error {
	a := ev.(TakeAdopted)
	request := a.t.request
	m.keepTakeStarted(a)
	p := m.claim.Pending
	if a.Generation != m.claim.Generation || p == nil || p.Number != a.Number || p.taken() {
		m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeRefused, Hold: HoldNotOwed})
		return nil
	}
	if a.Err != nil {
		return m.refusedAdoption(ctx, request, a.Err)
	}
	if hold := m.claimHold(); hold != "" {
		return m.refuseTake(ctx, request, hold)
	}
	if _, inTurn := m.adoptionWaits(); inTurn {
		return m.refuseTake(ctx, request, HoldIssueInTurn)
	}
	return m.undecided(ctx, request, m.accept(ctx, request))
}

// adoptedTooLate is an adoption's outcome reaching a claim that is no longer ready or idle: the
// take is refused by the state the claim is in now, whatever the adoption did (claimHold, which
// names a hold for every such state). A start the take ran is kept all the same where the claim
// still holds the task (keepTakeStarted): the working copy moved.
func adoptedTooLate(m *Machine, ctx context.Context, ev Event) error {
	a := ev.(TakeAdopted)
	request := a.t.request
	m.keepTakeStarted(a)
	hold := m.claimHold()
	if a.Generation != m.claim.Generation {
		m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeRefused, Hold: hold})
		return nil
	}
	return m.refuseTake(ctx, request, hold)
}

// keepTakeStarted keeps on the pending delivery what the runtime answered when the take whose
// outcome this is started the working copy at the issue's branch (keepStarted), where the outcome
// is of the claim's launch and of the task it still holds pending, whatever the take is then
// answered: accepted, refused by a hold that stands now, or refused because what followed the
// start failed. The working copy moved either way, so the accepted take's text, this one's or a
// later one's, says what moved (Delivery.message), and no later take of the task moves it again.
func (m *Machine) keepTakeStarted(a TakeAdopted) {
	if p := m.claim.Pending; a.Generation == m.claim.Generation && p != nil && p.Number == a.Number {
		m.keepStarted(a.Started)
	}
}

// refusedAdoption is a take whose adoption of the working copy failed, or whose start of it at
// the issue's branch did (Delivery.StartAt). It is recorded on the delivery (Delivery.SendFailures
// and its two companions), and only some failures cost budget: a refused adoption is the shim's
// own answer about this workspace and is charged (chargeTake), so it cannot repeat without bound —
// the third charge retires the process — while a role identity the daemon could not mint and a
// transport that lost the call are no answer at all and charge nothing. The take is refused with
// the adoption's hold either way; the value is written again once no hold stands, at the next
// sweep, hello or ready (offer).
//
// A start the shim refused (runtime.ErrStartAtRefused) charges nothing either, as a send's does
// (table.go's refused): what it waits for is a person's or the owning architect's act on the
// branch, which a charge that failed the claim would not wait for, so the owning architect is told
// instead, once per task, with the shim's words (tellStartRefused), and the telling's mark goes
// with the record's write. Neither does a read or a write of the issue's mark of that start that
// the daemon's store failed (runtime.ErrBranchStartMarkUnavailable), which is the daemon's own
// record and no answer of the far side.
//
// The text is the far side's own — a refused adoption carries the wedged command's whole stderr —
// so the delivery holds it, in memory as in the store, as the daemon keeps any far side's error
// text (storetext.FarSideError), a text the store takes whatever the far side wrote: the text the
// failure's line carries, which logFarSideError writes and returns, so the line, the record and
// the charge's own sentence carry one text. That is why the line is chosen before the record is
// written. The whole text follows the line under a message of its own (logFarSideError).
//
// The record's write is carried past rather than returned when it fails, so the charge is always
// made (the delivery is left unsaved, and settle writes it again).
func (m *Machine) refusedAdoption(ctx context.Context, request RequestTake, err error) error {
	p := m.claim.Pending
	o := sendOutcome(err)
	var msg string
	switch o {
	case runtime.OutcomeAdoptionRefused:
		msg = "supervise: the shim refused to adopt the working copy; the take is refused"
	case runtime.OutcomeIdentityUnavailable:
		msg = "supervise: the role's GitHub App identity could not be minted; the take is refused and the task waits"
	case runtime.OutcomeStartAtRefused:
		msg = "supervise: the shim refused to start the working copy at the branch; the take is refused and the task waits"
		m.tellStartRefused(ctx, p, err)
	case runtime.OutcomeBranchStartMarkUnavailable:
		msg = "supervise: the daemon's store could not read or write the issue's mark of its start at the branch; the take is refused and the task waits"
	default:
		msg = "supervise: the start or the adoption of the working copy was lost to the transport; the take is refused and the task waits"
	}
	p.SendFailures++
	p.LastSendFailureAt = m.deps.Clock.Now()
	p.LastSendError = m.logFarSideError(ctx, slog.LevelWarn, msg, err, "task", p.Number)
	if err := m.putPending(ctx); err != nil {
		m.log.Warn("supervise: the failed adoption was not recorded on the delivery; settle writes it again and the charge goes on",
			"task", p.Number, "error", err)
	}
	m.claim.recordTake(request, TakeRefused)
	m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeRefused, Hold: HoldAdoption})
	if Charges(o) {
		return m.chargeTake(ctx, o, WaitAdoption, "the working copy was not adopted: "+p.LastSendError)
	}
	return m.persist(ctx)
}

// accept accepts the take of the pending task: the delivery records the take (ConfirmedAt) and
// the text the take is answered with (TakenText), composed here with the notes the claim's state
// puts in front of the task (Delivery.message) — so a take sent again is answered with exactly
// this text, and after a restart too; the claim records the number taken (TaskTaken) and the take
// at its revision; the record of failed working-copy adoptions is cleared, since this task got
// through; and the records whose sentences this text carries are told. It all goes in one write,
// which is where the store tells the decisions the task names (store's putDelivery), and once
// that write holds the workflow is told the agent took its work (Deps.TaskConfirmed).
//
// This is where the claim's two records of what became of the agent's earlier work — the session
// the claim abandoned (AbandonedSession) and what the last let-go of its process ended
// (EndedWork) — become told, and it is the rule every other mention of their telling points to. A
// record is told by the accepted take whose text carried its sentence to this process
// (Delivery.message answers which it carries), since the worker runs that text as its turn's
// message, and it records the delivery whose take told it (ToldBy), and the take records which it
// told (Delivery.TakeTold). A take later taken back gives that telling back with it, so the next
// accepted take carries the sentence again (giveBackTake) — what this take told and nothing an
// earlier take of the same delivery told, whose id is the same; one a let-go cuts off once its
// turn started keeps it, since that turn ran the text (interrupted). A take sent again and
// answered from the record (answerAgain) marks nothing: the take it repeats marked it. Both
// records are the claim's fields and the mark is the delivery's, so they go in the same write as
// the take, and a restart reads all of them or none. The one record told anywhere else is the
// old session's record of a let-go, which the abandonment of that session ends by no delivery
// (forgetStored, where that rule is written).
//
// A task of the entry the claim's handshake names records its confirmation there too, the first
// one only (Claim.Handshake, EntryHandshake.confirmed): the delivery's own ConfirmedAt goes with
// the delivery when its task is finished, and the handshake is what keeps when the worker took
// that entry's work. The same write carries it, since the claim is half of it.
//
// News of the approved design is told the same way, by the copy this write gives the delivery
// (Delivery.Carried), its credit once the take's turn starts: the news the text answered here
// carries, which is the delivery's News as the decision of this take rendered it from the record
// (currentNews, takeable), since the text is composed from the task that render left beside it.
// The store reads the copy of a taken delivery whose take's turn has started (turn_started) as what
// its audiences took (design_news_told_in), and the finish of the take's turn makes it final
// (Delivery.Ran, finishTask); a take-back ends it with the take (interrupted, clearTake). Only an
// accepted take confirms a task, so no turn of the worker's own credits news its text never
// carried, and a take sent again is answered the text the record kept and credits nothing anew
// (answeredFromRecord).
//
// The prompt budgets are not cleared here: a take resets no count, and they go to zero at
// the start of this take's turn, as at any turn's start or end (turnStarted).
//
// A take accepted while the claim's count of its process's turns is not known keeps what it saw,
// in memory, for the report of its own turn to make that count known again (anchorTake,
// learnTurns).
//
// None of it is the claim's until the store holds it. The take is composed on a copy of the
// claim and one of its delivery, which memory takes only once the write lands, as queue's write
// is, and everything else the take does follows that: its lines, the workflow told
// (Deps.TaskConfirmed), the answer. So a write that fails leaves memory holding no part of the
// take: no ConfirmedAt or TakenText, hence no second wait armed (secondWaitNow) and no other role
// held behind it (Claim.InTurn), no telling, no handshake's confirmation, no number taken. The
// worker is answered the failure and never sends that take again, so the take is refused at its
// revision instead (undecided) and the value written again for the worker to ask at. The one
// thing done before the write that no write undoes is the adoption of the working copy a phase
// task made first (adopted): it is the shim's, and harmless to leave, since it hands the working
// copy the identity this same role adopts again at its next take of the task. A start of the
// working copy at the issue's branch made first is not undone either: the delivery keeps what it
// answered (keepTakeStarted) and the issue's mark of it was written before the adoption
// (markBranchStarted), so the next take of the task moves nothing again. A write whose
// answer was lost may have committed. The delivery is left unsaved and a claim write is
// owed only if the write-refusal rule classifies it as owed (claimWriteFailed). The next
// decision writes both rows from memory over whatever it
// committed, and the store's write of an unconfirmed delivery over a confirmed one holds again
// the decisions that confirmation told (internal/store's putBackARetakenConfirmation).
//
// Its contract is that the caller holds a pending task no take has been accepted for, which every
// caller has asked first (takePending, behind answeredFromRecord; adopted): it answers the take,
// so a nil check returning nothing would leave the worker unanswered and hide the caller's fault.
func (m *Machine) accept(ctx context.Context, request RequestTake) error {
	p := m.claim.Pending
	text, told := p.message(m.claim)
	taken := *p
	taken.ConfirmedAt, taken.TakenText, taken.TurnStarted = m.deps.Clock.Now(), text, false
	taken.SendFailures, taken.LastSendFailureAt, taken.LastSendError = 0, time.Time{}, ""
	taken.credit(taken.News)
	c := m.stored()
	c.Handshake = c.Handshake.confirmed(taken)
	if c.EndedWork.TookBack == taken.ID {
		// A later running verdict must not undo an interruption of this new take.
		c.EndedWork.TookBack = ""
	}
	toldAbandoned := told.abandoned && c.Abandoned.Tells()
	if toldAbandoned {
		c.Abandoned.Told, c.Abandoned.ToldBy = true, taken.ID
	}
	toldEnded := told.ended && c.EndedWork.Tells()
	if toldEnded {
		c.EndedWork.Told, c.EndedWork.ToldBy = true, taken.ID
	}
	taken.TakeTold = Sentences{Abandoned: toldAbandoned, Ended: toldEnded}
	first := m.claim.TaskTaken != taken.Number
	c.TaskTaken = taken.Number
	c.recordTake(request, TakeAccepted)
	const method = "PutClaimAndDelivery"
	err := m.putClaimAndDelivery(ctx, c, taken)
	if err != nil {
		m.recorded(ctx, err)
		return m.saved(m.claimWriteFailed(method, err))
	}
	*p = taken
	c.Pending = p
	m.claim = c
	m.wroteCarried()
	m.settleOwedWrite(ctx, method)
	m.recorded(ctx, nil)
	m.anchorTake(first)
	m.restoredTake = false
	m.setTurnUnseen(false)
	m.cutTurnOf = ""
	if toldAbandoned {
		m.log.Info("supervise: an accepted take told the agent of the session its claim abandoned",
			"task", p.Number, "delivery", p.ID, "session", c.Abandoned.Session)
	}
	if toldEnded {
		m.log.Info("supervise: an accepted take told the agent what its relaunch ended",
			"task", p.Number, "delivery", p.ID, "cause", c.EndedWork.Cause, "ended", c.EndedWork.Generation)
	}
	if m.deps.TaskConfirmed != nil {
		m.deps.TaskConfirmed(m.current())
	}
	m.takeAnswer(request, TakeAnswer{Outcome: TakeOutcomeAccepted, Text: text})
	return nil
}

// takeable decides whether the pending task, which no take has been accepted for, may be taken
// now: the name of the hold that stands, a drop the record made here, or neither. Both a take
// (takePending) and the hold's end (offer) ask it, so a value is written again exactly
// where a take would be accepted. owed says the decision has already asked the record whether it
// owes the task and was told it does (queue's dropUnowed), so the three drops are not asked again.
//
// The claim's own holds come first (claimHold). Then the three drops, which retire the task and
// delete its value (dropUnowed): an ask of an update round that an older daemon queued as a task,
// whichever round it names; the daemon's own delivery of a relaunch's record (Delivery.Relaunch,
// queueRelaunch) whose record no longer tells, since its text is that record's sentence and
// nothing else; and a task whose issue has left the phase it was queued for. Then, for a task that
// carries news of the approved design, that news rendered again from the record, with a task
// queued for its news alone dropped where nothing of it stands now (currentNews), whose drop
// deletes its value too. Then the claim's hold of the session it records (holdRecorded): a claim
// that does not hold it, or whose store does not answer, has its task wait. Then a root
// architect's task of a run, held while its root
// has no architect to hear it and narrowed to what it still names once the root hears
// (currentRootTask), and retired when that leaves it naming nothing; a resume task (Delivery.Resume)
// is written from the record there, or, on a daemon that wires no answer to RootHears, on its own,
// since the text it was queued with holds no resume. Last, for a task that adopts
// the working copy the issue's roles share, another role of the issue in a turn, or holding an
// accepted take whose turn has not ended (issueInTurn), and then a merge forward on the pull
// request of the task the claim's agent holds, owed to a role and not landed (mergeForwardOwed),
// which refuses the take in-turn whatever role takes, the asked role's own included: the merge is
// a role message and no take, so between two of its runs, or before its first run starts, no role
// of the issue is in a turn, and an adoption then would leave an empty commit on the merge in
// progress. A task that must still start the working
// copy at its issue's branch (Delivery.StartAt) is held by the same holds of the adoption
// (takeAdoptionHold), whatever adopts answers, as sendPending holds its send: the start moves that
// one working copy too. A take that neither adopts nor owes a start never reads the merge forward.
// A read of it that fails decides nothing, and the take is undecided (undecided). Once no hold
// stands, a phase worker's task has its working copy line written again from the repository its
// process works (currentWorkingCopy), so a take is answered naming the workspace of the process
// that takes it; an answer that fails leaves the take undecided too.
//
// This daemon queues no ask of an update round as a task: it publishes the ask to the role's
// Envoy topic (record.UpdateAsk). A task under an `update:` delivery id (updateTaskPrefix) is one
// an older daemon queued, and a claim restored from the store can hold one. Such a task is
// dropped here and never taken, the round the claim is in now included: its text is the older
// daemon's, and that text can tell the worker that the daemon reads the end of the turn as its
// answer. This daemon reads no end of a turn as an answer: only the worker's ready_for_update
// call answers a round, and a role that read that text before the deploy gets the round's Envoy
// ask as well. A claim that has answered its open round reaches no drop here (answeredOpenRound,
// claimHold): the task waits for the round's end, which drops an ask of that round
// (dropUpdateTask), and the next take after the end drops an ask of any other round here.
//
// A relaunch's record that no longer tells leaves its delivery nothing to say. The claim holds
// one in that state when its session is abandoned before the delivery is taken (forgetStored),
// and a take of it would tell the fresh agent the old session's record in the text it was queued
// with.
//
// A drop that leaves the claim holding nothing while its record of the last let-go still tells of
// running work gives it the daemon's own delivery of that record (queueRelaunch): the ready
// queues that delivery only for a claim that holds nothing then (finishReady), so a held task
// dropped at a take or a hold's end would otherwise leave the sentence waiting for whatever task
// comes next.
func (m *Machine) takeable(ctx context.Context, owed bool) (hold string, dropped bool, err error) {
	if hold := m.claimHold(); hold != "" {
		return hold, false, nil
	}
	p := m.claim.Pending
	if m.deps.DeliveryWaits != nil && m.deps.DeliveryWaits(m.claim) != nil {
		return HoldDeliveryWaits, false, nil
	}
	if holds, err := m.reviewHeadHolds(ctx); err != nil {
		m.log.Warn("supervise: the record did not answer which head the reviewer's task is for; the task waits",
			"task", p.Number, "delivery", p.ID, "error", err)
		return HoldReviewHead, false, nil
	} else if !holds {
		return HoldReviewHead, false, nil
	}
	if !owed {
		drop, err := m.pendingDrop(ctx, *p)
		if drop == lookReadFailed {
			m.log.Warn("supervise: the record did not answer whether the production check look still holds; the task waits",
				"task", p.Number, "delivery", p.ID, "error", err)
			return HoldLook, false, nil
		}
		if err != nil {
			return "", false, err
		}
		if drop != keepsTask {
			if err := m.dropUnowedTake(ctx, p, drop); err != nil {
				return "", true, err
			}
			return "", true, m.queueRelaunch(ctx)
		}
	}
	// A task that carries news of the approved design is rendered again from the record here,
	// where the take is decided, and one queued for its news alone that has nothing left to say is
	// dropped (currentNews): what the accepted take's text carries is what the record owes now, and
	// that is the copy the accept writes (Delivery.Carried).
	current, err := m.currentTaskText(ctx)
	if err != nil {
		return "", false, err
	}
	says, err := m.currentTakeNews(ctx, current)
	if err != nil {
		return "", false, err
	}
	if !says {
		return "", true, m.queueRelaunch(ctx)
	}
	p = m.claim.Pending
	// Nothing is taken by a process under a session its claim does not hold (holdRecorded). A claim
	// whose stop was refused at boot keeps its live process; giving it a task could put that
	// process to work under another claim's session, or one no claim holds.
	// The task waits, untaken and charged nothing. An offer asks again at the end of a hold or at
	// a sweep, so after an operator settles the name the value is written again. A store that does
	// not answer lets nothing
	// be taken either. For a claim holding its session this asks the store once per session
	// (Machine.heldNames).
	if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
		var refusal claim.Refusal
		switch {
		case !errors.As(err, &refusal):
			m.log.Warn("supervise: the store did not answer whether this claim holds its session; the task waits", "task", p.Number, "delivery", p.ID, "error", err)
		case m.unheldDelivery != p.ID:
			m.unheldDelivery = p.ID
			m.log.Error("supervise: this claim records a session it does not hold, so no task is taken by its process; the task waits until the claim holds it: an operator gives the claim a new session, or records it as the rightful holder of a name held for none",
				"task", p.Number, "delivery", p.ID, "session", m.claim.Session, "error", err)
		}
		return HoldSessionNotHeld, false, nil
	}
	asksRoot := m.asksRoot(*p)
	if asksRoot {
		hears, err := m.rootHears(ctx, *p)
		if err != nil {
			return "", false, err
		}
		if !hears {
			m.log.Info("supervise: the root of this task's tree has no architect to hear it; the task stays pending",
				"task", p.Number, "issue", m.claim.Issue, "run", p.Generation)
			return HoldRootHears, false, nil
		}
	}
	if asksRoot || len(p.Resume) > 0 {
		// Resume text is rendered from the record at each take, even where the daemon wires
		// no RootHears answer. The queued text holds no resume (Delivery.Resume).
		taken, err := m.currentRootTask(ctx)
		if err != nil {
			return "", !taken, err
		}
		if !taken {
			return "", true, m.queueRelaunch(ctx)
		}
	}
	if other, inTurn := m.adoptionWaits(); inTurn {
		m.log.Info("supervise: a claim of this issue is in a turn; the phase task waits rather than adopt the working copy they share",
			"task", p.Number, "issue", m.claim.Issue, "inTurn", other)
		return HoldIssueInTurn, false, nil
	}
	// A task that must still start the working copy at its issue's branch (Delivery.StartAt) is
	// held the same way, whatever adopts answers, as sendPending holds its send: the start moves
	// that one working copy too, and the branch moved whether or not this daemon mints the role's
	// identity.
	if m.adopts(*p) || p.StartAt.owed() {
		hold, err := m.takeAdoptionHold(ctx, p)
		if err != nil || hold != "" {
			return hold, false, err
		}
	}
	if err := m.currentWorkingCopy(ctx); err != nil {
		return "", false, err
	}
	return "", false, nil
}

// takeAdoptionHold checks the activity report and the worker's own turn before
// the take can adopt the working copy or start it at the issue's branch. Only a
// live connection can answer the extra turn probe; an HTTP take can reach a
// claim while its shim is reconnecting.
func (m *Machine) takeAdoptionHold(ctx context.Context, p *Delivery) (string, error) {
	asked, merging, err := m.mergeForwardOwed(ctx)
	if err != nil {
		return "", err
	}
	if merging {
		m.log.Info("supervise: a merge forward on the pull request of the task the claim's agent holds is owed and has not landed; the phase task waits rather than adopt the working copy the merge writes",
			"task", p.Number, "issue", m.claim.Issue, "asked", asked)
		return HoldInTurn, nil
	}
	activity, err := m.issueBackgroundWork(ctx)
	if err != nil {
		return "", err
	}
	if activity.Holder != "" {
		return HoldAdoptionBackground, m.noteAdoptionBackgroundHold(ctx, *p, activity)
	}
	m.adoptionBackgroundHold = adoptionBackgroundHold{}
	m.disarm(TimerAdoptionRetry)
	if conn, ok := m.deps.Conns.Conn(m.claim.Token); ok {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			m.log.Info("supervise: the agent is in a turn the daemon has not seen start; its phase task waits for that turn's end rather than adopt the working copy under it",
				"task", p.Number, "delivery", p.ID)
			m.claim.State, m.askFirst, m.admittedByAnswer = StateWorking, false, true
			return HoldInTurn, m.startOfTurn(ctx)
		}
	}
	if m.adoptionHeldByTurn(p.ID) {
		return HoldIssueInTurn, nil
	}
	return "", nil
}

// dropUnowed is the queue and parked launch's drop check. They ask the same
// record fences as takeable, even while a claim hold prevents taking.
func (m *Machine) dropUnowed(ctx context.Context) (bool, error) {
	p := m.claim.Pending
	if p == nil {
		return false, nil
	}
	drop, err := m.pendingDrop(ctx, *p)
	if err != nil || drop == keepsTask {
		return false, err
	}
	return true, m.dropUnowedTake(ctx, p, drop)
}

func (m *Machine) dropUnowedTake(ctx context.Context, p *Delivery, drop taskDrop) error {
	switch drop {
	case dropUpdateAsk:
		round, _ := updateRoundOf(p.ID)
		m.log.Info("supervise: this task is an ask an older daemon queued for an update round; it is dropped and never taken",
			"task", p.Number, "delivery", p.ID, "asked", round, "round", m.claim.UpdateRound, "left", m.claim.UpdateLeftRound)
	case dropSpentRelaunch:
		m.log.Info("supervise: the daemon's own delivery of a relaunch's record has nothing to say, since that record no longer tells; it is dropped rather than taken",
			"task", p.Number, "delivery", p.ID, "cause", m.claim.EndedWork.Cause, "ended", m.claim.EndedWork.Generation,
			"toldBy", m.claim.EndedWork.ToldBy)
	case dropLookEnded:
		m.log.Info("supervise: the production check look this task was queued for no longer holds; it is dropped rather than taken",
			"task", p.Number, "delivery", p.ID, "issue", m.claim.Issue, "look", p.CheckLook.Look)
	case dropRetroWakeTaken:
		m.log.Info("supervise: the tree takes this retro's wake no more; it is dropped rather than taken",
			"task", p.Number, "delivery", p.ID, "issue", m.claim.Issue)
	case dropRetroTaskLeft:
		m.log.Info("supervise: this task's retro is no longer open; it is dropped rather than taken",
			"task", p.Number, "delivery", p.ID, "issue", m.claim.Issue, "run", p.RetroRun)
	case dropPhaseLeft:
		m.log.Info("supervise: the issue has left the phase this task was queued for; it is dropped rather than taken",
			"task", p.Number, "delivery", p.ID, "issue", m.claim.Issue, "queuedFor", p.Phase)
	}
	return m.dropTakePending(ctx, valueDeletedDropped)
}

// claimHold is the hold the claim's own state puts on a take of its pending task, "" for none:
// the project's pause holding the claim, the claim not ready or idle, a suspension held over it, a
// launch the wake pacing holds over its process, an update round it has answered, a plugin stale
// enough that its every `legion` call is refused, and the wait a provider error armed for this
// task. It reads the claim and its memory alone, so it is asked again after an adoption that ran
// with the lock let go (adopted).
//
// Five of them hold the task instead of dropping it, each for a reason of its own: while the
// project is paused no task is taken by any role but the controller. The task stays pending, and
// the resume event writes its value again once the pause is over (resumePause,
// offer); a worker that answered its round is about to lose its process, and so is one
// whose launch waits its turn, and a task started there would be retired as served at a turn it
// never finished; a stale plugin's every call is refused, so a task taken there buys a model turn
// nothing can come of and puts the claim in a turn, which postpones the relaunch it is waiting
// for; and the provider-error wait is the task's own ladder (providererror.go).
func (m *Machine) claimHold() string {
	if _, holds := m.pauseHolds(); holds {
		return HoldProjectPaused
	}
	return m.stateHold()
}

// deathTookBackPending reports whether a death's own take-back returned the pending numbered
// task and neither letGo nor a running verdict has ended that death yet.
func (m *Machine) deathTookBackPending() bool {
	p := m.claim.Pending
	return p != nil && p.Number != 0 && m.claim.EndedWork.TookBack == p.ID
}

// stateHold is claimHold beneath the project's pause: the hold the claim's own state and memory put
// on a take of its task, whether or not the project is paused. The turn-start wait reads it where
// work waits behind a take a report put back (secondWaitNow): the pause holds the take, and the
// pause's own stop can be that work.
func (m *Machine) stateHold() string {
	switch m.claim.State {
	case StateReady, StateIdle:
	case StateWorking:
		return HoldInTurn
	default:
		return HoldNotReady
	}
	switch {
	case m.held != nil:
		return HoldSuspension
	case m.launchWaits():
		return HoldLaunchWaits
	case m.processGone || m.claim.DeathCharged || m.deathTookBackPending():
		return HoldProcessGone
	case m.claim.answeredOpenRound():
		return HoldUpdateRound
	case m.staleRefusesClaim():
		return HoldStalePlugin
	case m.claim.Pending != nil && m.waitsForProviderError(m.claim.Pending.ID):
		return HoldProviderError
	}
	return ""
}

// prepareWorkingCopy makes, with the machine's lock let go, what a take does to the working copy
// every role of the issue shares before it is answered, in startSend's order. A task that still
// owes its start at the issue's branch (Delivery.StartAt) reads the issue's mark of the
// generation's start first (branchStarted), and starts the working copy at the branch only where
// the mark does not stand (startAtBranch): where it stands, another task of the generation started
// the working copy, and a worker may have worked in it since. A task whose start ran, at this take
// or an earlier one (StartAt.Started), writes the mark next (markBranchStarted), so the mark
// stands before the take's turn can begin. Then a task that adopts the working copy adopts it
// (adoptTake), since the start puts a new working copy on the branch, which the adoption then
// gives the role's identity.
//
// The first failure ends the step and is its error: a start or a read of the mark that failed
// writes no mark and adopts nothing, and a write of the mark that failed adopts nothing. What the
// start answered is returned whatever followed it, nil for a take that started nothing, since the
// working copy moved (keepTakeStarted).
func (m *Machine) prepareWorkingCopy(ctx context.Context, a adoption) (*runtime.StartedAt, error) {
	var started *runtime.StartedAt
	if a.d.StartAt.owed() {
		marked, err := m.branchStarted(ctx, a.holder, a.d)
		if err != nil {
			return nil, err
		}
		if !marked {
			answer, err := m.startAtBranch(ctx, a.token, a.loc, &a.d)
			if err != nil {
				return nil, err
			}
			started = &answer
		}
	}
	if started != nil || a.d.StartAt.Started != nil {
		if err := m.markBranchStarted(ctx, a.holder, a.d); err != nil {
			return started, err
		}
	}
	if !a.adopts {
		return started, nil
	}
	return started, m.adoptTake(ctx, a)
}

// adoptTake uses the claim identity captured before releasing the machine lock.
func (m *Machine) adoptTake(ctx context.Context, a adoption) error {
	if a.loc == nil {
		return fmt.Errorf("adopt the working copy of %s: the claim has no locator", a.token)
	}
	id, err := m.deps.Identity(ctx, a.role, a.issue)
	if err != nil {
		return fmt.Errorf("%w: the git identity of %s: %w", runtime.ErrIdentityUnavailable, a.token, err)
	}
	started := m.deps.Clock.Now()
	if err := m.deps.Runtime.AdoptWorkingCopy(ctx, *a.loc, id, a.d.Branch); err != nil {
		return err
	}
	m.log.Info("supervise: the working copy was adopted for the phase task",
		"task", a.d.Number, "delivery", a.d.ID, "phase", string(a.d.Phase), "branch", a.d.Branch, "identity", id.Name,
		"took", m.deps.Clock.Now().Sub(started))
	return nil
}

// currentTakeNews renders the text for a take without changing its delivery ID.
func (m *Machine) currentTakeNews(ctx context.Context, d Delivery) (bool, error) {
	p := m.claim.Pending
	if m.deps.DesignNews == nil || len(d.News) == 0 || len(d.Resume) > 0 {
		if d.NewsOnly && d.Task == "" {
			return false, m.dropTakePending(ctx, valueDeletedDropped)
		}
		if d.Task != p.Task || !bytes.Equal(d.News, p.News) {
			return true, m.rewritePending(ctx, p.ID, d.Task, p.Kept, d.News)
		}
		return true, nil
	}
	task, news, err := m.deps.DesignNews(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read what the news task held for %s says now: %w", m.claim.Token, err)
	}
	if task == "" {
		m.log.Info("supervise: this task was queued for news of the approved design and none of it stands now; it is dropped rather than taken",
			"task", p.Number, "delivery", p.ID, "issue", m.claim.Issue)
		return false, m.dropTakePending(ctx, valueDeletedDropped)
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return true, nil
	}
	if err := m.rewritePending(ctx, p.ID, task, p.Kept, news); err != nil {
		return false, err
	}
	m.log.Info("supervise: the news this task carries was read again from the record; the task is taken as it reads now",
		"task", p.Number, "delivery", p.ID, "issue", m.claim.Issue)
	return true, nil
}

func (m *Machine) adoptionWaits() (claim.Token, bool) {
	if !m.adopts(*m.claim.Pending) {
		return "", false
	}
	return m.issueInTurn()
}

func (m *Machine) mergeForwardOwed(ctx context.Context) (claim.Role, bool, error) {
	if m.deps.MergeForwardOwed == nil || m.claim.Issue == "" {
		return "", false, nil
	}
	return m.deps.MergeForwardOwed(ctx, m.claim)
}

// replaceableTake is the take-row counterpart of replaceable. A take in flight
// cannot be replaced, even if it was of the daemon's own relaunch notice.
func (m *Machine) replaceableTake(p *Delivery) bool {
	return p.Number != 0 && !p.taken() && (m.waitsForProviderError(p.ID) || p.Relaunch())
}

// resetTakeBuild discards the previous row's transient state when the store
// refuses a write. The RPC currently being answered still owns m.taking.
func (m *Machine) resetTakeBuild() {
	m.cancelProtectedAsk()
	m.rewrite, m.valueUnwritten, m.valueWrittenAt, m.valueUndeleted = valueRewrite{}, false, time.Time{}, valueDelete{}
	m.seenFromStore, m.unseenListed = false, false
	m.firstFor, m.secondFor, m.awaitsAct = firstWait{}, time.Time{}, false
	m.finishOwed, m.restoredTake, m.restoredHandoff = false, false, false
	m.admittedByAnswer, m.connSeen, m.closedAt, m.helloAsked, m.turnUnseen = false, viewWhole, time.Time{}, false, false
	m.turns, m.turnsTask = turnCount{}, 0
	m.askTurn, m.askedAt, m.askTrigger = false, time.Time{}, ""
	m.heldStop, m.heldStopBy, m.heldReplacement = false, "", nil
	m.handoff, m.reportedAhead, m.ladderOwed = nil, aheadReport{}, nil
	m.staleForEnd = false
}
