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
	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/reviewround"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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

const retroWakeTaskPrefix = "retro-wake:"

// RetroWakeTaskID is the delivery id of the task of a retro's wake whose start row minted id: the
// outbox's start of the wake names it so, in place of the row's own id.
func RetroWakeTaskID(id string) string { return retroWakeTaskPrefix + id }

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
	ID                      string
	Task                    string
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
	MarkedBy                string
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
	ShimRecord              ShimRecord
	NewsOnly                bool
	ProviderErrorRetries    int
	ProviderErrorNote       string
	RoundNamed              bool
	Agent                   plan.AgentID
	StartAt                 StartAt
}

// StartAt names where a next change's role starts its working copy (Delivery.StartAt), by the
// `legion working-copy` line its task opens with (workingCopyLine): Bookmark, the issue's branch,
// Base, the branch the merge the next change starts from went into (the newest merge of the run in
// the issue's own repository), and MergedHead, the final head of that merge's pull request, not
// the merge or squash commit GitHub writes on the base. The command subtracts MergedHead's ancestry
// from the work a move would leave behind, so the merged head, a commit the branch no longer
// reaches once a fetch has moved the branch off it, is not named as work left behind
// (workspace.StartAtBranch). A Bookmark of "" is no start.
type StartAt struct {
	Bookmark   string `json:"bookmark"`
	Base       string `json:"base"`
	MergedHead string `json:"mergedHead"`
}

// Set is whether s names a start at all.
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

type sentences struct{ abandoned, ended bool }

func (d Delivery) message(c Claim) (string, sentences) {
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
	return workingCopyLine(d) + prefix + text, carried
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
		QueuedAt: m.deps.Clock.Now(), RoundNamed: request.RoundNamed, Branch: request.Branch, Agent: request.Agent, StartAt: request.StartAt}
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

func (c Claim) answeredOpenRound() bool {
	return c.UpdateRound != "" && c.UpdateSignalledAt != nil
}

func (c Claim) openRoundHoldsTask() bool {
	return c.answeredOpenRound() && !updatesRound(c.Pending, c.UpdateRound)
}

func (m *Machine) sendPending(ctx context.Context) error {
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	if state := m.claim.State; (state != StateReady && state != StateIdle) || m.held != nil || m.launchWaits() || m.processGone || m.podReplacementHolds() {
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
	if m.staleRefusesClaim(ctx) {
		return nil
	}
	reviews, err := m.reviewsRecordedHead(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the task waits", "delivery", p.ID, "error", err)
		return nil
	}
	if m.deps.DeliveryWaits != nil && m.deps.DeliveryWaits(m.claim, reviews, PendingTaskHold) != nil {
		return nil
	}
	if holds, err := m.reviewHeadHolds(ctx, false); err != nil {
		m.log.Warn("supervise: the record did not answer which head the reviewer's task is for; the task waits", "delivery", p.ID, "error", err)
		return nil
	} else if !holds {
		return nil
	}
	if _, awaiting := m.timers[TimerTurn]; awaiting {
		return nil
	}
	if m.waitsForProviderError(p.ID) {
		return nil
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		m.log.Info("supervise: no connection; the delivery waits for the shim's hello", "delivery", p.ID)
		return nil
	}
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
		return m.startSend(ctx, conn)
	}
	askAgent := m.askFirst && !m.askFirstNeverTakes(ctx, *p)
	m.askFirst = false
	if askAgent {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			m.claim.State = StateWorking
			m.startTurn(p.ID)
			m.log.Info("supervise: the agent is in a turn; confirming the delivery an earlier daemon sent", "delivery", p.ID)
			news, _ := m.turnAnswers(ctx)
			return m.confirmByQuestion(ctx, news)
		}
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
	return m.startSend(ctx, conn)
}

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

func (m *Machine) asksRoot(d Delivery) bool {
	return m.deps.RootHears != nil && d.Phase == "" && d.Generation != 0 && m.claim.treeRoot()
}

func unsentNews(d Delivery) bool { return len(d.News) > 0 && len(d.Carried) == 0 }

