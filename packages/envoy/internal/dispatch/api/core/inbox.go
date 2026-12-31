package core

import (
	"context"

	"strings"

	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

type InboxAsk struct {
	displaymodel.ShapedAsk
	Issue            *displaymodel.InboxIssue        `json:"issue,omitempty"`
	Document         *displaymodel.InboxDocument     `json:"document,omitempty"`
	Priority         *int                            `json:"priority"`
	ResolvedPriority *int                            `json:"resolved_priority"`
	PriorityFrom     *string                         `json:"priority_from"`
	LastReply        *model.AskLastReply             `json:"last_reply"`
	ApprovalGate     []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	SnoozedUntil     *string                         `json:"snoozed_until"`
	Thread           displaymodel.AskThread          `json:"thread"`
}

func (s *Server) InboxAssigneeFilter(ctx context.Context, raw string, caller model.Actor) (login *string, unassigned bool, err error) {
	switch value := strings.TrimSpace(raw); value {
	case "":
		return nil, false, nil
	case "unassigned":
		return nil, true, nil
	case "me":
		return new(model.CanonicalLogin(caller.ID)), false, nil
	default:
		login, err := AllowedLogin(ctx, s.Deps.Store.Pool, value)
		if err != nil {
			return nil, false, err
		}
		return &login, false, nil
	}
}

const InboxViewer = "(select arg from ask_visibility)"

type InboxAskRead struct {
	Ask    InboxAsk      `json:"-" dispatch:"private"`
	Thread asking.Thread `json:"-" dispatch:"private"`
}

func ShapeInboxAsks(reads []InboxAskRead, resolveRoute func(*displaymodel.AskReach), reader *texttrees.Reader) []InboxAsk {
	asks := make([]InboxAsk, len(reads))
	for index := range reads {
		asks[index] = reads[index].Ask
		asks[index].Thread = askroutes.ShapedThread(reads[index].Thread, reader)
		resolveRoute(&asks[index].Thread.AskReach)
	}
	for index := range asks {
		reader.ShapeAsk(&asks[index].ShapedAsk)
	}
	return asks
}

func InboxAskOf(read asks.Shown) InboxAsk {
	var ask InboxAsk
	ask.Ask, ask.LastReply = read.Wire(), read.LastReply
	if read.SnoozedUntil != nil {
		ask.SnoozedUntil = new(apiform.Timestamp(*read.SnoozedUntil))
	}
	if issue := read.Issue; issue != nil {
		ask.Issue = &displaymodel.InboxIssue{Key: issue.Key, Title: issue.Title, Status: issue.Status, Assignee: issue.Assignee}
		ask.Priority, ask.ResolvedPriority, ask.PriorityFrom = issue.Priority, issue.ResolvedPriority, issue.PriorityFrom
	}
	if read.Document != nil {
		ask.Document = new(displaymodel.InboxDocument(*read.Document))
	}
	return ask
}
