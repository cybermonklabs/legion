package record

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type RoleMessage struct {
	Role     string            `json:"role"`
	Body     string            `json:"body"`
	Conflict *ConflictDelivery `json:"conflict,omitempty"`
}

func (RoleMessage) OutboxKind() OutboxKind { return OutboxKindRoleMessage }

type ConflictDelivery struct {
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Repo       string      `json:"repo"`
	Number     int         `json:"number"`
	Head       string      `json:"head"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

type PhaseEnded struct {
	Role         claim.Role           `json:"role"`
	Claim        claim.Token          `json:"claim,omitempty"`
	From         phase.Phase          `json:"from"`
	To           phase.Phase          `json:"to"`
	Reason       string               `json:"reason"`
	MergeForward *DroppedMergeForward `json:"mergeForward,omitempty"`
}

type DroppedMergeForward struct {
	Head string     `json:"head"`
	Base string     `json:"base"`
	Role claim.Role `json:"role"`
}

const childrenFinished = "The daemon gives the issue its next task once its children are finished."

func (d DroppedMergeForward) RoleMessageBody(issue string) string {
	return fmt.Sprintf("%s: the issue moved into %s, where it waits on its open Dispatch children. %s %s",
		issue, phase.AwaitingChildren, d.told(issue), childrenFinished)
}

func (d DroppedMergeForward) told(issue string) string {
	return fmt.Sprintf("The daemon dropped the merge forward of %[2]s onto head %[3]s that it asked of you for %[1]s:"+
		" if you have begun that merge, finish it, push it and do nothing more; if you have not begun it, begin none."+
		" The daemon does not ask for that merge forward again: in a later task of the issue, merge %[2]s forward only once GitHub reads its pull request CONFLICTING.",
		issue, d.Base, d.Head)
}

func (PhaseEnded) OutboxKind() OutboxKind { return OutboxKindPhaseEnded }

func (p PhaseEnded) Message(issue string) string {
	work := fmt.Sprintf("Stop work on %s. Push deliverable work to your task's branch only if your role permits it. Save the rest of your own work on a new recovery branch.", p.From)
	if dropped := p.MergeForward; dropped != nil {
		if p.Role == dropped.Role {
			work = fmt.Sprintf("Commit and push what you have to your task's branch, and do no more work on %s. %s", p.From, dropped.told(issue))
		} else {
			work = fmt.Sprintf("Do not write to the shared working copy or push the assigned branch while the %s may be merging. "+
				"You can save your own existing work in a separate recovery copy. Put what you found on the Dispatch issue, and do no more work on %s.", dropped.Role, p.From)
		}
	}
	return fmt.Sprintf("%s: the daemon ended your %s phase, and the issue is in %s now: it waits on its open Dispatch children, and no task of yours follows."+
		" A completion of %s is refused (HANDOFF_NOT_CURRENT_PHASE)."+
		" %s %s"+
		" Nothing of yours is stopped: your turn, your jobs, your process and your session run on."+
		" Reason: %s.",
		issue, p.From, p.To, p.From, work, childrenFinished, p.Reason)
}

type HookPrompt struct {
	Hook        string         `json:"hook"`
	Role        claim.Role     `json:"role"`
	From        phase.Phase    `json:"from"`
	To          phase.Phase    `json:"to"`
	Count       int            `json:"count"`
	Counts      map[string]int `json:"counts"`
	PullRequest string         `json:"pullRequest,omitempty"`
	Prompt      string         `json:"prompt"`
	Claim       claim.Token    `json:"claim,omitempty"`
}

func (HookPrompt) OutboxKind() OutboxKind { return OutboxKindHookPrompt }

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

func (p HookPrompt) Undelivered(why string) string {
	return fmt.Sprintf("Legion hook %s fired at %d moves back: %s to %s. Its prompt for that round was not delivered, because %s. The prompt told the %s: %q",
		p.Hook, p.Count, p.From, p.To, why, p.Role, p.Prompt)
}

func (p UndeliveredHookPrompts) Message(issue string) MessagePost {
	opening := fmt.Sprintf("Legion hook prompts to the %s of %s were not delivered. This message names every prompt to the %s that ended undelivered in the hour after the first of them did.",
		p.Role, issue, p.Role)
	closing := fmt.Sprintf("No session of the %s received these words, and the daemon will not send them again.", p.Role)
	body := opening + "\n\n" + strings.Join(p.Paragraphs, "\n\n") + "\n\n" + closing
	return MessagePost{Body: body, HookPrompts: &p}
}

type UpdateAsk struct {
	Role  claim.Role  `json:"role"`
	Claim claim.Token `json:"claim,omitempty"`
	Round string      `json:"round"`
	Pod   string      `json:"pod,omitempty"`
	Text  string      `json:"text"`
}

func (UpdateAsk) OutboxKind() OutboxKind { return OutboxKindUpdateAsk }

func (p UpdateAsk) ClaimOf(project, issue string) (claim.Token, error) {
	return rowClaimOf(project, issue, p.Role, p.Claim)
}

func (p UpdateAsk) Message(string) string { return p.Text }