func unsentStart(d Delivery) bool { return d.StartAt.Set() && d.DeliveredAt.IsZero() }

func unacknowledgedLook(d Delivery) bool { return d.CheckLook.Look > 0 && d.DeliveredAt.IsZero() }

func (m *Machine) askFirstNeverTakes(ctx context.Context, d Delivery) bool {
	if m.asksRoot(d) || unsentNews(d) || unsentStart(d) || unacknowledgedLook(d) {
		return true
	}
	if d.Phase == "" || !d.DeliveredAt.IsZero() {
		return false
	}
	reviews, err := m.reviewsRecordedHead(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the question a restart left takes no turn for its phase task, which goes again",
			"delivery", d.ID, "error", err)
		return true
	}
	return reviews
}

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
	m.startTurn("")
	return m.persist(ctx)
}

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
// retirement (untellInFlight states the rule).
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
// settle at its turn's end, and otherwise retires the task, disarms TimerTurn, clears
// answeredBusy, answers the restart's question and gives a claim left holding nothing its
// relaunch record.
//
// When reported is true, it also writes look as ServingCheckLook when newer than the one the
// claim holds, retires look's unconfirmed task as served, and clears Budgets.PromptFailures and
// Budgets.PromptRetires in one line — whatever else the claim holds (a new run's testing task or
// a confirmed task included). A report that also closes the check queues one row with reported
// true and one with reported false, and both orders leave the same end state.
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

func (m *Machine) retireEndedTask(ctx context.Context) (retired bool, err error) {
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	m.answeredBusy = ""
	return true, m.answerAskFirstAfterDrop(ctx)
}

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

func (m *Machine) startSend(ctx context.Context, conn runtime.Conn) error {
	if err := m.currentWorkingCopy(ctx); err != nil {
		return err
	}
	d := *m.claim.Pending
	token, generation := m.claim.Token, m.claim.Generation
	prompt, carried := d.message(m.claim)
	m.carried.abandoned = m.carried.abandoned || carried.abandoned
	m.carried.ended = m.carried.ended || carried.ended
	if p := m.claim.Pending; p != nil && p.ID == d.ID {
		p.Prompted = true
	}
	send := &sending{id: d.ID, generation: generation}
	m.send, m.lastSend, m.helloDuringSend, m.heldSend, m.replaced = send, send, false, "", ""
	m.shimCopy.wrote(d.ID, generation, d.News)
	if seq := conn.Sequence(); seq > m.sentThrough {
		m.sentThrough = seq
	}
	m.goroutines++
	go func() {
		working := m.worker()
		var err error
		var request string
		if m.answeredBeforePrompt(send) {
			err = errSendAnswered
		} else {
			sending, cancel := context.WithTimeout(working, m.deps.Timeouts.RPC)
			request, err = conn.Prompt(sending, d.ID, prompt)
			cancel()
		}
		var ev Event = PromptAcked{Claim: token, Generation: generation, DeliveryID: d.ID, Request: request, send: send}
		if err != nil {
			ev = PromptRefused{Claim: token, Generation: generation, DeliveryID: d.ID, Request: request, Err: err, send: send}
		}
		if handleErr := m.Handle(working, ev); handleErr != nil {
			m.log.Log(working, DecisionErrorLevel(handleErr), "supervise: prompt outcome", "delivery", d.ID, "error", handleErr)
		}
		m.finishGoroutine()
	}()
	return nil
}

var errSendAnswered = errors.New("an answer of the task reached the send before its prompt was written, so the prompt was not sent")

func (m *Machine) answeredBeforePrompt(send *sending) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !send.resulted {
		return false
	}
	m.log.Info("supervise: an answer of the task reached its send before the prompt was written; the prompt is not sent",
		"delivery", send.id)
	return true
}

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

