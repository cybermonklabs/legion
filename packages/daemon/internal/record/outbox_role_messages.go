package record

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RoleMessage is one message the daemon sends a role holder, published to that role's topic: Role
// is the claim token, which the runner addresses as a role topic, and Body is the whole of what the
// holder is told. It is how the daemon reaches a worker with something to read rather than a task
// to do - a settled head's check results, which move nothing (workflow's tellChecks).
// A role with no live holder and no wake coming is told nothing: the row finishes, since the
// message is of a moment that has passed by the time anyone claims the role.
//
// A role whose claim is released is told nothing either, and is not woken for the message: the
// row finishes without a publish. Before a release stopped its session cleanly, such a message to
// a released role was dropped all the same once that session expired, and a wake for each message
// would start a pod for every CI settlement and every gate move, once per released role.
// Published, the message would meet a released role as one nobody holds: the listener answers
// holder_lapsed, or unclaimed once the reaper has freed the claim, and raises the role's wake
// beside either, so the pod would come back for a message the row had already dropped. The
// exceptions are a row a project's pause held for a role a pause stopped, and a row whose role a
// wake is already bringing back: without the pause the role would have had the message, and the
// woken role reads only its wake's task, so the row is published to the role once its session is
// back (internal/daemon's outbox.roleMessage, heldMessageOwed and wokenMessageOwed). The paused
// row's publish wakes its role; the woken role's row publishes nothing while its claim is still
// released, since its wake's queued start brings it back.
// A conflict notice (Conflict set) describes an ongoing conflict, not a past event. Its row waits
// for the recipient's session, wakes a released role, and is checked against the current issue,
// pull request and the notice's owner on the record (PullRequest.ConflictNotice) at each attempt.
//
// A CI message names, beside its body, the pull request and head it is of, and either the one
// check whose CI job failed there and the job's case (Check, CICase) or the head's whole settled
// snapshot: checks as name=word in name order (Checks) and commit statuses as context=state in
// context order (Statuses), as workflow's settlementMessage writes them. A report of new
// observations can name only part of that snapshot in its body. The outbox publishes the body
// alone (internal/daemon's outbox.roleMessage), so no
// role receives a field: the fields keep those values on the queued row, where
// validateOutboxPayload holds them to a pull request and a head and to one kind of message, and
// where a reader of the outbox reads each without parsing the sentence. Every other role message
// carries none of them. A release before these fields decodes a role message strictly
// (DisallowUnknownFields) and fails at every attempt a queued row that carries one, so the way
// back of 20261210194455_fix_beside_steps, which a rollback to a release before that migration
// runs (docs/rollbacks/20261210194455_fix_beside_steps.md),
// takes them off each queued role message of the project that rolls back.
type RoleMessage struct {
	Role        string            `json:"role"`
	Body        string            `json:"body"`
	Conflict    *ConflictDelivery `json:"conflict,omitempty"`
	PullRequest int               `json:"pull_request,omitempty"`
	Head        string            `json:"head,omitempty"`
	Check       string            `json:"check,omitempty"`
	CICase      string            `json:"ci_case,omitempty"`
	Checks      []string          `json:"checks,omitempty"`
	Statuses    []string          `json:"statuses,omitempty"`
}

func (RoleMessage) OutboxKind() OutboxKind { return OutboxKindRoleMessage }

