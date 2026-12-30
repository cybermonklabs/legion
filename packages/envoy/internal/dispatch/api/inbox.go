package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	assignee, unassigned, err := s.InboxAssigneeFilter(r.Context(), r.URL.Query().Get("assignee"), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	trees := texttrees.Wanted(r)
	asks, _, err := texttrees.PrepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) ([]displaymodel.InboxAsk, error) {
		reader := s.ReadDisplayTrees(ctx, trees)
		asks, err := s.readInboxAsks(ctx, caller, credential, project, assignee, unassigned, trees, reader)
		if err != nil {
			return nil, err
		}
		reader.Resolve()
		return asks, nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(ctx); atCut {
		at := asof.ElementsOf("")
		for index := range asks {
			core.LeaveOutInboxEntryAtTheCut(ctx, asks[index].ApprovalGate, at(index))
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
	core.WriteJSON(w, http.StatusOK, asks)
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project string, assignee *string, unassigned, trees bool, reader *texttrees.Reader) ([]core.InboxAsk, error) {
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	at := asof.ElementsOf("")
	var gates map[string][]displaymodel.ApprovalGateLine
	shown, err := s.AskUses().Show(ctx, tx, asks.Reader{Who: caller, Snoozes: caller.ID}, asks.Waiting(credential, project, assignee, unassigned), asking.Showing{
		Threads: true, AskAt: at, ThreadAt: func(index int) string { return at(index) + "/thread" }, Trees: trees,
		Beside: func(b *pgx.Batch, answer *asks.Answer) {
			var issueKeys []string
			for _, ask := range answer.Asks {
				if ask.Issue != nil {
					issueKeys = append(issueKeys, ask.Issue.Key)
				}
			}
			gates = core.QueueApprovalGates(ctx, b, issueKeys)
		},
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil && !shown.Threads.EndedTransaction() {
		return nil, err
	}
	for _, gate := range gates {
		core.RegisterApprovalGateTrees(reader, gate)
	}
	reads := make([]core.InboxAskRead, len(shown.Asks))
	for index, read := range shown.Asks {
		ask := inboxAskOf(read)
		if ask.Issue != nil {
			ask.ApprovalGate = gates[ask.Issue.Key]
		}
		reads[index] = core.InboxAskRead{Ask: ask, Thread: shown.Threads.Of(ask.ID)}
	}
	return core.ShapeInboxAsks(reads, func(reach *displaymodel.AskReach) { shown.Threads.GiveReach(ctx, reach) }, reader), nil
}

func inboxAskOf(read asks.Shown) core.InboxAsk {
	var ask core.InboxAsk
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
