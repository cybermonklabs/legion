package supervise

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// CheckLook names one look of one production check: the look's number and the check instance the
// look belongs to (record.ProductionCheck.OpenedAt, its id), as the start row that opens the look
// carries them (record.SuperviseRequest.CheckLook and CheckOpenedAt). The two travel together
// because each merge's check counts its own looks from one,
// so a look number alone names no look. It is comparable, so the one rule that picks what a claim
// is serving reads it as it reads the run and the entry (serving). The zero value is a task,
// or a claim, that is no look's: every phase task, an operator's own, a resume.
type CheckLook struct {
	Look     int
	OpenedAt time.Time
}

// same says whether l and other name the same look of the same check instance, comparing OpenedAt
// by instant rather than by struct equality.
func (l CheckLook) same(other CheckLook) bool {
	return l.Look == other.Look && l.OpenedAt.Equal(other.OpenedAt)
}

// newerThan says whether l is a newer look than other: a later check instance (OpenedAt), or a
// higher look number on the same check instance. Any positive look is newer than the zero value.
func (l CheckLook) newerThan(other CheckLook) bool {
	if l.Look <= 0 {
		return false
	}
	if other.Look <= 0 {
		return true
	}
	if !l.OpenedAt.Equal(other.OpenedAt) {
		return l.OpenedAt.After(other.OpenedAt)
	}
	return l.Look > other.Look
}

// RetroRun names the retro Legion runs as a task of no phase, after an issue's close or beside its
// merge, by the run it is of (the issue's generation, record.SuperviseRequest.RetroRun): the one
// number the start row that delivers the retro's task carries. A claim serves it as it serves a
// production check's look (Claim.ServingRetro, beside ServingCheck), so a completion from the
// claim that names no check (api/handoff.go, checkOpenedAt) is the retro's report and not a phase
// completion, but for one that carries no rating once the record holds that retro's own report,
// which is no report of that retro. The zero value is a task, or a claim, of no such retro: every
// phase task, a look's, an operator's own, a resume. It is comparable, so the one rule that picks
// what a claim is serving reads it as it reads the run, the entry and the look (serving).
// Machine.queue copies it from the request onto the delivery, and the retire of a confirmed
// delivery leaves it on the claim (Claim.ServingRetroRun), as it leaves the look.
type RetroRun uint64

// retroWakeTaskPrefix starts the delivery id of the task of a retro's wake of a tree root's
// architect (record.SuperviseRequest.RetroWake): the wake a finding of a retro after a close brings
// that architect back for. The task names no phase, no run, no entry, no look and no retro run, so
// the id is the one record of what it is, as the relaunch's prefix is (relaunchTaskPrefix), and the
// delivery keeps that id for as long as it waits. Two readers ask it: the send, which drops the task
// once its tree takes such a wake no more (sendPending, Deps.RetroWakeHolds), and the workflow's end
// of a tree's last retro after a close, which leaves an architect holding one to its idle release
// rather than suspend it (Delivery.RetroWake).
const retroWakeTaskPrefix = "retro-wake:"

// RetroWakeTaskID is the delivery id of the task of a retro's wake whose start row minted id: the
// outbox's start of the wake names it so, in place of the row's own id.
func RetroWakeTaskID(id string) string { return retroWakeTaskPrefix + id }

// retroWakeTask is whether delivery id is the task of a retro's wake (RetroWakeTaskID).
func retroWakeTask(id string) bool { return strings.HasPrefix(id, retroWakeTaskPrefix) }

// RetroWake is whether d is the task of a retro's wake of a tree root's architect
// (RetroWakeTaskID).
func (d Delivery) RetroWake() bool { return retroWakeTask(d.ID) }

// WorkRevision orders assignments and real work invalidations for one claim. Zero is unknown.
type WorkRevision uint64

// WorkAdvance is an explicit sequence of work invalidations to write with a claim decision.
// Base is the revision before the first operation; IDs are in decision order.
type WorkAdvance struct {
	Base WorkRevision
	IDs  []string
}

// PhaseCompletion is a phase assignment settled by one registered session.
type PhaseCompletion struct {
	Session    string
	Generation uint64
	Phase      phase.Phase
	PlanTask   string
	Entry      int64
	Revision   WorkRevision
}

// Matches reports whether this record proves that session completed this exact assignment.
// A plan task can visit several steps in one phase, so an unnumbered step cannot distinguish them.
func (p PhaseCompletion) Matches(session string, generation uint64, current phase.Phase, task string, entry int64, revision WorkRevision) bool {
	return session != "" && generation != 0 && current != "" && revision != 0 && p.Revision == revision &&
		(current != phase.Step || entry > 0) &&
		p.Session == session && p.Generation == generation && p.Phase == current && p.PlanTask == task && p.Entry == entry
}

// Delivery is a claim's pending task: at most one per claim, persisted, and sent only when the
// claim is ready or idle and its connection is registered.
//
// QueuedAt is when the task was handed to the claim; DeliveredAt is the latest acknowledgement of
// its prompt (MarkedBy is the request id that prompt went out under), and with it the daemon's answer to
// whether the agent may have read this task; ConfirmedAt is the turn that send started. An
// acknowledgement is not a delivery — Oh My Pi acknowledges before it starts a turn, and can
// accept a prompt that starts none — so only ConfirmedAt says the task arrived. A confirmed delivery stays until the turn it confirmed ends,
// because a refusal that arrives after the acknowledgement takes the confirmation back.
//
// DeliveredAt carries that second meaning because a refusal of that prompt clears it: an agent
// that refused it, in a turn of its own or with no turn at all, never read the task. A task
// acknowledged and waiting for a turn keeps the mark — the turn may be this task's, starting late
// — and so does one the wait for its turn re-queued. It is what a worker's read of its task is
// judged by wherever the claim has a run behind it; a claim that has served no run at all is
// working the one task it holds whether or not that mark is set (Claim.ServingRun).
//
// The id is the daemon's and travels on the prompt frame. It names the task entry, and the
// delivery keeps it across every send, take-back and rewrite of its text, so one task is never two
// prompts the agent could run twice: a shim that holds the id answers a send of it from its record
// without a second turn (shimwire's Dedupe), and forgets it once Oh My Pi's answer leaves the task
// still to do — a refusal, an answer or a result that ran no turn, a turn that ended in an error —
// so the send that follows reaches Oh My Pi as a real prompt.
//
// Phase is the issue phase the task was queued for, which is what says whether the task is still
// the work to do: it is carried here, persisted, because the task text is the workflow's to write.
// A delivery of no phase — an operator's own, an architect's — is never dropped for the phase its
// issue reaches, and a suspension does not take it either: it waits the suspension out and goes on
// the resume (settle).
type Delivery struct {
	ID   string
	Task string
	// Branch names the task's working copy. Empty means the issue's own working copy.
	Branch string
	// WaitID identifies the declaration whose time produced this task.
	WaitID string
	// Generation is the issue generation this task belongs to, from the start row that queued it.
	// A start delivers to whatever process the claim already has — a live worker is not
	// relaunched — so the pane's own environment names the run it was launched for, which may be
	// an earlier one. The work a worker reports is the task it was given, and this is that task's
	// run. Zero for a task of no run, such as an operator's own; a root architect's start carries
	// its root's generation, as a phase worker's start carries its issue's.
	Generation uint64
	// Entry is the phase entry this task is of, from the start row that queued it: the number the
	// transition raised on the role's phases row when that entry handed this role work, which
	// stands on the row beside the task itself. It is what tells one phase entry from the next
	// within a run, so a turn that outlived its phase cannot complete the phase's next entry
	// (intake.EntryFence). Zero for a task of no entry, including a level-entry resume; its start
	// row uses the existing entry as a fence. The promotion's resume of a mid-phase worker carries
	// the entry it raised (workflow.Engine.StartPromotedWorker).
	Entry int64
	// Role is the role of the step this task is of where that is a role other than the claim's own
	// (Claim.Role), from the request that queued it (RequestDeliver.Role), and "" for a task of the
	// claim's own role or of no step's role, which is every task of a claim that works one role.
	// Entry is numbered among that role's entries alone, so what the task's queue and retirement
	// write of the entry goes to that role's record (Claim.RoleEntries), and the claim's own
	// GivenEntry, ServedEntry and Handshake are weighed against the entries of a task of "" alone
	// (retirePending, supersedes, EntryHandshake). The store keeps it in
	// pending_task_deliveries.role.
	Role claim.Role
	// PhaseAssignment marks a phase task eligible to record completion. Its entry is separate
	// because a level resume's delivery carries Entry zero for the entry handshake.
	PhaseAssignment      bool
	PhaseAssignmentEntry int64
	// PhaseAssignmentRevision binds an eligible task to the claim's work revision.
	PhaseAssignmentRevision WorkRevision
	// CheckLook is the look and check instance this task gives the worker. ServingCheck reads it
	// for the owed route (api/owed.go) and for what the claim is left serving when the task
	// retires (retirePending); no report reads it, since a report's look id names its look. The
	// look fence (lookHolds) holds the task to this look. Phase tasks, operator tasks and resumes
	// carry zero.
	CheckLook CheckLook
	// LookID is the secret look id that a look's task gives the checking role, from the start
	// row that queued it (RequestDeliver.LookID, record.SuperviseRequest.LookID): the look id
	// the check recorded for that look (record.ProductionCheck.LookID). A look's task holds only
	// while it is the current look id of its look, so a task that carries none, which an older
	// daemon queued, never holds. Every other task carries none.
	LookID string
	// RetroRun is the run of the retro of no phase, after the close or beside the merge, this task
	// is of, from the start row that queued it (record.SuperviseRequest.RetroRun). It says a turn's
	// completion that names no check is that retro's report, but for one that carries no rating
	// once the record holds that retro's own report: the API routes on the run the claim's worker
	// took (Claim.ServingRetro). The zero value is a task of no retro: every phase task, a look's,
	// an operator's own, a resume.
	RetroRun RetroRun
	// PlanTask is the id of the plan task whose step this task starts, or whose retro beside the
	// merge it is, from the start row that queued it (RequestDeliver.PlanTask,
	// record.SuperviseRequest.PlanTask). The send-time read of a held task's text reads its own task
	// by it (Deps.TaskText), so no word of the task's text is read for which task it is, and a
	// phase worker's untaken task gives way to the start of a step of another plan task of its run
	// by it (SupersededByPlanTask). A task of a run with no plan rows, a retro after a close, an
	// operator's own, the daemon's own and one an earlier release queued carry none.
	PlanTask    string
	Phase       phase.Phase
	QueuedAt    time.Time
	DeliveredAt time.Time
	// MarkedBy is the request id of the send whose acknowledgement set DeliveredAt, the read mark
	// (runtime.Conn.Prompt), or the delivery id itself where that send's request is not known: a row
	// an earlier release wrote, or a connection that answered no request. Every prompt of the task
	// carries the task's one delivery id, so only the request tells the marking send from another:
	// a late refusal naming another send's request says nothing about the mark (answersAnotherSend),
	// and a build from the store reads the marking request back as the send whose acknowledgement
	// the machine took last (Machine.prompts), so a refused claim write that builds the machine again
	// forgets nothing of it. Only markRead and clearReadMark write it, each together with
	// DeliveredAt.
	MarkedBy    string
	ConfirmedAt time.Time
	// Interrupted says a turn of the task was running when the process the claim recorded was let
	// go (interrupted) — a death, a displacement, a repoint, a stall, a stale plugin, a held
	// suspension's stop — so the task is sent behind the sentence that says so from then on: the
	// claim's untold record of that let-go while it tells, and interruptedTask after (message). The
	// task text stays as the workflow wrote it.
	Interrupted bool
	// Prompted says the daemon has put a prompt of this task to the agent, whatever came of it —
	// a refusal, a busy answer, an acknowledgement, a turn. It is set when the send goes out
	// (startSend) and by any outcome of such a send (markRead, clearReadMark), never cleared while
	// the task lives, and persisted, because it is what tells a task nobody has read from one the
	// daemon has not sent at all: a claim that has served no run is working the task it holds
	// unless a prompt of that task has already come to nothing (Claim.ServingRun). Since it is set
	// before the send adopts the working copy and mints the role's identity, a send that failed at
	// either sets it with no prompt sent, so it is not what says a prompt reached the agent: for
	// news of the approved design, the copy an acknowledged prompt carried says that
	// (Delivery.Carried, unsentNews).
	Prompted bool
	// OutOfMemory says the end that cut a turn of this task off was its pod running out of memory
	// (runtime.Observation.OutOfMemory), so the task is sent behind outOfMemoryTask as well as
	// behind the sentence of its interruption from then on (message). The task text stays as the
	// workflow wrote it.
	OutOfMemory bool
	// SendFailures, LastSendFailureAt and LastSendError are the diagnosis record of this task's
	// sends that came to nothing without reaching a turn: those that came back from their own send
	// goroutine (table.go's refused), and the prompts Oh My Pi acknowledged and then answered a
	// failure with no turn of its own (promptAnswered). They are how many of them failed, when the
	// last one failed by the machine's clock, and the error it failed with: a record of what
	// happened, not a budget. The budget is the claim's (Claim.Budgets.PromptFailures and
	// PromptRetires), which only a prompt the agent acknowledged and never answered spends; none
	// of the failures counted here is charged. A send lost to the transport and every answered
	// failure wait for the next hello, sweep, turn end or ready — for ever, by design — so a claim
	// can sit for days with its budget untouched, and this record is what names why.
	// All three are written together on every such failure, and cleared together where the
	// budgets are cleared (confirmCarrying), so a task that got through carries zeroes.
	// LastSendError is the far side's text as the daemon keeps any far side's error text
	// (storetext.FarSideError), set so in memory as well as in the store, and the whole text is in
	// the log.
	SendFailures      int
	LastSendFailureAt time.Time
	LastSendError     string
	// Kept is what the task names of the decisions a person made while nobody in the root's tree
	// could hear them, as the row that queued the task recorded them (record.KeptDecisions, encoded
	// JSON). It is opaque here — this package knows nothing of the record — and is carried and
	// persisted with the delivery because the delivery is what holds those rows: the store's write
	// of this delivery marks each held by this claim and delivery id, the write that records
	// ConfirmedAt tells them, and the write that retires it leaves them kept for whichever tree
	// owes them. It is rewritten, with the task text, by the send-time narrowing of what the task
	// still names of this claim's tree (Deps.RootTask). Empty for a task that names none.
	Kept []byte
	// Resume marks the task as the resume task of a root a person answered, and is what its text is
	// rendered from at every send (Deps.RootTask, the daemon's rootTask): the wait the start
	// answers (record.SuperviseRequest.Awaiting, encoded JSON), opaque here as Kept is. The resume
	// text is not written when the task is queued, because a person can review the document again
	// before any send of it, and the issue's own record no longer holds that wait once the root has
	// resumed, so the delivery carries it, and every rewrite of the delivery keeps it. Until the
	// first send writes that text, the task's text is only the news its start carries, whose own
	// text (News) is empty, or empty where the start carries no news. Resume is empty for every
	// other task, and for a held task a daemon of an earlier release queued, which is sent as the
	// text it holds.
	Resume []byte
	// News is what the task carries of news of the approved design (record.DeliveryNews, encoded
	// JSON): the start's own text, each item it tells and each opening it carries. It is opaque here
	// as Kept is, and carried and persisted with the delivery. It is rewritten, with the task text,
	// at every send, by the one render that writes both (Deps.DesignNews, and Deps.RootTask where a
	// root architect's task is narrowed, and at every send of a resume task, whose text RootTask
	// writes from the record with this news rendered after it), so the news a delivery holds is
	// exactly what its text names: no writer keeps one beside a text it did not render with it. No
	// sentence the machine adds to a prompt is written into it: those are composed at each send
	// from the claim (message), after the render, so no render drops them. Empty for a task that
	// carries none, which no send asks about.
	News []byte
	// Carried is the copy of News that the prompt whose turn this delivery's confirmation takes
	// carried, and, while the delivery is confirmed, its credit: what its audiences are read as
	// having taken from it (the claim store's design_news_told_in), held by this delivery's row and
	// by nothing else, so the write that takes the confirmation back, or the retirement, ends exactly
	// that credit, whatever has been credited since. News is rendered again at each send, so a later
	// prompt can carry more than the earlier one whose turn starts — the late turn of a prompt whose
	// wait ran out while a resend was answered busy, or, after a restart, the turn of a prompt an
	// earlier daemon sent — and that turn's confirmation must credit only what its own prompt said
	// (turnAnswers).
	//
	// It is written where Oh My Pi acknowledges a prompt of the task (acked): the send's adoption of
	// the working copy and its identity mint went through, and the prompt reached the agent. A
	// send whose adoption or mint failed, or that Oh My Pi refused, writes nothing, so a task no
	// acknowledged prompt carried holds none, and the question a restart left never takes a turn of
	// the agent's own for it (unsentNews). The confirmation fixes it to the prompt its turn answers.
	// It goes where the confirmation is taken back, or the task is taken back with no prompt of it
	// left outstanding, since no turn of a prompt that carried it can start any more. It stays once
	// the turn's result says the turn ran, which makes the credit final (Ran).
	Carried []byte
	// Ran says the result of the prompt whose turn this delivery's confirmation took said that turn
	// ran with no provider error (promptResulted), which writes it at that result for every task,
	// with news of the approved design or none, as the mark alone, fenced on the delivery's id
	// (Store.MarkDeliveryRan, markDeliveryRan), and every write of the whole delivery writes it
	// beside the rest. So the stored row tells a confirmation that rests on its prompt's result from
	// one that rests on its turn alone, and a machine built again from the store (a daemon start,
	// the read after a refused claim write) still holds that fact where the same fact in memory
	// (Machine.ranTask, memory only) is gone; the outcome of a send such a rebuild forgot is moot for
	// a delivery that holds it (fenceOutcome). For a task with a copy, the agent read what Carried
	// credits, so the credit is final, and the write that records Ran folds it into the told rows
	// (the claim store's settleDesignNews), where it outlives the delivery; on a delivery with no
	// copy that write folds nothing. It is set only on a confirmed delivery, and it goes with the
	// confirmation as it goes with the copy: every write of Carried writes it false (credit), so a
	// confirmation (confirmCarrying) starts with none, and every take-back of one clears it
	// (takeBackConfirmation, takeBackInterrupted), so the result of an earlier confirmation never
	// backs a later one.
	Ran bool
	// ShimRecord is what this delivery's last write knew of the shim's record of its id
	// (Machine.shimCopy, shimRecord), the zero value where it knew of none: the news every prompt
	// of the id written to the claim's process carried, where they all carried the same, so a
	// machine built from the row (a daemon start, the read after a refused claim write) credits a
	// confirmation with that news, or with none where they differed. A prompt goes out only after
	// the write of the News it carries, so a prompt no write of the row saw carried the row's own
	// News.
	ShimRecord ShimRecord
	// NewsOnly says the task was queued for news of the approved design alone
	// (RequestDeliver.NewsOnly, the daemon's news-only start). It names its member's phase and run,
	// so that it is dropped once that step no longer stands (stepStands), but it is no task of
	// that phase: it hands the worker no work of the phase, only the news. So no reader of a
	// claim's pending delivery takes it for the phase's task (StillWorked, HoldsWork), and the start
	// or repair that sends the phase's task still sends it to a claim that holds one. The mark is
	// the delivery's own column (pending_task_deliveries.news_only), written and read beside News,
	// so no writer of the news can drop it.
	NewsOnly bool
	// ProviderErrorRetries is how many times this task has been sent again after a turn of it
	// ended in a provider error, from 0 (promptResulted's providerErrored). It is what the wait
	// before the next send is a function of (promptRetryDelay), so a daemon restarted in the
	// middle of a ladder goes on climbing it rather than starting again at the first step. It is
	// the task's own count, not the claim's: a new task starts at 0.
	ProviderErrorRetries int
	// ProviderErrorNote is the sentence such a task is sent behind, as an Interrupted task is
	// sent behind the sentence of its interruption: what ended the previous turn, and that the
	// daemon is sending the task again. It is built from structured fields alone — the HTTP
	// status the provider answered, else nothing more than "a provider error" — because a
	// refusal's own explanation is itself refused when it is sent back
	// (dispatch://INFRA-956/artifact/cause-evidence-md), so no provider text reaches a prompt.
	// Empty for a task no provider error has taken back.
	ProviderErrorNote string
	// RoundNamed is the typed fact that Task ends with the daemon's two sentences of a reviewer's
	// review round (reviewround.Sentences), from the start that queued it (RequestDeliver.RoundNamed):
	// the start row's own mark (record.SuperviseRequest.RoundNamed), or the round the start
	// executor names on a reviewer's start queued for news alone (the daemon's newsForStart). The
	// send of a task that carries news keeps the two last, after the news (the daemon's
	// renderNews). message reads it: a task of the reviewer without it, which a start row of the
	// release before this one, an operator or a delivery the release before stored can be, is sent
	// with the daemon's sentences naming no commit and no entry at its end.
	RoundNamed bool
	// Agent is the agent of the step the start that queued this task is a run of
	// (RequestDeliver.Agent, record.SuperviseRequest.Agent): the identity a workflow start names its
	// step's worker by (plan.Agent.ID). A running claim that records no agent of its session takes
	// this agent as that session's once the agent has acknowledged the prompt of its task, or its
	// result has reached the machine before that acknowledgement (Claim.SessionAgent, acked,
	// promptResulted), so a send refused before then records nothing, and a task the issue
	// has left is dropped before it. A task of no step's agent — an operator's own, a resume — carries "".
	Agent plan.AgentID
	// StartAt is where this task starts the working copy every role of its issue shares before it
	// is sent: a task of a next change written before the generation's start at the branch ran,
	// whose start row names the issue's branch and the base the branch moved to
	// (RequestDeliver.StartAt). Its send asks the runtime to start the working copy there
	// (Runtime.StartAtBranch) before the adoption and the prompt, under the hold of a task that
	// adopts the working copy or starts it at the issue's branch (sendPending), and keeps what the
	// runtime answered (StartAt.Started), so a later send of the task moves nothing again and still
	// says what moved (message). The issue's mark of the generation's start brackets it
	// (Deps.BranchStarted, Deps.MarkBranchStarted): a send reads the mark before the start and
	// starts nothing where another task of the generation already started the working copy, and
	// writes the mark after the start and before the adoption and the prompt (startSend). The zero
	// value is a task that starts nothing: every other task. It is the delivery's own column
	// (pending_task_deliveries.start_at), so a restart between the queue and the send still starts
	// the working copy first.
	StartAt StartAt
}

// StartAt is a task's start of the working copy at its issue's branch (Delivery.StartAt): the
// branch and its base (runtime.StartAt), what the runtime answered once the start ran (Started,
// nil before it has), and whether the owning architect was told that the shim refused it (Told),
// which a task's start tells once. A Bookmark of "" is no start. Each change of it is a new value
// with a new Started, so a copy of a delivery never shares a change it did not make.
type StartAt struct {
	runtime.StartAt
	Started *runtime.StartedAt `json:"started,omitempty"`
	Told    bool               `json:"told,omitempty"`
}

// Set is whether s names a start at all.
func (s StartAt) Set() bool { return s.Bookmark != "" }

// owed is whether a send of the task must still start the working copy: a start the runtime has
// not answered yet.
func (s StartAt) owed() bool { return s.Set() && s.Started == nil }

// note is what the task is sent behind once its start ran (startedNote), "" before.
func (s StartAt) note() string {
	if s.Started == nil {
		return ""
	}
	return startedNote(s.StartAt, *s.Started)
}

// startedNote is the sentences a task starts with once the runtime started its working copy at
// the branch at names: that the working copy moved, from which commit to which, and, where
// origin's base holds commits the branch does not, that the role merges the base forward first.
// A start that moved nothing and finds the branch level with its base says nothing.
func startedNote(at runtime.StartAt, started runtime.StartedAt) string {
	var sentences []string
	if started.Moved {
		sentences = append(sentences, fmt.Sprintf("Legion moved your working copy from commit %s to %s, the head of %s after the merge.",
			started.From, started.At, at.Bookmark))
	}
	if started.BehindBase {
		sentences = append(sentences, fmt.Sprintf("Branch %s on origin holds commits that %s does not hold.", at.Base, at.Bookmark),
			fmt.Sprintf("Merge %s into %s before you start this task.", at.Base, at.Bookmark))
	}
	if len(sentences) == 0 {
		return ""
	}
	return strings.Join(sentences, " ") + "\n\n"
}

// BranchOf is the GitHub branch this delivery works on, for the issue keyed issue: d.Branch when
// non-empty, or the issue's own branch (claim.IssueBranch) when d is nil or d.Branch is empty.
func (d *Delivery) BranchOf(issue string) string {
	if d != nil && d.Branch != "" {
		return d.Branch
	}
	return claim.IssueBranch(issue)
}

// StillWorked says whether a claim in state will still work this task as the task of generation's
// run in phase p: it is that run's task for that phase, and either not yet confirmed (sent once the
// claim is ready, a task a death took back included) or confirmed in the turn the claim is working.
// A confirmed task on a claim not working is over: the claim's next decision retires it. A task of
// news alone (NewsOnly) names the phase and the run but is no task of the phase, so it is never
// the phase's task a claim still works: a start that retries a failed claim still sends the
// phase's task (the daemon's keepsStartTask), the silence repair still sees a worker that holds
// no phase task (workflow's unpromptedPhaseWorker), and the rest of the readers of this rule read
// it the same way.
func (d Delivery) StillWorked(generation uint64, p phase.Phase, state ClaimState) bool {
	return !d.NewsOnly && d.Generation == generation && d.Phase == p && (d.ConfirmedAt.IsZero() || state == StateWorking)
}

// SupersededBy is whether a task of the run generation at entry takes d's place in a tree root
// architect's hands by the root architect's rule: d is a task of an earlier run, or of the same run
// at a lower entry, and d carries a run and an entry of its own. A task of no run (generation 0),
// an operator's own and the daemon's delivery of a relaunch's record among them, is superseded by
// nothing here, and so is a task of no entry: a wake's task (workflow's wakeRow), which is the
// sentence that says why the pod came back and is no entry's work, and every task a daemon
// delivered before it numbered entries. A newer task is refused behind such a task while it is
// untaken, as behind any untaken task, and it is sent first (queue). Four tasks are the
// exceptions, each replaced by another rule than this one. The two a newer task replaces whatever
// they carry (replaceable): the task a provider error took back while the ladder's wait stands for
// it, and the daemon's own delivery of a relaunch's record while no prompt of it waits on a result.
// A task of news of the approved design alone (NewsOnly), which carries no entry: the task of
// any entry takes its place, for every role (Machine.supersedes, whose first rule that is), since
// the start of an entry carries that same news itself. And a phase worker's task of another plan
// task of the same run at a lower entry, one of no entry among them, whose place the start of an
// entry of the plan task the claim works now takes (SupersededByPlanTask).
//
// It is the one statement of this comparison, and two readers make it: the claim's machine,
// before it puts a newer task in the place of the one the claim holds unconfirmed
// (Machine.supersedes), and the admission sweep, which writes the start of the entry a root
// architect's phases row names unless the claim holds a task that start would not replace
// (workflow.ArchitectStartPending). The sweep never reads a task of news alone as one that holds
// its start back (supervise.HoldsWork, which its reading of a start on its way goes through), so
// the sweep and the machine agree on which held task a start of the root's run at that entry
// replaces, a task of news alone among them.
func (d Delivery) SupersededBy(generation uint64, entry int64) bool {
	if d.Generation == 0 || d.Entry <= 0 {
		return false
	}
	return d.Generation < generation || (d.Generation == generation && d.Entry < entry)
}

// SupersededByPlanTask is whether request, the start of a phase worker's step, takes d's place in
// the claim's hands: both name a phase, both name a plan task and request's is another one, both
// are of one run, and d's entry is below request's, a resume task's entry 0 among them. A version
// that replaces a stopped plan task can leave the issue in d's phase and run, where the step
// fence keeps such a resume (Deps.StepStands), so d is work the claim runs no more. A start of
// the same plan task, of another run or of no higher entry leaves d where it is. It is the one
// statement of this comparison, and two readers make it: the claim's machine, before it queues
// request in d's place (Machine.supersedes, which also asks that request's entry was not given
// and that nothing of d is in the agent's hands), and the daemon's start, before it holds its own
// task back because the claim still works d (internal/daemon's keepsStartTask).
func (d Delivery) SupersededByPlanTask(request RequestDeliver) bool {
	return d.Phase != "" && request.Phase != "" && d.PlanTask != "" && request.PlanTask != "" && d.PlanTask != request.PlanTask &&
		d.Generation != 0 && d.Generation == request.Generation && d.Entry < request.Entry
}

// sentences is which of the claim's three untold records a prompt carries the sentence of: the
// session the claim abandoned (AbandonedSession, abandonedTask), what the last let-go of its
// process ended (EndedWork, relaunchSentence), and the commits a stale working copy's update left
// the edits in (LeftEdits, staleEditsSentence). Delivery.message answers it beside the prompt it
// composes, so what a prompt is marked as telling is what its text holds. The send in flight keeps
// its own (sending.carried), and the copy of the shim's record of the pending task's id keeps
// those every prompt of the id written to the claim's process carried (Machine.shimCopy). A
// turn's confirmation tells only those (confirmCarrying, creditSentences), never what one prompt
// of the claim carried that another the agent may have read did not.
type sentences struct{ abandoned, ended, leftEdits bool }

// without is s with the mark of every sentence drop names taken out.
func (s sentences) without(drop sentences) sentences {
	return sentences{
		abandoned: s.abandoned && !drop.abandoned,
		ended:     s.ended && !drop.ended,
		leftEdits: s.leftEdits && !drop.leftEdits,
	}
}

// shared is the mark of every sentence both s and o carry.
func (s sentences) shared(o sentences) sentences {
	return sentences{
		abandoned: s.abandoned && o.abandoned,
		ended:     s.ended && o.ended,
		leftEdits: s.leftEdits && o.leftEdits,
	}
}

// unmarkCarried takes the mark of each sentence drop names off every prompt this machine still
// answers for: the send in flight (Machine.send) and the prompts of the pending task's id written
// to the claim's process (Machine.shimCopy). Each caller has just written a newer record in place
// of the one such a prompt carried the sentence of, and the newer record's words are ones no
// prompt sent before carried, so only a prompt composed from here on can tell it
// (confirmCarrying), and only where no earlier prompt of the same id went to the same process,
// since the shim answers a later prompt of an id it holds from the record an earlier one started.
func (m *Machine) unmarkCarried(drop sentences) {
	if m.send != nil {
		m.send.carried = m.send.carried.without(drop)
	}
	m.shimCopy.carried = m.shimCopy.carried.without(drop)
}

