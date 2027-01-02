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

type TaskCheckFailure struct {
	Repository string `json:"repository"`
	Pull       int    `json:"pull"`
	Head       string `json:"head"`
	Check      string `json:"check,omitempty"`
	Task       string `json:"task,omitempty"`
	Attempt    string `json:"attempt,omitempty"`
	// EarlierKey is the key of the row's send to a recipient that the row left before it chose
	// its next one (ClearFirstTaskNoticePublish). The next send takes it where the listener serves
	// the role, so a copy the listener hands on from the earlier recipient and the send are one.
	EarlierKey string `json:"earlier_key,omitempty"`
}

type ConflictDelivery struct {
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Repo       string      `json:"repo"`
	Number     int         `json:"number"`
	Head       string      `json:"head"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

type PhaseEnded struct {
	Role   claim.Role  `json:"role"`
	Claim  claim.Token `json:"claim,omitempty"`
	From   phase.Phase `json:"from"`
	To     phase.Phase `json:"to"`
	Reason string      `json:"reason"`
}

func (PhaseEnded) OutboxKind() OutboxKind { return OutboxKindPhaseEnded }

func (p PhaseEnded) Message(issue string) string {
	return fmt.Sprintf("%s: the daemon ended your %s phase, and the issue is in %s now: it waits on its open Dispatch children, and no task of yours follows."+
		" A completion of %s is refused."+
		" Stop work on %s. Push deliverable work to your assigned branch if safe and permitted. "+
		"If you cannot safely push your own work there and want to keep it, save it on a new recovery branch."+
		" The daemon gives the issue its next task once its children are finished."+
		" Nothing of yours is stopped: your turn, your jobs, your process and your session run on."+
		" Reason: %s.",
		issue, p.From, p.To, p.From, p.From, p.Reason)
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

// Undelivered names, for the comment on the issue, a prompt that ended. unknown says that an attempt of it got no
// decision, so that its words can have reached a session.
func (p HookPrompt) Undelivered(why string, unknown bool) string {
	outcome := fmt.Sprintf("Its prompt for that round was not delivered, because %s. No session of the %s received its words.", why, p.Role)
	if unknown {
		outcome = fmt.Sprintf("Its prompt for that round ended, because %s. The daemon does not know whether its words reached a session of the %s, since an attempt to send them got no decision.", why, p.Role)
	}
	return fmt.Sprintf("Legion hook %s fired at %d moves back: %s to %s. %s The prompt told the %s: %q",
		p.Hook, p.Count, p.From, p.To, outcome, p.Role, p.Prompt)
}

func (p UndeliveredHookPrompts) Message(issue string) MessagePost {
	opening := fmt.Sprintf("Legion hook prompts to the %s of %s ended without word of a delivery. This comment names every prompt to the %s that ended this way in the hour after the first of them did.",
		p.Role, issue, p.Role)
	closing := "The daemon will not send these words again."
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
