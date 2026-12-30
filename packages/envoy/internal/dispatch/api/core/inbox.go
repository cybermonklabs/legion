package core

import (
	"context"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type inboxIssue struct {
	Key      string  `json:"key"`
	Title    string  `json:"title"`
	Status   *string `json:"status,omitempty" closedset:"issue_status"`
	Assignee *string `json:"assignee"`
}

type inboxDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

type AskThread struct {
	Replies   []ShapedComment                  `json:"replies"`
	Edits     []AskEditRead                    `json:"edits"`
	Answers   []displaymodel.AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower              `json:"followers"`
	AskReach  `dispatch:"private"`
}

type AskReach struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	model.IssueRouteReach
}

type InboxAsk struct {
	ShapedAsk        `dispatch:"private"`
	Issue            *inboxIssue                     `json:"issue,omitempty"`
	Document         *inboxDocument                  `json:"document,omitempty"`
	Priority         *int                            `json:"priority"`
	ResolvedPriority *int                            `json:"resolved_priority"`
	PriorityFrom     *string                         `json:"priority_from"`
	LastReply        *model.AskLastReply             `json:"last_reply"`
	ApprovalGate     []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	SnoozedUntil     *string                         `json:"snoozed_until"`
	Thread           AskThread                       `json:"thread"`
}

func (s *Server) InboxAssigneeFilter(ctx context.Context, raw string, caller model.Actor) (mode, login string, err error) {
	switch value := strings.TrimSpace(raw); value {
	case "":
		return "", "", nil
	case "unassigned":
		return "unassigned", "", nil
	case "me":
		return "login", model.CanonicalLogin(caller.ID), nil
	default:
		login, err := AllowedLogin(ctx, s.Deps.Store.Pool, value)
		if err != nil {
			return "", "", err
		}
		return "login", login, nil
	}
}

const InboxViewer = "(select arg from ask_visibility)"

type InboxAskRead struct {
	Ask    InboxAsk       `json:"-" dispatch:"private"`
	Thread AskThreadParts `json:"-" dispatch:"private"`
}

func ShapeInboxAsks(reads []InboxAskRead, resolveRoute func(*AskReach), reader *DisplayTreeReader) []InboxAsk {
	asks := make([]InboxAsk, len(reads))
	for index := range reads {
		asks[index] = reads[index].Ask
		asks[index].Thread = shapeAskThread(reads[index].Thread, reader)
		resolveRoute(&asks[index].Thread.AskReach)
	}
	for index := range asks {
		asks[index].Shape(reader)
	}
	return asks
}

func ScanInboxAsk(scanned pgx.Row, extra ...any) (InboxAsk, error) {
	var ask InboxAsk
	var issueKey, issueTitle, issueStatus, issueAssignee, documentProject, documentSlug, documentName *string
	var snoozedUntil *time.Time
	row, reply, err := ScanAskRead(scanned, append([]any{&issueKey, &issueTitle, &issueStatus, &issueAssignee, &ask.Priority,
		&ask.ResolvedPriority, &ask.PriorityFrom, &documentProject, &documentSlug, &documentName, &snoozedUntil}, extra...)...)
	if err != nil {
		return InboxAsk{}, err
	}
	ask.Ask = row
	ask.LastReply = reply
	if snoozedUntil != nil {
		stamp := TimestampValue(*snoozedUntil)
		ask.SnoozedUntil = &stamp
	}
	if issueKey != nil {
		ask.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Status: issueStatus, Assignee: issueAssignee}
	}
	if documentProject != nil {
		ask.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
	}
	return ask, nil
}
