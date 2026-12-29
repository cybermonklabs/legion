package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type inboxAsk struct {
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

func (s *server) inboxAssigneeFilter(ctx context.Context, raw string, caller model.Actor) (login *string, unassigned bool, err error) {
	switch value := strings.TrimSpace(raw); value {
	case "":
		return nil, false, nil
	case "unassigned":
		return nil, true, nil
	case "me":
		return new(model.CanonicalLogin(caller.ID)), false, nil
	default:
		login, err := s.allowedLogin(ctx, value)
		if err != nil {
			return nil, false, err
		}
		return &login, false, nil
	}
}

const inboxViewer = "(select arg from ask_visibility)"

func (s *server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	assignee, unassigned, err := s.inboxAssigneeFilter(r.Context(), r.URL.Query().Get("assignee"), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	reader := s.readDisplayTrees(ctx, texttrees.Wanted(r))
	asks, err := s.readInboxAsks(ctx, caller, credential, project, assignee, unassigned, texttrees.Wanted(r), reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	if _, atCut := asof.CutFrom(ctx); atCut {
		at := asof.ElementsOf("")
		for index := range asks {
			leaveOutInboxEntryAtTheCut(ctx, asks[index].ApprovalGate, at(index))
		}
	}
	gated := 0
	for index := range asks {
		if len(asks[index].ApprovalGate) > 0 {
			gated++
		}
	}
	accesslog.NoteInboxGated(ctx, gated)
	accesslog.NoteInboxQuoted(ctx, 0)
	WriteJSON(w, http.StatusOK, asks)
}

type inboxAskRead struct {
	ask    inboxAsk
	thread asking.Thread
}

func shapeInboxAsks(reads []inboxAskRead, resolveRoute func(*displaymodel.AskReach), reader *texttrees.Reader) []inboxAsk {
	asks := make([]inboxAsk, len(reads))
	for index := range reads {
		asks[index] = reads[index].ask
		asks[index].Thread = askroutes.ShapedThread(reads[index].thread, reader)
		resolveRoute(&asks[index].Thread.AskReach)
	}
	for index := range asks {
		reader.ShapeAsk(&asks[index].ShapedAsk)
	}
	return asks
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project string, assignee *string, unassigned, trees bool, reader *texttrees.Reader) ([]inboxAsk, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	at := asof.ElementsOf("")
	var gates map[string][]displaymodel.ApprovalGateLine
	shown, err := s.askUses().Show(ctx, tx, asks.Reader{Who: caller, Snoozes: caller.ID}, asks.Waiting(credential, project, assignee, unassigned), asking.Showing{
		Threads: true, AskAt: at, ThreadAt: func(index int) string { return at(index) + "/thread" }, Trees: trees,
		Beside: func(b *pgx.Batch, answer *asks.Answer) {
			var issueKeys []string
			for _, ask := range answer.Asks {
				if ask.Issue != nil {
					issueKeys = append(issueKeys, ask.Issue.Key)
				}
			}
			gates = queueApprovalGates(ctx, b, issueKeys)
		},
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil && !shown.Threads.EndedTransaction() {
		return nil, err
	}
	for _, gate := range gates {
		registerApprovalGateTrees(reader, gate)
	}
	reads := make([]inboxAskRead, len(shown.Asks))
	for index, read := range shown.Asks {
		ask := inboxAskOf(read)
		if ask.Issue != nil {
			ask.ApprovalGate = gates[ask.Issue.Key]
		}
		reads[index] = inboxAskRead{ask: ask, thread: shown.Threads.Of(ask.ID)}
	}
	return shapeInboxAsks(reads, func(reach *displaymodel.AskReach) { shown.Threads.GiveReach(ctx, reach) }, reader), nil
}

func inboxAskOf(read asks.Shown) inboxAsk {
	var ask inboxAsk
	ask.Ask, ask.LastReply = read.Ask, read.LastReply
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