// message is the prompt a delivery is sent as, and which of the claim's three untold records it
// tells (sentences): its task, behind the sentences the claim's state gives it that say what
// became of the agent's earlier work, and then the provider's, and after it the sentence that says
// where a stale working copy's update left the edits. In order:
//
//   - The first task the agent that replaced an abandoned session is given names that session
//     (abandonedTask), and says that everything of the old session is gone. A record that still
//     tells beside it is one of the fresh session's own processes (forgetStored), and that
//     record's sentence follows the abandoned session's (the next item): the prompt tells both.
//     What the abandoned session's sentence stands in place of is the old session's turn: the
//     note of an interruption (interruptedTask) and the out-of-memory note behind it, which a
//     task taken back from a turn of the old session's process still carries. A turn of the
//     fresh process that was cut off on this task is the fresh process's own, and the record
//     that tells says so (EndedWork.TaskTurn): the let-go that wrote it took the task back from
//     that turn and wrote its interruption anew (recordEnd, interrupted). So the record's
//     sentence says that turn was interrupted, and the out-of-memory note follows it as it does
//     where no session was abandoned.
//   - While the claim's record of what its last let-go ended is untold (EndedWork.Tells), every
//     prompt carries that record's sentence in front of its task (relaunchSentence): the cause,
//     the turn and the background work that let-go cut off, whatever the task. It also says what
//     interruptedTask would say of a task taken back from that turn — it begins with the turn of
//     this task being interrupted where the record says the claim's task was in it
//     (EndedWork.TaskTurn) and this is the task that let-go took back (Interrupted) — so a task
//     carries the one sentence and not both. In front of any other task, such as the new task of
//     its phase that a retry of the stopped claim (endStopped's comment names each) gives a worker
//     a stop cut off in its task's turn, it says instead that the turn the agent was in was
//     interrupted (EndedWork.inFrontOf).
//   - A task taken back from a turn (Interrupted) whose record has been told, or that no record
//     names, still says its turn was interrupted, under the cause the claim's record names
//     (interruptedTask): the let-go that took it back, whichever path that was, rather than the
//     last death's words. With an abandoned session still to tell, that turn was the old
//     session's, and the abandoned session's sentence stands in its place (the first item). A
//     false death a read found running names no cause here: where its record replaced the told
//     record of the end that took the task back, it kept that record (EndedWork.Earlier) and the
//     read put it back (reportedProcess), told by the confirmation that told it. Where the
//     death's take-back was refused, the result of that confirmation's prompt that takes the
//     task back, a provider error or one that ran no turn, takes that telling back too
//     (takeBackPending, untellBy), so the retry tells that end in its own sentence, with its
//     background work, and with its death kind's out-of-memory note where the task carries that
//     end's out-of-memory mark (the item above), as with no false death.
//   - A task a death the daemon judged of its process took back, sent again to that same process
//     after a read found it running (EndedWork.SentAgain), says in one sentence that it is sent
//     again because the daemon read the process wrongly as ended, and nothing of that death, its
//     cause or a turn it cut off (sentAgainTask): the process never ended, and the record of that
//     death is told already, by no delivery, or gone (reportedProcess). Where the read put back
//     an earlier launch's end that still tells (EndedWork.Earlier, Tells), that end's sentence
//     leads, with the out-of-memory note of the marks the read put back on the task
//     (Interrupted, EndedWork.TookBackEarlierTask), and the sentence of the task sent again
//     follows, since both are true: the earlier process ended, and this one did not. The death's
//     take-back stores that end untold where the confirmation it takes back told it and this
//     daemon has taken no clean result of that prompt (interrupted), as untellInFlight does while
//     the result is still awaited, so the task sent again carries it. An earlier end put back
//     told tells nothing in front of the task sent again, which goes behind its own sentence
//     alone. Where the prompt that told it ran to a
//     clean result this daemon took (Machine.ranTask), that turn was not interrupted, and the
//     take-back saves no marks of that end for the read to put back (interrupted). That holds for
//     a result taken since the daemon started, since ranTask is memory only: after a restart
//     between that result and the death, the take-back reads no clean result, so it stores that
//     end untold and saves its marks, and the task sent again tells that end again with its
//     interruption, as where the take-back makes a result that comes after it stale. The result
//     of the prompt the death's take-back replaced is stale (fence), so the task sent again
//     carries no provider-error note and no retry for that prompt. The sentence of a task sent
//     again is that task's alone, and only while the process it went to again lives: a task of
//     another id never carries it, a prompt of the task that comes to nothing, or a send that
//     rewrites it for its news, leaves the mark on the id the task keeps (takeBackPending,
//     rewritePending), a turn that runs the task's prompt to its result and the task's retirement
//     end the mark (promptResulted, retirePending), and so does the let-go of the process
//     (letGo), so the next process's prompt carries none.
//   - While the claim's record of the commits a stale working copy's update left the edits in is
//     untold (LeftEdits.Tells), every prompt carries that record's sentence after its text
//     (staleEditsSentence, withStaleEdits): the task whose adoption left the edits, and whatever
//     the claim is given after it — a phase task, a task of news alone, an operator's task, the
//     daemon's own delivery of a relaunch's record — so a role whose task is dropped or replaced
//     before any prompt of it reaches the agent is told in the next one it takes. It is composed
//     here from the claim at every send, after the render of the task's news (currentNews), so no
//     render drops it. A reviewer's task keeps the two sentences of its review round last, as
//     below.
//
// Composing a prompt tells nothing (confirmCarrying).
//
// Behind the interruption, when its end was the pod running out of memory, comes outOfMemoryTask
// — the agent reads that its turn was interrupted, then why, then the task. Where the record the
// interruption's sentence tells is of a death whose cause already says so with the container's
// memory limit (EndedWork.Death), the note is its guidance alone (outOfMemoryNote), so the task
// says once that the pod ran out of memory. A task a provider error took back carries its own
// sentence last of all (ProviderErrorNote), so the agent reads what the provider did and then the
// task; each of these says something the others do not.
//
// In front of all of them goes what the start of the working copy at the issue's branch did, once
// it ran (Delivery.StartAt, startedNote): the agent reads where its working copy stands now before
// what became of its earlier work. The send that ran the start puts the same sentences in front of
// the prompt it composed before the start (startSend), so every send of the task carries them.
//
// The daemon's own delivery of a relaunch's record (Delivery.Relaunch, queueRelaunch) has no task:
// its text is the record's sentence alone (RelaunchSentence), composed from the record as it
// stands when the prompt goes, so a let-go recorded after it was queued is told in it too. One
// whose record no longer tells has nothing to say, and sendPending retires it rather than send it.
// The abandoned session's sentence, the out-of-memory note and the provider's go in front of that
// text as they go in front of a task, the abandoned session's without the task's instruction,
// since there is no task to continue (abandonedTask); the record's sentence does not, because it
// is the text. The sentence of the commits a stale working copy's update left the edits in
// follows it, as it follows a task.
//
// A task of the reviewer ends with the daemon's two sentences of its review round, the last two
// of each task the reviewer is sent (reviewround.Sentences), and this is the one place each
// prompt of a delivery is composed, so it is where the rule holds for every task, whatever queued
// it. A task that says it ends with them (RoundNamed), as each task the workflow queues for the
// reviewer does (workflow's queuedRow) and each the start executor names on a reviewer's start
// queued for news alone (the daemon's newsForStart), is sent as it stands. A task of the reviewer
// that does not say so is given them at its end, naming no commit and no entry: a start row or a
// delivery the release before this one stored, whose text can end with words of the same shape
// that no review recorded, or a task an operator wrote. Its reviewer reads the whole change and
// keeps the entry of its round. It is the fact and never the task's text that tells the two
// apart, since two such texts can be the same word for word. The relaunch's record is no task,
// and gets no such sentences.
//
// Each prompt to a review role — the reviewer, or a role of type review the deployment or the
// claim's issue's plan defines (Machine.reviewsRecordedHead), the roles whose launch records a
// head — names the recorded head its process was launched at (Claim.ReviewLaunchHead, the commit
// LEGION_REVIEW_HEAD names and the optional `legion review-read` helper reads), where that is a
// full commit ID: a reviewer's task names it just before its two closing sentences, which
// reviewround.Split finds, another task at its end, and the relaunch's record at its end, each
// after the sentence of the commits a stale working copy's update left the edits in where the
// prompt carries one, so the process a head move started knows the head it reviews.
//
// Each task of a reviewer carries, before that head and its two closing sentences, the rules of a
// deciding round and a Legion footer for each pull request the task names (reviewround.Contract):
// its own pull request's, filled in with the claim's session, that head and the round's entry
// (the entry its sentences name, or, where they name none, the newest the claim was given,
// Claim.GivenEntry), and one for each of linked, the pull requests the task names beside its own,
// filled in with that pull request's head as the record held it when the send read it
// (reviewLinked). The relaunch's record carries them too, filled in with the head the process was
// started again at, so a reviewer whose head moved writes no footer of the old head: the record of
// a let-go that left a head the record no longer holds (leftReviewHead), and that of the process
// before a launch at another head (launchedAtAnotherHead). Each task of a merger ends with its
// rules before a merge (MergingTask), unless the task is of a phase other than merging: a wake or
// an operator's task names no phase (MergerRulesApply). Each is the daemon's because a repository
// role file in `mode: replace` takes the place of the role's own text, and the daemon reads what
// these rules produce.
//
// One case still sends a stale note: the previous release's upsert carries no out_of_memory
// column, so if an image rollback takes a marked task back again for another end, the row keeps
// the mark, and a roll-forward sends the note for that end.
func (d Delivery) message(c Claim, linked []reviewround.Linked, comment bool) (string, sentences) {
	text, carried := d.Task, sentences{}
	relaunch := d.Relaunch()
	if relaunch && c.EndedWork.Tells() {
		text, carried.ended = RelaunchSentence(c.EndedWork), true
	}
	if c.LeftEdits.Tells() {
		text, carried.leftEdits = withStaleEdits(text, !relaunch && d.RoundNamed, c.LeftEdits.Commits), true
	}
	if c.Role == claim.RoleReviewer && !relaunch && !d.RoundNamed {
		text += reviewround.Sentences("", 0)
	}
	switch {
	case c.Role == claim.RoleReviewer && relaunch:
		text += c.ReviewContract(linked, comment)
	case c.Role == claim.RoleReviewer:
		body, footer, _ := reviewround.Split(text)
		entry := reviewround.Entry(footer)
		if entry == 0 {
			entry = c.GivenEntry
		}
		text = body + c.reviewContract(entry, linked, comment) + footer
	case reviewround.IsHead(c.ReviewLaunchHead):
		recorded := "\n\n" + reviewround.LaunchHeadLabel + ": " + c.ReviewLaunchHead + "."
		if relaunch {
			text += recorded
		} else {
			body, footer, _ := reviewround.Split(text)
			text = body + recorded + footer
		}
	}
	if !relaunch && MergerRulesApply(c.Role, d.Phase) {
		text = MergingTask(text, c.Issue, comment)
	}
	again := !relaunch && c.sentAgain(d)
	var prefix string
	if c.Abandoned.Tells() {
		// The task's instruction ends the last sentence before the task, so the abandoned
		// session's carries it only where no record's sentence follows it.
		prefix, carried.abandoned = abandonedTask(c, &d, !relaunch && !c.EndedWork.Tells() && !again), true
	}
	// oldTurn is whether a turn this task was taken back from is the abandoned session's, whose
	// sentence stands in place of the notes of that turn: an abandoned session still tells, and
	// no record of the fresh process says the task was in a turn of its own.
	oldTurn := c.Abandoned.Tells() && !(c.EndedWork.Tells() && c.EndedWork.TaskTurn)
	switch {
	case relaunch:
		// Its text is the record's sentence already.
	case c.EndedWork.Tells():
		prefix, carried.ended = prefix+relaunchSentence(c.EndedWork.inFrontOf(d), true)+"\n\n", true
	case d.Interrupted && !oldTurn && !again:
		prefix += interruptedTask(c.EndedWork.Cause)
	}
	if d.Interrupted && d.OutOfMemory && !oldTurn && (!again || carried.ended) {
		prefix += outOfMemoryNote(c.EndedWork)
	}
	if again {
		prefix += sentAgainTask
	}
	if d.ProviderErrorNote != "" {
		prefix += d.ProviderErrorNote + "\n\n"
	}
	return d.StartAt.note() + prefix + text, carried
}

// reviewContract is what each prompt of a reviewer carries before its closing sentences: the rules
// of a deciding round with a Legion footer for each pull request its task names, filled in with
// the claim's session and entry: its own pull request's with the head its process was launched at,
// and each of linked's with its own head (reviewround.Contract, under the project's
// `review_on_github` that comment names); then the launch head's line where it is a full commit ID.
func (c Claim) reviewContract(entry int64, linked []reviewround.Linked, comment bool) string {
	var head, recorded string
	if reviewround.IsHead(c.ReviewLaunchHead) {
		head = c.ReviewLaunchHead
		recorded = "\n\n" + reviewround.LaunchHeadLabel + ": " + head + "."
	}
	return reviewround.Contract(c.Session, head, entry, linked, comment) + recorded
}

// ReviewContract is reviewContract filled in with the newest entry the claim was given, linked
// being the pull requests the reviewer's task names beside its own, at the heads the record holds
// for them, and comment the project's `review_on_github: comment`. The relaunch's record ends with
// it (message), and so does each message the daemon holds for a reviewer outside its tasks
// (internal/daemon's deliverHeld), which a reviewer down while its head moved (a suspension, a
// release, a pause) can read before the record its ready hands it (launchedAtAnotherHead).
func (c Claim) ReviewContract(linked []reviewround.Linked, comment bool) string {
	return c.reviewContract(c.GivenEntry, linked, comment)
}

// MergingTask is task as a merger is sent it while it merges (message): followed by its completion
// before each merge or enqueue, whose receipt the daemon keeps (record.MarkMergerCompletion), and
// a merge bound to the head it read. issue is the key the `Dispatch:` line of a squash names. The
// daemon's deliverHeld appends it to each message it holds for the merger that leads it to merge or
// enqueue (internal/daemon's heldMessage.mergeRules), and the tests of other packages hold what a
// merger is sent to it.
//
// comment is the project's `review_on_github: comment` (Deps.CommentReviews): no review is asked
// of a base merge, so the completion names the pull request and the head alone.
func MergingTask(task, issue string, comment bool) string {
	names := "the pull request, the head and any review that a base merge of yours asked for"
	if comment {
		names = "the pull request and the head"
	}
	return task + "\n\nBefore each merge or enqueue, call `handoff_complete` with a summary that names " + names + ": the call moves nothing. " +
		"`HANDOFF_ALREADY_RECORDED` means Legion already answered your call at that head: where the phase reminder still comes, that answer was a refusal, so tell your architect. " +
		"Then merge or enqueue the head you read and no other. On GitHub's merge queue, enqueue with `expectedHeadOid` set to that head, and where the repository sets `squash_merge_commit_message` to `PR_BODY`, first put the line `Dispatch: " + issue + "` in the pull request's body."
}

// MergerRulesApply says whether a message to role of phase at ends with the merger's rules before
// a merge (MergingTask): one to the merger while it merges, or one that names no phase, a wake's or
// an operator's task. It is the one statement of that condition: each task of a claim's send asks
// it (Delivery.message), and so does the daemon of each message it holds for a role that leads it
// to merge or enqueue (internal/daemon's heldMessage.mergeRules).
func MergerRulesApply(role claim.Role, at phase.Phase) bool {
	return role == claim.RoleMerger && (at == phase.Merging || at == "")
}

// HashBootToken is the one hash a boot token is stored and looked up by. A launch mints the token
// and puts its hash on the claim; the shim's hello and the agent's registration present the token,
// and whoever resolves them hashes it here.
func HashBootToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func pendingID(p *Delivery) string {
	if p == nil {
		return ""
	}
	return p.ID
}

// queue gives the claim the task a deliver request carries, with the phase and the entry it
// was queued for. An outbox repeats its row id after a crash before FinishOutbox; the same task
// and id are therefore accepted without changing the persisted delivery.
//
// A request whose entry the claim has already been queued a task of — an Entry at or below the
// entry of the request's role the claim was given (Claim.GivenEntryOf: GivenEntry for the claim's
// own role, its RoleEntries for another) — is accepted and queues nothing, whether that delivery
// is still pending, was taken back, or has been retired: that entry's work was given
// once, and a second row carrying it must not give it again. The rows that carry one entry twice
// are a row written while an older row of the same entry was leased, and a row run again after a
// failure that followed its delivery or a crash before the row finished. The entry is weighed
// against its own role's alone: each role numbers its entries apart, so a claim whose agent works
// steps of two roles, given a tester's entry 4, is still owed a reviewer's entry 1. The number is
// raised here, in the transaction that writes the delivery (putClaimAndDelivery), so what the
// claim was given is durable no later than the task itself; a request carrying an entry goes
// through that transaction whether or not it names an outbox row. The claim's handshake of that
// entry (Claim.Handshake), which is its own role's, is written in the same write for a request of
// that role: a task of another entry starts it afresh at this delivery's queued time, and a
// second task of the entry it names keeps the time the first was queued at
// (EntryHandshake.queued).
//
// One request carrying an entry is not decided by it: one marked a resend
// (RequestDeliver.ResendEntry), which is the held phase's retry
// (record.SuperviseRequest.ResendEntry, workflow.Engine.restart). That start hands the role the
// work of the entry its phases row already names, with a task of its own that names the retry's
// reason, so the claim was given that entry and must still take the task. The entry cannot tell
// that case from the one above it: a second row of the same entry written while the first was
// leased must queue nothing, and this one must queue its task, and the two rows are alike in
// everything the claim can read. Only the writer of the row knows which it wrote, so it says so
// on the payload, and such a request is decided by its outbox row alone — the guard that still
// stops a retry of the retry's own row from giving the task twice.
//
// A request that carries no entry is decided by the outbox row it came from: a row the claim has
// already queued a task from (Claim.DeliveredRows) is accepted and queues nothing, for the same
// reason, and a request from a row no task came from writes the row with its delivery, in that
// same transaction. Every delivery of a start that carries no entry rests on that rule
// (record.SuperviseRequest.Entry, which lists those starts; the tree architect's, which carries
// a person's recorded decisions, is one of them), so the row-id guard is what keeps one of them
// reaching one claim once, rather than a leftover of what the entry replaced.
// Only that row's own retry is refused this way: the supervise rows of one issue do not run in
// row order (record's outboxInOrder), so an older row the claim has never heard from still gives
// its task.
//
// A request a pending task refuses sends that task first (sendPending), so a task held back
// because its root had no architect to hear it never wedges the claim. A start that carries a
// newer entry's task supersedes a held task that carries an entry of its own, of an earlier run
// or of a lower entry of the same run (supersedes), which is retired unsent. A phase worker's
// start of a step supersedes the same way a held task of another plan task of its run at a lower
// entry, one of no entry among them (the fifth case below). Every other start behind an
// untaken held task is refused, retries on its backoff and sends the held task first: a start of
// no entry, a resend of the held task's own entry, and any other start behind a held task of no
// entry, a wake's among them (workflow's wakeRow). That refusal is over once the architect's
// turn on the held task has ended and the delivery retired.
//
// A pending delivery whose task the worker has already taken refuses nothing: the turn took it
// (confirmCarrying writes ConfirmedAt), so there is no task left to give and the delivery is only
// the record of the turn in flight. Such a delivery is retired here and the newer task queued in
// its place. Refusing it would leave the worker holding a delivery it had finished with instead
// of the phase's next start. The newer task is not sent into the running turn: queue sends
// nothing, and sendPending hands a working claim nothing. It goes at the next point a turn may
// take it, once, and no turn is interrupted or started twice.
//
// A taken task retired so before its turn's result has come ends the credit its confirmation made
// of the news of the approved design (Delivery.Carried, which goes with the row the claim store's
// RetireDelivery deletes): the result of that turn now answers a task the claim no longer holds,
// and the fence drops it, so a provider error that ends the turn could take nothing back. The news
// is owed again, and the next start of the phase, or the reconcile once the claim holds no untaken
// task, tells it: told twice, never not at all.
//
// Where the taken task's confirmation is in doubt, what it told goes back to untold before the
// retirement, so the newer task's prompt carries the sentences again (untellInFlight states the
// rule). The next adoption's commits join the untold LeftEdits rather than taking their place
// (leftEdits).
//
// An untaken pending delivery still refuses a second one, as it always has: that task has reached
// nobody, so accepting over it would lose a task rather than save one. A dead untaken delivery is
// retired before those refusal rules run (deadPendingDrop): a task whose phase or run the issue has
// already left, among them a confirmation in doubt that a stop took back and left unconfirmed on a
// retired claim after the issue moved on, a production check look task whose look no longer
// holds, and the task of a retro of no phase whose retro has ended (retroAfterCloseHolds). It is
// retired with its waits cleared (retireEndedTask), so the newer task takes its place
// instead of refusing ErrDeliveryPending. While a send of the dead task is in flight
// (Machine.send), the newer task is refused and retried instead. A task of a phase the issue has
// left is refused the same way while a prompt of it still waits on its result (awaitsResult), as
// supersedes refuses: that prompt can still start the session's next turn, and the next phase's
// task put in its place would take that turn for its own. A look task whose look has ended gives
// way even then (TestAnEndedLooksTaskGivesWayToTheNextTask): it holds no phase work that a newer
// start could be confused with, and the next look's task replaces it at once. A retro's task whose
// retro has ended gives way even then too, for the same reason.
//
// No delivery is written while a retirement whose write the rule owed is still to be made
// (owedClaimWrite.retire). The row still holds the retired delivery, and the write of a newer one
// replaces it there, so the repair's retirement would meet another delivery and what the retired
// one kept of a person's decisions would never be released. The newer task is refused
// ErrDeliveryPending and retried once the repair at the head of a later decision has made that
// retirement.
//
// Five live untaken deliveries are also not refused. Two of them are replaceable. One is the task
// a provider error took back, while the ladder's wait stands for it and nothing works it. The
// next step of the ladder can be ten minutes away and a run of errors has no end of its own, so a
// refusal would keep every newer task waiting for as long as the provider keeps failing. The
// newer task takes its place. The other is the daemon's own delivery of a relaunch's record
// (queueRelaunch) while no prompt of it waits on a result: it holds no work of the claim's, only
// the sentence, and the newer task carries that same sentence in front of itself while the
// record is untold (message), so nothing is lost and the phase worker's resume task the ready
// queued is not held behind it. Once a prompt of it is outstanding, its turn is the session's
// next, and the newer task waits for that turn to end as behind any untaken task.
//
// The third is a tree's root architect's task of a run that a task of a newer entry supersedes
// (supersedes): the pending task carries a run and an entry and is of an earlier run, or of the
// same run at a lower entry, and the request carries a run and an entry of its own. Each task the
// architect is given says what is true of its root, and the transition that raised the newer
// entry wrote that entry's task, so the older text is no longer what the daemon owes. A refusal
// would send the older task at the next ready and spend the architect's first turn on stale
// work. The newer task takes its place only while nothing of the older task is in the agent's
// hands: no send of it in flight and no prompt of it waiting on a result, the condition
// replaceable reads for the relaunch's record. An outstanding prompt can still start the
// session's next turn, which must not confirm and retire a replacement unsent. The start that
// carries the newer task installs it under the claim lock before a ready can send the older one
// (StartedBy).
//
// That rule is the root architect's alone. A phase worker that holds a task of another run is
// still refused and its start retried, which supervise's
// TestAnUnconfirmedTaskTheRuleDoesNotReachStillRefusesANewerOne pins for a phase worker's claim;
// the daemon's TestARetryOfAClaimThatKeptOtherWorkStillDeliversItsTask (its case "another run")
// starts with no entry, so supersedes answers false before it reads the role and that test pins
// nothing of the scope. Which of a phase worker's two tasks of one plan task goes first is that
// worker's model of its phase entries; the root architect's rule does not change it. Nor does
// the rule reach a root architect's task of no entry. A wake's task (workflow's wakeRow) is one:
// it says why the architect's pod came back, which no entry's task says, so a newer entry's task
// is refused behind it and the wake's task is sent first
// (TestAnUnconfirmedTaskTheRuleDoesNotReachStillRefusesANewerOne). The entry's task is sent once
// the wake's turn has ended
// (TestAnEntrysTaskRefusedBehindAWakesTaskIsSentOnceTheWakesTurnEnds).
//
// The fourth, for every role, is a task of news of the approved design alone (Delivery.NewsOnly)
// that a task of an entry supersedes (supersedes). It is a task of no entry, but not of the kind
// the architect's rule leaves in place: a wake's task says something no entry's task says, and
// everything a task of news alone says, the start of an entry carries too (the daemon's
// newsForStart reads the news the record owes the claim when the start runs, and a task no turn
// confirmed raised none of it). So the entry's task takes its place while nothing of it is in the
// agent's hands, and the worker is sent its entry's work, with the news, first and in one turn,
// rather than a turn of news and then, after the start's backoff, the work it is owed. A start of
// no entry carries no news, so it is refused behind such a task as behind any untaken task.
//
// The fifth is a phase worker's task of another plan task of the same run at a lower entry
// (Delivery.SupersededByPlanTask). A version that replaces a stopped task can leave the issue in
// the same phase and run. The step fence (Deps.StepStands) then keeps a held resume, which
// carries no entry, although its plan task is gone. The newer entry's start takes its place while
// nothing of the held task is in the agent's hands. StartedBy queues the replacing start under
// the claim lock, so a ready before the outbox's later Handle cannot send the removed task's
// work. The daemon's start asks the same comparison before it holds its task back for a failed
// or retired claim's kept task (internal/daemon's keepsStartTask).
//
// What the older task named of a person's decisions is not lost with it: its retirement releases
// them (the claim store's releaseKeptDecisions), so they are the tree's again, and the catch-up of
// the architect's next ready names them, as does the one the root's start writes for an architect
// it finds running (the daemon's outbox, workflow's claimReady). The daemon's
// TestADecisionASupersededTaskNamedIsToldToTheReadmittedArchitect follows one such decision to the
// catch-up that tells it.
//
// The replaced task's row ends as any other retirement ends it, and the question a restart armed
// for that task is answered in the same step, which is the one path every replacement of a pending
// task takes (dropPending): the delete releases what that task held of a person's
// decisions for whichever tree is owed them (the claim store's RetireDelivery and
// releaseKeptDecisions), where a row overwritten in place would leave them held by a delivery id
// that is gone, or move them to a task whose text never named them. The wait ends with the task,
// and the task queued behind it is never taken for the running turn's.
//
// What the ladder counted belongs to the delivery it counted for, and goes with it: the attempt
// count and the sentence the next prompt would have carried are the delivery's own fields
// (ProviderErrorRetries, ProviderErrorNote), so the task that replaces it starts its own ladder
// at the first step. The claim's run of provider-error turns is the claim's and stays
// (Claim.ProviderErrorRun): the provider failed this claim's turns whichever task they worked,
// and only a turn that ends with no error puts that run back to zero.
//
// A task queued for news of the approved design alone (RequestDeliver.NewsOnly) takes neither
// place: it holds no work of the claim's, so it replaces no task that does (HoldsTask), confirmed
// or not. A confirmed task is the work of the turn that is running. If that turn ends in a
// provider error, the machine takes the task back and sends it again (providerErrored), and it can
// do so only while the task is still pending. A retired task's prompt result is fenced as stale,
// and the phase's task is lost until a repair finds the silent worker. A task a provider error took
// back is owed work, and the ladder sends it again. So such a request is refused, as one behind an
// untaken task is, and its start waits on its row's backoff until the claim holds no task: the
// turn ended and its task was retired. The daemon's own delivery of a relaunch's record holds no
// work, and a task of news alone takes its place as any newer task does.
//
// Of a task an operator gave the claim, which carries no id of its own and no outbox row
// (operatorDelivery), neither thing accepted above can be true, so the second refusal below is
// exactly a claim that holds a pending delivery its worker has not finished with and that no
// newer task replaces. runParkedLaunchNow reads the same pending delivery before it runs a parked
// launch for such a task, so nothing runs for one this refuses; a task that replaces one runs that
// launch where it arrives, and retires the replaced delivery itself before it does — the launch
// takes the ladder's wait with the claim's timers and every prompt's wait for a result with the
// process (letGo), so the claim reaching here then holds no delivery at all.
//
// The task is as the store keeps it: Handle and StartedBy give a deliver request's text through
// the store's rule before queue reads it, and the daemon's own delivery of a relaunch's record
// (queueRelaunch) is written from the claim's record, which holds only text the store keeps. An
// operator's task can hold a NUL, which the request holds as the stored delivery does and a
// restart reads back. So the comparison with the pending task, the delivery written and the
// prompt the agent is sent all read the stored text, before a restart as after one.
func (m *Machine) queue(ctx context.Context, request RequestDeliver) error {
	id := request.ID
	if request.PhaseAssignment && len(m.workAdvance.IDs) != 0 {
		return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
	}
	queued := m.given(request)
	if pending := m.claim.Pending; pending != nil {
		if (id != "" && pending.ID == id && pending.Task == request.Task) || queued {
			return nil
		}
		if pending.ConfirmedAt.IsZero() {
			drop, err := m.deadPendingDrop(ctx, *pending)
			if err != nil {
				return err
			}
			if drop == keepsTask && pending.RetroRun > 0 {
				holds, err := m.retroAfterCloseHolds(ctx, *pending)
				if err != nil {
					return err
				}
				if !holds {
					drop = dropRetroTaskLeft
				}
			}
			if drop != keepsTask {
				if m.send != nil || (drop == dropPhaseLeft && m.awaitsResult()) {
					return m.refuseBehindPending(ctx)
				}
				switch drop {
				case dropLookEnded:
					m.log.Info("supervise: the pending production check look no longer holds; the newer task takes its place",
						"replaced", pending.ID, "look", pending.CheckLook.Look, "delivery", id)
				case dropRetroTaskLeft:
					m.log.Info("supervise: the pending retro task no longer holds; the newer task takes its place",
						"replaced", pending.ID, "retroRun", pending.RetroRun, "delivery", id)
				default:
					m.log.Info("supervise: the issue has left the phase the pending task was queued for; the newer task takes its place",
						"replaced", pending.ID, "queuedFor", pending.Phase, "delivery", id)
				}
				if _, err := m.retireEndedTask(ctx); err != nil {
					return err
				}
			}
		}
	}
	if pending := m.claim.Pending; pending != nil {
		switch {
		case request.NewsOnly && HoldsTask(pending):
			// A task of news alone waits behind every task that holds work, confirmed or owed
			// again after a provider error (RequestDeliver.NewsOnly). An untaken task is sent first,
			// as below; a confirmed one is not sent, since its turn is running.
			return m.refuseBehindPending(ctx)
		case pending.ConfirmedAt.IsZero():
			owed, attempt := pending.ID, pending.ProviderErrorRetries
			replaced, err := m.replaceOwedTask(ctx)
			if err != nil {
				return err
			}
			switch {
			case replaced && relaunchTask(owed):
				m.log.Info("supervise: a newer task replaces the daemon's delivery of the relaunch's record, which no prompt waits on; it carries the record's sentence in its place",
					"replaced", owed, "delivery", id)
			case replaced:
				m.log.Info("supervise: a newer task replaces the one a provider error took back",
					"owed", owed, "attempt", attempt, "delivery", id)
			case m.supersedes(*pending, request):
				// supersedes decided which of its three rules holds; the line names that one.
				why := "supervise: the root architect's unconfirmed task of an earlier run or entry is superseded by the newer entry's task, which takes its place"
				switch {
				case pending.NewsOnly:
					why = "supervise: the untaken task of news alone gives way to the newer entry's task, which carries that news itself"
				case pending.SupersededByPlanTask(request):
					why = "supervise: the untaken task of a plan task whose step the claim runs no more gives way to the newer entry's start of another plan task, which takes its place"
				}
				m.log.Info(why,
					"superseded", pending.ID, "supersededGeneration", pending.Generation, "supersededEntry", pending.Entry,
					"supersededTask", pending.PlanTask, "delivery", id, "generation", request.Generation, "entry", request.Entry,
					"task", request.PlanTask)
				if err := m.dropPending(ctx); err != nil {
					return err
				}
			default:
				return m.refuseBehindPending(ctx)
			}
		default:
			m.log.Info("supervise: the pending task was taken by a turn, so the newer task takes its place",
				"taken", pending.ID, "delivery", id, "phase", string(request.Phase), "generation", request.Generation)
			m.untellInFlight()
			if err := m.retirePending(ctx); err != nil {
				return err
			}
		}
	}
	if queued {
		m.log.Info("supervise: the claim was given this work already; not queued again",
			"row", request.Row, "entry", request.Entry, "role", request.Role, "given", m.claim.GivenEntryOf(request.Role), "delivery", id)
		return nil
	}
	if m.owedWrite != nil && m.owedWrite.retire != "" {
		return m.refuseBehindPending(ctx)
	}
	if id == "" {
		id = rand.Text()
	}
	role := m.claim.otherRole(request.Role)
	d := Delivery{ID: id, Task: request.Task, Phase: request.Phase, Generation: request.Generation, Kept: request.Kept,
		Resume: request.Resume, News: request.News, NewsOnly: request.NewsOnly, Entry: request.Entry, Role: role,
		PhaseAssignment: request.PhaseAssignment, PhaseAssignmentEntry: request.PhaseAssignmentEntry,
		CheckLook: request.CheckLook, LookID: request.LookID, RetroRun: request.RetroRun, PlanTask: request.PlanTask, WaitID: request.WaitID,
		QueuedAt: m.deps.Clock.Now(), RoundNamed: request.RoundNamed, Branch: request.Branch, Agent: request.Agent, StartAt: StartAt{StartAt: request.StartAt}}
	if request.Row > 0 || request.Entry > 0 || request.PhaseAssignment {
		// The claim records the row, the entry and its handshake only once the store has them
		// with the delivery: a write that failed leaves the row undelivered and the entry ungiven,
		// so its retry queues the task. Memory changes only once the store has taken the write,
		// so a failure the rule owes leaves nothing to make again (writeFailed). The entry of a
		// task of another role than the claim's own goes to that role's record, and the handshake,
		// the claim's own role's, stays as it is.
		stored := m.stored()
		if request.PhaseAssignment {
			stored.CompletedPhase = PhaseCompletion{}
			stored.WorkAdvance = WorkAdvance{Base: m.claim.WorkRevision, IDs: []string{fmt.Sprintf("assignment:%d:%s", request.Generation, id)}}
			stored.WorkRevision = m.claim.WorkRevision + 1
			d.PhaseAssignmentRevision = stored.WorkRevision
		}
		if request.Row > 0 {
			stored.DeliveredRows = append(slices.Clone(m.claim.DeliveredRows), request.Row)
		}
		switch {
		case request.Entry > 0 && role != "":
			stored.RoleEntries = stored.RoleEntries.with(role, RoleEntry{Given: request.Entry, Served: stored.RoleEntries[role].Served})
		case request.Entry > 0:
			stored.GivenEntry = request.Entry
			stored.Handshake = m.claim.Handshake.queued(request.Entry, request.Generation, d.QueuedAt)
		}
		written := m.putClaimAndDelivery(ctx, stored, d)
		m.recorded(ctx, written)
		if err := m.writeFailed("PutClaimAndDelivery", written); err != nil {
			return err
		}
		m.claim.DeliveredRows, m.claim.GivenEntry, m.claim.Handshake, m.claim.RoleEntries =
			stored.DeliveredRows, stored.GivenEntry, stored.Handshake, stored.RoleEntries
		m.claim.CompletedPhase = stored.CompletedPhase
		if request.PhaseAssignment {
			m.claim.WorkRevision = stored.WorkRevision
			m.claim.WorkRevisionOp = stored.WorkAdvance.IDs[0]
		}
	} else if err := m.writeFailed("PutDelivery", m.putDelivery(ctx, d)); err != nil {
		return err
	}
	m.claim.Pending, m.unsaved = &d, false
	return nil
}