func (m *Machine) confirmCarrying(ctx context.Context, news []byte) error {
	p := m.claim.Pending
	p.ConfirmedAt = m.deps.Clock.Now()
	p.credit(news)
	m.claim.Handshake = m.claim.Handshake.confirmed(*p)
	m.disarm(TimerTurn)
	m.askFirst = false
	m.clearRestoredDoubt()
	m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
	p.SendFailures, p.LastSendFailureAt, p.LastSendError = 0, time.Time{}, ""
	if a := &m.claim.Abandoned; m.carried.abandoned && a.Tells() {
		a.Told, a.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent of the session its claim abandoned",
			"delivery", p.ID, "session", a.Session)
	}
	if e := &m.claim.EndedWork; m.carried.ended && e.Tells() {
		e.Told, e.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent what its relaunch ended",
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

type turnBasis int

const (
	turnNone turnBasis = iota
	turnByPrompt
	turnBySend
	turnByTurnTimer
	turnByUnansweredPrompt
	turnByQuestion
)

func (m *Machine) turnAnswers(ctx context.Context) (news []byte, basis turnBasis) {
	p := m.claim.Pending
	switch {
	case m.awaitsResult():
		return m.turnNews(), turnByPrompt
	case m.sendUnanswered() && p != nil && m.send.id == p.ID:
		return m.creditNews(p), turnBySend
	case m.sendUnanswered():
		return nil, turnBySend
	}
	news = m.acknowledgedNews(p)
	if _, awaiting := m.timers[TimerTurn]; awaiting {
		return news, turnByTurnTimer
	}
	if p != nil && m.unansweredPrompt.delivery == p.ID {
		return news, turnByUnansweredPrompt
	}
	if m.askFirst && (p == nil || !m.askFirstNeverTakes(ctx, *p)) {
		return news, turnByQuestion
	}
	return news, turnNone
}

func (m *Machine) acknowledgedNews(p *Delivery) []byte {
	if p == nil || len(p.Carried) == 0 {
		return nil
	}
	return m.creditNews(p)
}

func (m *Machine) confirmByQuestion(ctx context.Context, news []byte) error {
	return m.confirmInDoubt(ctx, news, doubtEventQuestion)
}

func (m *Machine) confirmInDoubt(ctx context.Context, news []byte, event string) error {
	err := m.confirmCarrying(ctx, news)
	if m.refusal == nil {
		m.doubtConfirmation(m.claim.Pending.ID, event)
	}
	return err
}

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

func (m *Machine) sendUnproven() bool {
	if !m.confirmationInDoubt() || m.acknowledgedPrompt() {
		return false
	}
	return m.awaitsResult() || (m.send != nil && m.send.id == m.claim.Pending.ID) || m.restoredDoubtStands()
}

func (m *Machine) promptFailed(ctx context.Context, o runtime.Outcome, read bool) error {
	err := m.takeBackPending(ctx, read)
	m.disownTurn()
	if err != nil {
		return err
	}
	return m.chargePrompt(ctx, o)
}

func interruptedTask(cause string) string {
	return relaunchSentence(EndedWork{Cause: cause, Turn: true, TaskTurn: true}, true) + "\n\n"
}

const sentAgainTask = "This task is sent to you again because the daemon wrongly read your process as ended; " +
	"your process did not end, so carry on from where your conversation stands.\n\n"

func (c Claim) sentAgain(d Delivery) bool {
	return c.EndedWork.SentAgain != "" && d.ID == c.EndedWork.SentAgain
}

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
	next.credit(nil)
	doubt := m.confirmationInDoubt()
	untold := m.untellInFlight()
	stored := m.stored()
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

const (
	taskRead   = true
	taskUnread = false
)

const ordinaryEnd = false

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
}

func (m *Machine) markUnread(ctx context.Context) error {
	p := m.claim.Pending
	marked := !p.DeliveredAt.IsZero()
	m.clearReadMark(p)
	if !marked {
		return nil
	}
	return m.putPending(ctx)
}

func (m *Machine) copyTurnNews(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() {
		return false
	}
	news := m.turnNews()
	changed := !bytes.Equal(p.Carried, news)
	p.credit(news)
	return changed
}

func (d *Delivery) credit(news []byte) {
	d.Carried, d.Ran = news, false
}