// ConflictDelivery identifies the conflict and phase a conflict notice's row still applies to:
// the issue generation, the phase the issue stood at when the notice was assigned, and the pull
// request and head of the conflict. SentLaunch is the launch of the owner's claim the workflow
// sent the row again at (workflow's tellConflictAgain), 0 for the first row, as
// MergeForwardMessage.SentLaunch is for a merge-forward ask. A queued row is matched by these
// fields by name, SentLaunch aside (Store.QueuedConflictNotice).
type ConflictDelivery struct {
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Repo       string      `json:"repo"`
	Number     int         `json:"number"`
	Head       string      `json:"head"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

// PhaseEnded tells the worker of a parent that the admission pass moved into awaiting_children in
// the middle of its phase that its phase is over, on that role's own Envoy topic: a parent whose
// Dispatch child is open starts no phase, so the daemon ends the phase its worker is in and no task
// of that worker's follows (workflow's StopForChildren). Without it
// nothing tells the worker, since the daemon's next task for a role waits for that role's turn to
// end. Role is the recipient, From the phase that ended, To the phase the issue is in now, which is
// awaiting_children, Reason the open children that hold the parent, and MergeForward the merge
// forward of the parent's pull request that the move dropped while it was still open and not
// withdrawn, which chooses the form of the message (Message). It stops nothing: the recipient
// keeps its turn, its jobs, its process and its session.
//
// The kind is phase_ended, which the releases before the merge forward wrote for a head that
// conflicts with its base, and whose queued rows migration 20261119003157 deleted. A
// row that names no dropped merge forward has that kind's shape, so a release that still decodes
// it reads such a row. `mergeForward` is this release's field, and a release before this one
// decodes strictly (DisallowUnknownFields), so it refuses a row that carries it.
type PhaseEnded struct {
	Role claim.Role `json:"role"`
	// Claim is the claim of the worker whose phase ended, the agent that worked Role's step when
	// the move ended it (workflow's StopForChildren), where it is not Role's own token
	// (SuperviseClaimNamed). A row that names none is for Role's own token (ClaimOrOwn), as a row
	// the release before wrote is. A release before this field refuses a row that carries it
	// (DisallowUnknownFields).
	Claim  claim.Token `json:"claim,omitempty"`
	From   phase.Phase `json:"from"`
	To     phase.Phase `json:"to"`
	Reason string      `json:"reason"`
	// MergeForward is the merge forward the move into awaiting_children dropped while it was still
	// open and not withdrawn (PullRequest.MergeForward, OpenMergeForward), nil where it dropped
	// none, and nil where the claim the row is for is also the claim of the worker on the step of
	// the role the merge forward was asked of, one agent on both steps, which a role message tells
	// of it (workflow's awaitChildren).
	MergeForward *DroppedMergeForward `json:"mergeForward,omitempty"`
}

// DroppedMergeForward is a merge forward a move into awaiting_children dropped while it was open
// (PhaseEnded.MergeForward): Head is the head the merge forward was asked of, Base the base branch
// it was to merge forward onto that head, and Role the role it was asked of (MergeForward.Asked):
// the agent of the task's implementation step, or the merger for an ask made in merging. Its one
// writer, workflow's awaitChildren, sets Role on every value, and no release before this one wrote
// a row that carries the type, since such a release refuses a row with `mergeForward`
// (PhaseEnded). The row's validation refuses a dropped merge forward whose role no ask goes to
// (MergeForwardReaches), so no reader meets an empty role.
type DroppedMergeForward struct {
	Head string     `json:"head"`
	Base string     `json:"base"`
	Role claim.Role `json:"role"`
}

// childrenFinished is when a waiting parent's next task comes, in every message of a move into
// awaiting_children (PhaseEnded.Message, DroppedMergeForward.RoleMessageBody).
const childrenFinished = "The daemon gives the issue its next task once its children are finished."

// RoleMessageBody is the body of the role message (RoleMessage) the role d was asked of (Role) is
// sent when a move into awaiting_children that ends no phase of that role's drops d (workflow's
// awaitChildren): the issue waits on its open children, d named with that role's rule for it
// (told), and when the issue's next task comes.
func (d DroppedMergeForward) RoleMessageBody(issue string) string {
	return fmt.Sprintf("%s: the issue moved into %s, where it waits on its open Dispatch children. %s %s",
		issue, phase.AwaitingChildren, d.told(issue), childrenFinished)
}

// told is what the role d was asked of is told of d, in its phase-ended message
// (PhaseEnded.Message) or in its role message (RoleMessageBody), by the rule for the implementer:
// d named, with its base and its head; a role that has begun the
// merge finishes it, pushes it and does nothing more, and one that has not begun it begins none;
// and the daemon does not ask for it again, so the role merges the base forward in a later task
// only once GitHub reads the pull request CONFLICTING, since the tester's merge with the base finds
// a conflict that is still there and fails its round.
func (d DroppedMergeForward) told(issue string) string {
	return fmt.Sprintf("The daemon dropped the merge forward of %[2]s onto head %[3]s that it asked of you for %[1]s:"+
		" if you have begun that merge, finish it, push it and do nothing more; if you have not begun it, begin none."+
		" The daemon does not ask for that merge forward again: in a later task of the issue, merge %[2]s forward only once GitHub reads its pull request CONFLICTING.",
		issue, d.Base, d.Head)
}

func (PhaseEnded) OutboxKind() OutboxKind { return OutboxKindPhaseEnded }

// Message is what the runner publishes for issue: the phase ended and no task follows,
// a completion of it is refused, what the worker does with the
// work it has, and the issue's next task comes once its children are finished. The reason comes
// last, behind the `Reason:` label a started worker's task carries it under (workflow's task), and
// names each open child. What the worker does with its work takes one of three forms:
//
//   - where the move named no dropped merge forward (MergeForward nil: none, or one that landed,
//     closed or was withdrawn), the worker commits and pushes what it has and does no more work on
//     the phase, whatever its role;
//   - where it dropped one and the worker is the role it was asked of (DroppedMergeForward.Role),
//     the same, with the dropped merge forward named and that role's rule for it
//     (DroppedMergeForward.told);
//   - where it dropped one and the worker is another, it writes and pushes nothing more, since
//     the role the merge forward was asked of may be merging in the workspace the roles share,
//     and puts what it found on the Dispatch issue.
func (p PhaseEnded) Message(issue string) string {
	work := fmt.Sprintf("Commit and push what you have to the issue's branch, and do no more work on %s.", p.From)
	if dropped := p.MergeForward; dropped != nil {
		if p.Role == dropped.Role {
			work += " " + dropped.told(issue)
		} else {
			work = fmt.Sprintf("Write and push nothing more, because the %s may be merging in the workspace you share:"+
				" put what you found on the Dispatch issue, and do no more work on %s.", dropped.Role, p.From)
		}
	}
	return fmt.Sprintf("%s: the daemon ended your %s phase, and the issue is in %s now: it waits on its open Dispatch children, and no task of yours follows."+
		" A completion of %s is refused (HANDOFF_NOT_CURRENT_PHASE)."+
		" %s %s"+
		" Nothing of yours is stopped: your turn, your jobs, your process and your session run on."+
		" Reason: %s.",
		issue, p.From, p.To, p.From, work, childrenFinished, p.Reason)
}

// HookPrompt is a hook of the deployment that fired on a move back of the issue, and its words
// put in front of one role of the issue on that role's own Envoy topic. Hook is the hook's name
// as the deployment spells it, Role the recipient, From the phase the work left and To the phase
// it went back to, Count the hook's own count of that pair at the firing, Counts every
// backward-move count of the issue after the move, PullRequest the issue's pull request as
// `owner/name#n` where the issue has one, and Prompt the hook's own words.
//
// It rides the role-message lane (LaneRoleMessage) because a role hears a hook prompt while it is
// news, as it hears a merge forward's messages (MergeForwardMessage): a prompt held behind
// whatever the architect that owns its issue is owed would reach the role rounds after the round
// the firing wrote it for.
//
// The daemon writes the facts and never substitutes anything into the hook's own words: Message
// states the move, the counts and the pull request in sentences of the daemon's own, and then the
// prompt exactly as the deployment wrote it, so a hook that spells a word in angle brackets says
// that word. There is nothing for a hook to interpolate, because every fact it could ask for
// stands above its words already.
//
// The prompt is published with keep and names no source session, since the daemon is none. The
// Envoy listener keeps nothing for such a publish to a role no live session holds, since no notice
// of an expired copy could reach its sender, and answers it 404; the row is then the prompt's
// keeper, and waits up to an hour after it was made for a session to hold the role before it ends
// undelivered with a message on the issue. A listener that keeps such a publish answers it kept,
// and the row ends with one log line, the listener its keeper. The daemon's hookPrompt and
// publishKeptToRole say what each answer does to the row, and why a later round's session can be
// handed the prompt and what bounds it; the move back and the counts Message states tell that
// reader which round the words were written for.
type HookPrompt struct {
	Hook        string         `json:"hook"`
	Role        claim.Role     `json:"role"`
	From        phase.Phase    `json:"from"`
	To          phase.Phase    `json:"to"`
	Count       int            `json:"count"`
	Counts      map[string]int `json:"counts"`
	PullRequest string         `json:"pullRequest,omitempty"`
	Prompt      string         `json:"prompt"`
	// Claim is the claim the prompt is for, the agent that works Role's step in the round the move
	// opened, where it is not Role's own token (SuperviseClaimNamed). A row that names none, a row
	// a release before wrote among them, is for Role's own token (ClaimOrOwn). A release before
	// this field refuses a row that carries it (DisallowUnknownFields).
	Claim claim.Token `json:"claim,omitempty"`
}

func (HookPrompt) OutboxKind() OutboxKind { return OutboxKindHookPrompt }

// Message is what the runner publishes for issue, in three parts with a blank line between them:
// the daemon's header, which names the hook and the move back; the hook's words exactly as
// written; and the daemon's remaining facts, the count that fired the hook, every backward-move
// count of the issue and the pull request where the issue has one.
//
// The counts stand below the words because the words point at them: the shipped hook says the
// work "has gone back the number of times recorded below", and a message that put them above it
// would point at nothing. The header stays above, because a worker knows a hook by the line it
// starts with (`Legion hook `), which its role prompt and skill both name. The pull-request
// sentence is left out for an issue with no pull request.
//
// The counts are listed in the order phase.MovePairs() gives rather than the map's own, so
// two readings of one row read alike; a pair the map does not hold is left out. An empty map
// reads `Counts by move: none.` rather than dropping the sentence: the firing counted the move
// that fired it, so the map cannot normally be empty, and a sentence that says `none` tells a
// reader of a row written any other way that the daemon counted nothing, where a missing sentence
// would leave it to guess.
func (p HookPrompt) Message(issue string) string {
	listed := make([]string, 0, len(p.Counts))
	for _, pair := range phase.MovePairs() {
		if count, ok := p.Counts[pair]; ok {
			listed = append(listed, fmt.Sprintf("%s=%d", pair, count))
		}
	}
	counts := "none"
	if len(listed) > 0 {
		counts = strings.Join(listed, ", ")
	}
	pull := ""
	if p.PullRequest != "" {
		pull = fmt.Sprintf(" Pull request: %s.", p.PullRequest)
	}
	return fmt.Sprintf("Legion hook %s on %s: work went back from %s to %s.\n\n%s\n\n"+
		"Moves back this hook counts: %d. Counts by move: %s.%s",
		p.Hook, issue, p.From, p.To, p.Prompt, p.Count, counts, pull)
}

// Undelivered is the paragraph of the message on the issue that names this prompt, which ended
// undelivered for why (UndeliveredHookPrompts): written in the form of the message the hook's
// firing posts (workflow's Engine.fireHook: "Legion hook <name> fired at <n> moves back: <from> to
// <to>."), so the two read as a pair, then why it was not delivered and the words it carried, so a
// person or the issue's architect can give them to the role another way.
func (p HookPrompt) Undelivered(why string) string {
	return fmt.Sprintf("Legion hook %s fired at %d moves back: %s to %s. Its prompt for that round was not delivered, because %s. The prompt told the %s: %q",
		p.Hook, p.Count, p.From, p.To, why, p.Role, p.Prompt)
}

// Message is the message on issue that names these prompts: the data it is found and added to by
// (Store.NameUndeliveredHookPrompt), and the body rendered from it, which is an opening, each
// prompt's paragraph (HookPrompt.Undelivered) in the order they ended, and a closing, a blank line
// between each. The body is rendered at each write, so the row posts as any message posts, and a
// row whose data a rollback stripped posts the body it holds.
func (p UndeliveredHookPrompts) Message(issue string) MessagePost {
	opening := fmt.Sprintf("Legion hook prompts to the %s of %s were not delivered. This message names every prompt to the %s that ended undelivered in the hour after the first of them did.",
		p.Role, issue, p.Role)
	closing := fmt.Sprintf("No session of the %s received these words, and the daemon will not send them again.", p.Role)
	body := opening + "\n\n" + strings.Join(p.Paragraphs, "\n\n") + "\n\n" + closing
	return MessagePost{Body: body, HookPrompts: &p}
}

// UpdateAsk is an update round's ask to one role of the issue, on that role's own Envoy topic:
// the daemon opened Round over Pod and will replace that pod, and Text is the whole ask, as the
// sweep built it with supervise.UpdateTask from the round's recorded reasons and its recorded
// opening. Role is the recipient: a phase worker or the issue's architect, since every role whose
// process runs in the pod loses that process at the replacement. Pod is the pod the round was
// opened over: the sweep asks only a round whose claims record one.
//
// The row carries the finished text rather than the facts to build it from, for two reasons.
// record does not import supervise, which owns the words. And the round's terms are fixed when
// it opens, so a text built from what a later tick read would name drift the round was not
// opened for.
//
// The ask is best effort: the round ends at its bound whether or not the role reads it. So a
// row whose role no live session holds finishes undelivered, and a row whose round the claim no
// longer records, or whose claim the daemon suspended after the row was queued, or whose push is
// no longer the role's push, finishes without a publish (the daemon's updateAsk). The daemon marks
// a claim asked only once its row's publish reached a session, so an ask that finished undelivered
// is lost, not given, and the daemon's sweep writes the claim a new row of this kind at a later
// tick.
//
// Branch, OwnFix and FixReads are the push the ask told the role to make, copied from it so a test
// reads them, and so the daemon's updateAsk publishes the ask only while the role's push is still
// this one: Branch the branch beside a running fix the role pushes to, OwnFix that the branch is
// the fix's own, and FixReads that the fix still reads its job, so the implementer pushes nothing.
// An ask of an issue with no fix names none of them, and its row is the release before's; the way
// back of 20261210194455_fix_beside_steps takes them off each queued ask, since that release
// decodes strictly.
type UpdateAsk struct {
	Role claim.Role `json:"role"`
	// Claim identifies the claim this round asked. An empty value names the role's own claim.
	Claim    claim.Token `json:"claim,omitempty"`
	Round    string      `json:"round"`
	Pod      string      `json:"pod,omitempty"`
	Text     string      `json:"text"`
	Branch   string      `json:"branch,omitempty"`
	OwnFix   bool        `json:"ownFix,omitempty"`
	FixReads bool        `json:"fixReads,omitempty"`
}

func (UpdateAsk) OutboxKind() OutboxKind { return OutboxKindUpdateAsk }

// Message is what the runner publishes for issue: the text the sweep built, unchanged. Nothing is
// put in front of it, since the text names the round and the topic it goes to is the claim's the
// round asked (Claim, else Role's own claim on issue).
func (p UpdateAsk) Message(string) string { return p.Text }
