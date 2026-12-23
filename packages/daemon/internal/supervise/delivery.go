package supervise

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type CheckLook struct {
	Look     int
	OpenedAt time.Time
}

func (l CheckLook) same(other CheckLook) bool {
	return l.Look == other.Look && l.OpenedAt.Equal(other.OpenedAt)
}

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

type RetroRun uint64

const retroWakeTaskPrefix = "retro-wake:"

func RetroWakeTaskID(id string) string { return retroWakeTaskPrefix + id }

func retroWakeTask(id string) bool { return strings.HasPrefix(id, retroWakeTaskPrefix) }

func (d Delivery) RetroWake() bool { return retroWakeTask(d.ID) }

type WorkRevision uint64

type WorkAdvance struct {
	Base WorkRevision
	IDs  []string
}

type PhaseCompletion struct {
	Session    string
	Generation uint64
	Phase      phase.Phase
	PlanTask   string
	Entry      int64
	Revision   WorkRevision
}

func (p PhaseCompletion) Matches(session string, generation uint64, current phase.Phase, task string, entry int64, revision WorkRevision) bool {
	return session != "" && generation != 0 && current != "" && revision != 0 && p.Revision == revision &&
		(current != phase.Step || entry > 0) &&
		p.Session == session && p.Generation == generation && p.Phase == current && p.PlanTask == task && p.Entry == entry
}

// Delivery is a claim's pending task: at most one per claim, persisted, and published to the
// claim's role whenever the claim's process can take it (sendPending), whether or not its agent is
// in a turn.
// QueuedAt is when the task was handed to the claim; DeliveredAt is the latest publication of it
// that the listener stored for the claim's session (taskPublished), and with it the daemon's answer
// to whether the agent may have read this task; ConfirmedAt is the agent's take of it, the card's
// message_end on the worker stream naming the publication's event id (EventID, cardTaken). A
// publication is not a delivery — the session may never take the card — so only ConfirmedAt says
// the task arrived. A confirmed delivery stays until the end of the turn that took it (turnEnded).
// DeliveredAt is what a worker's read of its task is judged by wherever the claim has a run behind
// it; a claim that has served no run at all is working the one task it holds whether or not that
// mark is set (Claim.ServingRun).
// The id is the daemon's and is the dedupe key the task is published under (taskKey). It names
// the task entry, and the delivery keeps it across every send, take-back and rewrite of its text,
// so one task is never two messages the agent could take twice: a send again to the same holder is
// a repeat the listener answers from the message it holds, and that holder's session never shows
// the message twice.
type Delivery struct {
	ID                      string
	Task                    string
	Reason                  string
	Branch                  string
	WaitID                  string
	Generation              uint64
	Entry                   int64
	Role                    claim.Role
	PhaseAssignment         bool
	PhaseAssignmentEntry    int64
	PhaseAssignmentRevision WorkRevision
	CheckLook               CheckLook
	LookID                  string
	RetroRun                RetroRun
	PlanTask                string
	Phase                   phase.Phase
	QueuedAt                time.Time
	DeliveredAt             time.Time
	EventID                 string
	PublishKey              string
	PublishedHash           string
	EarlierEventID          string
	EarlierPublishKey       string
	EarlierCarried          []byte
	PublishedGeneration     uint64
	Again                   bool
	Replaces                string
	ConfirmedAt             time.Time
	Interrupted             bool
	Prompted                bool
	OutOfMemory             bool
	SendFailures            int
	LastSendFailureAt       time.Time
	LastSendError           string
	Kept                    []byte
	Resume                  []byte
	News                    []byte
	Carried                 []byte
	Ran                     bool
	NewsOnly                bool
	ProviderErrorRetries    int
	ProviderErrorNote       string
	RoundNamed              bool
	Agent                   plan.AgentID
	StartAt                 StartAt
}

type StartAt struct {
	Bookmark   string `json:"bookmark"`
	Base       string `json:"base"`
	MergedHead string `json:"mergedHead"`
}

func (s StartAt) Set() bool { return s.Bookmark != "" }

func workingCopyLine(d Delivery) string {
	if d.Phase == "" || !d.StartAt.Set() {
		return ""
	}
	command := shellprefix.Command([]string{"legion", "working-copy", "--branch", d.StartAt.Bookmark, "--base", d.StartAt.Base, "--merged-head", d.StartAt.MergedHead})
	return fmt.Sprintf("Start your working copy at this change's branch before you change a file: `%s`. With a `legion` that has no working-copy command: `%s`.\n\n",
		command, startFallback(d.StartAt))
}

func startFallback(s StartAt) string {
	one := func(revset string) string { return shellprefix.Word("exactly(" + revset + ", 1)") }
	leftBehind := shellprefix.Word(`::@ ~ ::(remote_bookmarks() | present(commit_id(` + s.MergedHead + `))) ~ (empty() & description(exact:""))`)
	apart := shellprefix.Word("The copy did not move. Bookmark " + s.Bookmark + " does not stand where origin's does: push it, or set it to origin's, then run this again.")
	return `(cd "$LEGION_WORKSPACE" && jj git fetch --config=git.abandon-unreachable-commits=false --branch ` + shellprefix.Word(s.Bookmark) + ` --branch ` + shellprefix.Word(s.Base) +
		` && t=$(jj log --no-graph -r ` + one(s.Bookmark) + ` -T commit_id) && o=$(jj log --no-graph -r ` + one(jjrevset.Origin(s.Bookmark)) + ` -T commit_id)` +
		` && if [ "$t" != "$o" ]; then echo ` + apart + ` >&2; false` +
		`; else p=$(jj log --no-graph -r @- -T 'commit_id ++ "\n"') && if [ "$p" != "$t" ]; then w=$(jj log --no-graph -T 'commit_id ++ " "' -r ` + leftBehind + `)` +
		` && if [ -z "$w" ]; then jj new "commit_id($t)"; else echo "The copy did not move. Push these commits, then run this again: $w" >&2; false; fi; fi; fi)`
}

func (d *Delivery) BranchOf(issue string) string {
	if d != nil && d.Branch != "" {
		return d.Branch
	}
	return claim.IssueBranch(issue)
}

func (d Delivery) StillWorked(generation uint64, p phase.Phase, state ClaimState) bool {
	return !d.NewsOnly && d.Generation == generation && d.Phase == p && (d.ConfirmedAt.IsZero() || state == StateWorking)
}