func (m *Machine) awaitResult(id string) {
	if m.outstandingPrompt(id) {
		return
	}
	m.outstanding = &awaitedPrompt{id: id}
}

type shimCopy struct {
	id         string
	generation uint64
	news       []byte
	known      bool
}

// ShimRecord is a delivery's stored form of the machine's copy of the shim's record of its id
// (Delivery.ShimRecord, shimCopy): the generation of the process the prompts went to, 0 for none,
// and the news they carried, where every one carried the same (Known).
type ShimRecord struct {
	Generation uint64
	News       []byte
	Known      bool
}

func (c *shimCopy) wrote(id string, generation uint64, news []byte) {
	if c.id != id || c.generation != generation {
		*c = shimCopy{id: id, generation: generation, news: news, known: true}
		return
	}
	if !sameNews(c.news, news) {
		c.known = false
	}
}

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

func restoredShimCopy(c Claim) shimCopy {
	p := c.Pending
	if p == nil {
		return shimCopy{}
	}
	if r := p.ShimRecord; r.Generation != 0 && r.Generation == c.Generation {
		return shimCopy{id: p.ID, generation: r.Generation, news: r.News, known: r.Known}
	}
	return shimCopy{id: p.ID, generation: c.Generation, news: p.News, known: true}
}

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

func (m *Machine) heldPrompt() (string, bool) {
	if o := m.outstanding; o != nil && o.held {
		return o.id, true
	}
	return "", false
}

func (m *Machine) acknowledgedPrompt() bool {
	return m.outstanding != nil && !m.outstanding.held
}

func (m *Machine) forgetOutstanding() {
	m.outstanding = nil
}

func (m *Machine) answered(id string) {
	if m.outstandingPrompt(id) {
		m.outstanding = nil
	}
}

func (m *Machine) promptNews(id string) ([]byte, bool) {
	if o := m.outstanding; o != nil && o.id == id && m.claim.Pending != nil {
		return m.creditNews(m.claim.Pending), true
	}
	return nil, false
}

func (m *Machine) outstandingPrompt(id string) bool {
	o := m.outstanding
	return o != nil && o.id == id
}

func (m *Machine) awaitsResult() bool { return m.outstanding != nil }

func (m *Machine) turnNews() []byte {
	if !m.awaitsResult() || m.claim.Pending == nil {
		return nil
	}
	return m.creditNews(m.claim.Pending)
}

func (m *Machine) takeBackPending(ctx context.Context, read bool) error {
	m.disarm(TimerTurn)
	m.answeredBusy = ""
	if m.awaitsResult() {
		return nil
	}
	p := m.claim.Pending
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

func (m *Machine) carryTakeBack(cleared bool) {
	if cleared {
		m.carryPending = true
	}
}

func (m *Machine) untellBy(from string) bool {
	untold := false
	if a := &m.claim.Abandoned; a.Told && a.ToldBy == from {
		a.Told, a.ToldBy, untold = false, "", true
	}
	if e := &m.claim.EndedWork; e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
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

func (m *Machine) confirmationInDoubt() bool {
	p := m.claim.Pending
	return p != nil && !p.ConfirmedAt.IsZero() && m.ranTask != p.ID &&
		(m.sendUnanswered() || m.awaitsResult() || m.restoredDoubtStands())
}

func (m *Machine) restoredDoubtStands() bool {
	p := m.claim.Pending
	return m.restoredDoubt.delivery != "" && p != nil && m.restoredDoubt.delivery == p.ID &&
		!p.ConfirmedAt.IsZero() && m.ranTask != p.ID
}

func (m *Machine) doubtConfirmation(id, event string) {
	m.restoredDoubt = restoredDoubt{delivery: id, event: event}
	m.log.Info(AwaitsResultLine, "delivery", id, "event", event)
}

func (m *Machine) clearRestoredDoubt() {
	m.restoredDoubt = restoredDoubt{}
	m.disarm(TimerRestoredResult)
}

func (m *Machine) untellInFlight() bool {
	if !m.confirmationInDoubt() {
		return false
	}
	return m.untellBy(m.claim.Pending.ID)
}