// refuseBehindPending is queue's refusal of a task that waits behind the claim's pending one, or
// behind a retirement still owed: the pending task, where there is one, is sent where a send can go
// now (sendPending), and the request is refused ErrDeliveryPending, which keeps a start's row on
// its backoff until the claim can take its task.
func (m *Machine) refuseBehindPending(ctx context.Context) error {
	if err := m.sendPending(ctx); err != nil {
		return err
	}
	return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
}

// given is whether the claim has already been given the work request carries, so queue queues
// nothing for it. A request that carries an entry of its own is decided by that entry, against
// the entry of the request's own role the claim was given (Claim.GivenEntryOf), and one that
// carries none — or that resends the entry its role's row already names — by the outbox row it
// came from.
func (m *Machine) given(request RequestDeliver) bool {
	if request.Entry > 0 && !request.ResendEntry {
		return request.Entry <= m.claim.GivenEntryOf(request.Role)
	}
	return request.Row > 0 && slices.Contains(m.claim.DeliveredRows, request.Row)
}

// supersedes is whether request's task takes the place of p, the task the claim holds pending and
// has not confirmed, by one of three rules. Each asks first that request carries an entry
// (RequestDeliver.Entry) and is no work the claim was given already (given, which queues nothing
// and so takes nobody's place).
//
// The first holds for every role: p is a task of news of the approved design alone
// (Delivery.NewsOnly). It holds no work, only the news, and the start of an entry carries that
// same news itself: the start executor reads what the record owes the claim when the start runs
// (the daemon's newsForStart), and p's news is still owed then, since a task no turn confirmed
// holds no credit (the claim store counts only a confirmed row's copy, design_news_told_in), and
// the send renders it again from the record (currentNews). So the entry's task goes first and
// alone, and the work the role is owed never waits a turn and a backoff behind news. Kept in front
// of it, p would also hold a root architect's entry out of the first stall arm, which reads only a
// task of the row's entry (admit's architectStalls). A start of no entry carries no news (the
// daemon's startNewsOf), so p is not superseded by it: queue refuses it behind p and sends p
// first, as behind any untaken task, and the reconcile tells p's news where no later start of an
// entry does.
//
// The second holds for a phase worker: request starts another plan task in p's run at a higher
// entry (Delivery.SupersededByPlanTask). This includes a held resume with no entry that the phase
// fence keeps after its plan task was replaced (queue's fifth case).
//
// The third is the rule only a tree's root architect is held to (queue): request carries a run,
// is no resend of an entry (RequestDeliver.ResendEntry), p is a task of the request's own role
// (Delivery.Role), and p is a task of a run that is either earlier than request's or the same run
// at a lower entry (Delivery.SupersededBy). A task of no run, an operator's own and the daemon's
// delivery of a relaunch's record among them, is never superseded by it, and neither is a task of
// no entry, a wake's task (workflow's wakeRow) among them: queue refuses request behind it, unless
// it is one a newer task replaces whatever it carries (replaceable, asked before this), and
// StartedBy sends it. Nor is a task of another role than the request's: each role numbers its
// entries apart, so a lower entry of one role is no earlier work of another's, and the request
// waits behind p as behind any untaken task. A request of no entry supersedes nothing. Two places
// read it, so each rule is decided once: queue, which retires p and queues request in its place,
// and StartedBy, which uses queue to install such a request before a relaunch or ready can send p.
//
// It answers false while anything of p is in the agent's hands: a send of it in flight
// (Machine.send), or a prompt of it still outstanding, acknowledged or held (awaitsResult). An
// acknowledged prompt's turn is the session's next, and a held one can still start its turn once
// the handoff ends, so a newer task put in p's place would be confirmed by p's turn and retired by
// its end, unsent (replaceable says the same of the relaunch's record).
//
// A superseded p ends no credit, since it holds none: its retirement removes a row no turn
// confirmed, and the claim store counts only a confirmed row's copy as a credit
// (design_news_told_in). So what p carried of the approved design stays owed on the told rows,
// whatever became of p before — never sent, sent and acknowledged by a daemon before a restart, or
// confirmed by a turn whose confirmation was then taken back — and the task that takes its place,
// or the reconcile, tells it.
func (m *Machine) supersedes(p Delivery, request RequestDeliver) bool {
	if !p.ConfirmedAt.IsZero() || m.send != nil || m.awaitsResult() {
		return false
	}
	if request.Entry <= 0 || m.given(request) {
		return false
	}
	if p.NewsOnly || p.SupersededByPlanTask(request) {
		return true
	}
	if !m.claim.treeRoot() || request.ResendEntry || request.Generation == 0 || p.Role != m.claim.otherRole(request.Role) {
		return false
	}
	return p.SupersededBy(request.Generation, request.Entry)
}

// answeredOpenRound is the hold an open update round puts on its claim: the round is open and
// the worker has answered it (ready_for_update), so that worker has said its work is pushed and
// its process may be replaced at any moment. The answer stands for the round, whatever turn
// starts after it, so the hold does too until the round ends (dispatch://INFRA-2981 R5, R9).
// sendPending hands such a claim nothing, and NewMachine reads it through openRoundHoldsTask.
func (c Claim) answeredOpenRound() bool {
	return c.UpdateRound != "" && c.UpdateSignalledAt != nil
}

// openRoundHoldsTask is whether the claim's open round holds the task the claim has pending: the
// hold above, over a task that is not an ask of this round (updatesRound). This daemon queues no
// ask of a round as a task: it publishes the ask to the role's Envoy topic (record.UpdateAsk). A
// task under an `update:` delivery id (updateTaskPrefix) is one an older daemon queued and left
// in the store. An ask of this round is excepted, because that daemon may have sent it before
// the worker answered, so the round's hold is not what keeps it from the worker: the restore
// asks whether the agent holds it (askFirst), and no send of this daemon carries it
// (sendPending drops it, and the round's end takes it back). An older daemon's ask of another
// round, on a claim that answered its current round, is not excepted: the answered round holds
// it, and the sendPending that runs after the round ends drops it. It is built from
// sendPending's own hold rather than written out again, so the restore that reads it
// (NewMachine) can never judge a task held that sendPending would send, or the other way about.
func (c Claim) openRoundHoldsTask() bool {
	return c.answeredOpenRound() && !updatesRound(c.Pending, c.UpdateRound)
}