// it, and the daemon's own delivery of a relaunch's record while no publication of it stands.
func (d Delivery) SupersededBy(generation uint64, entry int64) bool {
	if d.Generation == 0 || d.Entry <= 0 {
		return false
	}
	return d.Generation < generation || (d.Generation == generation && d.Entry < entry)
}

func (d Delivery) SupersededByPlanTask(request RequestDeliver) bool {
	return d.Phase != "" && request.Phase != "" && d.PlanTask != "" && request.PlanTask != "" && d.PlanTask != request.PlanTask &&
		d.Generation != 0 && d.Generation == request.Generation && d.Entry < request.Entry
}

// sentences is which of the claim's two untold records a message carries the sentence of: the
// process ended (EndedWork, relaunchSentence). Delivery.message answers it beside the message it
// composes, so what a message is marked as telling is what its text holds (Machine.carried, which
type sentences struct{ abandoned, ended bool }

// message returns the prefix, body and carried-record marks of a task. It leaves out the copy
// sentence so the sender can hash the same text whether or not it announces an earlier copy.
// The sentences in front of the body say what became of the agent's earlier work, in order:
//
//	record's sentence follows the abandoned session's (the next item): the message tells both.
//	message carries that record's sentence in front of its task (relaunchSentence): the cause,
//	death's take-back was refused, the end of the turn that took the task on a provider error
//	or with no answer of a model takes that telling back too (taskErrored, takeBackPending,
//	untellBy), so the retry tells that end in its own sentence, with its background work, and
//	with its death kind's out-of-memory note where the task carries that end's out-of-memory
//	mark (the item above), as with no false death.
//	take-back stores that end untold where the confirmation it takes back told it and no turn
//	of the task ended clean before it (interrupted, Delivery.Ran), so the task sent again
//	carries it and the agent's take of that task's card tells it. An earlier end put back told
//	tells nothing in front of the task sent again, which goes behind its own sentence alone.
//	Where a turn of the task ended clean before the take-back, that turn was not interrupted,
//	and the take-back saves no marks of that end for the read to put back (interrupted). The
//	sentence of a task sent again is that task's alone, and only while the process it went to
//	again lives: a task of another id never carries it; a take-back after a provider error, or
//	a send that rewrites the task for its news, leaves the mark on the id the task keeps
//	(takeBackPending, rewritePending); the task's retirement ends the mark (retirePending), the
//	retirement a clean end of the turn that took it makes among them, and so does the let-go of
//	the process (letGo), so the next process's message carries none.
//
// A task that takes the place of one a turn took (Delivery.Replaces) opens with the sentence that
// names that task (replacesTask), last in front of the task, so the agent reading it inside the
// turn that works the older task drops that task.
//
// Composing a message tells nothing (confirmCarrying).
// The start command goes first (workingCopyLine) so the role reads it before changing files.
// stands when the message goes, so a let-go recorded after it was queued is told in it too. One
// task the reviewer is sent (reviewround.RoundSentence), and this is the one place each message of
// a delivery is composed, so it is where the rule holds for every task, whatever queued it. A task
// Each message to a review role — the reviewer, or a role of type review the claim's issue's plan
func (d Delivery) message(c Claim) (string, string, sentences) {
	text, carried := d.Task, sentences{}
	relaunch := d.Relaunch()
	if relaunch && c.EndedWork.Tells() {
		text, carried.ended = RelaunchSentence(c.EndedWork), true
	}
	if c.Role == claim.RoleReviewer && !relaunch && !d.RoundNamed {
		text += reviewround.RoundSentence("")
	}
	if reviewround.IsHead(c.ReviewLaunchHead) {
		recorded := "\n\n" + reviewround.LaunchHeadLabel + ": " + c.ReviewLaunchHead + "."
		if relaunch {
			text += recorded
		} else {
			body, round, _ := reviewround.Split(text)
			text = body + recorded + round
		}
	}
	again := !relaunch && c.sentAgain(d)
	var prefix string
	if c.Abandoned.Tells() {
		prefix, carried.abandoned = abandonedTask(c, &d, !relaunch && !c.EndedWork.Tells() && !again), true
	}
	oldTurn := c.Abandoned.Tells() && !(c.EndedWork.Tells() && c.EndedWork.TaskTurn)
	switch {
	case relaunch:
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
	if d.Replaces != "" {
		prefix += replacesTask(d.Replaces)
	}
	if d.Again {
		prefix += againTask(d.ID)
	}
	return workingCopyLine(d) + prefix, text, carried
}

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

// A pending delivery whose task the worker has already taken refuses nothing: the agent took it
// (takeTask, confirmCarrying writes ConfirmedAt), so there is no task left to give and the
// delivery is only the record of the turn in flight. Such a delivery is retired here and the newer
// task queued in its place. Refusing it would leave the worker holding a delivery it had finished
// with instead of the phase's next start. The newer task goes at once, into the running turn if
// there is one: Envoy hands its card to the agent at the turn's next step. So it names the task it
// replaces (Delivery.Replaces, replacesTask), and the agent drops that task rather than finish it
// first or mix the two. The turn that took the replaced task is no take of the newer one: only
// the newer task's own card takes it (cardTaken).
// A taken task retired so before its turn has ended ends the credit its confirmation made of the
// news of the approved design (Delivery.Carried, which goes with the row the claim store's
// RetireDelivery deletes). The news is owed again, and the next start of the phase, or the
// reconcile once the claim holds no untaken task, tells it: told twice, never not at all.
// already left, among them one a stop took back unconfirmed on a retired claim after the issue
// moved on, a production check look task whose look no longer
// (Machine.send), the newer task is refused and retried instead. A look task whose look has ended gives
// (queueRelaunch) while no publication of it stands: it holds no work of the claim's, only
// queued is not held behind it. Once it is published, the agent may take its card at its next
// step, and the newer task waits for that take and its turn as behind any untaken task.
// hands: no send of it in flight and no publication of it standing, the condition replaceable
// reads for the relaunch's record. A standing publication can still be taken at the agent's next
// step, and that take must not confirm a replacement unsent. The start that
// The replaced task's row ends as any other retirement ends it, the one path every replacement of
// a pending task takes (dropPending): the delete releases what that task held of a person's
// that is gone, or move them to a task whose text never named them. The task queued in its place
// is taken only by its own card (cardTaken).
// count and the sentence the next send would have carried are the delivery's own fields
// or not. A confirmed task is the work of the turn that took it. If that turn ends in a provider
// error or with no answer of a model, the machine takes the task back and sends it again
// (taskErrored), and it can do so only while the task is still pending: a task retired under it
// would leave the phase's work lost until a repair finds the silent worker. A task a provider
// error took back is owed work, and the ladder sends it again. So such a request is refused, as
// one behind an untaken task is, and its start waits on its row's backoff until the claim holds no
// task: the turn ended and its task was retired. The daemon's own delivery of a relaunch's record
// holds no work, and a task of news alone takes its place as any newer task does.
// takes the ladder's wait and the bound for a take with the claim's timers (letGo), so the claim
// reaching here then holds no delivery at all.
// message the agent is sent all read the stored text, before a restart as after one.
func (m *Machine) queue(ctx context.Context, request RequestDeliver) error {
	id := request.ID
	if request.PhaseAssignment && len(m.workAdvance.IDs) != 0 {
		return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
	}
	queued := m.given(request)
	replaces := ""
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
				if m.send != nil {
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
			return m.refuseBehindPending(ctx)
		case pending.ConfirmedAt.IsZero():
			owed, attempt := pending.ID, pending.ProviderErrorRetries
			replaced, err := m.replaceOwedTask(ctx)
			if err != nil {
				return err
			}
			switch {
			case replaced && relaunchTask(owed):
				m.log.Info("supervise: a newer task replaces the daemon's delivery of the relaunch's record, which no publication waits on; it carries the record's sentence in its place",
					"replaced", owed, "delivery", id)
			case replaced:
				m.log.Info("supervise: a newer task replaces the one a provider error took back",
					"owed", owed, "attempt", attempt, "delivery", id)
			case m.supersedes(*pending, request):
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
			replaces = pending.ID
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
	d := Delivery{ID: id, Task: request.Task, Reason: request.Reason, Phase: request.Phase, Generation: request.Generation, Kept: request.Kept,
		Resume: request.Resume, News: request.News, NewsOnly: request.NewsOnly, Entry: request.Entry, Role: role,
		PhaseAssignment: request.PhaseAssignment, PhaseAssignmentEntry: request.PhaseAssignmentEntry,
		CheckLook: request.CheckLook, LookID: request.LookID, RetroRun: request.RetroRun, PlanTask: request.PlanTask, WaitID: request.WaitID,
		QueuedAt: m.deps.Clock.Now(), RoundNamed: request.RoundNamed, Branch: request.Branch, Agent: request.Agent, StartAt: request.StartAt,
		Replaces: replaces}
	if request.Row > 0 || request.Entry > 0 || request.PhaseAssignment {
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

func (m *Machine) refuseBehindPending(ctx context.Context) error {
	if err := m.sendPending(ctx); err != nil {
		return err
	}
	return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
}

func (m *Machine) given(request RequestDeliver) bool {
	if request.Entry > 0 && !request.ResendEntry {
		return request.Entry <= m.claim.GivenEntryOf(request.Role)
	}
	return request.Row > 0 && slices.Contains(m.claim.DeliveredRows, request.Row)
}

// (Machine.send), or a publication of it that stands on its holder's subject (publicationStands).
// The agent is shown that message's card, so a newer task put in p's place would leave the agent a
// task the claim no longer holds. p's take, or the bound for it, decides p first, and a newer task
// that comes after p's take names p as the task it replaces (queue).
// whatever became of p before — never sent, published by a daemon before a restart, or taken by
// a turn whose take was then taken back — and the task that takes its place,
func (m *Machine) supersedes(p Delivery, request RequestDeliver) bool {
	if !p.ConfirmedAt.IsZero() || m.send != nil || m.publicationStands(&p) {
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

func (c Claim) answeredOpenRound() bool {
	return c.UpdateRound != "" && c.UpdateSignalledAt != nil
}

// the worker answered, so the round's hold is not what keeps it from the worker: no send of this
// daemon carries it (sendPending drops it, and the round's end takes it back). An older daemon's
// ask of another
func (c Claim) openRoundHoldsTask() bool {
	return c.answeredOpenRound() && !updatesRound(c.Pending, c.UpdateRound)
}

// sendPending publishes the pending delivery to the claim's role if everything a send needs is
// true now: the claim is ready, idle or working — the agent takes a card at its next step, so a
// turn holds no task back — the delivery is neither confirmed nor already on its way, no
// publication of it stands (publicationStands), the claim's plugin reads its tasks from Envoy
// cards (Deps.EnvoyTaskContract), the issue is still in the phase the task was queued for, a phase
// worker's task and the task of a retro of no phase hold the text of their task's block as the
// plan gives it now (currentTaskText, which rewrites it from the record), a task carrying news of
// the approved design still has some to say (currentNews, which renders it again from the record),
// the root of a root architect's task has an architect to hear it, and the claim's connection
// is registered. A missing connection is not a failure; the shim's next hello can trigger a send.
// An explicit project release holds task publication even during a turn (Deps.ProjectReleaseHolds):
// new work could outlive the pod's deletion deadline. The task stays pending for the next boot,
// or for ProjectReleaseCleared if the release failed to begin and this daemon cleared the hold.
// That drop and the phase check's are one shape below, and both leave through the one exit every
// drop takes (retirePending, relaunchAfterDrop).
func (m *Machine) sendPending(ctx context.Context) error {
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	// (fenceOutcome, refused), a turn's end or a card's take the stream delivers late, the
	if !SaidReady(m.claim.State) || m.held != nil || m.launchWaits() || m.processGone || m.podReplacementHolds() {
		return nil
	}
	// Nor is a claim whose session is being compacted (Machine.compacting): the agent writes the
	// handoff document then, and the compaction's end sends what waits (compactEnded).
	if m.compacting != nil {
		return nil
	}
	if m.deps.ProjectReleaseHolds != nil && m.deps.ProjectReleaseHolds() {
		return nil
	}
	if m.claim.answeredOpenRound() {
		return nil
	}
	p := m.claim.Pending
	if p == nil || !p.ConfirmedAt.IsZero() || m.send != nil {
		return nil
	}
	if m.staleRefusesClaim() {
		return nil
	}
	// A plugin below the Envoy card contract cannot take the task. The task waits, charged
	// nothing, for the process that replaces it: the stale-plugin refresh's where the daemon can
	// relaunch the claim onto its plugin, and otherwise the update round that replaces a pod
	// made below the daemon's floor (api.DaemonAPIFloor). The new process's registration supplies
	// the contract used to decide whether to send.
	if m.claim.PluginContract < m.deps.EnvoyTaskContract {
		if m.belowEnvoyContract != p.ID {
			m.belowEnvoyContract = p.ID
			m.log.Warn("supervise: the claim's plugin reads no task from an Envoy card; the task waits for the process that replaces it",
				"delivery", p.ID, "pluginContract", m.claim.PluginContract, "envoyTaskContract", m.deps.EnvoyTaskContract)
		}
		return nil
	}
	// A role's definition decides whether its pod and recorded review head permit a send.
	reviews, err := m.reviewsRecordedHead(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the task waits", "delivery", p.ID, "error", err)
		return nil
	}
	if m.deps.DeliveryWaits != nil && m.deps.DeliveryWaits(m.claim, reviews, PendingTaskHold) != nil {
		return nil
	}
	if holds, err := m.reviewHeadHolds(ctx, false); err != nil {
		m.logStoreFailure(ctx, err, slog.LevelWarn, reviewTaskHeadUnread, "delivery", p.ID)
		return nil
	} else if !holds {
		return nil
	}
	// A card of the task's publication the agent took before this decision could match it — one
	// a resumed session's stream relayed before the agent said ready (cardBeforeReady) — is the
	// take of the task: it is taken now rather than published again.
	if p.ConfirmedAt.IsZero() {
		if card, seen := m.cardOfTask(p); seen {
			return m.takeTask(ctx, card)
		}
	}
	// A publication of the task that stands on its holder's subject is not published again: its
	// take, or its bound, decides it (publicationStands). An earlier daemon's publication, whose
	// event id the delivery keeps, stands the same way, so a restart publishes nothing again, and
	// the bound for its take is armed here, at the first decision that would have sent it. A claim
	// in a turn arms none: the agent takes its cards at its next step, and the turn's end arms it.
	//
	// A standing publication of a task a drop takes — its phase left, its look ended, its retro
	// over — is dropped all the same: its card, taken later, names a task the claim holds no more.
	if m.publicationStands(p) {
		drop, err := m.pendingDrop(ctx, *p)
		if err != nil {
			return err
		}
		if drop != keepsTask {
			return m.dropPendingFor(ctx, drop)
		}
		if _, armed := m.timers[TimerTurn]; !armed && m.claim.State != StateWorking {
			m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
		}
		return nil
	}
	if m.waitsForProviderError(p.ID) {
		return nil
	}
	if _, ok := m.deps.Conns.Conn(m.claim.Token); !ok {
		m.log.Info("supervise: no connection; the delivery waits for the shim's hello", "delivery", p.ID)
		return nil
	}
	// the one exit below, so every drop retires the delivery the same way and gives the claim the
	// delivery of its record of the last let-go when that record still tells (relaunchAfterDrop).
	// Nothing here sends, so an older daemon's ask of an update round is dropped before the
	// listener stores anything of it for the worker. The one drop that leaves elsewhere is a root
	// currentRootTask), which retires it there and leaves through relaunchAfterDrop as well.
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
		return m.dropPendingFor(ctx, drop)
	}
	if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
		var refusal claim.Refusal
		switch {
		case !errors.As(err, &refusal):
			m.logStoreFailure(ctx, err, slog.LevelWarn, sendHoldUnanswered, "delivery", p.ID)
		case m.unheldDelivery != p.ID:
			m.unheldDelivery = p.ID
			m.log.Error("supervise: this claim records a session it does not hold, so no task is sent to its process; the task waits until the claim holds it: an operator gives the claim a new session, or records it as the rightful holder of a name held for none",
				"delivery", p.ID, "session", m.claim.Session, "error", err)
		}
		return nil
	}
	// A root architect's task of a run (asksRoot) may be one nobody has ever sent — it is held on
	// the claim while its root has no architect to hear it, across restarts — and the decisions it
	// names are held by this delivery and told at its confirmation, which only the agent's take of
	// its own card makes (cardTaken). While the root does not hear, the task stays pending and
	// unconfirmed and nothing is published; once the root hears, it is narrowed to what it says now
	// (currentRootTask) and published, into a turn the agent is in as well: the agent takes its card
	// at its next step. Its phase check always holds — such a task names no phase — so a dropped
	// task is never this one.
	if m.asksRoot(*p) {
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
		return m.startSend(ctx)
	}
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
	return m.startSend(ctx)
}

// dropPendingFor retires the pending delivery for the drop that applies to it (pendingDrop), or
// for a task of news alone that has nothing left to say (keepsTask), with the line that names why, and
// gives the claim the delivery of its record of the last let-go where that record still tells
// (relaunchAfterDrop). It is the one exit of every drop sendPending decides.
func (m *Machine) dropPendingFor(ctx context.Context, drop taskDrop) error {
	p := m.claim.Pending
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
	return m.relaunchAfterDrop(ctx)
}

var (
	reviewTaskHeadUnread = storeFailureLines{
		failed:  "supervise: the record did not answer which head the reviewer's task is for; the task waits",
		stopped: "supervise: the daemon's stop cut short the read of the head the reviewer's task is for; the task waits",
	}
	sendHoldUnanswered = storeFailureLines{
		failed:  "supervise: the store did not answer whether this claim holds its session; the task waits",
		stopped: "supervise: the daemon's stop cut short the hold of this claim's session; the task waits, and the claim's next decision asks again",
	}
)

type taskDrop int

const (
	keepsTask taskDrop = iota
	dropUpdateAsk
	dropSpentRelaunch
	dropPhaseLeft
	dropLookEnded
	dropRetroWakeTaken
	dropRetroTaskLeft
	dropWaitReplaced
)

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

// run, and the claim is its tree's root — on a daemon with a workflow to answer for it.
func (m *Machine) asksRoot(d Delivery) bool {
	return m.deps.RootHears != nil && d.Phase == "" && d.Generation != 0 && m.claim.treeRoot()
}

// confirmation, so a send while the tree is parked, lingering or waiting for its slot would tell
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

// renders a released decision from the text the start wrote. The id is kept (Delivery), and so is
// its key (taskKey): a publish under it to the same holder is a repeat the listener answers from
// the message it holds, so the agent keeps the text it read then, and the news a take credits is
// what that stored message carried (taskPublished, Delivery.Carried). The narrowed task is
// persisted before it is sent, so a restart reads the same task this send carried.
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

// The id is kept, as every rewrite of the task keeps it (Delivery), and so is its key (taskKey): a
// publish under that key to the same holder is a repeat the listener answers from the message it
// holds, and the agent then keeps the start task it already read. A task taken back from a turn
// its process could not finish goes to the relaunched process under a key of its own
// (Delivery.PublishKey), so that send is a message of its own.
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

// owns the pending delivery, at every send — a send the listener did not store is rendered again
// when it is sent again — and what the answer no longer carries goes from the delivery as well as
// from the text, so the next message carries what the record owes now.
// What this renders is not what a take credits. The take credits what the stored message its card
// names carried (Delivery.Carried), kept from the listener's answer to the publish that stored
// that message (taskPublished): a render here that adds an opening adds nothing to the copy of a
// message the listener already stored.
// A rewrite keeps the id and the key (Delivery, taskKey), so one key can carry two renderings of
// the news, and the listener answers a publish under a key it already holds for that holder from
// the message it holds, with no second card: the agent reads the first publish's text. So the news
// a take credits is that stored message's, which the answer to a repeat leaves as the delivery
// holds it (taskPublished). A copy it cannot say credits nothing, and the news is told again:
// told twice, never not at all.
// is false: sendPending retires it through the one exit every drop leaves by, which gives a claim
// that drop leaves holding nothing the delivery of its untold record of the last let-go
// (relaunchAfterDrop). The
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

// dropPending retires the pending delivery (retirePending), which is what every replacement of an
// untaken pending task by a newer one does: replaceOwedTask for the task a provider error took
// back and for the relaunch's record, and queue for a task a newer entry supersedes (supersedes).
func (m *Machine) dropPending(ctx context.Context) error {
	return m.retirePending(ctx)
}

// (Machine.send): the task is already being published, so the retirement waits for the send to
// settle and is asked again, when the task is either published or back as unsent, and either way
// retired then.
var ErrTaskSending = wait.New("the task is on its way to the agent")

// The bound for the task's take goes with it (TimerTurn): it names the retired id, so its timer is
// fenced out when it fires and never clears it, and a card of the retired task the agent takes
// later names no task the claim holds (cardTaken).
// never retires it. The abandoned session's sentence opens the next message the claim is sent, as
// it opens every message while it tells (Delivery.message).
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
		"delivery", d.ID, "issue", m.claim.Issue, "phase", p, "entry", d.Entry, "confirmed", !d.ConfirmedAt.IsZero())
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	return true, m.relaunchAfterDrop(ctx)
}

// settle at its turn's end, and otherwise retires the task, disarms TimerTurn, answers the
// restart's question and gives a claim left holding nothing its relaunch record.
func (m *Machine) RetireLookTask(ctx context.Context, look CheckLook, reported bool) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	if m.evicted.Load() {
		return false, ErrEvicted
	}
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
		"delivery", d.ID, "issue", m.claim.Issue, "look", look.Look, "reported", reported)
	retired, err := m.retireEndedTask(ctx)
	if err != nil {
		if !retired && claimChanged {
			m.oweWrite("RetireDelivery", err)
		}
		return retired, err
	}
	return true, m.relaunchAfterDrop(ctx)
}

// and the claim's wait on it: the retirement (retirePending), then the bound for its take, in that
// order. retired says whether the retirement landed, so a failure after it is told from a failure
// of the retirement itself.
// queue runs it for an unconfirmed task whose phase, look or retro no longer holds when a newer
// task arrives, and RetireLookTask for the task of a look the workflow ended.
func (m *Machine) retireEndedTask(ctx context.Context) (retired bool, err error) {
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	return true, nil
}

// It runs after the drop's retirement, so the delivery it queues is the claim's only one. Nothing
// The newer task, retried by its row, then waits for that delivery's take, as it would behind any
// untaken task, and takes its place once the agent has taken it (queue), rather than carrying the
// sentence in front of itself.
func (m *Machine) relaunchAfterDrop(ctx context.Context) error {
	if err := m.queueRelaunch(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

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

func (m *Machine) lookHolds(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.LookHolds == nil || d.CheckLook.Look <= 0 {
		return true, nil
	}
	if d.LookID == "" {
		return false, nil
	}
	holds, err := m.deps.LookHolds(ctx, m.claim.Issue, m.claim.Role, d.CheckLook, d.LookID)
	if err != nil {
		return false, fmt.Errorf("read the production check look of %s: %w", m.claim.Token, err)
	}
	return holds, nil
}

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
	m.disarm(TimerPromptRetry)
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
	retired.Budgets.Deaths = 0
	retired.EndedWork.SentAgain = ""
	err := m.writeClaim(ctx, func(ctx context.Context) error {
		return m.deps.Store.RetireDelivery(ctx, retired, p.ID)
	})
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
	// The cards kept for a publish in flight go with it (Machine.cards, below): they name a
	// message of a task the claim no longer holds, so a newer task queue puts in its place is never
	// taken by one of them.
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
	m.completedTask, m.cards = "", nil
	switch {
	case errors.Is(err, ErrNoSuchDelivery):
		m.log.Warn("supervise: the store holds no such delivery; the refusal is of a retirement it has already made",
			"delivery", p.ID, "error", err)
		m.oweWrite("RetireDelivery", err)
		m.recorded(ctx, err)
		return nil
	case err != nil:
		m.oweWrite("RetireDelivery", err)
		m.owedWrite.completion = completion
		m.owedWrite.retire = p.ID
		m.recorded(ctx, err)
		return err
	}
	m.retirementLanded(ctx, retired.State)
	return nil
}

func (m *Machine) retirementLanded(ctx context.Context, state ClaimState) {
	m.rowState = state
	if m.owedWrite != nil {
		m.owedWrite.retire = ""
	}
	m.settleOwedWrite(ctx, "RetireDelivery")
	m.recorded(ctx, nil)
}

func (m *Machine) saved(err error) error {
	m.unsaved = err != nil
	return err
}

func (m *Machine) putPending(ctx context.Context) error {
	return m.saved(m.writeFailed("PutDelivery", m.putDelivery(ctx, *m.claim.Pending)))
}

// readAgentState asks about the agent's turn and startup hold; answered is false when it could
// not say (the ask failed or timed out).
func (m *Machine) readAgentState(ctx context.Context, conn runtime.Conn) (state runtime.ConnState, answered bool) {
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	state, err := conn.GetState(asking)
	if err != nil {
		m.log.Warn("supervise: the agent could not say whether it is in a turn", "error", err)
		return runtime.ConnState{}, false
	}
	return state, true
}

// repository the claim's process works first (currentWorkingCopy), then publishes the task to the
// claim's role on its own goroutine (publishTask) and posts the outcome back to the machine. It is
// the one place a task goes out, so no send of a worker's task, the first or any send again after
// a refusal, a lost publish or a relaunch, goes out with the line its start was composed with. The
// task is marked as put to the agent before the goroutine starts (Delivery.Prompted), whatever
// then comes of it. Of the claim's two untold records, this marks which the message carries the
// sentence of, as message composed it (Machine.carried), and tells neither, as confirmCarrying
// states. Its answer names the news of the approved design the stored message carried.
func (m *Machine) startSend(ctx context.Context) error {
	if err := m.currentWorkingCopy(ctx); err != nil {
		return err
	}
	d := *m.claim.Pending
	token, generation, session := m.claim.Token, m.claim.Generation, m.claim.Session
	// A task whose stored, untaken publication to this session (one sent since the launch that
	// spawned it, Machine.sessionFrom) carried other text goes under a key of its own, named for its
	// new text, so the holder is shown the text composed now; the earlier card stays a take of the
	// task (Delivery.EarlierEventID). A fresh session is another holder, which the key's repeat
	// does not reach, so its task goes under its key as it is. The hash is of the text without the sentence a
	// copy opens with, so the next send compares like with like.
	prefix, body, carried := d.message(m.claim)
	message := prefix + body
	hash := textHash(message)
	if p := m.claim.Pending; p != nil && p.ID == d.ID && p.ConfirmedAt.IsZero() && p.EventID != "" &&
		p.PublishedGeneration >= m.sessionFrom && p.PublishedHash != "" && p.PublishedHash != hash {
		p.EarlierPublishKey = taskKey(*p)
		p.PublishKey, p.EarlierEventID, p.EventID = p.ID+"."+hash, p.EventID, ""
		p.EarlierCarried = p.Carried
		m.unsaved = true
		d = *p
	}
	if d.EarlierEventID != "" && !d.Again {
		message = prefix + copyTask(d.ID) + body
	}
	m.carried.abandoned = m.carried.abandoned || carried.abandoned
	m.carried.ended = m.carried.ended || carried.ended
	if p := m.claim.Pending; p != nil && p.ID == d.ID {
		p.Prompted = true
	}
	payload := taskPayload{Task: message, DeliveryID: d.ID, Claim: token, Generation: generation, Replaces: d.Replaces}
	key, news := taskKey(d), d.News
	records := m.recordsWorkerEvents() && session != ""
	var intent workerevent.Event
	if records {
		intent = m.taskWorkerEvent(d.ID, key)
		intent.Kind, intent.Reason = workerevent.Prompt, d.promptReason(m.claim.Role)
	}
	send := &sending{id: d.ID, generation: generation}
	m.send, m.lastSend, m.helloDuringSend = send, send, false
	m.goroutines++
	go func() {
		working := m.worker()
		var err error
		if records {
			if written := m.writePromptEvent(working, intent, d, message); written != nil {
				err = fmt.Errorf("%w: record the task of delivery %s: %w", runtime.ErrWorkerEventUnavailable, d.ID, written)
			}
		}
		var stored notify.Stored
		if err == nil {
			stored, err = publishTask(working, m.deps.Tasks, session, key, payload)
			if records && errors.Is(err, context.DeadlineExceeded) {
				m.recordTaskPublishTimeout(working, intent)
			}
		}
		var ev Event
		if err != nil {
			ev = TaskPublishFailed{Claim: token, Generation: generation, DeliveryID: payload.DeliveryID, Err: err, send: send}
		} else {
			ev = TaskPublished{Claim: token, Generation: generation, DeliveryID: payload.DeliveryID, Stored: stored, Key: key,
				Hash: hash, News: news, send: send}
		}
		if handleErr := m.Handle(working, ev); handleErr != nil {
			m.log.Log(working, DecisionErrorLevel(handleErr), "supervise: send outcome", "delivery", payload.DeliveryID, "error", handleErr)
		}
		m.finishGoroutine()
	}()
	return nil
}

// launched on (Claim.WorkingRepository). A repository correction can land between queuing and
// publishing: the record changes at once but the process moves only at its next launch,
// Persist changed text before publishing so a restart reads the copy this send carries.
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

type rolePhase struct {
	generation uint64
	entry      int64
	commits    bool
	read       bool
}

func (m *Machine) roleEntry() int64 {
	if p := m.claim.Pending; p != nil {
		return p.Entry
	}
	return 0
}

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

func (m *Machine) reviewsRecordedHead(ctx context.Context) (bool, error) {
	commits, err := m.roleCommits(ctx)
	if err != nil {
		return false, err
	}
	return plan.ReviewWorker(m.claim.Role, commits), nil
}

// confirmCarrying records the agent's take of the pending delivery (takeTask): the claim and the
// delivery together, because either half alone is a claim a restart reads wrongly — a working
// claim whose delivery is unconfirmed holds a publication that stands, whose bound charges a missed
// turn once the turn ends although the agent took it, and an idle claim holding a confirmed
// delivery holds one nothing retires. Once the write holds, the workflow is told the agent took its
// work (Deps.TaskConfirmed): a root whose wait that untaken task held is decided at the pass this
// fact owes rather than at the next tick. A write that failed tells no one, and one the rule owes
// is owed: the claim it carries is the claim memory holds from here on — the agent took the task
// whether or not the row says so — so the write is marked and made again at the claim's next
// decision (claimWriteFailed). The mark is taken beside saved rather than instead of it, and saved
// still sees the same error, because the two say different things: saved is the delivery's own,
// and settle writes it again before the next decision, where the mark is the claim's.
// The take clears the claim's prompt budgets and, with them, the
// A record is told at the take of a message that carried its sentence to this process
// (Delivery.message, Machine.carried), since the take of the card is the agent reading that
// message, and it records the delivery whose confirmation told it (ToldBy). A confirmation taken
// back after a provider error or no answer of a model takes that telling back with it, so the next
// message carries the sentence again (taskErrored, takeBackPending, untellBy); one a let-go takes
// back keeps it (interrupted), since the agent read the message. A take of a message that carried
// no sentence — one published before the record was written, or one an earlier daemon published,
// of which this machine knows nothing — tells nothing, and the next message carries the sentence
// again: told twice, never not at all. Both records are the claim's fields, so they go in the same
// write as the confirmation, and a restart reads both or neither. The one record told anywhere else
// is the old session's record of a let-go, which the abandonment of that session ends by no
// delivery (forgetStored, where that rule is written).
// credit (Delivery.Carried): news, as its caller took it — what the stored message the agent took
// carried, as the listener's answer to its publish left it (taskPublished) — never the news the
// delivery holds now, which a send since may have rendered again with more in it. A second
// confirmation of the same delivery writes its own copy over the first, so the delivery holds one
// credit, the last one written.
func (m *Machine) confirmCarrying(ctx context.Context, news []byte) error {
	p := m.claim.Pending
	p.ConfirmedAt = m.deps.Clock.Now()
	p.credit(news)
	m.claim.Handshake = m.claim.Handshake.confirmed(*p)
	m.disarm(TimerTurn)
	m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
	p.SendFailures, p.LastSendFailureAt, p.LastSendError = 0, time.Time{}, ""
	if a := &m.claim.Abandoned; m.carried.abandoned && a.Tells() {
		a.Told, a.ToldBy = true, p.ID
		m.log.Info("supervise: the agent took the task that told it of the session its claim abandoned",
			"delivery", p.ID, "session", a.Session)
	}
	if e := &m.claim.EndedWork; m.carried.ended && e.Tells() {
		e.Told, e.ToldBy = true, p.ID
		m.log.Info("supervise: the agent took the task that told it what its relaunch ended",
			"delivery", p.ID, "cause", e.Cause, "ended", e.Generation)
	}
	method := m.pendingWriteMethod()
	if err := m.saved(m.claimWriteFailed(method, m.putClaimAndPending(ctx))); err != nil {
		return err
	}
	if m.deps.TaskConfirmed != nil {
		m.deps.TaskConfirmed(m.current())
	}
	return nil
}

// A confirmed task is the task of the turn that took it (takeTask): the take names the stored
// message the card shows, so no other turn is taken for it, and a background job's result, a
// reminder or another Envoy message starts a turn that takes no task. The turn that took it is
// over at the first end after the take of a run that is the last of its turn (turnEnded), which
// decides the task there (endTaskTurn): its work is done and it is retired here, or the turn ended
// on a provider error or with no answer of a model and the task is kept, its confirmation taken
// back (taskErrored). A claim the store holds outside working with its task confirmed is past that
// turn's end, and the task is retired.
// leaves a confirmed task to its turn's end, but a let-go that cuts that turn off takes the task
// back (interrupted), so a task RetireLookTask left confirmed is unconfirmed after that end, on a
// claim that sends nothing. It is retired once
func (m *Machine) settle(ctx context.Context) error {
	p := m.claim.Pending
	if p == nil {
		return nil
	}
	if m.unsaved {
		if err := m.saved(m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx))); err != nil {
			m.log.Warn("supervise: the pending delivery is still not written", "delivery", p.ID, "error", err)
			if m.refusal != nil {
				return err
			}
		}
	}
	turnOver := !p.ConfirmedAt.IsZero() && m.claim.State != StateWorking && !m.podReplacementHolds()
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

func interruptedTask(cause string) string {
	return relaunchSentence(EndedWork{Cause: cause, Turn: true, TaskTurn: true}, true) + "\n\n"
}

// need not open the message: the sentence and the out-of-memory note of an earlier end the read
const sentAgainTask = "This task is sent to you again because the daemon wrongly read your process as ended; " +
	"your process did not end, so carry on from where your conversation stands.\n\n"

// d's id. A task of another id is not, and neither is the task once its retirement or the let-go
// of the process ends the mark (retirePending, letGo); a take-back after a provider error, or a
// send that rewrote the task for its news, leaves the mark on the id the task keeps
// (takeBackPending, rewritePending). The record can be an earlier
func (c Claim) sentAgain(d Delivery) bool {
	return c.EndedWork.SentAgain != "" && d.ID == c.EndedWork.SentAgain
}

// abandonedTask begins the first task given to the agent that replaced a session the claim
// The reason can be far-side text read into an agent's task — a runtime's account of a death,
// string with %q, the way a check run's name is where the daemon reads one into a message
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

// a phase that gains a handoff later is named in this message without anyone remembering to come
func handoffWords() string {
	names := make([]string, 0, len(phase.All))
	for _, p := range phase.All {
		if word, _, ok := phase.Handoff(p); ok {
			names = append(names, word)
		}
	}
	return strings.Join(names, ", ")
}

const outOfMemoryTask = outOfMemoryStatement + outOfMemoryGuidance

const (
	outOfMemoryStatement = "Your pod ran out of memory. Kubernetes ended the container that runs " +
		"every role of this issue, with the reason OOMKilled, and that end is what stopped your turn. "
	outOfMemoryGuidance = "The work that filled the pod can be another role's, not yours. Run a heavy build or a whole test " +
		"suite in CI or where your deployment's instructions say.\n\n"
)

func outOfMemoryNote(ended EndedWork) string {
	if ended.Death == runtime.DeathMemoryLimit {
		return outOfMemoryGuidance
	}
	return outOfMemoryTask
}

// Pi does not resume the turn itself. why names which, for the line it logs. The agent took the
// task's card, so it keeps its read mark; it goes back unconfirmed under its id, marked
// Interrupted, so it is sent behind the sentence of its interruption (message), and under a
// publish key of its own (renewPublishKey), since the session the relaunch resumes holds the
// message the turn took already. outOfMemory says that end was the pod running out of memory,
// The task is neither retired nor its run marked served, since the turn never finished. A task no
// take has confirmed is left as it is: the relaunch sends it as it was. An older daemon's ask of an
// update round is the one task the relaunch never sends: it keeps its id, which names its round,
// and sendPending drops it.
// A take-back that did not land leaves the task confirmed and the turn's end, or the let-go's next
// try, to decide it; one that did land leaves the task unconfirmed, which settle retires in no
// state at all.
// What the confirmation it clears told stays told (confirmCarrying): the take of the card is the
// agent reading the sentence its message carried, so the let-go that cuts that turn off takes no
// telling back. The record of the let-go that cut the turn off is new words, and is told by a
// message of its own. The claim's handshake keeps the confirmation for the same reason
// (Claim.Handshake, takeBackConfirmation): the take is the worker taking the task.
// take-back. Where the confirmation this clears told that record and no turn of the task ended
// clean before this take-back (Delivery.Ran), this stores that record untold, and memory takes it
// once the write lands, as it takes TookBack: a read that finds the process running would
// otherwise put back a record told by a confirmation the task no longer holds. The marks the
// TookBackEarlierOutOfMemory) where the task carries them and no turn of it ended clean: such a
// turn was not interrupted, so the task sent again after the read says nothing of an
// interruption.
func (m *Machine) interrupted(ctx context.Context, why string, outOfMemory bool) error {
	_, err := m.takeBackInterrupted(ctx, why, outOfMemory)
	return err
}

func (m *Machine) takeBackInterrupted(ctx context.Context, why string, outOfMemory bool) (string, error) {
	p := m.claim.Pending
	if p == nil || p.ConfirmedAt.IsZero() {
		return "", nil
	}
	m.log.Warn("supervise: "+why+"; the task waits for the relaunch", "delivery", p.ID)
	next := *p
	next.ConfirmedAt, next.Interrupted, next.OutOfMemory = time.Time{}, true, outOfMemory
	// The agent took the task's message, so the next process's session, when it resumes this one,
	// holds it already: the next publish goes under a key of its own (renewPublishKey).
	next.renewPublishKey()
	// copy, where no clean end of the turn made it final (Delivery.Ran), and the task sent again
	// carries the news again.
	next.credit(nil)
	stored := m.stored()
	// not, whose take-back may have marked this task. A turn that ended clean before this
	// take-back (Delivery.Ran) was no interrupted turn, and a telling by the confirmation this
	// clears with no such end goes back to untold, in a copy that memory takes once the write
	// lands.
	e := &stored.EndedWork
	keptEarlier := e.Died && e.Generation == m.claim.Generation && e.Earlier != nil
	if keptEarlier {
		ran := p.Ran
		e.TookBack = next.ID
		e.TookBackEarlierTask = e.Earlier.TaskTurn && p.Interrupted && !ran
		e.TookBackEarlierOutOfMemory = e.TookBackEarlierTask && p.OutOfMemory
		if e.Earlier.Told && e.Earlier.ToldBy == p.ID && !ran {
			earlier := *e.Earlier
			earlier.Told, earlier.ToldBy = false, ""
			e.Earlier = &earlier
		}
	}
	method := "PutDelivery"
	var err error
	if keptEarlier {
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
	m.claim.EndedWork.TookBack = stored.EndedWork.TookBack
	m.claim.EndedWork.TookBackEarlierTask = stored.EndedWork.TookBackEarlierTask
	m.claim.EndedWork.TookBackEarlierOutOfMemory = stored.EndedWork.TookBackEarlierOutOfMemory
	m.claim.EndedWork.Earlier = stored.EndedWork.Earlier
	// The taken message stands no more, whether or not a let-go follows: the task goes again
	// under its new key at the next decision that sends.
	m.cutTurnOf, m.lapsed = next.ID, next.ID
	return method, nil
}

const (
	taskRead   = true
	taskUnread = false
)

const ordinaryEnd = false

// of the copy writes it — a confirmation (confirmCarrying), the listener's answer to a first
// publish of an untaken task (taskPublished) and a let-go's take-back of a confirmation
// (interrupted), which drops the copy
func (d *Delivery) credit(news []byte) {
	d.Carried, d.Ran = news, false
}

// takeBackPending returns the pending delivery to waiting after the turn that took it ended on the
// provider's failure (taskErrored), under the id it keeps (Delivery), with the bound for its take
// disarmed. The confirmation goes, and so does what it told, so the next message carries that
// sentence again (untellBy): a provider error is a model call that failed, often the turn's
// first, so the agent may never have read the task, and where an earlier call of the turn did,
// the sentence is told twice rather than lost. The task keeps its read mark unless read says the
// agent never read it.
// The take-back holds at once in memory, and stands while the write recording it is owed: a write
// that fails for a cause the rule owes leaves the delivery unsaved, and settle writes it again
// with the claim (saved). A write the rule refuses ends the decision with the machine built again
// over the claim's row (settleRefusal). A telling that moved, or a handshake that gave its
// confirmation back (takeBackConfirmation), goes in the same write as the delivery, so a restart
// never reads a record told by a confirmation the delivery no longer holds.
func (m *Machine) takeBackPending(ctx context.Context, read bool) error {
	m.disarm(TimerTurn)
	p := m.claim.Pending
	cleared, handshakeMoved := m.takeBackConfirmation(p)
	if !read {
		p.DeliveredAt = time.Time{}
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

// with it where that confirmation was p's own (EntryHandshake.unconfirmed), and with it the credit
// of the news its copy held (Delivery.credit): the write that records the take-back ends that
// credit (the claim store's design_news_told_in). It answers whether it cleared a confirmation p
// held, which each caller hands carryTakeBack, and whether the handshake changed, which is whether
// the write that records the take-back must carry the claim. A let-go's take-back of the task
// (interrupted) does not come here: the agent's take of the task stands for the handshake.
func (m *Machine) takeBackConfirmation(p *Delivery) (cleared, handshakeMoved bool) {
	cleared = !p.ConfirmedAt.IsZero()
	handshake, handshakeMoved := m.claim.Handshake.unconfirmed(*p)
	p.ConfirmedAt = time.Time{}
	p.credit(nil)
	if handshakeMoved {
		m.claim.Handshake = handshake
	}
	return cleared, handshakeMoved
}

func (m *Machine) carryTakeBack(cleared bool) {
	if cleared {
		m.carryPending = true
	}
}

// and the next message carries its sentence again. The told record of an earlier launch that a
// no false death; no message carries it while it is kept, so its untelling is not logged. Its one
// caller is takeBackPending, the take-back of a task whose turn ended on a provider error or with
// no answer of a model (taskErrored), which writes the claim with the delivery
// (putClaimAndDelivery) when this reports true.
func (m *Machine) untellBy(from string) bool {
	untold := false
	if a := &m.claim.Abandoned; a.Told && a.ToldBy == from {
		a.Told, a.ToldBy, untold = false, "", true
	}
	if e := &m.claim.EndedWork; e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	if untold {
		m.log.Info("supervise: the take of the task that told the agent what became of its earlier work was undone; the next task tells it again",
			"delivery", from)
	}
	if e := m.claim.EndedWork.Earlier; e != nil && e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	return untold
}