// sendPending sends the pending delivery if everything a send needs is true now: the claim is
// ready or idle, the delivery is neither confirmed nor already on its way, the issue is still in
// the phase the task was queued for, a phase worker's task and the task of a retro of no phase
// hold the text of their task's block as the plan gives it now (currentTaskText, which rewrites it
// from the record), a task carrying news of the approved design still has some to say
// (currentNews, which renders it again from the record), the root of a root architect's task of a
// run has an architect to hear it, the claim's connection is registered, and — for a task that
// adopts the working copy the issue's roles share (adopts), or still owes its start of that
// working copy at the issue's branch (StartAt.owed) — no other claim of the issue is in a turn or
// has a prompt on its way to one. A missing connection is not a failure —
// the shim's next hello sends it. A delivery an earlier daemon may have sent is sent again only
// after the agent says it is not already in a turn; if it is, that turn is taken as the
// delivery's — except for a root architect's task of a run, which may be a task nobody has sent at
// all (asksRoot), and a task carrying news of the approved design that no acknowledged prompt
// carried (unsentNews): no turn of the agent's own is ever taken for either (askFirstNeverTakes).
//
// Four states hand the claim nothing and hold the task instead of dropping it: a claim holding a
// suspension (holdSuspension), a claim that has answered its open update round
// (answeredOpenRound, opened by openPodUpdate), a claim whose launch waits its turn in the
// wake pacing over the process this send would reach (launchWaits), and a claim whose plugin is
// stale enough that this daemon refuses its every `legion` call (staleRefusesClaim). Starting
// the worker of an answered round on a task it is about to lose would waste both the turn and
// the work, and so would starting the worker of a process the next turn replaces: that launch
// lets the process go (launchNow), and the task it had just begun would be retired as served at
// the turn it never finished (settle, retirePending). Such a claim is decided as a claim whose
// launch is in flight, which is what it is — the gate left its state alone only so that a
// restart would not find a live process recorded launching — so its deliveries wait here exactly
// as a launching claim's are queued (deliverLater), and go at the ready of the process the
// launch starts.
// PodUpdateEnded releases the round's held task once the round is over (endPodUpdate), and the
// wake's turn is where the launch takes the other back.
//
// The fourth is the same waste a wake earlier: a stale claim's relaunch is often not even
// reserved yet — the refresh gate holds the lane to one minute of the pacing, so a fleet's
// worth of claims wait sweeps for their credit (dispatch://INFRA-2712 R1, R2) — and through
// all of it the daemon answers that claim's own routes 409 (internal/api's staleClaim). A task
// sent there buys a model turn the worker can finish nothing in, and worse, it puts the claim
// in a turn, which is exactly what postpones the relaunch it is waiting for (refreshPlugin's
// holdStaleRelaunch). So the task waits, and it goes when the replacement process registers on
// this daemon's contract and says it is ready, where every task held for a launch goes
// (finishReady, table.go). Nothing else is needed to release it: the registration records the
// daemon's own contract, which takes the claim out of the set this hold reads. The wait can run
// for many sweeps while the lane works through a fleet, so the first time this hold keeps a
// delivery back it writes one line naming the delivery and both contracts, and no line again for
// that delivery (Machine.staleHeldDelivery): a task that waits here is read in the log rather than
// by elimination of every hold that writes one.
//
// One task never waits on that third hold: an operator's own, which runs the launch the pacing
// holds before the row that queues it is reached (runParkedLaunchNow). A person is waiting on
// that task and the paced turn is tens of minutes away in a wave, so the claim this sees is one
// whose launch has run: it is launching over the process that launch let go, and the task is
// queued for the process it started, which is where every task held here goes. A task the claim
// refuses is no such task — a claim already holding a delivery no provider error took back
// answers it "a delivery is already pending" and no launch runs for it (queue) — and the send
// this refusal makes first reaches the hold with the launch still waiting, so the task the claim
// is holding stays for that turn.
//
// It waits on the fourth all the same, and that is the spec as written (dispatch://INFRA-2712
// P6): a stale claim whose credit the gate has not granted holds no parked launch for that task
// to run, and the process it would reach refuses the operator's task every `legion` call it
// could be worked with. So such a task waits for the credit and then for the replacement
// process's ready, which is the same wait every other task of that claim is already in.
//
// This daemon queues no ask of an update round as a task: it publishes the ask to the role's
// Envoy topic (record.UpdateAsk). A task under an `update:` delivery id (updateTaskPrefix) is one
// an older daemon queued, and a claim restored from the store can hold one. Such a task is
// dropped here and never sent, whichever round it names, the round the claim is in now included.
// Its text is the older daemon's, and that text can tell the worker that the daemon reads the end
// of the turn as its answer. This daemon reads no end of a turn as an answer: only the worker's
// ready_for_update call answers a round. A worker that read that text would end its turn and
// take the end for its answer, so this daemon never sends it; a role that read it before the
// deploy gets the round's Envoy ask as well. A claim that has answered its open round reaches no
// drop here (answeredOpenRound): the task waits for the round's end, which takes back an ask of
// that round (dropUpdateTask), and the send after the end drops an ask of any other round here.
// The delivery id names the round, and the delivery keeps it across every take-back, so an ask
// whose turn a death cut off comes back still an ask and is dropped here rather than sent again.
// That drop and the phase check's are one shape below, and both leave through the answer every
// drop of a delivery gives the mark armed for it (answerAskFirstAfterDrop).
//
// A third drop takes the same shape: the daemon's own delivery of a relaunch's record
// (Delivery.Relaunch, queueRelaunch) whose record no longer tells. Its text is that record's
// sentence and nothing else, so once the record is told it has nothing to say. The claim holds
// one in that state when its session is abandoned before the delivery's turn (forgetStored), and
// sending it would tell the fresh agent the old session's record in the text it was queued with.
// So does a fourth: a task queued for news of the approved design alone that has nothing left to
// say once its news is read again from the record (currentNews). And a fifth: the task of a
// retro's wake of a tree root's architect (Delivery.RetroWake) once its tree takes that wake no
// more (Deps.RetroWakeHolds): it names no phase, so no phase drops it, and its text says a retro
// ran in the tree within the last hour, which the tree's readmission, or that hour passing with no
// retro open, makes false. And a sixth: the task of the retro Legion runs as a task of no phase
// (Delivery.RetroRun) once its retro has ended (Deps.RetroAfterCloseHolds): its report, its bound,
// the merger's return out of merging, the start of a next change of the issue, or a `todo` that
// takes the issue into a new run. It names no phase either, and its text says whether the issue is
// closed and that the retro moves it nowhere, which a return, a next change or a `todo` makes
// false. Neither stops the claim, so a task still waiting on the
// claim — behind a turn of another task, or for the ready of a process a resume started — is
// dropped here rather than sent, and the report it asks for would be refused.
//
// A drop that leaves the claim holding nothing while its record of the last let-go still tells
// gives it the daemon's own delivery of that record and sends it (relaunchAfterDrop): the ready
// gives that delivery only to a claim that holds nothing then (finishReady, queueRelaunch), so a
// held task dropped at the ready's own send would otherwise leave the sentence waiting for
// whatever task comes next.
//
// Before all of it, a claim the project's pause holds is handed nothing at all (decision 8 of
// dispatch://INFRA-3759's plan): while the project is paused, no task leaves for any role but the
// controller (pauseHolds). The task stays pending, decided nothing about and dropped for nothing,
// and the resume's event sends it once the pause is over (ResumePause).
func (m *Machine) sendPending(ctx context.Context) error {
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	// A claim holding a suspension is handed nothing (holdSuspension), and neither is one whose
	// paced launch is about to replace the process a send would reach (launchWaits), nor one
	// whose process the runtime last reported gone (Machine.processGone), nor one whose process an
	// update round's replacement is ending (podReplacementHolds): a gone or dying process takes
	// no task, so the task waits for the relaunch, whose ready sends it once (finishReady). Every
	// send of the claim comes through here, so this one hold covers each path that can reach a
	// claim over its gone process before the relaunch lets that process go: a compaction's end
	// (compactEnded, afterTurn), the late outcome of a send in flight at the report
	// (fenceOutcome, refused), a turn's end or a prompt's result the stream delivers late, the
	// provider-error ladder's wait (promptRetryDue), a pause's end, a hello, and a request that
	// queues or releases a task (deliverNow, refuseBehindPending, releaseHeld).
	if state := m.claim.State; (state != StateReady && state != StateIdle) || m.held != nil || m.launchWaits() || m.processGone || m.podReplacementHolds() {
		return nil
	}
	// A claim that answered its open update round is handed nothing until the round ends.
	if m.claim.answeredOpenRound() {
		return nil
	}
	p := m.claim.Pending
	if p == nil || !p.ConfirmedAt.IsZero() || m.send != nil {
		return nil
	}
	// Nor is a claim whose every `legion` call this daemon refuses for a stale plugin handed its
	// task: it waits for the process the refresh lane's relaunch starts (staleRefusesClaim). It is
	// asked below the three above and below the question of whether there is a task at all,
	// because it is the costliest of the four: under Kubernetes, for a claim its cheap terms find
	// stale, Deps.NoPluginInstall reads the plan of the claim's issue from the daemon's store, and
	// every send of a claim holding nothing would otherwise pay for it. The hold is told once per
	// delivery, the first time it keeps that delivery back.
	if m.staleRefusesClaim(ctx) {
		if m.staleHeldDelivery != p.ID {
			m.staleHeldDelivery = p.ID
			m.log.Info("supervise: the process speaks another plugin contract, so this daemon refuses its every legion call; the task waits for the process the refresh lane's relaunch starts",
				"delivery", p.ID, "pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract)
		}
		return nil
	}
	// The definition of the claim's role on its issue (roleCommits) decides the rest of the send:
	// whether the daemon holds its task for its pod (Deps.DeliveryWaits), whether its process
	// reviews a recorded head (reviewHeadHolds), and whether its phase task adopts the working copy
	// (adopts) or is one the question a restart left never takes (askFirstNeverTakes). A store that
	// does not answer holds the task too, and the next decision asks again.
	commits, err := m.roleCommits(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the task waits", "delivery", p.ID, "error", err)
		return nil
	}
	// Nor is a claim whose task the daemon holds back for a reason the claim does not record
	// (Deps.DeliveryWaits), told whether the claim's role is a review role on its issue: a review
	// role the deployment or the issue's plan defines whose process runs in a pod whose role-init
	// prepares no recorded review commits for it is handed its task in the pod that replaces it,
	// once its process runs there and is ready. The task is the held thing, under the one hold
	// source a machine has (PendingTaskHold), since a claim holds at most one pending task, so the
	// hold lasts the task's whole life whatever id a take-back gives it (takeBackPending,
	// takeBackInterrupted), and ends with it: where the machine retires it
	// (retirePendingWithCompletion) and where this send gets past the wait.
	if m.deps.DeliveryWaits != nil && m.deps.DeliveryWaits(m.claim, plan.ReviewWorker(m.claim.Role, commits), PendingTaskHold) != nil {
		return nil
	}
	// Nor is a reviewer handed anything by a process launched for a head other than the one its
	// record holds now (reviewHeadHolds). The task waits, unsent and charged nothing, while the
	// process is replaced for the record's head, and goes to the process that replacement starts
	// once it is ready. A record that does not answer holds the task too, and the next decision
	// asks again.
	if holds, err := m.reviewHeadHolds(ctx, false); err != nil {
		m.log.Warn("supervise: the record did not answer which head the reviewer's task is for; the task waits", "delivery", p.ID, "error", err)
		return nil
	} else if !holds {
		return nil
	}
	if _, awaiting := m.timers[TimerTurn]; awaiting {
		return nil
	}
	// The ladder's wait a provider error arms is the delivery's own, so it is fenced on the id
	// the arming recorded (waitsForProviderError): the newer task that takes the place of the
	// one the wait is for (queue) is a task no wait names, so it goes at once rather than
	// waiting out a ladder step that was counted against the task it replaced.
	if m.waitsForProviderError(p.ID) {
		return nil
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		m.log.Info("supervise: no connection; the delivery waits for the shim's hello", "delivery", p.ID)
		return nil
	}
	// Every reason to drop the delivery rather than send it is decided here and leaves through
	// the one exit below, because a dropped delivery leaves no mark armed for it, here or at
	// any other drop (answerAskFirstAfterDrop): a drop that returned of its own would
	// leave the question a restart armed for that delivery standing (askFirst), and the next
	// task would be confirmed by whatever turn is running and retired unsent. Nothing here
	// sends, so an older daemon's ask of an update round is dropped before the connection
	// carries anything of it to the worker. The one drop that leaves elsewhere is a root
	// architect's held task that names nothing any more (asksRoot's branch below,
	// currentRootTask): that branch clears askFirst before anything else, so it leaves no
	// question armed and asks none. Each drop ends with the claim given the delivery of its
	// record of the last let-go when that record still tells (relaunchAfterDrop).
	//
	// Which drop applies, if any, is pendingDrop's. says is whether a task it keeps has anything to
	// say: a task queued for news of the approved design alone can have nothing left once the record
	// is read again (currentNews), which is asked only of a task no drop takes, so a task its phase
	// has left is dropped without a read of its news.
	drop, err := m.pendingDrop(ctx, *p)
	if err != nil {
		return err
	}
	says := true
	if drop == keepsTask {
		next, err := m.currentTaskText(ctx)
		if err != nil {
			return err
		}
		if says, err = m.currentNews(ctx, next); err != nil {
			return err
		}
	}
	if drop != keepsTask || !says {
		switch drop {
		case dropWaitReplaced:
			m.log.Info("supervise: the wait-time task's declaration, session or run changed; dropped without delivery", "delivery", p.ID, "wait", p.WaitID)
		case dropUpdateAsk:
			round, _ := updateRoundOf(p.ID)
			m.log.Info("supervise: this task is an ask an older daemon queued for an update round; it is dropped and never sent",
				"delivery", p.ID, "asked", round, "round", m.claim.UpdateRound, "left", m.claim.UpdateLeftRound)
		case dropSpentRelaunch:
			m.log.Info("supervise: the daemon's own delivery of a relaunch's record has nothing to say, since that record no longer tells; it is dropped rather than sent",
				"delivery", p.ID, "cause", m.claim.EndedWork.Cause, "ended", m.claim.EndedWork.Generation, "toldBy", m.claim.EndedWork.ToldBy)
		case dropLookEnded:
			m.log.Info("supervise: the production check look this task was queued for no longer holds; it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue, "look", p.CheckLook.Look)
		case dropRetroWakeTaken:
			m.log.Info("supervise: this task is a retro's wake of the tree root's architect, and its tree takes that wake no more (it runs again, or the hour after its last retro after a close ended has passed); it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue)
		case dropRetroTaskLeft:
			m.log.Info("supervise: this task is the task of a retro of no phase that no longer holds (its retro ended by its report, its bound, a todo, the merger's return, or a next change's start); it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue, "run", p.RetroRun)
		case dropPhaseLeft:
			m.log.Info("supervise: the issue has left the phase, run or entry this task was queued for; it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue, "queuedFor", p.Phase, "entry", p.Entry)
		default:
			m.log.Info("supervise: this task was queued for news of the approved design and none of it stands now; it is retired rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue)
		}
		if err := m.retirePending(ctx); err != nil {
			return err
		}
		if err := m.answerAskFirstAfterDrop(ctx); err != nil {
			return err
		}
		return m.relaunchAfterDrop(ctx)
	}
	// Nothing is sent to a process under a session its claim does not hold (holdRecorded, plan E's
	// t-e-54): a claim the boot could not suspend, its stop refused, keeps its live process, and a
	// task sent to it would put that process to work under another claim's session, or one no claim
	// holds (review round 12 of #4220). The task waits, unsent and charged nothing, and the next
	// decision asks again, so an operator's settle of the name sends it. A store that does not
	// answer sends nothing either. For a claim holding its session this asks the store once per
	// session (Machine.heldNames). The check comes before both sends below: a root architect's task
	// of a run (asksRoot), whose narrowing (currentRootTask) waits on it too, and every other task, a
	// task that carries news and a task of news alone among them. The news render above
	// (currentNews) rewrites the delivery and sends nothing.
	if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
		var refusal claim.Refusal
		switch {
		case !errors.As(err, &refusal):
			m.log.Warn("supervise: the store did not answer whether this claim holds its session; the task waits", "delivery", p.ID, "error", err)
		case m.unheldDelivery != p.ID:
			m.unheldDelivery = p.ID
			m.log.Error("supervise: this claim records a session it does not hold, so no task is sent to its process; the task waits until the claim holds it: an operator gives the claim a new session, or records it as the rightful holder of a name held for none",
				"delivery", p.ID, "session", m.claim.Session, "error", err)
		}
		return nil
	}
	// A root architect's task of a run (asksRoot) is one of the two deliveries the question a
	// restart left never answers (the other is below): such a task may be one nobody has ever
	// sent — it is held on the claim while its root has no architect to hear it, across restarts —
	// and the decisions it names are held by this delivery and told at its confirmation, so a turn
	// of the agent's own taken for this task's would confirm it unsent and tell a person's decision
	// to nobody. The question is resolved here rather than asked: while the root does not hear,
	// the task stays pending and unconfirmed and nothing is sent; once the root hears, it is sent.
	// A send can meet an agent still in a turn of its own, which answers it busy and leaves the
	// task waiting, charged nothing, with the claim recorded working for that turn (refused,
	// recordBusyTurn), and the turn's end sends it again: sending again is the lesser fault of the
	// two. Its phase check always holds — such a task names no phase — so a dropped task is never
	// this one.
	if m.asksRoot(*p) {
		m.askFirst = false
		hears, err := m.rootHears(ctx, *p)
		if err != nil {
			return err
		}
		if !hears {
			m.log.Info("supervise: the root of this task's tree has no architect to hear it; the task stays pending",
				"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
			return nil
		}
		sends, err := m.currentRootTask(ctx)
		if err != nil {
			return err
		}
		if !sends {
			return m.relaunchAfterDrop(ctx)
		}
		return m.startSend(ctx, conn, commits)
	}
	// The question a restart left — whether the turn the agent may be in is the pending
	// delivery's — is asked once, here. Left armed, it would make the next task the running
	// turn's: confirmed, never prompted. A turn of the agent's own moves the claim to working and
	// confirms the delivery the earlier daemon sent, which is the turn's own task or another
	// input's, so that confirmation waits for the task's own result (confirmByQuestion).
	// An agent that cannot say is taken as not streaming here: sending under the same id is what
	// the shim's dedupe and the next agent_start make safe.
	//
	// A task carrying news of the approved design that no acknowledged prompt carried (unsentNews)
	// is resolved here rather than asked, as a root architect's task of a run is above: no earlier
	// daemon's prompt of it reached the agent, so the turn the agent is in is not its turn, and its
	// confirmation would record news no prompt carried as taken. It is sent. An agent in a turn of
	// its own answers busy, which leaves it waiting, charged nothing, with the claim recorded
	// working for that turn (refused, recordBusyTurn), and the turn's end sends it again. A task an
	// earlier daemon's prompt did carry is asked about, and the agent's turn confirms it with the one
	// rule's news over the restored record of the shim's copy (turnAnswers, acknowledgedNews,
	// creditNews): the news every prompt of the id carried to that process, or none where two of
	// them differed, never the news the send above rendered again.
	//
	// A task of a next change, written before the generation's start at the branch ran, whose
	// start of the working copy no answer was kept for (unsentStart) is resolved the same way: it
	// is sent, and its send starts the working copy first unless the issue's mark says the
	// generation's start already ran. An earlier daemon's send of it may have reached its prompt
	// all the same — a crash took that daemon between the prompt and the write of the start's
	// answer, or the send found the mark standing and started nothing, which keeps no answer — and
	// then this send goes under the same id, which the shim answers without a second turn
	// (shimwire's Dedupe), so the resend does no harm. Where no prompt of it reached the agent, its
	// confirmation would retire a task nobody sent over a working copy still at the previous
	// change: of the two faults, the resend is the one that loses nothing. Its start is not run
	// under a turn of the agent's own, as a send that meets such a turn otherwise would be, since
	// the start puts the working copy on the branch's tree, under the files of the turn the agent
	// is in. So the agent is asked before the start, as before an adoption (adoptionHeld), and a
	// turn of its own is recorded working (recordAgentTurn): the task waits, unconfirmed and
	// unstarted, and the turn's end starts it and sends it.
	restarted := m.askFirst
	askAgent := restarted && !m.askFirstNeverTakes(ctx, *p)
	m.askFirst = false
	if askAgent {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			// The agent's answer is the daemon's first word of the turn. The turn this claim is
			// put in is dated and logged before the write that records it (startTurn,
			// Claim.LastTurnStart), as turnStarted logs its own: a line written after the write
			// would say nothing of the turn whose write failed.
			m.claim.State = StateWorking
			m.startTurn(p.ID)
			m.log.Info("supervise: the agent is in a turn; confirming the delivery an earlier daemon sent", "delivery", p.ID)
			news, carried, _ := m.turnAnswers(ctx)
			return m.confirmByQuestion(ctx, news, carried)
		}
	}
	// The roles of an issue can share a working copy, so a phase task that adopts its task's
	// working copy, and a task that must still start that working copy at its issue's branch
	// (Delivery.StartAt), waits while another claim of the issue is in a turn there, other than an
	// architect's, or sending there, while this claim reports background work running in any copy,
	// or while this claim's own agent says it is in a turn (adoptionHeld). Another claim's
	// background work holds nothing, so the end of each turn of another claim sends the task. The
	// task that owes its start is held whatever adopts answers: the start moves that working copy
	// too, and the branch moved whether or not this daemon mints the role's identity. A turn or send
	// hold past issueHoldTold tells the architect once (heldBehindIssue); both turn and background
	// holds also use AdoptionBackgroundLimit. A task that gets past this check ends the hold it had.
	if m.adopts(*p, commits) || p.StartAt.owed() {
		held, err := m.adoptionHeld(ctx, conn, *p, askAgent)
		if err != nil || held {
			return err
		}
	}
	m.issueHold = issueHold{}
	// A resume task is written at its send, wherever that send is decided: one on a daemon that
	// wires no answer to RootHears is still written from the record first (currentRootTask), since
	// the text it was queued with holds no resume, only the news its start carries or nothing at
	// all (Delivery.Resume).
	if len(p.Resume) > 0 {
		sends, err := m.currentRootTask(ctx)
		if err != nil || !sends {
			return err
		}
	}
	if m.deps.WaitHolds != nil {
		holds, err := m.deps.WaitHolds(ctx, m.claim, *p)
		if err != nil || holds {
			return err
		}
	}
	return m.startSend(ctx, conn, commits)
}

// taskDrop is which of sendPending's drops takes a pending task rather than send it, of those
// that read nothing of the task's text, or keepsTask for none (pendingDrop).
type taskDrop int

const (
	keepsTask taskDrop = iota
	// dropUpdateAsk is an older daemon's ask of an update round, whichever round it names, which
	// is never the claim's to send; its issue's phase is not asked about.
	dropUpdateAsk
	// dropSpentRelaunch is the daemon's own delivery of a relaunch's record whose record no longer
	// tells (EndedWork.Tells), whose sentence is all it carries; it names no phase either.
	dropSpentRelaunch
	// dropPhaseLeft is a task of a step that no longer stands: its run ended, its task is held or
	// stopped, its issue moved to another run, or a later entry of its step superseded it
	// (stepStands).
	dropPhaseLeft
	// dropLookEnded is the task of a production check look that no longer holds (lookHolds).
	dropLookEnded
	// dropRetroWakeTaken is the task of a retro's wake its tree takes no more (retroWakeHolds).
	dropRetroWakeTaken
	// dropRetroTaskLeft is the task of a retro of no phase that its issue no longer takes
	// (retroAfterCloseHolds): its retro ended, by its report, its bound, a todo, the merger's return
	// or a next change's start.
	dropRetroTaskLeft
	// dropWaitReplaced is a timer task whose declaration, session or run changed.
	dropWaitReplaced
)

// pendingDrop is which of sendPending's drops applies to p, the claim's pending task, asked in
// the order sendPending asks them, so that the first that applies is the one it names: the two
// that read nothing (dropUpdateAsk, dropSpentRelaunch), then the four fences that read the
// issue's record, each asked only of a task the ones before it keep. keepsTask is a task no drop
// takes, which sendPending still renders and may retire for news that no longer stands
// (currentNews), a rewrite of the task that only a task of news alone can end in nothing. The
// error is a fence's read, with no drop decided. It is the one statement of these drops: the
// launch that goes on for a held task over a start its issue left asks it too (pendingWorkHolds).
func (m *Machine) pendingDrop(ctx context.Context, p Delivery) (taskDrop, error) {
	if _, asks := updateRoundOf(p.ID); asks {
		return dropUpdateAsk, nil
	}
	if p.Relaunch() && !m.claim.EndedWork.Tells() {
		return dropSpentRelaunch, nil
	}
	if p.WaitID != "" && m.deps.WaitTaskCurrent != nil {
		current, err := m.deps.WaitTaskCurrent(ctx, m.claim, p.WaitID)
		if err != nil {
			return keepsTask, err
		}
		if !current {
			return dropWaitReplaced, nil
		}
	}
	drop, err := m.deadPendingDrop(ctx, p)
	if err != nil || drop != keepsTask {
		return drop, err
	}
	var holds bool
	if p.RetroWake() {
		if holds, err = m.retroWakeHolds(ctx); err != nil {
			return keepsTask, err
		}
		if !holds {
			return dropRetroWakeTaken, nil
		}
	}
	if p.RetroRun > 0 {
		if holds, err = m.retroAfterCloseHolds(ctx, p); err != nil {
			return keepsTask, err
		}
		if !holds {
			return dropRetroTaskLeft, nil
		}
	}
	return keepsTask, nil
}

// deadPendingDrop is which of pendingDrop's drops of a task whose work the issue's record says is
// over applies to p: dropPhaseLeft where the step p was queued for no longer stands (stepStands),
// then dropLookEnded where p's production check look no longer holds (lookHolds), or keepsTask for
// neither. The error is a fence's read, with no drop decided. pendingDrop asks it in its own order,
// and queue asks it of an untaken pending task a newer task would otherwise wait behind.
func (m *Machine) deadPendingDrop(ctx context.Context, p Delivery) (taskDrop, error) {
	holds, err := m.stepStands(ctx, p)
	if err != nil {
		return keepsTask, err
	}
	if !holds {
		return dropPhaseLeft, nil
	}
	if holds, err = m.lookHolds(ctx, p); err != nil {
		return keepsTask, err
	}
	if !holds {
		return dropLookEnded, nil
	}
	return keepsTask, nil
}

// asksRoot says whether a delivery's send waits on whether the root of this claim's tree has an
// architect to hear it (rootHears): a root architect's task of a run — it names no phase and a
// run, and the claim is its tree's root — on a daemon with a workflow to answer for it. It is also
// one of the two deliveries the question a restart left cannot confirm by itself
// (askFirstNeverTakes, table.go's turnStarted): a task nobody has sent is no task in flight.
func (m *Machine) asksRoot(d Delivery) bool {
	return m.deps.RootHears != nil && d.Phase == "" && d.Generation != 0 && m.claim.treeRoot()
}

// unsentNews says whether d carries news of the approved design (Delivery.News) that no
// acknowledged prompt carried (Delivery.Carried). The write that records its confirmation makes
// what the prompt its turn answers carried the delivery's credit, its items and the opening it
// carried (the claim store reads the copy a confirmed row holds, design_news_told_in, and folds it
// once the turn's result says it ran, settleDesignNews), so its confirmation must come from a turn
// that such a prompt started. The mark is the copy, not Delivery.Prompted: Prompted is set as the
// send goes out, before the send adopts the working copy and mints its identity, so a send whose
// adoption was refused (runtime.ErrAdoptRefused) or whose mint failed
// (runtime.ErrIdentityUnavailable) is Prompted with no prompt ever sent, where the copy is written
// only at Oh My Pi's acknowledgement (acked). A restart that left such a task pending knows that no
// earlier daemon's prompt of it reached the agent, so the question that restart left (askFirst)
// never takes a turn of the agent's own for it, at the send (sendPending) or at a turn's start
// (beginTurn). The copy is persisted at that acknowledgement, so a prompt acknowledged just before
// a crash reads as never sent and the news is sent a second time: of the two faults, that is the
// one that loses nothing.
func unsentNews(d Delivery) bool { return len(d.News) > 0 && len(d.Carried) == 0 }

// unsentStart says whether d is a task of a next change, written before the generation's start at
// the branch ran, whose start of the working copy there no answer was kept for (Delivery.StartAt,
// owed). The answer is kept on the task the moment the send's start ran, before its prompt
// (startRan), and written with the task's next write: the claim's next decision writes it with
// the claim (settle), which is the send's outcome where no decision comes first, or leftEdits
// writes it with the adoption's commits. So a restart that finds none knows that no earlier
// daemon's prompt of the task reached the agent, unless a crash took the daemon between the prompt
// and that write, or the send found the issue's mark of the generation's start standing and
// started nothing, which keeps no answer (Deps.BranchStarted). Then the task is sent a second time
// under the same id, which the shim answers without a second turn, and its send finds that mark
// standing, since a send that runs the start writes it before its prompt, and starts nothing: of
// the two faults, that is the one that loses nothing. A restart that finds an answer knows nothing
// of the prompt either way, since a decision made while the send is out can write the answer
// before the prompt goes; a task that adopts is confirmed by a turn of the agent's own only once a
// prompt of it was acknowledged (askFirstNeverTakes).
func unsentStart(d Delivery) bool { return d.StartAt.owed() }

// unacknowledgedLook says whether d is a production check look task that no prompt of its own
// carried to an acknowledgement (DeliveredAt is zero). A restart that left such a task pending
// knows no prompt of it was acknowledged by the agent, so askFirst never takes a running turn
// (such as a previous look's late turn) for this look's turn.
func unacknowledgedLook(d Delivery) bool { return d.CheckLook.Look > 0 && d.DeliveredAt.IsZero() }

// askFirstNeverTakes says whether a turn the agent started by itself is never taken for d's turn
// by the question a restart left (askFirst): a root architect's task of a run (asksRoot), which
// may be a task nobody has sent, a task carrying news no acknowledged prompt carried
// (unsentNews), a task of a next change, written before the generation's start at the branch ran,
// whose start no answer was kept for (unsentStart), a production check look task no prompt of its
// own carried to an acknowledgement (unacknowledgedLook), and an adopting phase task or a review
// role's phase task (plan.ReviewWorker) no prompt carried to an acknowledgement. The
// confirmation of each of the first three tells something — a person's decisions, the news, a
// task over a working copy it started — so only a turn a send of this machine's own started may
// confirm it. The last two read the definition of the claim's role on its issue (roleCommits);
// where the store does not answer, the question takes no turn for the task, which goes again: a
// resend loses nothing, and the shim answers one its prompt already reached from its record.
func (m *Machine) askFirstNeverTakes(ctx context.Context, d Delivery) bool {
	if m.asksRoot(d) || unsentNews(d) || unsentStart(d) || unacknowledgedLook(d) {
		return true
	}
	if d.Phase == "" || !d.DeliveredAt.IsZero() {
		return false
	}
	commits, err := m.roleCommits(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the question a restart left takes no turn for its phase task, which goes again",
			"delivery", d.ID, "error", err)
		return true
	}
	return m.adopts(d, commits) || plan.ReviewWorker(m.claim.Role, commits)
}

// rootHears asks whether the root of this claim's tree has an architect to hear the task now
// (Deps.RootHears). Only a root architect's task of a run is put to the answer (asksRoot): it names
// no phase, so the phase check never drops it, and the decisions it names are told at its own
// confirmation, so a prompt while the tree is parked, lingering or waiting for its slot would tell
// them to an architect no run of the root owns. Every other delivery — a phase worker's, an
// operator's, a production check's look, the controller's start message — is sent as it always was,
// and a daemon with no workflow configured supplies no answer, where every delivery is sent.
func (m *Machine) rootHears(ctx context.Context, d Delivery) (bool, error) {
	if !m.asksRoot(d) {
		return true, nil
	}
	hears, err := m.deps.RootHears(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read whether the root of %s has an architect to hear its task: %w", m.claim.Token, err)
	}
	return hears, nil
}

// currentRootTask writes the held task back to what it says now (Deps.RootTask) and answers
// whether there is still a task to send. Such a task names decisions this delivery holds, and each
// item it names can stop being this task's to tell while the task waited. It can stand no longer:
// the person's later word superseded a decision or the kept approval, or the step's gate stands
// open while it holds the kept approval, opened by the person's approval or by an ancestor's
// approval beside which the gate keeps the person's apart, so the answer drops it from the task. Or
// the kept approval stands while the step's gate does not stand open, but the step was told open
// and a newer version of its document owes its digest: nothing is owed for it while the step is
// told open, so the answer drops it from the task as well, and since nothing ended it, releases
// this delivery's hold on it, which leaves it kept for the tree's next start or ready to name once
// that digest has the step told closed. Or an issue one of the decisions was decided on can have
// left this claim's tree: the tree it stands in now owes the person that answer, so the answer
// drops it from the task, releases this delivery's hold on it and writes that tree's architect a
// catch-up naming it. This is where the task stops naming it, because it is the machine that owns
// the pending delivery: the hand-over commits in a transaction of the admission's own, with no
// lock on this claim, and a task rewritten there would be overwritten by the machine's next write
// of what memory still held. An item that stays can be told otherwise now as well, such as the
// kept approval at a later version of its document, so a rewrite can drop nothing, and the one
// line a rewrite logs is true of both.
//
// A task left naming nothing is retired rather than sent: there is nothing to tell this architect,
// and the start row that queued it is recorded on the claim (Claim.DeliveredRows), so no retry
// gives it again. A task that carries news of the approved design is narrowed in the start's own
// text, which its news follows, and the answer renders both again through the one render a send of
// news goes through, so the news it carries is exactly what its text names and no later send
// renders a released decision from the text the start wrote. The id is kept (Delivery): a send
// under it that reached the agent before is one the shim answers from its record, so the agent
// keeps the text it read then, and the news a confirmation credits is what the shim's record
// carries (Machine.shimCopy). The narrowed task is persisted before it is sent, so a restart reads
// the same task this send carried.
func (m *Machine) currentRootTask(ctx context.Context) (bool, error) {
	p := m.claim.Pending
	if m.deps.RootTask == nil {
		return true, nil
	}
	task, kept, news, err := m.deps.RootTask(ctx, m.claim, *p)
	if err != nil {
		return false, fmt.Errorf("read what the task held for %s says now: %w", m.claim.Token, err)
	}
	if task == p.Task && bytes.Equal(kept, p.Kept) && bytes.Equal(news, p.News) {
		return true, nil
	}
	if task == "" {
		m.log.Info("supervise: nothing this held task named is this tree's to tell now; it is retired rather than sent",
			"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
		return false, m.retirePending(ctx)
	}
	if err := m.rewritePending(ctx, task, kept, news); err != nil {
		return false, err
	}
	if len(p.Resume) > 0 {
		m.log.Info("supervise: the resume task is written from the record as it stands at this send",
			"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
		return true, nil
	}
	m.log.Info("supervise: this held task is written again as the record stands at this send, without any item that is no longer this tree's to tell now",
		"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
	return true, nil
}

// rewritePending writes the pending delivery back with task as its text, and kept and news as the
// decisions and the news it carries, then holds that delivery in memory: the one persist-and-swap
// of a held task read again at its send (currentRootTask, currentTaskText for a task that carries
// no news, currentNews, currentWorkingCopy), each of which keeps its own rule for when to rewrite
// and when to retire. Its callers render the task's text and its news together, so news is always
// what task names. The write comes first, so a restart reads the task the send that follows
// carries, and a failed write leaves memory as the record holds it.
func (m *Machine) rewritePending(ctx context.Context, task string, kept, news []byte) error {
	next := *m.claim.Pending
	next.Task, next.Kept, next.News = task, kept, news
	err := m.putDelivery(ctx, next)
	if m.saved(m.writeFailed("PutDelivery", err)) != nil {
		return err
	}
	*m.claim.Pending = next
	return nil
}

// currentTaskText is a worker's held task with the text of its task's block as the plan gives it
// now (Deps.TaskText), before the news it carries is rendered again from the start's own text
// (currentNews). The task is a phase worker's start, or the task of a retro of no phase
// (Delivery.RetroRun): the retro beside the merge, which the pass of the task's last step gives
// the implementer, or the retro after a close. A later version of the plan can change only the
// text of a running task, and the claim of the step that runs holds the start task it was given:
// the task waits for its send, or a turn of it was cut off and the task was taken back
// (interrupted), and the send that follows goes to the relaunched agent, which can be a fresh
// session. That send carries the text the plan holds now, and no send is made for the version
// itself. This is where the task is rewritten, because it is the machine that owns the pending
// delivery: the version commits in a transaction of the workflow's, with no lock on this claim,
// and a task rewritten there would be overwritten by the machine's next write of what memory still
// held.
//
// A task that carries no news is written back here (rewritePending). A task that carries news is
// answered with the news rewritten, and is not written: its text is rendered from that news, and
// currentNews renders it and writes the two together, so no failure between them leaves a task
// on record whose news its text does not name.
//
// The id is kept, as every rewrite of the task keeps it (Delivery): a send under that id that
// reached the agent before is one the shim answers from its record, and the agent then keeps the
// start task it already read. A task taken back from a turn its process could not finish goes to
// the relaunched process, whose shim holds no record, so that send is a real prompt.
//
// The retro's task ends with the owner's part, as a step's start does (workflow's retroTask), and
// it waits as a step's start waits: for the ready of the process its start brings back (an
// implementer an idle release suspended is resumed), or behind a turn of another task. A version
// taken meanwhile reaches that task here and nowhere else. It names no phase, and the run whose
// plan Deps.TaskText reads for it is the retro's own (Delivery.RetroRun). Every other delivery
// that names no phase or no run is no worker's start and is answered as it is: an operator's own,
// and the daemon's own delivery of a relaunch's record (Delivery.Relaunch), which queueRelaunch
// queues with no phase, no run and no retro run.
func (m *Machine) currentTaskText(ctx context.Context) (Delivery, error) {
	p := m.claim.Pending
	if m.deps.TaskText == nil || (p.RetroRun == 0 && (p.Phase == "" || p.Generation == 0)) {
		return *p, nil
	}
	task, news, err := m.deps.TaskText(ctx, m.claim, *p)
	if err != nil {
		return Delivery{}, fmt.Errorf("read the text of the task of %s's held task now: %w", m.claim.Token, err)
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return *p, nil
	}
	m.log.Info("supervise: a later version of the plan changed the text of this held task's task; the task is sent with it",
		"delivery", p.ID, "issue", m.claim.Issue, "phase", p.Phase, "run", p.Generation, "retroRun", p.RetroRun)
	if len(p.News) > 0 {
		next := *p
		next.Task, next.News = task, news
		return next, nil
	}
	if err := m.rewritePending(ctx, task, p.Kept, news); err != nil {
		return Delivery{}, err
	}
	return *m.claim.Pending, nil
}

// currentNews writes a task that carries news of the approved design back to what it says now
// (Deps.DesignNews) and answers whether it still has anything to say. Such a task was composed
// from the record when the start that queued it ran, and the record can move while it waits: the
// gate it names can close again, a later approval can replace an item it tells, and another
// delivery's confirmation can tell it first. So the text is rendered again here, where the machine
// owns the pending delivery, at every send — a send refused busy is rendered again when it is sent
// again — and what the answer no longer carries goes from the delivery as well as from the text,
// so the next prompt carries what the record owes now.
//
// What this renders is not what a confirmation credits. The confirmation credits what the prompt
// its turn answers carried (Delivery.Carried, turnAnswers), written as that prompt is
// acknowledged: a render here that adds an opening, before the restart's question is asked or for
// a resend Oh My Pi answers busy, adds nothing to the copy of a prompt that went out before it.
//
// A rewrite keeps the id (Delivery), so one id can carry two renderings of the news, and the shim
// answers a send under an id it already holds from its own record, without forwarding it to Oh My
// Pi (shimwire's Dedupe): the acknowledgement of such a resend is the first send's, and the agent
// read the first send's text — after a restart whose question finds the agent out of the turn, or
// after the answer to the first send was lost on the way back and the reconnect's hello sends the
// task again. So the news an acknowledgement records is not the rendering this send carries but
// what the shim's record of the id carries, as far as this machine knows it (Machine.shimCopy,
// creditNews): the rendering every prompt of the id written to this process carried, or none where
// two of them carried different renderings. A copy it cannot say credits nothing, and the news is
// told again: told twice, never not at all.
//
// A task queued for its news alone that is left with nothing to say is not sent, and the answer
// is false: sendPending retires it through the one exit every drop leaves by, which answers the
// question a restart left for it (answerAskFirstAfterDrop) and gives a claim that drop leaves
// holding nothing the delivery of its untold record of the last let-go (relaunchAfterDrop). The
// rewritten task is persisted before it is sent, so a restart reads the task this send carried. A
// task that carries no news is never asked about, and every task holds where nothing answers
// (Deps.DesignNews nil).
//
// d is the held task as currentTaskText answers it, whose news can carry a later text of the
// task's block that nothing wrote yet: the render reads it from d, and the one write here saves the
// text and the news together.
//
// Nor is a resume task (Delivery.Resume) asked here: the start queued it with no text of its own,
// so the news it carries follows an empty text, and a render of that alone would send the news
// without the resume, or read a resume whose news no longer stands as a task with nothing to say.
// Every send of it renders its text from the record first (currentRootTask, Deps.RootTask), and
// the news after that text in the same answer, so the one render of its news is there.
func (m *Machine) currentNews(ctx context.Context, d Delivery) (bool, error) {
	p := m.claim.Pending
	if m.deps.DesignNews == nil || len(d.News) == 0 || len(d.Resume) > 0 {
		return true, nil
	}
	task, news, err := m.deps.DesignNews(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read what the news task held for %s says now: %w", m.claim.Token, err)
	}
	if task == "" {
		return false, nil
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return true, nil
	}
	if err := m.rewritePending(ctx, task, p.Kept, news); err != nil {
		return false, err
	}
	m.log.Info("supervise: the news this task carries was read again from the record; the task is sent as it reads now",
		"delivery", p.ID, "issue", m.claim.Issue)
	return true, nil
}

// answerAskFirstAfterDrop answers the question a restart armed for a delivery that is now gone
// (askFirst), and every drop of a delivery runs it in the same step as the drop: sendPending's
// six — the task its issue's phase has left behind, an older daemon's ask of an update round,
// the daemon's own delivery of a relaunch's record that no longer tells, the task queued for news
// of which nothing stands now (currentNews), the task of a retro's wake its tree takes no more
// and the task of a retro of no phase that no longer holds — the retirement's (machine.go's
// retire), the retirement of the task of a phase the workflow stopped (RetireStoppedTask), and
// dropUpdateTask, which makes it of its own for the three drops a round that is over makes
// through it (leaveRound, endPodUpdate, openPodUpdate's round switch). The one drop that does not
// run it is currentRootTask's retirement of a root architect's held task that names nothing any
// more: sendPending's asksRoot branch clears askFirst before it, without asking, so no question is
// left to answer. Left armed over nothing pending, the question would make the claim's next task
// the running turn's — confirmed by a turn of another cause, never prompted, and retired unsent by
// that turn's end — and the worker would never receive that task at all.
//
// It asks what a send would have asked, and confirms nothing: no delivery is left to confirm, so
// an agent the ask finds in a turn only moves the claim to working, dated from the answer
// (Claim.LastTurnStart), and the claim is written. The ask is worth making with nothing pending
// because the claim's state is the daemon's record of whether its agent is busy, and the drop
// does not make that record current: discarded instead, the claim stays ready while its agent
// works, and the task that follows the dropped one is prompted into a busy agent, whose busy
// answer is what then records the claim working (recordBusyTurn). The turn is nobody's task's
// either way, and the next task waits for it to end.
//
// An agent that cannot say, and a claim whose shim is not connected, are taken as not streaming:
// the mark goes all the same, since it is the dropped delivery's, and one busy answer is what a
// send into a turn this daemon could not read costs, since that answer records the turn.
//
// Two claims are answered nothing. One that still holds a delivery is one no drop left empty: the
// question is that delivery's, and sendPending asks it against that delivery. A working claim's
// question is its turn's rather than its task's — no daemon ever sent the task a drop takes from a
// claim that is not ready or idle — and askTurnOver and turnEnded answer it there, where an agent
// that is not streaming ends the turn rather than leaving a working claim nobody watches.
func (m *Machine) answerAskFirstAfterDrop(ctx context.Context) error {
	if !m.askFirst || m.claim.Pending != nil {
		return nil
	}
	if state := m.claim.State; state != StateReady && state != StateIdle {
		return nil
	}
	m.askFirst = false
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return nil
	}
	if streaming, _ := m.streaming(ctx, conn); !streaming {
		return nil
	}
	m.log.Info("supervise: the agent is in a turn of its own after its task was dropped")
	m.claim.State = StateWorking
	// The guard above has already established that the claim holds no delivery, so this turn is
	// no task's and the line names none. The turn is dated from the agent's answer, the daemon's
	// first word of it (startTurn, Claim.LastTurnStart), before the write, as the others are.
	m.startTurn("")
	return m.persist(ctx)
}

// dropPending retires the pending delivery (retirePending) and answers the question a restart
// armed for it (answerAskFirstAfterDrop), in that order, which is what every replacement of a
// pending task by a newer one does: replaceOwedTask for the task a provider error took back and
// for the relaunch's record, and queue for a root architect's task a newer entry supersedes
// (supersedes). The answer comes after the retirement because it asks only of a claim holding
// nothing, so the newer task queued next is never taken for the running turn's.
func (m *Machine) dropPending(ctx context.Context) error {
	if err := m.retirePending(ctx); err != nil {
		return err
	}
	return m.answerAskFirstAfterDrop(ctx)
}

// ErrTaskSending is RetireStoppedTask finding the task it would retire on its way to the agent
// (Machine.send): the prompt is already leaving, so the retirement waits for the send to settle
// and is asked again, when the task is either confirmed by the turn it started or back as
// unsent, and either way retired then.
var ErrTaskSending = wait.New("the task is on its way to the agent")

// RetireStoppedTask retires the task this claim holds for phase p of run generation, at an entry
// no later than entry (0 for a stop that names no entry), and answers whether it held one. It is
// the retirement of the task of a phase the workflow stopped under its worker: the admission
// pass's move of a parent into awaiting_children, which holds that phase's start on the record
// and gives it back later on an entry of its own (internal/workflow's StopForChildren and
// ReturnFromChildren). Its one caller is the outbox, which runs the move's `retire_task` row
// (internal/daemon's outbox).
//
// The task goes whether or not a turn has taken it. Unsent, every send already drops it while
// the issue waits (sendPending asks StepStands first), but the return puts the issue back in that
// same phase at the same run, where the step stands again, and a task held back the whole
// wait — behind a suspension, an answered update round, a paced launch, a stale plugin or a turn
// that outlives the wait — would then reach the worker before the return's own start is given
// its slot. Taken, the turn that took it runs on, and a death that takes it back marked
// interrupted would send it again the same way. So it goes here, as a newer task retires one a
// turn has taken (queue), and the claim keeps its state, its turn and its session: the task is
// stale, not the agent.
//
// A task of another phase or run, one of a later entry — the return's own start, should it reach
// the claim before this row runs — and a task of no phase (an operator's own, an architect's, the
// daemon's own delivery of a relaunch's record) are not this phase's work and are left where they
// are. A task on its way to the agent is answered ErrTaskSending and retired when the outbox runs
// the row again.
//
// The retirement holds to the rules a busy answer, a late turn and a relaunch's record keep. The
// prompts the task waited on a result for go with it (retirePending, Machine.outstanding), and so
// does the wait for the turn of a prompt Oh My Pi acknowledged and has not started (TimerTurn).
// That wait names the retired id, so its timer is fenced out when it fires and never clears it;
// left armed, it would hold every later send of the claim (sendPending) and take the late turn of
// the retired prompt for the next task's (beginTurn). That late turn once it starts, and the turn
// a busy answer recorded the claim working for (recordBusyTurn), are then no task's turn, and the
// end of each sends the next task.
//
// Where this task's confirmation is in doubt, what it told goes back to untold before the
// retirement (untellInFlight states the rule), including LeftEdits, whose next adoption's commits
// join the untold record rather than taking its place.
//
// A record that tells after the retirement, untold so or never told, is handled as at each of
// sendPending's drops (relaunchAfterDrop): the claim, which holds nothing now, is given the
// daemon's own delivery of the record of the last let-go and sent it, since the task that would
// have carried the sentence in front of itself is gone. That delivery names no phase, so this row
// never retires it. The abandoned session's sentence opens the next prompt the claim is sent, as
// it opens every prompt while it tells (Delivery.message).
func (m *Machine) RetireStoppedTask(ctx context.Context, p phase.Phase, generation uint64, entry int64) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "RetireStoppedTask"
	if err := m.rereadWait(); err != nil {
		return false, err
	}
	d := m.claim.Pending
	if d == nil || d.Phase == "" || d.Phase != p || d.Generation != generation || (entry > 0 && d.Entry > entry) {
		return false, nil
	}
	if m.send != nil {
		return false, ErrTaskSending
	}
	m.log.Info("supervise: the workflow stopped the phase this task was queued for; it is retired rather than kept",
		"delivery", d.ID, "issue", m.claim.Issue, "phase", p, "entry", d.Entry, "confirmed", !d.ConfirmedAt.IsZero(),
		"outstanding", m.outstanding)
	m.untellInFlight()
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	if err := m.answerAskFirstAfterDrop(ctx); err != nil {
		return true, err
	}
	return true, m.relaunchAfterDrop(ctx)
}

// RetireLookTask retires the pending task of look when the look fence rejects it, and answers
// whether it retired one. It runs in every state of a claim (suspended, failed, idle included).
// It answers ErrTaskSending while a send of that task is in flight, leaves a confirmed task to
// settle at its turn's end, and otherwise retires the task, disarms TimerTurn, clears the
// answer kept for its wait (waitAnswer), answers the restart's question and gives a claim left
// holding nothing its relaunch record.
//
// When reported is true, it also writes look as ServingCheckLook when newer than the one the
// claim holds, retires look's unconfirmed task as served, and clears Budgets.PromptFailures and
// Budgets.PromptRetires in one line — whatever else the claim holds (a new run's testing task or
// a confirmed task included). A report that also closes the check queues one row with reported
// true and one with reported false, and both orders leave the same end state.
func (m *Machine) RetireLookTask(ctx context.Context, look CheckLook, reported bool) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "RetireLookTask"

	retire := false
	if d := m.claim.Pending; d != nil && d.CheckLook.same(look) && d.ConfirmedAt.IsZero() {
		holds, err := m.lookHolds(ctx, *d)
		if err != nil {
			return false, err
		}
		if !holds {
			if m.send != nil {
				return false, ErrTaskSending
			}
			retire = true
		}
	}

	claimChanged := false
	if reported {
		if look.newerThan(m.claim.ServingCheckLook) {
			m.claim.ServingCheckLook = look
			claimChanged = true
		}
		before := m.claim.Budgets
		m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
		if m.claim.Budgets != before {
			claimChanged = true
		}
	}

	if !retire {
		if claimChanged {
			return false, m.persist(ctx)
		}
		return false, nil
	}

	d := m.claim.Pending
	m.log.Info("supervise: the production check look this task was queued for ended; it is retired rather than kept",
		"delivery", d.ID, "issue", m.claim.Issue, "look", look.Look, "reported", reported, "outstanding", m.outstanding)
	retired, err := m.retireEndedTask(ctx)
	if err != nil {
		if !retired && claimChanged {
			m.oweWrite("RetireDelivery", err)
		}
		return retired, err
	}
	return true, m.relaunchAfterDrop(ctx)
}

// retireEndedTask retires an unconfirmed pending task whose phase, look or retro no longer holds,
// and the claim's waits on it: the retirement (retirePending), then the turn timer, the answer kept
// for the task's wait (waitAnswer) and the question a restart armed for it (answerAskFirstAfterDrop),
// in that order. retired says whether the retirement landed, so a failure after it is told from a
// failure of the retirement itself. queue runs it for an unconfirmed task whose phase, look or
// retro no longer holds when a newer task arrives, and RetireLookTask for the task of a look the
// workflow ended.
func (m *Machine) retireEndedTask(ctx context.Context) (retired bool, err error) {
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	m.waitAnswer = keptAnswer{}
	return true, m.answerAskFirstAfterDrop(ctx)
}

// relaunchAfterDrop gives a claim that one of sendPending's drops left holding nothing the
// daemon's own delivery of its record of the last let-go (queueRelaunch), when that record still
// tells, and sends it. The ready queues that delivery only for a claim that holds nothing when it
// is ready (finishReady), before the send that ready makes; a held task that send then drops —
// its phase gone, an older daemon's ask of an update round, a task queued for news of the
// approved design alone with nothing left to say (currentNews), or a root architect's held task
// left naming nothing (currentRootTask) — leaves the claim holding nothing, and the sentence
// would wait for whatever task came next. The retirement of the task of a phase the workflow
// stopped (RetireStoppedTask) leaves the claim the same way, and ends the same way.
//
// It runs after the drop's retirement and after the answer to the question a restart armed for
// the dropped delivery (answerAskFirstAfterDrop), which asks only of a claim holding nothing, so
// that question is answered for the dropped delivery and never taken for the new one's. Nothing
// here recurses without end. queue sends nothing for a claim that holds no delivery, and the send
// below drops nothing it queues: the delivery has no phase, no round, no run and no news, so
// neither the phase check, the round's drops nor the read of its news drops it, it asks no root
// (asksRoot), and it is queued only while its record tells, so it is not spent either. A record
// that does not tell queues nothing, and the send then finds nothing to send.
//
// One order costs a turn and loses nothing. A newer task that queue refuses because the claim
// holds an untaken task whose look and phase still hold runs sendPending first (queue), and when
// that send drops the held task (for another cause, such as an older update-round ask or a task of
// news alone with nothing left to say) the delivery queued here takes the slot and goes at once.
// The newer task, retried by its row, then waits for that delivery's turn, as it would behind any
// prompt still outstanding, rather than carrying the sentence in front of itself. The agent reads
// the sentence alone in that turn and the newer task in the next one.
func (m *Machine) relaunchAfterDrop(ctx context.Context) error {
	if err := m.queueRelaunch(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

// stepStands asks whether the step this task was queued for still stands (Deps.StepStands): the
// claim runs an open run of the issue at the task's phase and run whose task is not held. A
// delivery that names no phase is nobody's to drop — an operator's own, an architect's — and is
// never put to the answer at all, so the exemption this package documents is this package's own
// rather than a promise every implementation has to keep. A daemon with no workflow configured
// supplies no answer, and every delivery holds.
func (m *Machine) stepStands(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.StepStands == nil || d.Phase == "" {
		return true, nil
	}
	stands, err := m.deps.StepStands(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read whether the step of %s's task stands: %w", m.claim.Token, err)
	}
	return stands, nil
}

// lookHolds asks whether the production check look this task was queued for still holds
// (Deps.LookHolds). A delivery that names no look (CheckLook.Look <= 0) is never put to the
// answer. A daemon with no workflow configured supplies no answer (Deps.LookHolds == nil), and
// every delivery holds. Otherwise, a look task carrying no look id never holds.
func (m *Machine) lookHolds(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.LookHolds == nil || d.CheckLook.Look <= 0 {
		return true, nil
	}
	if d.LookID == "" {
		return false, nil
	}
	holds, err := m.deps.LookHolds(ctx, m.claim.Issue, d.CheckLook, d.LookID)
	if err != nil {
		return false, fmt.Errorf("read the production check look of %s: %w", m.claim.Token, err)
	}
	return holds, nil
}

// retroWakeHolds asks whether the tree root the claim works still takes the wake of a retro's
// finding whose task the claim holds (Deps.RetroWakeHolds). It is asked only about such a task
// (Delivery.RetroWake). A daemon with no workflow configured supplies no answer, and the task holds.
func (m *Machine) retroWakeHolds(ctx context.Context) (bool, error) {
	if m.deps.RetroWakeHolds == nil {
		return true, nil
	}
	holds, err := m.deps.RetroWakeHolds(ctx, m.claim.Issue)
	if err != nil {
		return false, fmt.Errorf("read whether the tree of %s takes a retro's wake: %w", m.claim.Token, err)
	}
	return holds, nil
}

// retroAfterCloseHolds asks whether the retro of no phase of the claim's issue that d is the task
// of, after the issue's close or beside its merge, on the run it names, is still open and the
// issue still takes its task (Deps.RetroAfterCloseHolds). It is asked only about such a task
// (Delivery.RetroRun). A daemon with no workflow configured supplies no answer, and the task holds.
func (m *Machine) retroAfterCloseHolds(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.RetroAfterCloseHolds == nil {
		return true, nil
	}
	holds, err := m.deps.RetroAfterCloseHolds(ctx, m.claim.Issue, d.RetroRun)
	if err != nil {
		return false, fmt.Errorf("read whether the retro of no phase of run %d of %s is open: %w", d.RetroRun, m.claim.Token, err)
	}
	return holds, nil
}

// retirePending drops the pending delivery, and is the one place a delivery ends: settle calls
// it for a delivery whose life is over, sendPending for a task the issue's phase has left
// behind, for an older daemon's ask of an update round, for the daemon's own delivery of a
// relaunch's record that no longer tells, for a task queued for news of which nothing stands
// now, for the task of a retro's wake its tree takes no more and for the task of a retro of no
// phase that no longer holds, dropUpdateTask for the ask of a round that is over, retire for the
// ask the claim ends with, and queue for the task a newer one replaces. The claim keeps its state
// — the task is stale, not the agent.
//
// A confirmed task of a run leaves the run behind it, and its phase entry and its check look
// with it: the worker goes on working it in whatever turn comes next — one an Envoy notice
// starts, with no delivery of its own — and its completion belongs to that run, that entry and
// that look. Only a delivery whose turn actually ran moves them, so a confirmation taken back by
// a busy refusal never does, and only a task that carries them: an operator's task carries no
// generation, no entry and no look, a resume that raised no entry and a production check's look
// no entry, and a phase task no look, and each leaves what the claim is serving alone. Every
// retire of a confirmed task of a run writes the row, the second task of one run included: the
// write is unconditional on the value, not a diff. Which value each takes is the claim's own
// accessors, read here off the claim this delivery is still pending on — the entry for the task's
// own role (ServingEntry of Delivery.Role) — so what the claim is left serving is by construction
// what ServingRun, ServingEntry and ServingCheck answered while that delivery was pending.
//
// A task of an entry the worker never confirmed goes the other way: Claim.GivenEntry is put back
// to Claim.ServedEntry, so the entry stands above what this claim was given again, the admission
// pass reads this role as owed that entry's work (record.PhaseRow.Entry), and the daemon sends
// that entry's task a second time. It is put back only when the retired delivery's Entry is the
// claim's GivenEntry: a retirement of an older task must not lower a number a later delivery has
// already raised. A retired delivery of no entry leaves both numbers where they are, as it leaves
// the run and the look.
//
// Both numbers are of the task's own role. A task of a role other than the claim's own
// (Delivery.Role) moves that role's two numbers alone (Claim.RoleEntries), by the same two rules,
// and leaves GivenEntry and ServedEntry as they stand: each role numbers its entries apart, so
// that role's entry the worker took is no entry of the claim's own role, and its retirement puts
// back nothing the claim's own role was given. A confirmed task of no entry of that role leaves
// that role's served entry where it stood, as one of the claim's own role leaves ServedEntry, and
// lends that role no entry of the claim's own role either: ServingEntry reads each role apart.
//
// The claim goes with the delete, in the store's one transaction, and is durable there rather
// than left for the claim's next write: the wait that follows can be hours long — a tester on CI,
// a merger on a person — and a daemon that crashed between the two writes, or was restarted in
// that wait, rebuilds the machine from the store, where a run left unwritten would refuse the
// completion the worker's next turn reports.
//
// ErrNoSuchDelivery means an earlier retirement committed its claim write and deletion together.
// The later claim write remains owed, preserving any actions and decisions it carries.
//
// The store's other refusal of a delete that removed no row — the claim's row holding a delivery
// under another id (ErrOtherDelivery) — is no retirement already made, and is returned as the
// failure it is. The row holds a delivery this machine is not retiring: a write that put another
// delivery on the row had its answer cut off by the claim-write bound and committed all the same,
// so the store holds that delivery while memory holds this one. Read as a retirement already
// made, it would drop the delivery memory holds and leave the stored one behind, pending,
// unconfirmed and never retired, with the decisions it keeps never released.
//
// So the decision fails, and the delivery memory holds is marked unsaved on the way out, because
// the refusal says exactly what the row is missing: that delivery. The next settle writes it
// before it retires anything (putClaimAndPending), which puts the row back under memory's own id
// — PutDelivery upserts on the claim token (internal/store's claims.go), so the row the other
// write left is the one it writes over — and the retirement that follows it, where that settle
// retires at all, then finds the delivery it is of. What the other row held of the decisions it
// keeps is held under an id no row carries any more, and a hold whose delivery is not stored
// unconfirmed counts for nothing (keptCounts in internal/record), so the tree's next start or
// catch-up names those decisions again: at worst one is told twice, and none is lost.
//
// Without the mark nothing would ever write the row: this path owes no claim write, so no repair
// makes one, and the settle at the head of every decision from here on would meet the same
// refusal and drop that claim's event (supervisor.decisionFailed in internal/daemon), which is
// the wedge the owed write exists to end. One event is lost, the one whose decision met the
// refusal; the claim decides the next and every one after it.
//
// Every other failure of the retirement is put to the rule (sortWriteFailure). A refusal is
// returned with memory as the row holds it: the claim still holds the task. A failure the rule owes
// leaves the retirement standing, as every decision whose write is owed stands: memory drops the
// task as a landed retirement does, and the owed mark keeps the retirement (owedClaimWrite.retire),
// so the repair at the claim's next decision makes Store.RetireDelivery, which deletes the delivery
// the row still holds, rather than a write of the claim alone, which would leave it there for a
// restart to send again. The decision still fails with the error, as every decision whose write is
// owed does.
//
// A retirement that landed is the repair of any claim write the machine owed: the store wrote
// the claim beside the delete, so the row is no longer behind memory (settleOwedWrite), and a
// retirement the mark still held is moot, since the row holds no delivery at all now.
//
// A project pause's stop the machine owes is written first, through its own transaction, with the
// claim and this delivery as memory holds them now — the repair's own write (putClaimAndPending,
// putStops) — and the retirement after it, as it would have run: the pause's records land with the
// first claim write that lands, and the retirement keeps the store's fenced answers
// (ErrNoSuchDelivery, ErrOtherDelivery) whole. A stop that fails again stops the retirement here,
// with nothing retired, for the next decision's repair and settle to make in that same order.
func (m *Machine) retirePending(ctx context.Context) error {
	return m.retirePendingWithCompletion(ctx, false)
}

func (m *Machine) retirePendingWithCompletion(ctx context.Context, completed bool) error {
	if len(m.owedStops()) > 0 {
		if err := m.putClaimAndPending(ctx); err != nil {
			return m.claimWriteFailed("PauseStopped", err)
		}
	}
	p := m.claim.Pending
	// The ladder's wait is this task's, so it ends with it (providererror.go), and so does the
	// grace deadline of a hold on its adoption (armAdoptionRetry).
	m.disarm(TimerPromptRetry)
	m.disarm(TimerAdoptionRetry)
	retired := m.stored()
	var completion PhaseCompletion
	if completed && p.PhaseAssignment {
		completion = PhaseCompletion{Session: m.claim.Session, Generation: p.Generation, Phase: p.Phase,
			PlanTask: p.PlanTask, Entry: p.PhaseAssignmentEntry, Revision: p.PhaseAssignmentRevision}
		if completion.Matches(retired.Session, p.Generation, p.Phase, p.PlanTask, p.PhaseAssignmentEntry, m.claim.WorkRevision) {
			retired.CompletedPhase = completion
			retired.CompletionWrite = completion
		} else {
			completion = PhaseCompletion{}
		}
	}
	other := retired.RoleEntries[p.Role]
	switch {
	case !p.ConfirmedAt.IsZero() && p.Role != "":
		retired.ServingGeneration, retired.ServingCheckLook, retired.ServingRetroRun =
			m.claim.ServingRun(), m.claim.ServingCheck(), m.claim.ServingRetro()
		if served := m.claim.ServingEntry(p.Role); served != other.Served {
			retired.RoleEntries = retired.RoleEntries.with(p.Role, RoleEntry{Given: other.Given, Served: served})
		}
	case !p.ConfirmedAt.IsZero():
		retired.ServingGeneration, retired.ServedEntry, retired.ServingCheckLook, retired.ServingRetroRun =
			m.claim.ServingRun(), m.claim.ServingEntry(p.Role), m.claim.ServingCheck(), m.claim.ServingRetro()
	case p.Entry != 0 && p.Role != "" && p.Entry == other.Given:
		retired.RoleEntries = retired.RoleEntries.with(p.Role, RoleEntry{Given: other.Served, Served: other.Served})
	case p.Entry != 0 && p.Role == "" && p.Entry == m.claim.GivenEntry:
		retired.GivenEntry = retired.ServedEntry
	}
	// The deaths were charged against this task, so they end with it, in the same write.
	retired.Budgets.Deaths = 0
	// So does the mark of a task sent again (EndedWork.SentAgain): the task it names is gone.
	retired.EndedWork.SentAgain = ""
	err := m.writeClaim(ctx, func(ctx context.Context) error {
		return m.deps.Store.RetireDelivery(ctx, retired, p.ID)
	})
	// The row holds a delivery this machine is not retiring, so what it lacks is exactly the
	// delivery memory holds; the mark is what has the next settle write it there. The claim write
	// went with the refused delete, so what waits for the claim's record waits on for the write
	// that makes it (awaitingRecord).
	if errors.Is(err, ErrOtherDelivery) {
		m.unsaved = true
		return err
	}
	if err != nil && !errors.Is(err, ErrNoSuchDelivery) && m.sortWriteFailure("RetireDelivery", err) == WriteRefused {
		m.recorded(ctx, err)
		return err
	}
	if err != nil {
		retired.CompletedPhase = m.claim.CompletedPhase
	}
	// The prompts the retired task waited on a result for go with it (Machine.outstanding): their
	// results answer a task the claim no longer holds, and the fence drops them, so a newer task
	// queue puts in its place is never taken for the turn one of them runs. So does the doubt of
	// its confirmation (Machine.restoredDoubt), which names a task the claim no longer holds.
	writtenWork := retired.WorkAdvance
	retired.WorkAdvance = WorkAdvance{}
	retired.CompletionWrite = PhaseCompletion{}
	m.claim, m.unsaved = retired, false
	if m.deps.DeliveryHoldEnds != nil {
		m.deps.DeliveryHoldEnds(m.claim, PendingTaskHold)
	}
	if err == nil {
		m.confirmWork(writtenWork)
	}
	m.completedTask = ""
	m.forgetOutstanding()
	m.clearRestoredDoubt()
	switch {
	case errors.Is(err, ErrNoSuchDelivery):
		m.log.Warn("supervise: the store holds no such delivery; the refusal is of a retirement it has already made",
			"delivery", p.ID, "error", err)
		m.oweWrite("RetireDelivery", err)
		m.recorded(ctx, err)
		return nil
	case err != nil:
		// Owed: the retirement stands in memory and on the mark, for the repair to make.
		m.oweWrite("RetireDelivery", err)
		m.owedWrite.completion = completion
		m.owedWrite.retire = p.ID
		m.recorded(ctx, err)
		return err
	}
	m.retirementLanded(ctx, retired.State)
	return nil
}

// retirementLanded is a retirement that landed (Store.RetireDelivery), whose claim write left the
// row in state: the row holds no delivery now, so no retirement the owed mark held is left to
// make, the claim write the mark owed is made good (settleOwedWrite), and what waits for the
// claim's record acts (recorded). It is retirePending's end and the repair's (repairRetirement).
func (m *Machine) retirementLanded(ctx context.Context, state ClaimState) {
	m.rowState = state
	if m.owedWrite != nil {
		m.owedWrite.retire = ""
	}
	m.settleOwedWrite(ctx, "RetireDelivery")
	m.recorded(ctx, nil)
}

// saved records the outcome of a write of the pending delivery that memory changed first, since
// the decision it records has been made whether the store takes the write or owes it. A write
// that failed for a cause the rule owes leaves the delivery unsaved, and settle writes it again,
// with the claim, before the next decision - confirmCarrying's write covers both, and a delivery
// written confirmed beside a claim still ready is a turn a restart would find over. So once the
// store takes writes again, a restart reads what the machine decided rather than what it replaced;
// one before that reads the older rows, as a restart after a crash between a decision and its
// write does. A write the rule refuses keeps none of the decision: the decision ends by reading
// the claim's row and building the machine again over it (settleRefusal), which holds the delivery
// as the store holds it.
func (m *Machine) saved(err error) error {
	m.unsaved = err != nil
	return err
}

// putPending writes the pending delivery as memory holds it (saved), its failure put to the rule
// with the delivery's own mark kept (writeFailed).
func (m *Machine) putPending(ctx context.Context) error {
	return m.saved(m.writeFailed("PutDelivery", m.putDelivery(ctx, *m.claim.Pending)))
}

// streaming asks the agent whether a turn is in flight; answered is false when the agent could not
// say (the ask failed or timed out), and each caller decides what an unanswered ask means for it.
func (m *Machine) streaming(ctx context.Context, conn runtime.Conn) (streaming, answered bool) {
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	state, err := conn.GetState(asking)
	if err != nil {
		m.log.Warn("supervise: the agent could not say whether it is in a turn", "error", err)
		return false, false
	}
	return state.IsStreaming, true
}

// startSend sends the pending delivery: it writes the task's working copy line from the
// repository the claim's process works first (currentWorkingCopy), then runs one prompt on its own
// goroutine and posts its outcome back to the machine, but for a send that leftEdits ends, which
// prompts nothing and posts no outcome (below). It is the one place a prompt goes out, so
// no send of a worker's task, the first or any resend after a busy answer, a lost answer or a
// relaunch, goes out with the line its start was composed with. The task is marked as put to the
// agent before the goroutine starts (Delivery.Prompted), whatever the agent then answers: from
// here on, a prompt of it has gone out. Of the claim's three untold records, the send keeps which
// its prompt carries the sentence of, as message composed it (sending.carried), and tells none, as
// confirmCarrying states. Whether the send starts the working copy at the issue's branch and
// adopts it first is decided here, under the machine's lock, so the goroutine acts on the claim
// the hold in sendPending was decided against.
//
// A send that starts the working copy (Delivery.StartAt) does so before the adoption, since the
// start puts a new working copy on the branch, which the adoption then gives the role's identity.
// So a send runs, in this order: the read of the issue's mark, the start at the branch, the write
// of the mark, the adoption, leftEdits where the adoption names commits, and the prompt. What the
// start answered is kept on the pending task the moment the start ran (startRan), since the
// working copy moved whatever becomes of the send; it goes in front of this prompt (startedNote)
// and with the outcome back to the machine (PromptAcked.Started), whose fence keeps it only where
// the outcome is the pending task's and that task still owes its start (fenceOutcome). A start
// that failed sends nothing and adopts nothing: the outcome is that failure (refused).
//
// The issue's mark that its generation's start ran (Deps.BranchStarted, Deps.MarkBranchStarted)
// brackets the start. A send that still owes its start reads the mark first and, where it stands at
// the task's generation, starts nothing and sends the task without the start's sentences: another
// task of the generation started the working copy, and a worker may have worked in it since. A send
// whose task's start ran, here or at an earlier send (StartAt.Started), writes the mark next,
// before the adoption and the prompt, so the mark stands before any worker of the generation begins
// its task's turn. A read or a write that failed sends nothing and adopts nothing either: the
// outcome is that failure (runtime.OutcomeBranchStartMarkUnavailable), a start this send ran
// before a write that failed is kept all the same (startRan), and the next send reads or writes
// again.
//
// The send's start, its adoption and its prompt run in that order outside the lock, after
// sendPending's holds were read, and the adoption alone can take hundreds of milliseconds. An
// answer of an earlier prompt of the task can make the send moot in that time (sending.resulted):
// a result reporting the turn that prompt ran — one whose wait ran out, or whose turn the daemon
// matched to no prompt — confirms the task and, in an idle claim, retires it. So the send asks
// once more just before its prompt is written (answeredBeforePrompt), and one an answer reached
// writes none; its outcome (errSendAnswered) is moot at the fence (fenceOutcome), whether or not
// the machine still holds the send.
//
// The news of the approved design this prompt carries is the pending delivery's own (d.News, as
// sendPending's render and currentWorkingCopy left it). The id carries every rendering of the task
// (Delivery), and the shim answers a send of an id it holds from its record, so the send records
// what it carries against what the shim's record of the id may carry (Machine.shimCopy), and its
// acknowledgement, and a turn taken for the task's while it is in flight, credit that record's
// copy (creditNews, acked, turnAnswers). The copy keeps, of the claim's three untold records,
// those every prompt of the id written to the claim's process carried the sentence of, and takes
// this send's own (sending.carried) just before its prompt is written (answeredBeforePrompt), so a
// turn taken for the task's tells only what every prompt the agent may have read carried
// (creditSentences).
//
// The prompt's text is fixed here, before the adoption runs, and an adoption that brought a stale
// working copy up to date can answer commits in which the update left the edits that no jj
// command had recorded (runtime.Adoption). Such a send does not prompt with the text fixed here:
// the goroutine hands the commits to the machine first (leftEdits). leftEdits records the commits
// on the claim (LeftEdits), and the send goes on with the task's prompt composed again, so the
// prompt the agent gets names the commits and still begins with what the start moved
// (startedNote), which the task holds already (startRan, at this send or an earlier one); where
// the adoption failed after naming them, the send prompts nothing, so nothing is composed again.
// The task keeps its id: a shim that holds it from an earlier prompt answers this one from that
// record, which never carried these words, so the copy tells the record only where no earlier
// prompt of the id went to the process (unmarkCarried), and otherwise the next prompt the claim
// sends names the commits again. Where the store refuses that write, or a read of the claim's row
// is owed, leftEdits ends the send instead (leftEditsEnded): the goroutine prompts nothing and
// posts no outcome, so where the adoption failed after naming the commits, no outcome counts its
// error on the task, and the Error line of that end names it (leftEdits' adoptionErr). The machine
// then carries the commits to the next prompt the claim sends (Machine.carriedEdits), and
// startRan's carry takes the start's answer onto the task the claim's row holds once the machine
// is built again over that row (Machine.carriedStart), so the task's next send starts nothing
// again and its prompt still says what moved. An adoption the shim refused that names commits is
// recorded on the claim the same way before the refusal's own handling, so the next prompt the
// claim sends carries them, though its own adoption, of a working copy that is up to date by
// then, names none: that task's own, or whichever task the claim holds next.
//
// commits is the claim's role's answer to roleCommits, which sendPending read before it.
//
// A reviewer's prompt gives a Legion footer for each pull request its task names beside its own
// (Delivery.message), at the head the record holds for it when the prompt is composed
// (reviewLinked), so that read comes first here, after every check of sendPending that can leave
// the task unsent. A record that does not answer holds the task: nothing is sent, and the next
// decision asks again, as for the head the reviewer reads (reviewHeadHolds).
func (m *Machine) startSend(ctx context.Context, conn runtime.Conn, commits bool) error {
	linked, err := m.reviewLinked(ctx)
	if err != nil {
		m.log.Warn("supervise: the record did not answer the heads of the pull requests the reviewer's task names beside its own; the task waits",
			"delivery", pendingID(m.claim.Pending), "error", err)
		return nil
	}
	if err := m.currentWorkingCopy(ctx); err != nil {
		return err
	}
	d := *m.claim.Pending
	token, generation, role, loc := m.claim.Token, m.claim.Generation, m.claim.Role, m.claim.Locator
	adopting, starting := m.adopts(d, commits), d.StartAt.owed()
	// The claim the hooks of the issue's mark are asked with (Deps.BranchStarted), taken here under
	// the lock as the rest is; only a task that starts the working copy asks them.
	var holder Claim
	if d.StartAt.Set() {
		holder = m.current()
	}
	prompt, carried := d.message(m.claim, linked, m.deps.CommentReviews)
	if p := m.claim.Pending; p != nil && p.ID == d.ID {
		p.Prompted = true
	}
	// A phase task's prompt puts the agent to work in its task's working copy, which its send
	// adopts first. Until the agent takes that prompt (takeAck), it may work in either copy.
	at, _ := d.phaseCopy(m.claim.Issue)
	if at != "" && at != m.agentCopy {
		m.agentCopy = ""
	}
	send := &sending{id: d.ID, generation: generation, carried: carried, copy: at, linked: linked}
	m.send, m.lastSend, m.helloDuringSend, m.heldSend, m.replaced = send, send, false, "", ""
	m.shimCopy.wrote(d.ID, generation, d.News)
	if seq := conn.Sequence(); seq > m.sentThrough {
		m.sentThrough = seq
	}
	m.goroutines++
	go func() {
		// The send runs on a goroutine of its own, so its read of the issue's mark, its start at the
		// branch, its write of the mark, its adoption, its prompt and its outcome's decision share
		// one fresh context, one after another.
		working := m.worker()
		var err error
		var request string
		var started *runtime.StartedAt
		if starting {
			var marked bool
			if marked, err = m.branchStarted(working, holder, d); err == nil && !marked {
				var answer runtime.StartedAt
				if answer, err = m.startAtBranch(working, token, loc, &d); err == nil {
					started = &answer
					m.startRan(send, &d, started)
					prompt = startedNote(d.StartAt.StartAt, answer) + prompt
				}
			}
		}
		if err == nil && (started != nil || d.StartAt.Started != nil) {
			err = m.markBranchStarted(working, holder, d)
		}
		ended := false
		if err == nil && adopting {
			var edits []string
			edits, err = m.adopt(working, role, loc, &d)
			if len(edits) > 0 {
				next, text, outcome := m.leftEdits(working, send, edits, err)
				switch outcome {
				case leftEditsRewritten:
					d, prompt = next, text
				case leftEditsEnded:
					ended = true
				}
			}
		}
		if !ended {
			if err == nil && m.answeredBeforePrompt(send) {
				err = errSendAnswered
			}
			if err == nil {
				sending, cancel := context.WithTimeout(working, m.deps.Timeouts.RPC)
				request, err = conn.Prompt(sending, d.ID, prompt)
				cancel()
			}
			var ev Event = PromptAcked{Claim: token, Generation: generation, DeliveryID: d.ID, Request: request, Started: started, send: send}
			if err != nil {
				ev = PromptRefused{Claim: token, Generation: generation, DeliveryID: d.ID, Request: request, Err: err, Started: started, send: send}
			}
			if err := m.Handle(working, ev); err != nil {
				m.log.Error("supervise: prompt outcome", "delivery", d.ID, "error", err)
			}
		}
		m.mu.Lock()
		m.goroutines--
		m.idle.Broadcast()
		m.mu.Unlock()
	}()
	return nil
}

// errSendAnswered is the outcome of a send whose prompt was not written because an answer of the
// task reached the send first (answeredBeforePrompt).
var errSendAnswered = errors.New("an answer of the task reached the send before its prompt was written, so the prompt was not sent")

// answeredBeforePrompt is whether an answer of the task has made send moot (sending.resulted),
// read under the machine's lock, which every answer is decided under, just before the send's
// prompt is written (startSend). An answer decided after this read does not stop the prompt. A
// send it lets go on is a prompt about to be written to the shim of send's process, so the copy of
// the shim's record of its id takes which of the claim's three untold records that prompt carries
// the sentence of (shimCopy.prompt), as composed by now: leftEdits can have composed it again
// since startSend.
func (m *Machine) answeredBeforePrompt(send *sending) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !send.resulted {
		m.shimCopy.prompt(send.id, send.generation, send.carried)
		return false
	}
	m.log.Info("supervise: an answer of the task reached its send before the prompt was written; the prompt is not sent",
		"delivery", send.id)
	return true
}

// currentWorkingCopy writes a phase worker's held task back to the working copy the process it
// goes to works (Deps.WorkingCopy): its working copy line, which the start that queued it composed
// from the issue's record then, written again from the repository the claim's process was
// launched on (Claim.WorkingRepository). The two can differ: a correction of the issue's
// repository can land between the start and the send (the claim held the task behind a turn, a
// busy agent, a launch), and it moves the record at once and the process only at its next launch,
// a tmux pane's or the relaunch into the pod its update round builds. The line names the
// workspace the agent that reads it is in, and a relaunch moves it. Only a worker's task is asked:
// a task of a phase, and the task of a retro of no phase (RetroRun), after the close or beside the
// merge, which names no phase and opens with the same line, composed where the retro's task is
// given (workflow's retroTask). A task of news alone (NewsOnly) holds none of the phase's text,
// and no other task of no phase (an operator's own, a look's, a wake's) is composed with the line.
// The daemon's answer (its workingCopy) reads no record: what can fail is its decoding of the news
// the task holds, which fails the same way at every trigger while the task holds that news. An
// answer that fails sends nothing: the task stays pending, unsent and charged nothing, so no send
// carries a line its process does not work in and none goes without one.
//
// A task the answer leaves as it is is sent as it is. One it rewrites is persisted before it is
// sent, so a restart reads the task this send carries, under the id it keeps (Delivery). The line
// changes where the process does, and a process the claim was relaunched into has a shim with no
// record of the id, so the send reaches the agent naming the directory it works.
func (m *Machine) currentWorkingCopy(ctx context.Context) error {
	p := m.claim.Pending
	if m.deps.WorkingCopy == nil || (p.Phase == "" && p.RetroRun == 0) || p.NewsOnly {
		return nil
	}
	task, news, err := m.deps.WorkingCopy(ctx, m.claim, *p)
	if err != nil {
		return fmt.Errorf("write again the working copy line of the task held for %s: %w", m.claim.Token, err)
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return nil
	}
	if err := m.rewritePending(ctx, task, p.Kept, news); err != nil {
		return err
	}
	m.log.Info("supervise: the working copy this task names was written again for the process it goes to; the task is sent naming the workspace that process works",
		"delivery", p.ID, "issue", m.claim.Issue)
	return nil
}

// rolePhase is the claim's role's answer to Deps.RoleCommits for one launch generation of the
// claim and one phase entry of its pending task (roleCommits): whether it commits in its phase, and
// whether it was read at all.
type rolePhase struct {
	generation uint64
	entry      int64
	commits    bool
	read       bool
}

// roleEntry is the phase entry of the claim's pending task (Delivery.Entry), 0 where it has none:
// what, beside the launch, a role's definition can change across. A later version of the plan
// changes no role that a running task's steps name (plan.RunningChange), so the type of a plan's
// role changes only once its task stopped, and the task's next start raises a new entry of the
// role's step; that start goes to the process the claim already runs, which no launch replaces.
func (m *Machine) roleEntry() int64 {
	if p := m.claim.Pending; p != nil {
		return p.Entry
	}
	return 0
}

// roleCommits is whether the claim's role commits to its issue's shared working copy in its phase
// (Deps.RoleCommits, plan.RoleCommits.InPhase): by the definition of the role the issue's plan in
// force gives it, else the deployment's or Legion's. It is read once for the launch the claim
// names (Claim.Generation) and the phase entry of its pending task (roleEntry), and kept for them
// (Machine.committing): the launch that starts a process keeps the answer its spec carries
// (runtime.SpawnSpec.PhaseCommits), or reads it as it builds the spec where the builder gave none
// (spawnSpec), and a process a restart adopted, or a task of a later entry, is read at the first
// decision that asks. So a phase task is judged by the definition in force when its entry was
// raised, which is the one its launch was built by until the plan changes the role, and the store
// is asked once for each launch and entry rather than at each send; Legion's roles read nothing. A
// read that fails is the error, and keeps nothing, so the next decision reads again.
func (m *Machine) roleCommits(ctx context.Context) (bool, error) {
	entry := m.roleEntry()
	if kept := m.committing; kept.read && kept.generation == m.claim.Generation && kept.entry == entry {
		return kept.commits, nil
	}
	reading, cancel := m.bounded(ctx)
	commits, err := m.deps.RoleCommits.InPhase(reading, m.claim.Issue, m.claim.Role)
	cancel()
	if err != nil {
		return false, fmt.Errorf("whether the %s commits in its phase on %s: %w", m.claim.Role, m.claim.Issue, err)
	}
	m.committing = rolePhase{generation: m.claim.Generation, entry: entry, commits: commits, read: true}
	return commits, nil
}

// reviewsRecordedHead is whether the claim's role is a review worker on its issue
// (plan.ReviewWorker over roleCommits): the reviewer, and a role of type review the deployment or
// the issue's plan defines, never the controller or an architect. Each is told the recorded head
// it reviews at launch (spawnSpec records it), and its process is replaced when that head moves
// (reviewHeadHolds). A read that fails is the error, with false.
func (m *Machine) reviewsRecordedHead(ctx context.Context) (bool, error) {
	commits, err := m.roleCommits(ctx)
	if err != nil {
		return false, err
	}
	return plan.ReviewWorker(m.claim.Role, commits), nil
}

// adopts is whether sending d hands the claim's working copy the role's App identity first
// (adopt): a task of an issue phase whose role commits in its phase (commits, the role's answer
// to roleCommits), which is the work this role commits for. Every other prompt adopts nothing — a
// message another role sent, a notice, a reminder, an operator's own task, the controller's start
// — because the role is not about to commit for a phase, and the working copy is the issue's
// rather than this claim's: an adoption made for a prompt that writes no phase commit only takes
// the workspace from whichever role is working in it. A daemon with no GitHub Apps adopts
// nothing. The controller has no checkout, and a review role (the reviewer, or a role of type
// review the deployment or the issue's plan defines) reads evidence without writing a phase commit
// to the issue's workspace.
func (m *Machine) adopts(d Delivery, commits bool) bool {
	return m.deps.Identity != nil && d.Phase != "" && commits
}

// issueInTurn names another claim of this claim's issue whose turn or send holds this claim's
// adoption of the working copy adoption is of, if any: a turn other than an architect's, or a send,
// that may be in that copy (ClaimView.TurnIn). Deps.IssueInTurn identifies the holding turns and
// sends from the machines' own state, rather than a second record of who is in a turn. That state
// moves with everything that ends a turn, including an agent's end, a process found dead, a
// suspension or a close.
func (m *Machine) issueInTurn(adoption AdoptionCopy) (claim.Token, bool) {
	if m.deps.IssueInTurn == nil || adoption.Issue == "" {
		return "", false
	}
	return m.deps.IssueInTurn(adoption)
}

// issueHoldTold is how long sendPending holds a phase task back from adopting its working copy, or
// from starting it at the issue's branch, behind another claim of its issue in a turn or with a
// send on its way to one (issueInTurn), before the issue's architect is told of the hold, once
// (heldBehindIssue). The hold is right however long it lasts, since the roles of an issue share
// one working copy, but a task that waits this long is a phase that does not move.
const issueHoldTold = 10 * time.Minute

// IssueHoldKind is what holds a phase task back from adopting the working copy its issue's roles
// share, or from starting it at the issue's branch, as heldBehindIssue's Warn line (heldBy) and
// Deps.IssueHoldReached name it.
type IssueHoldKind string

const (
	// IssueHoldTurn is another claim of the issue in a turn, or with a prompt on its way to one
	// (issueInTurn, adoptionHeldByTurn).
	IssueHoldTurn IssueHoldKind = "turn"
)

// issueHold is the hold sendPending keeps on the pending phase task, which adopts the working copy
// or still owes its start at the issue's branch, behind another claim's turn or send: the task it
// holds, by the moment that task was queued (Delivery.QueuedAt, as answeredFailure's count is
// keyed), the moment the hold began, and whether the issue's architect has been told of it. The
// zero value is no hold.
type issueHold struct {
	task  time.Time
	since time.Time
	told  bool
}

// heldBehindIssue records that sendPending holds p back from adopting the working copy or from
// starting it at the issue's branch (adoptionHeld) behind holder, for what kind names: another
// claim of the issue in a turn or with a send on its way to one (IssueHoldTurn). It tells the
// issue's architect, once, when the hold has lasted more than issueHoldTold: one Warn line, and
// the daemon's notice through Deps.IssueHoldReached, both naming the held claim, its task, the
// claim that holds it and the kind. A hold begins at the first sweep, hello, turn end, ready or
// grace deadline that holds the task, and ends only where a pending task gets past the hold
// (sendPending clears it there) or a task queued at another moment is held in its place, a newer
// one that replaced it or the next after a drop, which begins a hold of its own. A trigger at
// which sendPending returns before the hold — a pause, the claim not ready or idle, a held
// suspension, an answered update round, a send in flight, the stale-plugin gate, a turn timer, the
// provider-error wait, no connection — neither holds the task nor ends the hold, so its time runs
// on across them. Nor does a failed read of the issue's background work, or the agent's own word
// that it is in a turn, which records the claim working rather than holding the task behind
// anyone (recordAgentTurn). A hold behind a claim's background work (issueBackgroundWork) is not
// timed here: it neither begins nor ends the hold, so a task held behind a turn, then behind
// background work, then behind a turn again keeps the start of its first turn hold.
//
// The claim that holds the task can change while the task waits, as one role's turn ends and
// another's begins. The task waits the whole time, so the hold keeps its start and its key, the
// task, and the line and the notice name the holder standing when they are written. The hold is
// memory only, so a daemon restart begins it again from the first hold the new machine makes.
func (m *Machine) heldBehindIssue(p Delivery, holder claim.Token, kind IssueHoldKind) {
	now := m.deps.Clock.Now()
	h := &m.issueHold
	if h.since.IsZero() || !h.task.Equal(p.QueuedAt) {
		*h = issueHold{task: p.QueuedAt, since: now}
		return
	}
	held := now.Sub(h.since)
	if h.told || held <= issueHoldTold {
		return
	}
	h.told = true
	m.log.Warn("supervise: a phase task has waited more than 10 minutes behind another claim of its issue in a turn; the issue's architect is told",
		"delivery", p.ID, "phase", string(p.Phase), "issue", m.claim.Issue,
		"holder", holder, "heldBy", string(kind), "heldSince", h.since, "held", held)
	if m.deps.IssueHoldReached != nil {
		m.deps.IssueHoldReached(m.current(), holder, kind, held)
	}
}

// adopt hands the working copy the role's App identity before the phase task d reaches the agent,
// so the task's commits are authored by the bot. A failure keeps the task from being sent. Who
// adopts, and when, is adopts and sendPending's hold.
//
// A mint that failed is marked as what it is (runtime.ErrIdentityUnavailable) rather than left to
// read as the transport's silence: it is raised here, before any frame leaves the daemon, and the
// send's refusal is logged by that name (table.go's refused).
//
// An adoption the shim answers ok is logged here, once, at Info: the task, its phase, the App's git
// name — never a token — and how long the call to adopt took (Runtime.AdoptWorkingCopy): the
// runtime's own check of where the claim's process runs, then the round trip to the shim and back,
// with the shim's own work inside it. The refusals are logged where the send's outcome is
// (refused); without this line nothing in the log tells which tasks adopted the working copy,
// which is what a production check reads to see the rule held (dispatch://INFRA-2695).
//
// It answers each commit in which the adoption's update of a stale working copy left the edits
// that no jj command had recorded, on a refusal as on a success (runtime.Adoption), and the line
// of an adoption the shim answers ok names them too.
func (m *Machine) adopt(ctx context.Context, role claim.Role, loc *runtime.Locator, d *Delivery) ([]string, error) {
	if loc == nil {
		return nil, fmt.Errorf("adopt the working copy of %s: the claim has no locator", m.claim.Token)
	}
	id, err := m.deps.Identity(ctx, role, m.claim.Issue)
	if err != nil {
		return nil, fmt.Errorf("%w: the git identity of %s: %w", runtime.ErrIdentityUnavailable, m.claim.Token, err)
	}
	started := m.deps.Clock.Now()
	adoption, err := m.deps.Runtime.AdoptWorkingCopy(ctx, *loc, id, d.Branch)
	if err != nil {
		return adoption.EditsCommits, err
	}
	args := []any{"delivery", d.ID, "phase", string(d.Phase), "branch", d.Branch, "identity", id.Name, "took", m.deps.Clock.Now().Sub(started)}
	if len(adoption.EditsCommits) > 0 {
		args = append(args, "editsCommits", adoption.EditsCommits)
	}
	m.log.Info("supervise: the working copy was adopted for the phase task", args...)
	return adoption.EditsCommits, nil
}

// LeftEdits is the claim's record of the commits in which the adoption's update of a stale
// working copy (`jj workspace update-stale`) left the edits that no jj command had recorded, which
// are no longer on disk (runtime.Adoption). The role is told in a
// prompt: the sentence staleEditsSentence composes from the record, after the text of every
// prompt the claim is sent while the record tells (Delivery.message), and marked told at the
// confirmation of a prompt that carried it (confirmCarrying). It is the claim's and not the task's
// because the task the adoption was made for can be dropped or replaced before any prompt of it
// reaches the agent — its phase moved on, a stop retired it, a newer entry took its place — and
// the role is still owed where its edits are, in the next task it takes. It is written where a
// send's adoption names the commits (leftEdits) and persisted on the claim's row (the store's
// left_edits), since that next task can be a relaunch and a daemon restart away.
//
// The zero value is a claim no adoption left edits for: Commits is empty.
type LeftEdits struct {
	// Commits are the commits that hold the edits, in the order the adoptions named them, each
	// once.
	Commits []string `json:"commits"`
	// At is when the last adoption that named commits answered, by the machine's clock, and
	// Delivery the id of the task that adoption was made for, as its send carried it.
	At       time.Time `json:"at"`
	Delivery string    `json:"delivery"`
	// Told is whether a turn has taken a prompt that carried the record's sentence, and ToldBy
	// the delivery whose confirmation told it, as confirmCarrying states. A confirmation taken
	// back takes the telling back with it (untellBy).
	Told   bool   `json:"told,omitempty"`
	ToldBy string `json:"toldBy,omitempty"`
}

// Tells is whether the next prompt to this claim's agent must still carry the record: an adoption
// left edits in a commit and no turn has confirmed a prompt that carried its sentence.
func (l LeftEdits) Tells() bool { return len(l.Commits) > 0 && !l.Told }

// with is the record once the adoption of the task delivery, answering at at, has left the edits
// in commits: those commits after the ones l still tells, each once, since what an earlier
// adoption left is still true and still untold; and in place of a record already told, whose
// commits the agent has read.
func (l LeftEdits) with(commits []string, delivery string, at time.Time) LeftEdits {
	var held []string
	if l.Tells() {
		held = slices.Clone(l.Commits)
	}
	for _, commit := range commits {
		if !slices.Contains(held, commit) {
			held = append(held, commit)
		}
	}
	return LeftEdits{Commits: held, At: at, Delivery: delivery}
}

// carriedEdits is the stale-adoption commits that leftEdits took into memory and that no claim
// write holding them has landed for yet, kept on Machine across rebuilds. leftEdits sets it where
// memory takes the commits, before any write, and where a read of the row is owed (rereadWait),
// so no failed, owed or refused write loses them: a landed claim write that holds them ends it
// (settleOwedWrite), and after any refusal reread records them again once a read lands. The zero
// value is no carry: commits is empty.
type carriedEdits struct {
	commits  []string
	delivery string
	at       time.Time
}

// with adds commits, from the adoption of delivery answering at at, to c, keeping every commit
// already carried, each once, in order.
func (c carriedEdits) with(commits []string, delivery string, at time.Time) carriedEdits {
	held := slices.Clone(c.commits)
	for _, commit := range commits {
		if !slices.Contains(held, commit) {
			held = append(held, commit)
		}
	}
	return carriedEdits{commits: held, delivery: delivery, at: at}
}

// heldBy is whether every commit c carries is already recorded in l (whether told or not), false
// when c carries nothing.
func (c carriedEdits) heldBy(l LeftEdits) bool {
	if len(c.commits) == 0 {
		return false
	}
	for _, commit := range c.commits {
		if !slices.Contains(l.Commits, commit) {
			return false
		}
	}
	return true
}

// carriedStart is the answer of a start of the working copy at the issue's branch that a send ran
// (startSend), with the task's id and the start it names. Each keep of the answer carries it
// (keepStarted): startRan's, the moment the start ran, before the mark and the adoption, and the
// fence's or a read's after it; while a read of the claim's row is owed, startRan carries it
// without keeping it. The carry lasts until a write of the claim and its pending task lands
// (startWritten), so a refused write and the machine's rebuild lose no answer: the row still holds
// the task under its id, and a read keeps the answer on it again (keepCarriedStart). A replacement
// has another id even if it was queued at the same moment with the same start, so it takes no
// answer of the task it replaced. The zero value is no carry: started is nil.
type carriedStart struct {
	task    string
	at      runtime.StartAt
	started *runtime.StartedAt
}

// of is whether c carries a start's answer for d as the store held it before the write, and d
// still owes that start (StartAt.owed): the same task id and the same start, not yet answered.
func (c carriedStart) of(d *Delivery) bool {
	return c.started != nil && d != nil && d.ID == c.task && d.StartAt.StartAt == c.at && d.StartAt.owed()
}

// keepCarriedStart keeps the start's answer the machine carries (Machine.carriedStart) on the
// pending task of the claim the machine was built again over (reread), where that task is the one
// the start was made for and still owes its start: the row was written before the answer was
// taken, or the write that held it was refused. It answers whether it kept the answer, and the
// caller writes the task with the claim. A row whose task holds the answer already, or that holds
// another task or none, ends the carry: the answer is written, or the task it was for is gone, and
// a later task of the generation reads the issue's mark and starts nothing (Deps.BranchStarted).
func (m *Machine) keepCarriedStart() bool {
	c := m.carriedStart
	if c.started == nil {
		return false
	}
	if !c.of(m.claim.Pending) {
		m.carriedStart = carriedStart{}
		return false
	}
	return m.keepStarted(c.started)
}

// startWritten ends the carry of a start's answer (Machine.carriedStart) once the store has taken
// the claim with its pending task (wroteCarried): that task holds the answer, so the row holds it
// now, or it is another task, so the task the answer was for is gone from the row as well. The
// carry stays only where the task written is the one the answer was for and still owes its start.
func (m *Machine) startWritten() {
	if !m.carriedStart.of(m.claim.Pending) {
		m.carriedStart = carriedStart{}
	}
}

// carryStart carries started, the answer of a start of the working copy at the issue's branch,
// for the pending task as it stands: its id and the start it names (Machine.carriedStart).
// keepStarted calls it for each answer it keeps, and startRan while a read of the claim's row is
// owed.
func (m *Machine) carryStart(started *runtime.StartedAt) {
	p := m.claim.Pending
	m.carriedStart = carriedStart{task: p.ID, at: p.StartAt.StartAt, started: started}
}

// startRan keeps started, what send's start of the working copy at the issue's branch answered,
// on the task send was made for, the moment the start ran (startSend), before the mark, the
// adoption and the prompt. The working copy moved whatever becomes of the send, and the send's
// outcome may find no task of its own to keep the answer on (fenceOutcome): a claim write the
// store refuses while the send is out forgets the send (giveBackHeld) and builds the claim again
// from its row, and an early answer of the task makes the outcome moot (sending.resulted). So the
// answer is kept on its task at once (keepStarted), and a later send of the task starts nothing
// again and still says what moved (Delivery.message); the keep carries it too (carryStart), so a
// rebuild from the row keeps it again on the task the row holds (keepCarriedStart, reread), until
// a write of the claim with its task lands (startWritten). The claim's next decision writes the
// task (settle).
//
// It acts only where the task the send was made for is still pending in the send's generation:
// the pending delivery holds d's id and d's start, as that task does across every rewrite and
// take-back and as the task a rebuild from the row holds, and as no replacement does (the task
// carriedStart.of names). While a read of the claim's row is owed (rereadWait), memory holds what
// the refused decision left, so it only carries the answer, and the read that lands keeps it. d is
// the task as the send took it. It is a decision of the send's goroutine, made under the machine's
// lock and ended by unlock, as leftEdits is.
func (m *Machine) startRan(send *sending, d *Delivery, started *runtime.StartedAt) {
	m.mu.Lock()
	defer m.unlock()
	p := m.claim.Pending
	if send.generation != m.claim.Generation || p == nil {
		return
	}
	if p.ID != d.ID || p.StartAt.StartAt != d.StartAt.StartAt {
		return
	}
	if m.rereadWait() != nil {
		m.carryStart(started)
		return
	}
	m.keepStarted(started)
}

// leftEditsOutcome is what leftEdits tells startSend's goroutine to do next.
type leftEditsOutcome int

const (
	// leftEditsUnchanged leaves the send as it was: the task is no longer this send's, and the
	// write of the claim's record was not refused.
	leftEditsUnchanged leftEditsOutcome = iota
	// leftEditsRewritten sends the pending task's prompt composed again.
	leftEditsRewritten
	// leftEditsEnded ends the send without prompting or posting an outcome: the store refused a
	// write of the decision, or a read of the claim's row was owed (rereadWait).
	leftEditsEnded
)

// leftEdits records on the claim the commits in which the adoption of send, bringing a stale
// working copy up to date, left the edits that no jj command had recorded, which are no longer on
// disk (LeftEdits), and answers the delivery, the prompt and what startSend's goroutine does next
// (leftEditsOutcome): the pending task and its prompt composed again (Delivery.message), which
// carries the record's sentence (staleEditsSentence). The sentence is the claim's from here on and
// not the task's: every prompt the claim is sent carries it until a turn takes one that did
// (confirmCarrying). That is every later send of this task — after a refusal, a busy answer or a
// daemon restart — where the adoption of each, of a working copy that is up to date by then, names
// no commit; and, where this task is dropped or replaced before a prompt of it reaches the agent,
// the next task the claim is given. It is composed at each send after the render of the task's
// news (currentNews), so no render drops it. Where the adoption failed after naming the commits
// (adoptionErr), the send prompts nothing (startSend), so nothing is composed: the prompt answered
// is empty, and send carries no sentence.
//
// The task keeps its id (Delivery), so a shim that holds the id from an earlier prompt answers the
// prompt composed here from that record, and the agent never reads these words. The telling rule
// covers it: no prompt sent before carried these words, so the mark of the record's sentence goes
// from every such prompt — send, the send in flight, and the prompts of the id written to the
// claim's process (unmarkCarried) — as recordEnd's does for a record of its own. The copy of the
// shim's record takes send's prompt as composed here just before it is written
// (answeredBeforePrompt), so a turn of the task tells the record only where this is the first
// prompt of the id that copy takes (creditSentences); otherwise the record stays untold, and the
// next prompt the claim sends names the commits again: told twice, never not at all.
//
// A record still untold keeps its commits and takes these after them (LeftEdits.with). The commits
// are named once, by this adoption, so the machine carries them, with every commit the record
// keeps before them, from the moment memory takes them, before any write (Machine.carriedEdits),
// until a claim write holding them lands (settleOwedWrite), which on a write that lands at once is
// this decision: whichever write fails, owed or refused, in this decision or a later one, the carry
// still holds them. The claim and the task are written as memory holds them, and a write that
// failed for a cause the rule owes is written again at the next decision (saved,
// claimWriteFailed).
//
// A write the rule refuses, in either branch, ends the send (leftEditsEnded): unlock builds the
// machine again over the claim's row (settleRefusal), and send prompts nothing and posts no
// outcome at all. The row read again does not hold these commits, so settleRefusal writes the one
// Error line that names them, and reread records them again from the carry and writes them once a
// read lands. The carry holds the record as this decision joined it, so a row that still reads
// the earlier commits told, by a confirmation this decision untold, gives way to all of them
// untold (LeftEdits.with), and no refusal drops those. Where the task held a confirmation when the
// refused write was asked for, the machine keeps that confirmation's time
// (restoredDoubt.invalidatedAt), which the rebuild keeps only while the row holds that same
// confirmation, and the turn's end then takes it back rather than wait for a result (settle): the
// turn it rests on read no prompt that named these commits. While a read of the claim's row is
// already owed (rereadWait), leftEdits touches neither the claim nor the store: it carries the
// commits, logs one Error line naming them, and ends the send (leftEditsEnded). Where the send
// ends, adoptionErr, the error of an adoption that failed after naming the commits (adopt answers
// both), is counted on no task, since no outcome is posted, so the Error line of that end names it
// (adoptionError): leftEdits' own, or the one settleRefusal writes for the refusal
// (claimRefusal.adoptionErr).
//
// It is a decision of the send's goroutine, made under the machine's lock and ended by unlock as
// every decision is. The record is the claim's whatever became of the send. The task's prompt is
// composed again only on the one condition that send is still the pending task's: no outcome has
// ended it and the task it was made for is still pending at the generation it was made at. A send
// that is not goes on as it was (leftEditsUnchanged), and its outcome is fenced as ever; the claim
// is written with its record, and the next prompt it is sent names the commits.
//
// A turn that started while the adoption ran confirmed the task and told the claim's untold
// records by the task's id (confirmCarrying). Where send is the pending task's, what becomes of
// that confirmation is decided first, before the commits join the record: with no earlier prompt
// of the task outstanding (!awaitsResult) and that confirmation in doubt (confirmationInDoubt), the
// turn began before this send called Prompt and is another input's, so the confirmation and the
// handshake's are taken back (takeBackConfirmation) and the records it told are untold (untellBy),
// and a real turn of the prompt composed here confirms the task and tells them; an owed failure of
// the write below carries the take-back (carryTakeBack). With an earlier prompt of the task still
// outstanding, or a confirmation no longer in doubt, the confirmation stays: its turn is that
// prompt's, which never carried the sentence of the record this writes.
//
// The rule of the join is that it never drops commits whose telling a confirmation in doubt holds:
// told twice, never not at all (untellInFlight). So, before the commits join the record, a record
// told by the pending task's id goes back to untold while that confirmation is in doubt
// (confirmationInDoubt), and an Info line names it (untellLeftEditsInDoubt). In the take-back the
// record is untold already (untellBy). The other records keep their telling, since nothing joins
// them. A record told by any other id was told by a confirmation that stood, so its commits were
// read and these take their place: a let-go untells first whatever its doubt holds
// (untellInFlight, interrupted), and the retirements of a task a turn has taken while its
// confirmation is in doubt, by a newer task (queue) and by the workflow's stop of its phase
// (RetireStoppedTask), untell the record that doubt holds before the task retires
// (untellLeftEditsInDoubt). A record untold keeps the commits of the earlier adoption and takes
// these after them (LeftEdits.with), as recordEnd untells a telling before it joins its record
// (untellInFlight, EndedWork.joined). Joined while still told, the record would take these commits
// in place of the earlier ones, and no prompt would name those, which no turn may have read.
//
// leftEdits neither keeps nor carries the answer of a start of the working copy at the issue's
// branch. Where the pending task is the one the send was made for, it holds that answer already,
// kept by this send's startRan or by an earlier send, so the prompt composed again still begins
// with what moved (Delivery.message, startedNote), and the write of the claim and the task carries
// the answer. The carry made with that answer (keepStarted, Machine.carriedStart), where it made
// one, lasts until a write of the claim with its task lands (startWritten), so where this write is
// refused, or a read of the claim's row is owed, the read that lands keeps the answer again on the
// task the row holds (keepCarriedStart, reread), and the task's next send starts nothing again and
// its prompt still says what moved. Where the pending task is another one, no task keeps the
// answer: the issue's mark, which the send wrote before its adoption, keeps every later task of
// the generation from starting the working copy again (Deps.BranchStarted).
func (m *Machine) leftEdits(ctx context.Context, send *sending, commits []string, adoptionErr error) (next Delivery, prompt string, outcome leftEditsOutcome) {
	m.mu.Lock()
	defer m.unlock()
	now := m.deps.Clock.Now()
	if err := m.rereadWait(); err != nil {
		m.carriedEdits = m.carriedEdits.with(commits, send.id, now)
		attrs := []any{"delivery", send.id, "editsCommits", commits, "error", err}
		if adoptionErr != nil {
			attrs = append(attrs, "adoptionError", adoptionErr)
		}
		m.log.Error("supervise: a read of the claim's row is owed, so the commits the adoption left the edits in were not written; no prompt names them yet; the claim carries them and writes them again once its row is read, and a daemon restart before that loses them",
			attrs...)
		return Delivery{}, "", leftEditsEnded
	}
	p := m.claim.Pending
	own := m.send == send && p != nil && p.ID == send.id && send.generation == m.claim.Generation
	var cleared bool
	// The confirmation that stood when this decision ran, whether it clears it or keeps it for an
	// earlier prompt: a refused write records it (restoredDoubt.invalidatedAt).
	var invalidatedAt time.Time
	if own {
		invalidatedAt = p.ConfirmedAt.Truncate(time.Microsecond)
		if !m.awaitsResult() && m.confirmationInDoubt() {
			cleared, _ = m.takeBackConfirmation(p)
			m.untellBy(p.ID)
		}
	}
	m.untellLeftEditsInDoubt(pendingID(p))
	m.claim.LeftEdits = m.claim.LeftEdits.with(commits, send.id, now)
	m.carriedEdits = m.carriedEdits.with(m.claim.LeftEdits.Commits, send.id, now)
	m.unmarkCarried(sentences{leftEdits: true})
	send.carried.leftEdits = false
	if !own {
		err := m.persist(ctx)
		if m.refusal != nil {
			m.refusal.adoptionErr = adoptionErr
			return Delivery{}, "", leftEditsEnded
		}
		if err != nil {
			m.log.Warn("supervise: the claim that records the commits the adoption left the edits in was not written",
				"error", err)
		}
		m.log.Warn("supervise: the adoption left the edits no jj command had recorded in a commit, and the task it was made for is no longer this send's; the claim's next prompt names the commit",
			"delivery", send.id, "pending", pendingID(p), "editsCommits", commits)
		return Delivery{}, "", leftEditsUnchanged
	}
	if err := m.writeClaimAndPending(ctx); err != nil {
		if m.refusal != nil {
			if !invalidatedAt.IsZero() {
				m.restoredDoubt = restoredDoubt{delivery: p.ID, invalidatedAt: invalidatedAt}
			}
			m.refusal.adoptionErr = adoptionErr
			return Delivery{}, "", leftEditsEnded
		}
		m.carryTakeBack(cleared)
		m.log.Warn("supervise: the claim that records the commits the adoption left the edits in, and its task, were not written; they are written again at the next decision",
			"delivery", p.ID, "error", err)
	}
	next = *p
	m.log.Info("supervise: the adoption brought a stale working copy up to date and left the edits no jj command had recorded in a commit; the task names it",
		"delivery", next.ID, "issue", m.claim.Issue, "editsCommits", commits)
	if adoptionErr != nil {
		send.carried = sentences{}
		return next, "", leftEditsRewritten
	}
	prompt, send.carried = next.message(m.claim, send.linked, m.deps.CommentReviews)
	return next, prompt, leftEditsRewritten
}

// withStaleEdits is task with the sentence that names the commits a stale working copy's update
// left the edits in (staleEditsSentence), a blank line before it where the task says anything. It
// goes at the task's end, after any news the task's text renders, except before the two sentences
// of a reviewer's review round where the task ends with them (roundNamed, Delivery.RoundNamed),
// which stay the last two of each task the reviewer is sent (reviewround).
func withStaleEdits(task string, roundNamed bool, commits []string) string {
	body, round := task, ""
	if roundNamed {
		if cut, sentences, named := reviewround.Split(task); named {
			body, round = cut, sentences
		}
	}
	if body != "" {
		body += "\n\n"
	}
	return body + staleEditsSentence(commits) + round
}

// staleEditsSentence tells the role that the working copy was stale before its task, and where
// the edits that no jj command had recorded went when it was brought up to date: into commits,
// which are not checked out, and off the disk.
func staleEditsSentence(commits []string) string {
	const stale = "Before this task, the working copy was stale. Bringing it up to date left the edits that no jj command had recorded in "
	if len(commits) == 1 {
		return stale + "commit " + commits[0] + ", and they are no longer on disk: read them with `jj show " + commits[0] + "` and restore what you need."
	}
	return stale + "commits " + strings.Join(commits, ", ") + ", and they are no longer on disk: read each with `jj show <commit>` and restore what you need."
}

// startAtBranch starts the working copy every role of the issue shares at the issue's branch
// before d, a task of a next change written before the generation's start at the branch ran,
// reaches the agent (Delivery.StartAt): the runtime asks the claim's shim (Runtime.StartAtBranch).
// Who starts, and when, is startSend and sendPending's hold, which holds the start while another
// claim of the issue is in a turn. A start the shim answers is logged here, once, at Info, with
// the commit the working copy left and the one it stands on now. A refusal is logged where the
// send's outcome is (refused).
func (m *Machine) startAtBranch(ctx context.Context, token claim.Token, loc *runtime.Locator, d *Delivery) (runtime.StartedAt, error) {
	if loc == nil {
		return runtime.StartedAt{}, fmt.Errorf("start the working copy of %s at %s: the claim has no locator", token, d.StartAt.Bookmark)
	}
	begun := m.deps.Clock.Now()
	started, err := m.deps.Runtime.StartAtBranch(ctx, *loc, d.StartAt.StartAt)
	if err != nil {
		return runtime.StartedAt{}, err
	}
	m.log.Info("supervise: the working copy was started at the branch for the next change's task",
		"delivery", d.ID, "phase", string(d.Phase), "branch", d.StartAt.Bookmark, "base", d.StartAt.Base,
		"moved", started.Moved, "from", started.From, "at", started.At, "behindBase", started.BehindBase,
		"took", m.deps.Clock.Now().Sub(begun))
	return started, nil
}

// branchStarted reads whether the issue's mark that its generation's start of the working copy at
// the branch ran stands at d's generation (Deps.BranchStarted), before the send that owes d's start
// makes it (startSend): where it stands, another task of the generation started the working copy,
// and the send starts nothing. A mark that stands is logged here, once, at Info, since no start
// line follows it. The read is the daemon's store call, so it runs under the claim-write bound
// (bounded) rather than an agent round trip's (Timeouts.RPC). It runs on the send's goroutine,
// outside the machine's lock, so it is no write of a decision (Machine.write) and is made once: a
// failure is the send's, marked as the store's (runtime.ErrBranchStartMarkUnavailable) so that the
// send's refusal is logged by that name (table.go's refused) rather than as the transport's
// silence, and the task's next send reads again. Nil reads no mark: the start is made.
func (m *Machine) branchStarted(ctx context.Context, c Claim, d Delivery) (bool, error) {
	if m.deps.BranchStarted == nil {
		return false, nil
	}
	reading, cancel := m.bounded(ctx)
	defer cancel()
	marked, err := m.deps.BranchStarted(reading, c, d)
	if err != nil {
		return false, fmt.Errorf("%w: read whether %s's working copy started at %s in generation %d: %w",
			runtime.ErrBranchStartMarkUnavailable, c.Issue, d.StartAt.Bookmark, d.Generation, err)
	}
	if marked {
		m.log.Info("supervise: a task of this generation already started the working copy at the branch; the next change's task starts nothing",
			"delivery", d.ID, "phase", string(d.Phase), "issue", c.Issue, "generation", d.Generation, "branch", d.StartAt.Bookmark)
	}
	return marked, nil
}

// markBranchStarted raises the issue's mark to d's generation (Deps.MarkBranchStarted) once d's
// start of the working copy at the branch ran, at this send or an earlier one, before the adoption
// and the prompt (startSend), so the mark is durable before the task's worker begins its turn. It
// runs under the claim-write bound, once, for the reasons branchStarted does: a failure is the
// send's, marked as branchStarted marks it (runtime.ErrBranchStartMarkUnavailable), and the task's
// next send writes again, which changes nothing of a mark that stands (Deps.MarkBranchStarted).
// Nil writes no mark.
func (m *Machine) markBranchStarted(ctx context.Context, c Claim, d Delivery) error {
	if m.deps.MarkBranchStarted == nil {
		return nil
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	if err := m.deps.MarkBranchStarted(writing, c, d); err != nil {
		return fmt.Errorf("%w: mark that %s's working copy started at %s in generation %d: %w",
			runtime.ErrBranchStartMarkUnavailable, c.Issue, d.StartAt.Bookmark, d.Generation, err)
	}
	return nil
}

// tellStartRefused tells, once per task (StartAt.Told), that the shim refused to start p's working
// copy at its issue's branch, with the shim's words (Deps.StartAtRefused): the owning architect
// reads it, and a person or the architect resolves the branch by the refusal's ways out. The task
// waits, charged nothing and counted on the pending task as an answered failure (refused,
// answeredFailure), as a refused adoption is, and each sweep, hello, turn end or ready tries the
// start again until that act resolves it.
//
// The hook answers whether its notice is durable, and runs under the claim-write deadline as a
// write of the decision does (Machine.write). The mark is set only on that answer, and reaches the
// store with the refusal's own write of the delivery, so a notice whose enqueue failed leaves the
// task unmarked, and the task's next refusal tells again. A stop between the notice's commit and
// that write, or a refusal of that write, which builds the machine again over the stored row
// (settleRefusal), leaves the stored task unmarked too, and its next refusal asks for the telling
// again: the hook tells each task once (Deps.StartAtRefused), so nobody is told twice.
func (m *Machine) tellStartRefused(ctx context.Context, p *Delivery, err error) {
	if !p.StartAt.Set() || p.StartAt.Told || m.deps.StartAtRefused == nil {
		return
	}
	reason := runtime.RefusalReason(err)
	if reason == "" {
		reason = err.Error()
	}
	told := m.current()
	if err := m.write(ctx, func(ctx context.Context) error { return m.deps.StartAtRefused(ctx, told, *p, reason) }); err != nil {
		m.log.Warn("supervise: the owning architect could not be told that the shim refused to start the working copy; the next refusal tells again",
			"delivery", p.ID, "error", err)
		return
	}
	p.StartAt.Told = true
}

// confirmCarrying records that the pending delivery's turn started: the claim and the delivery
// together, because either half alone is a claim a restart reads wrongly — a working claim whose
// delivery is unconfirmed is re-sent under the same id and answered by the shim without a second
// turn, so its worker is never prompted again, and an idle claim holding a confirmed delivery holds
// one nothing retires. Once the write holds, the workflow is told the agent took its work
// (Deps.TaskConfirmed): a root whose wait that untaken task held is decided at the pass this fact
// owes rather than at the next tick. A write that failed tells no one, and one the rule owes is
// owed: the claim it carries is the claim memory holds from here on — the turn started whether or
// not the row says so — so the write is marked and made again at the claim's next decision
// (claimWriteFailed). The mark is taken beside saved rather than instead of it, and saved still
// sees the same error, because the two say different things: saved is the delivery's own, and
// settle writes it again before the next decision, where the mark is the claim's.
//
// The send that reached this turn clears the claim's prompt budgets and, with them, the
// delivery's record of the sends that failed before it (Delivery.SendFailures and its two
// companions): a task that got through carries zeroes, so what an operator reads on a pending
// delivery is the run of failures standing in the way of the send it is still waiting for,
// never one an earlier turn of the same task already got past. It is cleared on the delivery the
// claim holds, which is the row putClaimAndPending writes, so the write below carries it.
//
// A task of the entry the claim's handshake names records its confirmation there too, the first
// one only (Claim.Handshake, EntryHandshake.confirmed): the delivery's own ConfirmedAt goes with
// the delivery when the turn ends, and the handshake is what keeps when the worker took that
// entry's work. The same write carries it, since the claim is half of it.
//
// This is also where the claim's three records of what became of the agent's earlier work — the
// session the claim abandoned (AbandonedSession), what the last let-go of its process ended
// (EndedWork), and the commits a stale working copy's update left the edits in (LeftEdits) —
// become told, and it is the rule every other mention of their telling points to.
// A record is told at the confirmation of a turn of the task whose every prompt written to this
// process carried its sentence (Delivery.message, sentences, creditSentences), since the turn
// starting is the agent reading one of those prompts: every prompt of the task carries its one id,
// and the shim answers a send of an id it holds from the record an earlier prompt started, so no
// answer says which of them the agent read. It records the delivery whose confirmation told it
// (ToldBy). A confirmation later taken back takes that telling back with it, so the next prompt
// carries the sentence again (untellBy); one a let-go takes back once the prompt's result has come
// keeps it (interrupted). None is marked at the prompt's acknowledgement (acked): the pinned Oh My Pi
// acknowledges a prompt at its admission and can then answer it busy, and a sentence marked told
// there would never reach the agent, since the prompt sent after the busy answer would carry none.
// A turn of an id one of whose prompts carried no sentence — one sent before the record was
// written, or one an earlier daemon sent, of which this machine knows nothing — tells nothing, and
// the next prompt carries the sentence again: told twice, never not at all. So it goes where a
// let-go cuts off a turn that confirmed the task while the send of its prompt was still in flight
// or a prompt of the task still waited on its result, or a turn whose confirmation no send or
// prompt of this machine's own can settle (Machine.restoredDoubt): that turn may have been another
// input's, so the let-go takes the telling back (untellInFlight), and so does a retirement of the
// task that finds its confirmation so (queue, RetireStoppedTask). The records are the claim's
// fields, so they go in the same write as the confirmation, and a restart reads all of them or
// none. The one record told anywhere else is the old session's record of a let-go, which the
// abandonment of that session ends by no delivery (forgetStored, where that rule is written).
//
// A confirmation ends what was in doubt of an earlier one (clearRestoredDoubt): it rests on a
// send or a prompt of this machine's own, whose answer settles it, or on a prompt's own result.
// The one confirmation that rests on neither, the question a restart leaves, records its own doubt
// once this has run (confirmByQuestion), and waits for the task's own result as a confirmation a
// build from the store finds with no result recorded does.
//
// News of the approved design is told the same way, by the copy this write makes the delivery's
// credit (Delivery.Carried): news, as its caller took it from the one rule (creditNews) — the news
// every prompt of the id written to the claim's process carried, or none where two of them
// differed, since no answer says which of them the agent read — never the news the delivery holds
// now, which a send since may have rendered again with more in it. carried is which of the three
// records above those prompts all carried the sentence of, as its caller took it from the same
// copy (creditSentences). A turn's start, a restart's question and a prompt's result that confirms
// a task no turn was matched to all take both from that copy (turnAnswers, promptResulted). A
// second confirmation of the same delivery writes its own copy over the first, so the delivery
// holds one credit, the last one written.
func (m *Machine) confirmCarrying(ctx context.Context, news []byte, carried sentences) error {
	p := m.claim.Pending
	p.ConfirmedAt = m.deps.Clock.Now()
	p.credit(news)
	m.claim.Handshake = m.claim.Handshake.confirmed(*p)
	m.disarm(TimerTurn)
	m.askFirst = false
	m.clearRestoredDoubt()
	m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
	m.answeredFailures = 0
	p.SendFailures, p.LastSendFailureAt, p.LastSendError = 0, time.Time{}, ""
	if a := &m.claim.Abandoned; carried.abandoned && a.Tells() {
		a.Told, a.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent of the session its claim abandoned",
			"delivery", p.ID, "session", a.Session)
	}
	if e := &m.claim.EndedWork; carried.ended && e.Tells() {
		e.Told, e.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent what its relaunch ended",
			"delivery", p.ID, "cause", e.Cause, "ended", e.Generation)
	}
	if l := &m.claim.LeftEdits; carried.leftEdits && l.Tells() {
		l.Told, l.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent where a stale working copy's update left its edits",
			"delivery", p.ID, "editsCommits", l.Commits)
	}
	if err := m.writeClaimAndPending(ctx); err != nil {
		return err
	}
	if m.deps.TaskConfirmed != nil {
		m.deps.TaskConfirmed(m.current())
	}
	return nil
}

// turnBasis is the arm of turnAnswers that takes a turn naming no prompt for the pending task's,
// turnNone where none does, so a caller that needs to know which arm took the turn reads it here.
type turnBasis int

const (
	// turnNone takes the turn for no task's.
	turnNone turnBasis = iota
	// turnByPrompt is a prompt of the task still waiting on its result (Machine.outstanding).
	turnByPrompt
	// turnBySend is a send in flight whose answer is still to come (sendUnanswered), under any id.
	turnBySend
	// turnByTurnTimer is the wait for an acknowledged prompt's turn (TimerTurn).
	turnByTurnTimer
	// turnByQuestion is the question a restart left (askFirst), and nothing of this machine's own.
	turnByQuestion
)

// turnAnswers is the one answer to which prompt of the pending task a turn that starts now
// answers: the news of the approved design the turn is credited with (news), which of the claim's
// three untold records it tells (carried, sentences), both of which the turn's confirmation
// records (confirmCarrying), and the basis a turn that names no prompt is taken for the task's
// on, turnNone where it is not (turnBasis). beginTurn confirms the task by it, and so does
// sendPending where a restart's question finds the agent in a turn, so a new reason a turn is the
// task's is written here once. In order:
//
//   - While a prompt of the task waits on its result (Machine.outstanding), acknowledged or held
//     (awaitedPrompt), the turn is taken for that prompt's (turnByPrompt), and its confirmation
//     credits the news every prompt of the id written to the process carried (creditNews) and
//     tells the records every such prompt carried the sentence of (creditSentences): the shim
//     answers each later send of the id from the record the first one it holds started, so the
//     agent read one of them and no answer says which. An acknowledged prompt is one Oh My Pi
//     admitted, and the pinned Oh My Pi runs one admitted prompt at a time, so the turn is that
//     prompt's. A held prompt is one whose frame the daemon wrote while a compaction held the
//     send and whose reply did not come: written, not known to be received, and parked by Oh My
//     Pi until the handoff ends if it was. The turn confirms it only tentatively, since a turn is
//     no proof that Oh My Pi admitted it: a confirmation that rests on a held prompt is unproven,
//     and a let-go takes it back (sendUnproven). A resend that rendered an opening or composed a
//     sentence another prompt of the id did not carry adds none to what the turn's confirmation
//     credits or tells.
//   - Otherwise, while a send of the pending task is in flight and no answer has made it moot
//     (sendUnanswered), the turn is that send's (turnBySend; the INFRA-264 race, where the
//     prompt's own turn starts before its acknowledgement), and its confirmation credits what that
//     send carried to the agent, the copy of the shim's record of the pending id (creditNews), and
//     tells what every prompt of the id written to the process carried, this send's among them
//     (creditSentences). A turn of another input's that starts while the send is still adopting
//     the working copy or minting its identity is taken the same way, and the send's own outcome
//     takes it back with its credit wherever the prompt does not then run: a refused or lost send,
//     a busy answer or a result that ran no turn, a let-go while the send or its prompt is
//     outstanding (untellInFlight), and, after a build from the store forgot the send, the bound
//     that ends the wait for the task's own result (restoredResultDue, takeBackPending). Where the
//     prompt does run, its news and sentences were read, so the credit and telling stand.
//   - A send in flight under another id, its answer still to come, carried another delivery's
//     news and sentences — a retired task that a newer one replaced while its send was out — so
//     the turn is taken for the task's (turnBySend), and credits and tells nothing of it: told
//     twice, never credited or marked told for a prompt that was not this delivery's.
//   - A send whose answer has come (sending.resulted) is read as no send at all, under any id, so
//     a turn that starts after that answer is the task's only by the bullet below. The answer has
//     said what became of the prompt: a result that ran a turn says which turn that was
//     (promptResulted), and a no-turn answer takes the task back (promptAnswered, takeBackPending)
//     with its confirmation cleared, so the pending task's own send is read by its answer, not by
//     its id alone. Taken for the task's, such a turn would confirm a task with nothing left to
//     come that could take the confirmation back: a let-go in that turn would vouch for it
//     (confirmationInDoubt), and the end of the turn a busy answer named would retire the task as
//     served (settle). A resend that an earlier prompt's result marked answered, that result's
//     turn having ended in a provider error, is read the same way: nothing confirms the task, and
//     the retry sends it again.
//   - Otherwise the turn is taken for the task's while the wait for an acknowledged prompt's turn
//     is armed (turnByTurnTimer), or while a restart's question stands for a task it may take
//     (askFirst, askFirstNeverTakes; turnByQuestion), and it credits the one rule's news
//     (creditNews) where an acknowledged prompt carried news, as the copy the delivery holds says
//     (Delivery.Carried), and none where no prompt was acknowledged, and tells no record (this
//     machine sent no prompt it can vouch for). A confirmation the question alone makes rests on
//     no word of its prompt (confirmByQuestion). A turn a replay names by the pending id credits
//     and tells the same, and is that prompt's turn, in no doubt.
//
// Every branch that credits news takes it from creditNews, the one decision of what a turn is
// credited with, and every branch that tells a record takes it from creditSentences; the branches
// decide only whether a turn is credited and told at all.
func (m *Machine) turnAnswers(ctx context.Context) (news []byte, carried sentences, basis turnBasis) {
	p := m.claim.Pending
	switch {
	case m.awaitsResult():
		return m.turnNews(), m.creditSentences(p, nil), turnByPrompt
	case m.sendUnanswered() && p != nil && m.send.id == p.ID:
		return m.creditNews(p), m.creditSentences(p, m.send), turnBySend
	case m.sendUnanswered():
		return nil, sentences{}, turnBySend
	}
	news = m.acknowledgedNews(p)
	if _, awaiting := m.timers[TimerTurn]; awaiting {
		return news, sentences{}, turnByTurnTimer
	}
	if m.askFirst && (p == nil || !m.askFirstNeverTakes(ctx, *p)) {
		return news, sentences{}, turnByQuestion
	}
	return news, sentences{}, turnNone
}

// acknowledgedNews is what a turn of p is credited with where no prompt of p is outstanding:
// creditNews where an acknowledged prompt of p carried news, as p's unconfirmed copy says
// (Delivery.Carried, written at each acknowledgement by copyTurnNews and read back after a
// restart), and none where none did (unsentNews). The copy says only whether; what is credited is
// creditNews's, since a later prompt of p may have carried other news since the copy was written.
func (m *Machine) acknowledgedNews(p *Delivery) []byte {
	if p == nil || len(p.Carried) == 0 {
		return nil
	}
	return m.creditNews(p)
}

// confirmByQuestion confirms the pending task with news and carried sentences (confirmCarrying)
// on the word of the question a restart left alone (turnByQuestion): a turn that names no prompt,
// with no send or prompt of this machine's own outstanding and no wait for a prompt's turn armed
// (beginTurn), or the agent's answer that it is streaming (sendPending). Such a turn may be another
// input's, so the confirmation is in doubt as one a build from the store finds with no result
// recorded is (doubtConfirmation, event "restart question"): it waits for the task's own result,
// and the task goes out again if none comes within the bound (TimerRestoredResult).
// The doubt is recorded wherever the confirmation stands in memory, its write landed or owed;
// a write the rule refuses builds the machine again over the row, which holds no confirmation.
func (m *Machine) confirmByQuestion(ctx context.Context, news []byte, carried sentences) error {
	err := m.confirmCarrying(ctx, news, carried)
	if m.refusal == nil {
		m.doubtConfirmation(m.claim.Pending.ID, doubtEventQuestion)
	}
	return err
}

// settle retires a delivery whose life is over, and runs around every decision. The first two rules
// hold however the claim got where it is — the turn ending, a suspension — and hold again at once
// for a claim restored from a store a crash left in between: a confirmed delivery lives exactly as
// long as its turn, and a suspended claim holds no task the suspension finished. A death takes
// the task whose turn it ended back first (interrupted), so the confirmed-turn rule finds nothing
// to retire. A death that leaves the claim failed can still reach the conditional ended-look rule
// below. An update round's replacement holds the process it is about to end
// (podReplacementHolds), and a confirmed task outlives its turn's end under that hold: the dying
// agent reports the end of the turn the replacement cuts off before the runtime reports the
// process gone, and the displacement that follows takes the task back for the relaunch.
//
// Which turn was the delivery's is what the result of its outstanding prompt answers
// (Machine.outstanding), and until it has, no turn that ends is taken for it (resultPending).
// Oh My Pi's agent_end names no prompt at all, and with background work on for every role a
// background result wakes a settled session and starts a turn the daemon never prompted: a
// confirmed task retired at that turn's end would be one the role never worked, and the turn that
// really is its own would serve no run. The result lands on the heels of the agent_end of the
// turn the prompt ran, so the wait is milliseconds; a prompt the agent refused leaves none
// outstanding, and the turn's end decides as it always did. A build from the store leaves none
// outstanding either, nor does the question a restart leaves on the agent's word, so a
// confirmation either finds with no result recorded waits for the task's own result the same way
// (Machine.restoredDoubt), and goes out again where none comes within the bound
// (TimerRestoredResult); one the stored row holds a result for (Delivery.Ran) is retired at the
// turn's end.
//
// A confirmed task likewise stays while a send of the task's prompt is in flight and no answer has
// made it moot (sending.resulted): its own result or its refusal after the acknowledgement, or a
// turn-reporting result of any prompt of the task (resultPending's send window). A turn that starts
// then is taken for the task's (turnAnswers), and its end can be decided before the send's
// acknowledgement, which reaches the machine on the send's own goroutine (sending). A task retired
// at that end would have its prompt's result dropped as stale (fence), and with it the final credit
// of the news the prompt carried, which would then be owed and sent again, or the provider error
// that leaves the work owed (providerErrored). The send's outcome and the prompt's result say which
// turn it was, as they do for a prompt acknowledged first.
//
// A daemon suspension ends the claim's phase, so a task queued for a phase is the finished phase's
// and goes with it; the next resume is handed its new phase's task, never that one. An operator
// suspension is different: the operator resumes this same claim, so its pending phase task waits
// through that suspension and is sent after the operator's resume. A released claim's is the same
// — the daemon released an idle pod, not the phase, and the role's next wake resumes this session
// in that phase with the task it kept. SuspendSource.RetiresPhaseTask is the one statement of
// which sources end the phase. A task of no phase is likewise not the workflow's to end.
//
// A third thing holds the same way, and a death that fails the claim reaches it too: a suspended
// or failed claim holds no unconfirmed task of a production check look that ended. RetireLookTask
// leaves a confirmed task to its turn's end, but a let-go there takes a confirmation in doubt back
// (letGo, sendUnproven), and a death takes its task back (interrupted), so a task RetireLookTask
// left confirmed is unconfirmed after that end, on a claim that sends nothing. It is retired once
// the look fence answers that its look ended (lookHolds), unless a send is in flight, as
// RetireLookTask keeps a task then (ErrTaskSending). Only such a task in those two states is put
// to the fence, so the decisions of a working, idle or ready claim read nothing more. A read that
// fails retires nothing and fails the decision, and the next decision reads the fence again.
func (m *Machine) settle(ctx context.Context) error {
	p := m.claim.Pending
	// The provenance of leftEdits' refused write (restoredDoubt.invalidatedAt) lasts only while the
	// pending task holds that confirmation under that id with no result of it come: a retirement, a
	// new confirmation or a result ends it here.
	if !m.restoredDoubtStands() || !m.restoredDoubt.invalidated(p) {
		m.restoredDoubt.invalidatedAt = time.Time{}
	}
	if p == nil {
		return nil
	}
	if m.unsaved {
		if err := m.saved(m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx))); err != nil {
			m.log.Warn("supervise: the pending delivery is still not written", "delivery", p.ID, "error", err)
			// A refused write ends the decision, as a refused repair does (handle): its caller
			// returns, so no fence, row or send acts over a claim the rebuild is about to replace.
			if m.refusal != nil {
				return err
			}
		}
	}
	// Take back only the confirmation that stood when leftEdits' refused write was asked for: no
	// prompt its turn read named the commits that decision recorded. The pending id and exact
	// confirmation must still match its memory-only provenance. A later confirmation under the same
	// id, or one found after a restart, waits for its own result.
	if (m.claim.State == StateReady || m.claim.State == StateIdle) && m.send == nil && !m.awaitsResult() &&
		!m.restoredDoubt.invalidatedAt.IsZero() &&
		m.claim.LeftEdits.Tells() && m.claim.LeftEdits.Delivery == p.ID {
		return m.takeBackPending(ctx, taskRead)
	}
	turnOver := !p.ConfirmedAt.IsZero() && m.claim.State != StateWorking && !m.resultPending() && !m.podReplacementHolds()
	suspended := m.claim.State == StateSuspended && p.Phase != "" && m.claim.SuspendedBy.RetiresPhaseTask()
	if !turnOver && !suspended {
		if !p.ConfirmedAt.IsZero() || p.CheckLook.Look <= 0 || m.send != nil ||
			(m.claim.State != StateSuspended && m.claim.State != StateFailed) {
			return nil
		}
		holds, err := m.lookHolds(ctx, *p)
		if err != nil {
			return err
		}
		if holds {
			return nil
		}
	}
	completed := turnOver && !suspended && p.Ran && m.completedTask == p.ID &&
		m.claim.State != StateFailed && m.claim.State != StateRetired && !m.claim.answeredOpenRound()
	return m.retirePendingWithCompletion(ctx, completed)
}

// sendUnproven is whether the pending task's confirmation is in doubt (confirmationInDoubt, which
// reads the pending task, its confirmation and the successful result) and rests on nothing Oh My
// Pi admitted: no acknowledged prompt of the task is outstanding, and either the task's own send is
// still in flight, a held prompt is outstanding (awaitedPrompt's two states), or the
// confirmation is one no send or prompt of this machine's own can settle (restoredDoubtStands): a
// build from the store found it with no result recorded, or the question a restart leaves made it
// on the agent's word. A turn took the task for its own on the strength of a send whose answer has
// not come, or of nothing this machine can still hear, so it may have been another input's. A
// let-go fences out the answer that would settle it and takes the confirmation back (letGo). It is
// the one reading of that rule there. A confirmation in doubt with no send of the task in flight
// has no send to read, so the send is read only where there is one.
func (m *Machine) sendUnproven() bool {
	if !m.confirmationInDoubt() || m.acknowledgedPrompt() {
		return false
	}
	return m.awaitsResult() || (m.send != nil && m.send.id == m.claim.Pending.ID) || m.restoredDoubtStands()
}

// promptFailed is a prompt that was acknowledged and then came to nothing with no answer: the wait
// for its turn ran out (noTurn). It hands the prompt's outcome to the prompt budget, which charges
// it where the policy says so (chargePrompt, Charges), so an agent that never takes one and never
// answers walks its budget to the relaunch and the retirement; the budget's one other caller is a
// turn a provider error ended (providerErrorTurnEnded), whose outcome the policy waives. The task
// goes back to waiting. read says whether the agent may have read it, and is the caller's to
// answer, not the policy's: a turn that has not started may still be this task's, and a prompt
// the agent said within the wait it could not take, being in a turn of its own, never ran
// (Machine.waitAnswer). A prompt the far side answered goes through promptAnswered instead, which
// charges nothing.
//
// The wait that ran out names no prompt, and its prompt stays outstanding, since its turn at the
// pin is still the session's next (Machine.outstanding). Whatever stays outstanding is what the
// take-back reads (takeBackPending).
func (m *Machine) promptFailed(ctx context.Context, o runtime.Outcome, read bool) error {
	err := m.takeBackPending(ctx, read)
	m.disownTurn()
	if err != nil {
		return err
	}
	return m.chargePrompt(ctx, o)
}

// promptAnswered is a prompt Oh My Pi acknowledged and then answered a failure with no turn of its
// own running: it ran no turn for it, or refused it. The task goes back to waiting and nothing is
// charged, since an agent that answers is live. The answer is recorded on the pending task as a
// failed send, as refused records the answers to a send (Delivery.SendFailures), and is counted
// for the issue's architect (answeredFailure). read says whether the agent may have read it: a
// result that ran no turn may have been, and a refusal never was. why is the far side's text. The
// caller has already ended the wait for the prompt its answer names (answered,
// Machine.outstanding), so the take-back finds none outstanding and writes the task. A
// confirmation the take-back clears was a turn's that is not the task's, so that turn's end names
// no delivery (disownTurn), as after promptFailed.
func (m *Machine) promptAnswered(ctx context.Context, read bool, why string) error {
	p := m.claim.Pending
	p.failedSend(m.deps.Clock.Now(), storetext.FarSideError(why))
	// The take-back's write carries the record, since the delivery it writes is this one.
	err := m.takeBackPending(ctx, read)
	m.disownTurn()
	return errors.Join(err, m.answeredFailure(ctx, p.LastSendError))
}

// failedSend records one more send of the task that came to nothing without reaching a turn, at
// at by the machine's clock, with kept, the far side's text as the daemon keeps it
// (Delivery.SendFailures and its two companions).
func (d *Delivery) failedSend(at time.Time, kept string) {
	d.SendFailures++
	d.LastSendFailureAt, d.LastSendError = at, kept
}

// interruptedTask begins a task taken back from a turn its process could no longer finish
// (interrupted), once nothing untold stands in front of it: the claim's record of the let-go that
// cut the turn off has been told, or no record names it (message). Oh My Pi does not continue an
// interrupted turn when its session is resumed, and the resumed session already holds the task,
// so the agent is told to carry on from where the turn stopped, not start over. It is the record's
// own sentence for a task whose turn was cut off (relaunchSentence), under cause, the cause the
// claim's record names (EndedWork.Cause): the let-go that took the task back, whichever path that
// was — a death, a displacement, a repoint, a stall, a stale plugin, a suspension — rather than
// the last death's words, which named a death for every one of them. It says what that end took
// with it: a tool call in flight answered nobody, and the daemon cannot say which subagents and
// background jobs went with the process, so it says that every one of them is gone, none of which
// the resumed transcript shows as missing — a worker relaunched six times in an hour and told none
// of this read its own transcript as work in progress (dispatch://INFRA-714 R6). A record with no
// cause says so plainly rather than inventing one.
func interruptedTask(cause string) string {
	return relaunchSentence(EndedWork{Cause: cause, Turn: true, TaskTurn: true}, true) + "\n\n"
}

// sentAgainTask is the sentence in front of a task a death the daemon judged of its process took
// back, sent again to that same process after a read found it running (Claim.sentAgain): it says
// why the task comes again and that the process did not end, and nothing of a cause or a turn. It
// need not open the prompt: the sentence and the out-of-memory note of an earlier end the read
// put back untold go in front of it (Delivery.message).
const sentAgainTask = "This task is sent to you again because the daemon wrongly read your process as ended; " +
	"your process did not end, so carry on from where your conversation stands.\n\n"

// sentAgain is whether d is the task a death the daemon judged of the claim's process took back,
// sent again to that process, which a read found running (EndedWork.SentAgain): the record names
// d's id. A task of another id is not, and neither is the task once a turn has run its prompt to
// its result or once the process is let go, each of which ends the mark (promptResulted, letGo);
// a prompt of the task that came to nothing, or a send that rewrote it for its news, leaves the
// mark on the id the task keeps (takeBackPending, rewritePending). The record can be an earlier
// launch's end that the read put back (EndedWork.Earlier), so its launch says nothing here.
func (c Claim) sentAgain(d Delivery) bool {
	return c.EndedWork.SentAgain != "" && d.ID == c.EndedWork.SentAgain
}

// abandonedTask begins the first prompt given to the agent that replaced a session the claim
// abandoned (forgetStored): one whose last turns the provider refused, one left behind by a
// fresh session the operator or the controller asked for or by the operator's forget-session
// (forgottenBy), one no session store holds any more, one left behind by a start for another agent
// than the one whose session the claim held (revive), or one the daemon replaced for the project
// controller (replaceEndedSession, replaceAgedSession). Nothing in a new session says that an
// older one existed, so a worker reading an empty transcript takes its task for a fresh start and
// does again what is already pushed (item 4 of the refusal section of the phase-workflow spec). It
// names the session that was left behind and why in the words the claim recorded, and then the
// two things that outlive a session: the branch of the delivery's task (d.BranchOf(c.Issue)), and
// the handoff records the issue's phases wrote on the Dispatch issue.
//
// The controller works no checkout and has no architect, so it is told neither: its sentence
// (controllerAbandonedTask) names the session it replaces and why, and says that Envoy messages
// sent to that session may be lost, before the start message its keeper sends it
// (dispatch://INFRA-2045 R4).
//
// last is whether this sentence is the last one before the task, and so ends in the task's own
// instruction: in front of a task with no record's sentence after it. Where the record's sentence
// follows it (EndedWork.Tells), that sentence is the last and carries the instruction instead
// (relaunchSentence); in front of the daemon's own delivery of a relaunch's record, which has no
// task (Delivery.Relaunch), neither carries one (Delivery.message).
//
// The reason can be far-side text read into an agent's prompt — a runtime's account of a death,
// or the provider's own words in a failure an earlier daemon wrote — so it is quoted as a Go
// string with %q, the way a check run's name is where the daemon reads one into a prompt
// (workflow's namedConclusions): the quotes bound it, and a newline or a quote inside it is
// escaped rather than ending the sentence that carries it, so no refusal text can read as an
// instruction of the daemon's own. The abandoned session's id is quoted the same way, with %q.
//
// A session that was another agent's than the one the claim records now
// (AbandonedSession.OfAnotherAgent) gets a sentence of its own: the agent it is told to is new on
// its step, so it is told that the session was another agent's, of an earlier step, and that the
// branch and the earlier steps' handoff records say what was done, not that work of its own was
// lost and must not be repeated. That holds whether the start of the new agent left the session
// behind or the earlier agent lost it before that start.
func abandonedTask(c Claim, d *Delivery, last bool) string {
	if c.Role == claim.RoleController {
		return controllerAbandonedTask(c, last)
	}
	read := fmt.Sprintf("read the issue, then your branch %s and the handoff records its phases wrote on "+
		"the issue, which `dispatch handoff-read --issue %s --phase <word>` reads (%s)",
		d.BranchOf(c.Issue), c.Issue, handoffWords())
	another := c.Abandoned.OfAnotherAgent(c.SessionAgent)
	var sentence string
	if another {
		sentence = fmt.Sprintf("You are a new agent on this step. The session this claim ran before this one, %q, was another "+
			"agent's, of an earlier step, and was left behind: %q. You start in a session of your own, and nothing of that "+
			"session is yours: what the earlier steps did is in what they pushed and committed and in what they reported. "+
			"Before you begin, %s.", c.Abandoned.Session, c.Abandoned.Why, read)
		if last {
			sentence += " Then do the task."
		}
	} else {
		sentence = fmt.Sprintf("The session this claim ran before this one, %q, was abandoned where it stood: %q. "+
			"This session is a new one: the turns, tool calls, subagents and background jobs of that session are "+
			"gone, and only what it pushed and committed survives. Before you repeat any of that work, %s, and "+
			"tell the architect your Legion addressing line names what you found, unless that is you or it names none.",
			c.Abandoned.Session, c.Abandoned.Why, read)
		if last {
			sentence += " Then continue the task."
		}
	}
	return sentence + "\n\n"
}

// controllerAbandonedTask is abandonedTask for the project's controller: the session it replaces
// and why, quoted as abandonedTask quotes them, that the old session's work is gone, and that an
// Envoy message sent to the old session may never reach this one, so the controller reads the
// records its start procedure reads rather than wait for a message it may never get.
func controllerAbandonedTask(c Claim, last bool) string {
	sentence := fmt.Sprintf("The session this controller ran before this one, %q, was replaced by this one: %q. "+
		"This session is a new one: the turns, tool calls, subagents and background jobs of that session are "+
		"gone, and Envoy messages sent to that session may be lost, so read the daemon's state and the Dispatch "+
		"records your start procedure reads before you act on any of that session's work.",
		c.Abandoned.Session, c.Abandoned.Why)
	if last {
		sentence += " Then continue the task."
	}
	return sentence + "\n\n"
}

// handoffWords is every phase word an issue's handoff records are written under, in the
// transition table's order: the records the replacement of an abandoned session is told to read.
// It is built from the phases themselves (phase.All, phase.Handoff) rather than spelled here, so
// a phase that gains a handoff later is named in this prompt without anyone remembering to come
// back.
func handoffWords() string {
	names := make([]string, 0, len(phase.All))
	for _, p := range phase.All {
		if word, _, ok := phase.Handoff(p); ok {
			names = append(names, word)
		}
	}
	return strings.Join(names, ", ")
}

// outOfMemoryTask follows the sentence of a task's interruption on a task whose turn ended when
// its pod ran out of memory. The agent cannot see why the kubelet ended its container, and the
// heavy work that filled the pod is the thing it must stop doing there, so it is told what
// happened and where the rule about work a pod does not run is written.
const outOfMemoryTask = outOfMemoryStatement + outOfMemoryGuidance

// outOfMemoryStatement is outOfMemoryTask's account of what happened, and outOfMemoryGuidance what
// the agent does about it. In front of a task whose record already says the pod ran out of memory
// in the daemon's plain sentence, which names the container's memory limit (EndedWork.Death), the
// note is the guidance alone (outOfMemoryNote), so the task says once that the pod ran out of
// memory, in the sentence that names the limit (dispatch://INFRA-1117 R9).
const (
	outOfMemoryStatement = "Your pod ran out of memory. Kubernetes ended the container that runs " +
		"every role of this issue, with the reason OOMKilled, and that end is what stopped your turn. "
	outOfMemoryGuidance = "The work that filled the pod can be another role's, not yours. Run a heavy build or a whole test " +
		"suite in CI or where your deployment's instructions say.\n\n"
)

// outOfMemoryNote is the out-of-memory note in front of a task taken back from a turn its pod's
// running out of memory cut off, where ended is the record the sentence in front of it tells:
// outOfMemoryTask, or its guidance alone where that record is of the `roles` container killed for
// passing its memory limit (runtime.DeathMemoryLimit), whose cause opens with the plain sentence
// naming that limit (plainCause, endDied).
func outOfMemoryNote(ended EndedWork) string {
	if ended.Death == runtime.DeathMemoryLimit {
		return outOfMemoryGuidance
	}
	return outOfMemoryTask
}

// interrupted takes back the pending task whose turn the claim's process can no longer finish — it
// died, or a forced stop is about to end it — so the relaunched agent's ready sends it again: Oh My
// Pi does not resume the turn itself. why names which, for the line it logs. The turn ran,
// so the agent read the task and it keeps its read mark; it goes back unconfirmed under its id,
// which the new process's shim holds no record of, marked Interrupted, so it is sent behind the
// sentence of its interruption (message). outOfMemory says that end was the pod running out of memory,
// which adds outOfMemoryTask to what is sent; it is written on every call, true or false, so a
// second interruption of the same task for another reason clears a note that no longer
// describes it.
// The task is neither retired nor its run marked served, since the turn never finished. A task
// whose turn ended while its prompt's result was still to come, which leaves the claim idle with
// the task confirmed, is taken back as one whose turn still runs: no result has said that turn was
// the task's (resultPending), and the process that would send it is going. A task no turn has
// confirmed is left as it is: the relaunch sends it as it was. An older daemon's ask of an update
// round is the one task the relaunch never sends: it keeps its id, which names its round, and
// sendPending drops it.
//
// The taken-back task becomes the claim's only once its write has landed. A write that fails
// leaves the task confirmed in memory as in the store, and the process is still recorded, so the
// sweep finds it gone again and this takes the task back then — where a task taken back in memory
// alone would be skipped by that death, relaunched from a store still holding it confirmed, and
// retired as served by a restart.
//
// The wait for the task's prompts' results ends with that same write (Machine.outstanding),
// after it rather than before, and for every prompt of the task at once: the turn they ran is
// the one this ends, and the process that would answer them is going. While the task stands
// confirmed, the wait is what keeps the turn that ends next from being taken for a prompt of its
// (resultPending), and settle retires a confirmed task of a ready or idle claim the moment
// nothing is waiting on a result for it (turnOver). Ending the wait for a take-back that did not
// land would leave a claim whose task is confirmed, whose prompts are over as far as this machine
// is concerned, and whose next settlement retires a task no turn ever finished. A take-back that
// did land leaves the task unconfirmed, which settle retires in no state at all.
//
// A take-back that lands also marks the task as taken from a turn of the process the claim records
// (Machine.cutTurnOf), and the let-go that follows records from that mark that the task's turn was
// cut off, whatever the claim's state (recordEnd): the confirmation it clears is what that let-go
// would otherwise read, and it reads that only where a turn still runs. A decision that records
// its let-go before this take-back marks the task first (recordGoneEnd).
//
// What the confirmation it clears told stays told (confirmCarrying) where the result of the prompt
// it confirmed has come: that result says a turn ran the prompt, so the agent read the sentence the
// prompt carried, and the let-go that cuts that turn off takes no telling back (untellBy). A
// confirmation a turn took while the send of its prompt was still in flight, or while a prompt of
// the task still waited on its result, may be another input's, and goes back to untold with the
// confirmation (untellInFlight, where that rule is), in the same write as the delivery when a
// telling moved. The untelling stands in memory while that write is owed, since untold is the safe way
// round, and the claim's next write carries it; a write the rule refuses ends the decision with
// the machine built again over the claim's row (settleRefusal), which holds the telling the store
// holds. The record of the let-go that cut the turn off is new words, and is told by a prompt of
// its own.
//
// The record of a death died judged keeps the told record of an earlier launch's end
// (EndedWork.Earlier) as it stood when the death's record was written (recordEnd), before this
// take-back. Where the confirmation this clears told that record and this daemon has taken no
// clean result of the confirmed prompt (Machine.ranTask), this stores that record untold, and
// memory takes it once the write lands, as it takes TookBack. That is the untelling
// untellInFlight makes while the prompt's result is awaited, for the case it cannot see: after a
// restart this machine waits on no prompt of the task, and a read that finds the process running
// would otherwise put back a record told by a confirmation the task no longer holds. The marks the
// earlier end's take-back left on the task are saved for that read (EndedWork.TookBackEarlierTask,
// TookBackEarlierOutOfMemory) where the task carries them and this daemon has taken no clean
// result of the prompt this replaces: a turn that ran that prompt to its result was not
// interrupted, so the task sent again after the read says nothing of an interruption. Both rules
// read a clean result this daemon took since it started, since ranTask is memory only. After a
// restart between that result and the death, this reads no clean result: it stores the record
// untold and saves the marks, and the task sent again tells that end again with its interruption.
//
// The claim's handshake gives back the same confirmation by the same reading (Claim.Handshake,
// EntryHandshake.unconfirmed), where it was this task's: a turn that may be another input's is no
// proof that the worker took the task, and a handshake that kept it would give the state an
// `entryConfirmedAt` for an entry the worker may never have taken (dispatch://INFRA-2614 R6). The
// doubt is read here, before anything forgets the send or the prompts outstanding
// (confirmationInDoubt). A confirmation whose prompt's result has come, or for which no send or
// prompt of the task was outstanding and no build from the store or restart's question left a
// doubt (Machine.restoredDoubt), is one a turn of the task did take, and the handshake keeps it
// across the relaunch. Unlike the untelling, the handshake moves only with the take-back's write,
// as queue writes it: the claim goes with the delivery when either changed, and a write that fails
// leaves the handshake as the store holds it, for the take-back made again to read. A take-back
// that lands ends the doubt with the confirmation (clearRestoredDoubt).
func (m *Machine) interrupted(ctx context.Context, why string, outOfMemory bool) error {
	_, err := m.takeBackInterrupted(ctx, why, outOfMemory)
	return err
}

// takeBackInterrupted is interrupted, answering beside its error the store call its write made,
// for a caller that keeps a failure the rule owes on the claim's owed mark
// (suspendOverADeadProcess). A failure of that write is put to the rule here (writeFailed): memory
// takes the take-back only once the store has, so an owed failure leaves nothing of it to make
// again.
func (m *Machine) takeBackInterrupted(ctx context.Context, why string, outOfMemory bool) (string, error) {
	p := m.claim.Pending
	if p == nil || p.ConfirmedAt.IsZero() {
		return "", nil
	}
	m.log.Warn("supervise: "+why+"; the task waits for the relaunch", "delivery", p.ID)
	next := *p
	next.ConfirmedAt, next.Interrupted, next.OutOfMemory = time.Time{}, true, outOfMemory
	// The confirmation goes, and with it the credit its copy held: the write ends it with the
	// copy, where the turn's result had not yet made it final, and the relaunch's prompt carries
	// the news again.
	next.credit(nil)
	doubt := m.confirmationInDoubt()
	untold := m.untellInFlight()
	stored := m.stored()
	// Store the take-back and the earlier task's marks with the delivery so a restart can undo
	// the take-back: the death's record keeps an earlier launch's (EndedWork.Earlier), told or
	// not, whose take-back may have marked this task. A prompt run to a clean result this daemon
	// took (ran) was no interrupted turn, and a telling by the confirmation this clears with no
	// such result goes back to untold, in a copy that memory takes once the write lands.
	e := &stored.EndedWork
	keptEarlier := e.Died && e.Generation == m.claim.Generation && e.Earlier != nil
	if keptEarlier {
		ran := m.ranTask == p.ID
		e.TookBack = next.ID
		e.TookBackEarlierTask = e.Earlier.TaskTurn && p.Interrupted && !ran
		e.TookBackEarlierOutOfMemory = e.TookBackEarlierTask && p.OutOfMemory
		if e.Earlier.Told && e.Earlier.ToldBy == p.ID && !ran {
			earlier := *e.Earlier
			earlier.Told, earlier.ToldBy = false, ""
			e.Earlier = &earlier
		}
	}
	var handshakeMoved bool
	if doubt {
		stored.Handshake, handshakeMoved = m.claim.Handshake.unconfirmed(*p)
	}
	method := "PutDelivery"
	var err error
	if untold || handshakeMoved || keptEarlier {
		method = "PutClaimAndDelivery"
		err = m.putClaimAndDelivery(ctx, stored, next)
		m.recorded(ctx, err)
	} else {
		err = m.putDelivery(ctx, next)
	}
	if m.writeFailed(method, err) != nil {
		return method, err
	}
	*p = next
	m.claim.Handshake, m.claim.EndedWork.TookBack = stored.Handshake, stored.EndedWork.TookBack
	m.claim.EndedWork.TookBackEarlierTask = stored.EndedWork.TookBackEarlierTask
	m.claim.EndedWork.TookBackEarlierOutOfMemory = stored.EndedWork.TookBackEarlierOutOfMemory
	m.claim.EndedWork.Earlier = stored.EndedWork.Earlier
	m.forgetOutstanding()
	m.clearRestoredDoubt()
	m.cutTurnOf, m.replaced = next.ID, next.ID
	return method, nil
}

// taskRead and taskUnread say whether the agent may have read a task being taken back: the task
// keeps its delivered mark when it may have been read, which is what lets a completion reported
// from a turn the daemon did not deliver be attributed to it.
const (
	taskRead   = true
	taskUnread = false
)

// ordinaryEnd is interrupted's outOfMemory at a call site that ends the turn of a process still
// running — one replaced mid-turn, for a stale address, a stale plugin, a stalled turn or a paced
// launch whose turn has come, or one a held suspension's deadline stops — where nothing ended the
// pod's container, so the end was not the pod running out of memory. A death and a displacement
// pass the observation's own OutOfMemory instead, and the suspension that lands over a process a
// report found gone passes what that report recorded (suspendOverADeadProcess, goneDeath).
const ordinaryEnd = false

// markRead and clearReadMark are the only writers of the pending task's read mark: its
// acknowledgement time (DeliveredAt), the request the acknowledged send went out under (MarkedBy,
// Machine.prompts) and the connection that acknowledgement came on (Machine.markedThrough, the
// connection the send went through) are set together and cleared together, so the send a late
// refusal is judged against is always the one whose acknowledgement set the mark standing now. Each
// also records that a prompt of this task went out (Delivery.Prompted), as the send itself does: an
// outcome of either kind is proof that the agent was put to it.
//
// clearReadMark is a prompt that came to nothing unread, so the copy of the news an unconfirmed
// task holds (Delivery.Carried) goes back to that of the first prompt still outstanding, or to none
// (copyTurnNews): the prompt that set it starts no turn. A confirmed task keeps the copy its
// confirmation credited, which only that confirmation's own take-back moves. The working copy
// the prompt's acknowledgement put the agent in goes too (agentCopy, takeAck): the agent never
// took the prompt, so it may still work in the copy it worked in before.
func (m *Machine) markRead(p *Delivery) {
	p.DeliveredAt, p.MarkedBy, p.Prompted = m.deps.Clock.Now(), p.ID, true
	if m.prompts.delivery == p.ID && m.prompts.acked != "" {
		p.MarkedBy = m.prompts.acked
	}
	m.markedThrough = m.sentThrough
}

func (m *Machine) clearReadMark(p *Delivery) {
	p.DeliveredAt, p.MarkedBy, p.Prompted = time.Time{}, "", true
	m.markedThrough = 0
	m.copyTurnNews(p)
	if at, phase := p.phaseCopy(m.claim.Issue); phase && at == m.agentCopy {
		m.agentCopy = ""
	}
}

// markUnread drops the pending task's read mark without touching its id or its budget: an
// outcome that arrived for a send this machine had already given up on says only that the agent
// never read the task.
func (m *Machine) markUnread(ctx context.Context) error {
	p := m.claim.Pending
	marked := !p.DeliveredAt.IsZero()
	m.clearReadMark(p)
	if !marked {
		return nil
	}
	return m.putPending(ctx)
}

// copyTurnNews writes, on a task no turn has confirmed, the copy of the news its next turn would
// credit: the one rule's news while a prompt of it is outstanding, whose turn is the session's
// next, none where no prompt is (turnNews). A confirmed task keeps the copy its confirmation fixed.
// It is the one writer of the pending task's unconfirmed copy: for an acknowledgement (acked), a
// prompt that came to nothing (clearReadMark), a confirmation taken back (takeBackConfirmation)
// and a let-go (letGo). It answers whether the copy changed, so a caller that leaves the write of
// the delivery to settle marks it unsaved (letGo). A let-go's take-back of a confirmation
// (interrupted) writes no copy of the pending task: it drops the copy of the task that takes that
// task's place once its write lands (credit, with no news).
func (m *Machine) copyTurnNews(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() {
		return false
	}
	news := m.turnNews()
	changed := !bytes.Equal(p.Carried, news)
	p.credit(news)
	return changed
}

// credit writes news as the delivery's copy (Carried), not yet final (Ran). It is how every writer
// of the copy writes it — a confirmation (confirmCarrying), the writer of an unconfirmed copy
// (copyTurnNews) and a let-go's take-back of a confirmation (interrupted), which drops the copy
// and with it the credit the confirmation held — so no copy is ever written beside a stale mark
// that it is final, and no confirmation, made or taken back, keeps the result an earlier one
// recorded.
func (d *Delivery) credit(news []byte) {
	d.Carried, d.Ran = news, false
}

// awaitResult records id as the prompt of the pending task Oh My Pi acknowledged, whose result is
// still to come (Machine.outstanding). An id already recorded stays as it is: the shim answers a
// prompt it has a record of without a second turn (shimwire's dedupe), so its acknowledgement can
// come twice for one prompt. It records no news: what a turn of that prompt is credited with is
// creditNews's, read when the turn is credited.
func (m *Machine) awaitResult(id string) {
	if m.outstandingPrompt(id) {
		return
	}
	m.outstanding = &awaitedPrompt{id: id}
}

// shimCopy is what this machine knows of the shim's record of a delivery id (Machine.shimCopy):
// the id, the generation of the process it wrote the prompts to, the news of the approved design
// the first prompt of that id it wrote to that process carried, and whether every prompt of the id
// it wrote to that process carried the same news (known); and which of the claim's three untold
// records every such prompt carried the sentence of (carried), once a prompt's sentences are
// taken (prompted). Whatever record the shim holds for the id in that process was started by one
// of those prompts, and every answer it gave came from one, so where all of them carried the same
// news the agent read that news, and where they differ this machine cannot say which the agent
// read (creditNews); a record's sentence is read the same way, only where every one of them
// carried it (creditSentences). No answer of Oh My Pi changes the copy: an answer names its prompt
// by the task's one id alone, so it cannot say which prompt it ended, and a rule that ended the
// copy on one would credit a later rendering, or tell a later sentence, the shim answered from an
// earlier prompt's record. Only another id or another process, whose shim holds no record, starts
// the copy again. The zero value knows of no prompt.
//
// The news is taken where the send starts (wrote), as the write of the delivery that precedes a
// new rendering records it (shimRecord); the sentences are taken just before the prompt is written
// (prompt), since leftEdits can compose a send's prompt again in between and a send whose
// adoption or start failed writes no prompt. prompted is also set where a prompt this machine did
// not see may have gone to the process (restoredShimCopy), and carried is then none.
type shimCopy struct {
	id         string
	generation uint64
	news       []byte
	known      bool
	carried    sentences
	prompted   bool
}

// ShimRecord is a delivery's stored form of the machine's copy of the shim's record of its id
// (Delivery.ShimRecord, shimCopy): the generation of the process the prompts went to, 0 for none,
// and the news they carried, where every one carried the same (Known).
type ShimRecord struct {
	Generation uint64
	News       []byte
	Known      bool
}

// wrote records a prompt of id carrying news, written to the shim of the process of generation:
// the first prompt of an id or a process starts the copy, and a later one that carries other news
// leaves it unknown for as long as the copy names that id and process.
func (c *shimCopy) wrote(id string, generation uint64, news []byte) {
	if c.id != id || c.generation != generation {
		*c = shimCopy{id: id, generation: generation, news: news, known: true}
		return
	}
	if !sameNews(c.news, news) {
		c.known = false
	}
}

// prompt records that a prompt of id whose text carries the sentences of carried
// (Delivery.message) is about to be written to the shim of the process of generation
// (answeredBeforePrompt): the first prompt the copy takes gives it that prompt's sentences, and
// each later one keeps only those it carries too. A copy of another id or process takes nothing,
// since a newer send started it (wrote).
func (c *shimCopy) prompt(id string, generation uint64, carried sentences) {
	if c.id != id || c.generation != generation {
		return
	}
	if !c.prompted {
		c.carried, c.prompted = carried, true
		return
	}
	c.carried = c.carried.shared(carried)
}

// creditNews is the one decision of the news of the approved design a turn of the pending task p
// is credited with, and every path that credits a turn takes its news from it (turnNews,
// promptNews, turnAnswers, acknowledgedNews): the news every prompt of p's id written to the
// claim's process carried, where the copy knows it (shimCopy); none where two of them carried
// different news, since the agent read one of them and no answer says which; and p's own news
// where no prompt of p's id is recorded, as before any send of it. Other state decides only
// whether a turn is credited, never with what.
func (m *Machine) creditNews(p *Delivery) []byte {
	c := m.shimCopy
	if c.id != p.ID || c.generation != m.claim.Generation {
		return p.News
	}
	if !c.known {
		return nil
	}
	return c.news
}

// creditSentences is the one decision of which of the claim's three untold records a turn of the
// pending task p tells, and every path that confirms a turn of a prompt this machine wrote takes it
// from here (turnAnswers, promptResulted): those every prompt of p's id written to the claim's
// process carried the sentence of (shimCopy.carried), and, with send, a send of p in flight whose
// prompt the copy may not have taken yet, only those send carries as well. It is none where the
// copy names another id or process, or knows of no prompt and no send is given: a sentence is told
// only where every prompt the agent may have read carried it, so a confirmation never marks told a
// record the prompt the agent read did not name, and a record it cannot vouch for is told again by
// the next prompt the claim sends.
func (m *Machine) creditSentences(p *Delivery, send *sending) sentences {
	c := m.shimCopy
	if p == nil || c.id != p.ID || c.generation != m.claim.Generation {
		return sentences{}
	}
	switch {
	case send != nil && c.prompted:
		return c.carried.shared(send.carried)
	case send != nil:
		return send.carried
	case c.prompted:
		return c.carried
	}
	return sentences{}
}

// shimRecord is what a write of d records of the shim's record of d's id (Delivery.ShimRecord):
// this machine's copy of it, where the copy names d's id in the claim's process, as it stands for
// the next prompt of d, which carries d's News — unknown where any prompt of the id written to
// that process carried other news — and the zero value where the copy names none, so the next
// prompt starts the copy with d's own News.
func (m *Machine) shimRecord(d Delivery) ShimRecord {
	c := m.shimCopy
	if c.id != d.ID || c.generation == 0 || c.generation != m.claim.Generation {
		return ShimRecord{}
	}
	if c.known && sameNews(c.news, d.News) {
		return ShimRecord{Generation: c.generation, News: c.news, Known: true}
	}
	return ShimRecord{Generation: c.generation}
}

// sameNews is whether two encodings of news of the approved design say the same thing: the store's
// jsonb column gives back what a render wrote with its keys reordered and its spaces dropped, so a
// delivery read back from the store carries the same news in other bytes.
func sameNews(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// restoredShimCopy is the copy of the shim's record of the pending delivery's id a machine built
// from the claim c holds: the one its row recorded for the claim's process (Delivery.ShimRecord),
// and otherwise one carrying the delivery's own News, since a prompt no write of the row saw
// carried that. A row's record of the claim's process says a prompt of the id went there, and no
// row records what such a prompt carried of the claim's records, so that copy tells none of them
// (prompted, carried none) until another id or process starts it again: told twice, never not at
// all.
func restoredShimCopy(c Claim) shimCopy {
	p := c.Pending
	if p == nil {
		return shimCopy{}
	}
	if r := p.ShimRecord; r.Generation != 0 && r.Generation == c.Generation {
		return shimCopy{id: p.ID, generation: r.Generation, news: r.News, known: r.Known, prompted: true}
	}
	return shimCopy{id: p.ID, generation: c.Generation, news: p.News, known: true}
}

// keepHeldPrompt keeps the prompt of a send the compaction held, whose frame the daemon wrote and
// whose wait ran out with no answer, as a held prompt of the pending task (heldSend,
// awaitedPrompt's held). The write proves the frame went out, not that Oh My Pi received it. Where
// it did, the pinned Oh My Pi parks a prompt that reaches it while a handoff runs, and admits and
// acknowledges it only once the handoff ends, so the turn that prompt starts is taken for the
// task's, tentatively, whichever comes first, that turn's start or the compaction's end
// (turnAnswers, sendUnproven, compactEnded). The acknowledgement Oh My Pi then writes reaches no
// daemon request (stream's Conn.answer), so the prompt is outstanding with no acknowledgement and
// its task is not marked read. The wait for its turn is armed from the moment the turn can start:
// here once the compaction is over, and at its end while it runs (compactEnded). A task its turn
// already confirmed waits for no turn, and nor does a prompt held over a process the runtime last
// reported gone (Machine.processGone, watchAgain): that report dropped the compaction with the
// process (compactionLostProcess), so the send's wait can run out after it, and a gone process
// starts no turn.
func (m *Machine) keepHeldPrompt(r PromptRefused) {
	p := m.claim.Pending
	if !m.outstandingPrompt(p.ID) {
		m.outstanding = &awaitedPrompt{id: p.ID, held: true}
	}
	m.log.Info("supervise: the prompt's send ran out while the handoff held it; its turn is still the task's",
		"delivery", p.ID, "error", r.Err)
	if m.compacting == nil && p.ConfirmedAt.IsZero() && !m.processGone {
		m.disarm(TimerTurn)
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
	}
}

// heldPrompt is the delivery id of the outstanding prompt a send the compaction held left with no
// acknowledgement (keepHeldPrompt), and whether there is one.
func (m *Machine) heldPrompt() (string, bool) {
	if o := m.outstanding; o != nil && o.held {
		return o.id, true
	}
	return "", false
}

// acknowledgedPrompt is whether the outstanding prompt is one Oh My Pi acknowledged rather than
// one a compaction held (awaitedPrompt).
func (m *Machine) acknowledgedPrompt() bool {
	return m.outstanding != nil && !m.outstanding.held
}

// forgetOutstanding ends the wait for the prompt of the pending task (Machine.outstanding): a
// turn's result, the sweep's answer that the agent is in no prompt, a let-go, a take-back of a task
// whose turn its process can no longer finish, and a retirement each end it.
func (m *Machine) forgetOutstanding() {
	m.outstanding = nil
}

// answered ends the wait for the prompt id: Oh My Pi answered it, a result or a refusal, and
// answers no prompt twice.
func (m *Machine) answered(id string) {
	if m.outstandingPrompt(id) {
		m.outstanding = nil
	}
}

// promptNews is the news a turn of the outstanding prompt id is credited with (creditNews), and
// whether id is outstanding at all.
func (m *Machine) promptNews(id string) ([]byte, bool) {
	if o := m.outstanding; o != nil && o.id == id && m.claim.Pending != nil {
		return m.creditNews(m.claim.Pending), true
	}
	return nil, false
}

// outstandingPrompt is whether id is the prompt of the pending task still waiting on its result.
func (m *Machine) outstandingPrompt(id string) bool {
	o := m.outstanding
	return o != nil && o.id == id
}

// awaitsResult is whether a prompt of the pending task is still waiting on its result.
func (m *Machine) awaitsResult() bool { return m.outstanding != nil }

// turnNews is the news a confirmation of the session's next turn credits while a prompt of the
// pending task is outstanding, acknowledged or held (creditNews), nil where none is outstanding.
// turnAnswers says why the turn is taken for that prompt's, and when the confirmation is only
// tentative: only an acknowledged prompt proves Oh My Pi admitted it (awaitedPrompt).
func (m *Machine) turnNews() []byte {
	if !m.awaitsResult() || m.claim.Pending == nil {
		return nil
	}
	return m.creditNews(m.claim.Pending)
}

// takeBackPending returns the pending delivery to waiting after a prompt came to nothing, under
// the id it keeps (Delivery), with the wait for its turn disarmed. A shim that still holds the id
// answers the next send from its record without a second turn, and one whose record Oh My Pi's
// answer ended forwards it as a real prompt (shimwire's Dedupe).
//
// While a prompt of the task is still outstanding once the caller has dropped the one its answer
// named (awaitsResult), acknowledged or held, that prompt can still answer, so the task keeps its
// confirmation, its read mark and what that confirmation told for it, and nothing is written. For
// an acknowledged prompt the session's next turn, running or still to come, is that prompt's: the
// pinned Oh My Pi runs one admitted prompt at a time and refuses the rest. A held prompt is not
// known to be admitted, and a confirmation that rests on held prompts alone stays tentative
// (sendUnproven). The usual case is the wait for the turn running out while Oh My Pi still
// prepares that turn (noTurn), which takes back nothing of it. With none outstanding, the wait for
// the task's results is over, and the task goes back unconfirmed if a turn had confirmed it, and a
// task taken back unread loses the mark, so nothing the worker reports from whatever turn follows
// belongs to it. A caller whose prompt's turn is over or aborted therefore leaves nothing of the
// task outstanding before it calls, since the set is what this reads to tell the two apart: a
// provider error's result has ended the wait already (promptResulted).
//
// A confirmation it clears was taken by a turn that was not the task's — another input's, or one
// the prompt's own answer says came to nothing — so what it told goes back to untold with it, and
// the next prompt carries that sentence again (untellBy). One caller clears a confirmation a
// turn of the task itself may have taken, and the untelling is right for it: a provider error
// (providerErrored) is a model call that failed, often the turn's first, so the agent never read
// the prompt, and where an earlier call of the turn did, the sentence is told twice rather than
// lost. A compaction takes nothing back: it is Oh My Pi's handoff, which aborts no turn
// (compactStart).
//
// The refusal or timeout behind it arrives once, and settle and ServingRun read the claim as memory
// holds it, so what it established — not confirmed, not read when taken back unread, and no longer
// told by that confirmation — holds at once, and stands while the write recording it is owed: a
// write that fails for a cause the rule owes leaves the delivery unsaved, and settle writes it
// again with the claim (saved). A write the rule refuses ends the decision with the machine built
// again over the claim's row (settleRefusal), which holds the delivery and the claim as the store
// holds them. The wait for the prompts' results is over before that write, which is safe here,
// where interrupted ends the wait after its own write: this clears ConfirmedAt in memory first, so
// the claim a failed owed write leaves is one settle reads as a task still waiting rather than as a
// turn that is over (turnOver, resultPending). A telling that moved goes in the same write as the
// delivery, the claim and the delivery together, so a restart never reads a record told by a
// confirmation the delivery no longer holds.
//
// A confirmation taken back was never the worker's, so the claim's handshake gives back its own
// too (takeBackConfirmation), and the confirmation's doubt goes with it (Machine.restoredDoubt).
// Where the handshake gives its own back, the claim goes with the delivery in one write, as
// confirmCarrying wrote the two and as a telling that moved goes: a write that fails leaves the
// delivery unsaved as before, and settle's write of it (putClaimAndPending) carries the claim, so
// the cleared handshake reaches the store with the first write the store takes and no failure is
// handled any other way.
func (m *Machine) takeBackPending(ctx context.Context, read bool) error {
	m.disarm(TimerTurn)
	m.waitAnswer = keptAnswer{}
	if m.awaitsResult() {
		return nil
	}
	p := m.claim.Pending
	// No prompt of the task is left whose turn can start, so no copy of the news a prompt carried
	// stands either (Delivery.Carried); a confirmation it clears ends its credit with the write.
	cleared, handshakeMoved := m.takeBackConfirmation(p)
	if !read {
		m.clearReadMark(p)
	}
	untold := m.untellBy(p.ID)
	method := "PutDelivery"
	var err error
	if untold || handshakeMoved {
		method = "PutClaimAndDelivery"
		err = m.putClaimAndDelivery(ctx, m.stored(), *p)
		m.recorded(ctx, err)
	} else {
		err = m.putDelivery(ctx, *p)
	}
	if m.saved(m.writeFailed(method, err)) != nil {
		m.carryTakeBack(cleared)
		return err
	}
	return nil
}

// takeBackConfirmation clears the pending delivery p's confirmation, and the claim's handshake's
// with it where that confirmation was p's own (EntryHandshake.unconfirmed). It answers whether it
// cleared a confirmation p held, which each caller hands carryTakeBack, and whether the handshake
// changed, which is whether the write that records the take-back must carry the claim.
// A let-go's take-back of the task (interrupted) does not come here, since its task becomes the
// claim's only once its write lands: it gives the handshake's confirmation back by the same
// reading where the confirmation is in doubt (confirmationInDoubt), and keeps it where a turn of
// the task did take it.
//
// Its callers take a confirmation back with no prompt of the task acknowledged and still
// outstanding (takeBackPending, refused, leftEdits; letGo, for a confirmation that rests on its own
// send alone or on a doubt no send or prompt of the machine's own can settle, sendUnproven), so no
// turn of an earlier prompt that carried news of the approved design can start any more, and the
// copy of that news goes with the confirmation (Delivery.Carried, copyTurnNews, which writes none
// with no prompt outstanding): the write that records the take-back ends the credit the copy held,
// and no other (the claim store's design_news_told_in). The doubt of the confirmation it clears
// goes with it (clearRestoredDoubt), in memory at once as the confirmation does: a write the rule
// refuses builds the machine again over the row, which still holds the confirmation and the doubt.
func (m *Machine) takeBackConfirmation(p *Delivery) (cleared, handshakeMoved bool) {
	cleared = !p.ConfirmedAt.IsZero()
	handshake, handshakeMoved := m.claim.Handshake.unconfirmed(*p)
	p.ConfirmedAt = time.Time{}
	m.clearRestoredDoubt()
	m.copyTurnNews(p)
	if handshakeMoved {
		m.claim.Handshake = handshake
	}
	return cleared, handshakeMoved
}

// carryTakeBack marks that memory took back a confirmation the store's row still holds: every
// claim write carries the pending delivery until a write of both lands (carriesPending). A claim
// write that landed alone could store the claim's turn over beside the delivery still confirmed,
// which a restart retires as served (settle, retirePending). A take-back of a task found
// unconfirmed adds no obligation, since its stored row holds no confirmation for a restart to
// retire, so its claim's writes stay free of the delivery's (putClaim); an obligation an earlier
// take-back set stands until a write of both lands (wroteCarried). A refused write's rebuild drops
// the obligation with the rest of memory (build).
func (m *Machine) carryTakeBack(cleared bool) {
	if cleared {
		m.carryPending = true
	}
}

// untellBy takes back what the confirmation of delivery from told (confirmCarrying), now that the
// confirmation is taken back and tells nothing any more, and reports whether any record had a
// telling to take back: each of the claim's three records whose ToldBy is from goes back to
// untold, and the next prompt carries its sentence again. The told record of an earlier launch that
// a death's record keeps (EndedWork.Earlier) follows the confirmation that told it too, so a read
// that finds the process running puts it back told or untold as that telling now stands, as with
// no false death; no prompt carries it while it is kept, so its untelling is not logged. Its
// callers:
//
//   - refused, a send that reached no turn with no other prompt of the task outstanding: the
//     turn that confirmed the task was another input's. It writes the claim with the delivery
//     (putClaimAndPending) when this reports true.
//   - takeBackPending, a prompt that came to nothing with no prompt of the task left outstanding:
//     a late busy answer, refusal or result that ran no turn (lateRefused, refusedElsewhere,
//     refusedUnprompted, waitedOutAnswer, promptResulted), a wait for a turn that ran out (noTurn,
//     through promptFailed, and the answers through promptAnswered) and a provider error
//     (providerErrored). It writes the claim with the delivery (putClaimAndDelivery) when this
//     reports true.
//   - leftEdits, a send of the pending task whose adoption brought a stale working copy up to
//     date while a confirmation in doubt stood with no earlier prompt outstanding: it takes the
//     confirmation and its telling back, in the claim-and-task write it already makes.
//   - untellInFlight, the take-back of what a confirmation in doubt told (confirmationInDoubt): one
//     a turn took while the send of its prompt was in flight or a prompt of the task still waited
//     on its result, or one the machine was built over from the store or the question a restart
//     leaves made, with no result recorded. interrupted writes the claim with the delivery
//     (putClaimAndDelivery) when this reports true; recordEnd writes nothing, since the let-go's
//     own write carries the claim; and queue and RetireStoppedTask write nothing of their own,
//     since the retirement that follows writes the claim with the delete in one transaction
//     (retirePending, Store.RetireDelivery).
func (m *Machine) untellBy(from string) bool {
	untold := false
	if a := &m.claim.Abandoned; a.Told && a.ToldBy == from {
		a.Told, a.ToldBy, untold = false, "", true
	}
	if e := &m.claim.EndedWork; e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	if l := &m.claim.LeftEdits; l.Told && l.ToldBy == from {
		l.Told, l.ToldBy, untold = false, "", true
	}
	if untold {
		m.log.Info("supervise: the confirmation of the prompt that told the agent what became of its earlier work was taken back; the next prompt tells it again",
			"delivery", from)
	}
	if e := m.claim.EndedWork.Earlier; e != nil && e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	return untold
}

// confirmationInDoubt is whether the pending task's confirmation is one a let-go or a retirement
// of the task cannot vouch for: it stands while a send is in flight whose answer is still to come
// (sendUnanswered), a prompt of the task still waits on its result (awaitsResult), acknowledged or
// held (awaitedPrompt), or the confirmation is one no send or prompt of this machine's own can
// settle (restoredDoubtStands: the machine was built over it from the store with no result
// recorded, or the question a restart leaves made it on the agent's word), and no prompt's
// successful result has said a turn ran the task (Machine.ranTask). untellInFlight states the rule
// and why; this is its one reading, which recordEnd, queue and RetireStoppedTask make for the
// telling (untellInFlight), interrupted for the claim's handshake and sendUnproven for the
// confirmation, so the result, the confirmation and the telling always agree. It reads the send,
// the prompts outstanding and the doubt, so it is read before the let-go forgets them (letGo,
// forgetSend; interrupted) and before the retirement does (retirePending).
func (m *Machine) confirmationInDoubt() bool {
	p := m.claim.Pending
	return p != nil && !p.ConfirmedAt.IsZero() && m.ranTask != p.ID &&
		(m.sendUnanswered() || m.awaitsResult() || m.restoredDoubtStands())
}

// restoredDoubtStands is whether the pending task's confirmation is the one Machine.restoredDoubt
// names, and no successful result of the task has come since (Machine.ranTask): a confirmation that
// waits for its own result with nothing of the machine's own to settle it. Every reader of the
// doubt reads it here, so each compares the doubt's delivery with the pending id.
func (m *Machine) restoredDoubtStands() bool {
	p := m.claim.Pending
	return m.restoredDoubt.delivery != "" && p != nil && m.restoredDoubt.delivery == p.ID &&
		!p.ConfirmedAt.IsZero() && m.ranTask != p.ID
}

// doubtConfirmation records the pending delivery id's confirmation in doubt with nothing of the
// machine's own to settle it, left so by event (Machine.restoredDoubt), and logs that once at Info
// (AwaitsResultLine): a build from the store that finds the delivery confirmed with no result
// recorded (build), and a confirmation the question a restart leaves makes (confirmByQuestion).
// The bound is armed at the end of the decision where it waits (armRestoredResult).
func (m *Machine) doubtConfirmation(id, event string) {
	m.restoredDoubt = restoredDoubt{delivery: id, event: event}
	m.log.Info(AwaitsResultLine, "delivery", id, "event", event)
}

// clearRestoredDoubt ends the doubt of a confirmation this machine changes (Machine.restoredDoubt)
// and disarms its bound (TimerRestoredResult).
func (m *Machine) clearRestoredDoubt() {
	m.restoredDoubt = restoredDoubt{}
	m.disarm(TimerRestoredResult)
}

// untellInFlight is the rule for a confirmation a let-go cannot vouch for (confirmationInDoubt).
// The pending task's confirmation is uncertain at a let-go while a send is in flight whose answer
// is still to come (sendUnanswered) or any prompt of the task still waits on its result
// (awaitsResult), acknowledged or held. A turn that starts then is taken for the task's
// (beginTurn): with a send in flight, the INFRA-264 race, and with a prompt outstanding, however
// late the turn starts. Either way the turn may be another input's, an Envoy notice's, and what
// would say so is still to come: the send's busy answer (refused), or the prompt's own answer, a
// busy answer or a late refusal that ran no turn (promptResulted, lateRefused, takeBackPending),
// each of which takes the confirmation back. It is uncertain too where no send or prompt of this
// machine's own can settle it (restoredDoubtStands): the machine was built over it from the store,
// which keeps no send, no prompt and no result of the task, or the question a restart leaves made
// it on the agent's word, and only the task's own result would say the turn was its own. The
// let-go forgets the send, the prompts outstanding and that doubt (letGo, forgetSend;
// interrupted), so that answer is fenced out (fenceOutcome, fence) and never takes anything back
// or vouches for anything. So the let-go takes back what the confirmation told
// (untellBy): the record goes back to untold, the record of this let-go joins it rather than
// replacing it (recordEnd, joined), and the next prompt carries its sentence again. Where the turn
// was the task's own, the agent is told twice, which is the accepted cost: told twice, never not
// at all. A confirmation whose prompt's result has come stands, whether or not the outcome of that
// prompt's send has been read yet (sending.resulted): that result says a turn ran the prompt
// (promptResulted), so the agent read the sentence the prompt carried, and a let-go after it, in
// that turn or later, keeps the record told. The take-back of the task gives the claim's handshake's
// confirmation back by the same reading (interrupted).
//
// A retirement of a task a turn has taken meets the same doubt and ends the same way: queue's,
// where a newer task takes the taken task's place, and RetireStoppedTask's, of the task of a phase
// the workflow stopped. The retirement forgets the prompts outstanding and the doubt
// (retirePending), and the answer of a send still in flight, or of a prompt, names a delivery the
// claim no longer holds, so it is fenced out (fenceOutcome, fence): nothing after the retirement
// takes the confirmation back, and no prompt of the retired task carries the sentence again. So
// each retirement calls this after its line and before retirePending: the record goes back to
// untold in memory, retirePending stores that claim with the delete in one transaction
// (Store.RetireDelivery), and the next prompt of the claim carries the sentence (the newer task's,
// in front of itself, or the daemon's own delivery of the record, relaunchAfterDrop). A
// confirmation whose result has come keeps the record told there too. A refused retirement builds
// the machine again over the row, which still holds the task and the told record, and the
// retirement's caller runs again (the newer task's start, the outbox's `retire_task` row) over the
// rebuilt machine, which reads the stored confirmation as in doubt (build) and untells again.
//
// It reports whether a telling moved, and it is idempotent: once it has run, no record is told by
// the pending id. Its callers are the let-go's two, recordEnd and interrupted, and the two
// retirements, queue and RetireStoppedTask. Of the let-go's two, whichever a let-go runs first
// untells. recordEnd calls it before anything else, in memory only, since the let-go's own write
// carries the claim: a death and a displacement record the end before they take the task back
// (died, displaced). interrupted calls it before it clears the confirmation, and writes the claim
// with the delivery when it reports true, for every path that takes the task back before the
// let-go records the end: the held suspension's deadline (suspendAtTimeout), a paced launch whose
// turn has come (runWake), a suspension over a dead process (suspendOverADeadProcess), and the
// replacement of a process still running (replaceProcess, replaceNow) for a stale address
// (repoint), a stale plugin (relaunchMarked) and the stall backstop (backstopStalledTurn). queue
// and RetireStoppedTask call it in memory only, since the retirement's own write carries the claim
// (retirePending).
func (m *Machine) untellInFlight() bool {
	if !m.confirmationInDoubt() {
		return false
	}
	return m.untellBy(m.claim.Pending.ID)
}

// untellLeftEditsInDoubt puts the claim's record of the commits a stale working copy's update left
// the edits in (LeftEdits) back to untold where it is told by told, the pending task's id, and that
// task's confirmation is in doubt (confirmationInDoubt), and an Info line names it. It is the rule
// of the join (leftEdits), which calls it before the commits join the record: told twice, never
// not at all (untellInFlight). It untells LeftEdits alone before a new adoption's commits join it;
// retirements use untellInFlight for every record. It changes memory, and leftEdits' write carries
// the claim.
func (m *Machine) untellLeftEditsInDoubt(told string) {
	l := &m.claim.LeftEdits
	if !l.Told || l.ToldBy != told || !m.confirmationInDoubt() {
		return
	}
	l.Told, l.ToldBy = false, ""
	m.log.Info("supervise: a confirmation still in doubt had told the agent where a stale working copy's update left its edits; the record goes back to untold, and the next prompt names those commits again",
		"delivery", told, "editsCommits", l.Commits)
}
