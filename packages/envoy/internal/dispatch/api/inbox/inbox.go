package inbox

import (
	"context"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"net/http"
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
		if _, limited := core.RestrictedPersonViewer(ctx); limited {
			if !strings.Contains(value, "@") {
				return nil, false, core.Errorf(apicode.AssigneeNotAllowed, "%q is no person's email", value)
			}
			return new(model.CanonicalLogin(value)), false, nil
		}
		login, err := core.AllowedLogin(ctx, s.Deps.Store.Pool, value)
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

func InboxAskOf(ctx context.Context, read asks.Shown) InboxAsk {
	var ask InboxAsk
	ask.Ask, ask.LastReply = read.Wire(), read.LastReply
	if read.SnoozedUntil != nil {
		ask.SnoozedUntil = new(apiform.Timestamp(*read.SnoozedUntil))
	}
	if issue := read.Issue; issue != nil {
		ask.Issue = &displaymodel.InboxIssue{Key: issue.Key, Title: issue.Title, Status: issue.Status, Assignee: issue.Assignee}
		ask.Priority, ask.ResolvedPriority, ask.PriorityFrom = issue.Priority, issue.ResolvedPriority, core.ShownIssueKey(ctx, issue.PriorityFrom)
	}
	if read.Document != nil {
		ask.Document = new(displaymodel.InboxDocument(*read.Document))
	}
	return ask
}

func (s *Server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	assignee, unassigned, err := Of(s.Server).InboxAssigneeFilter(r.Context(), r.URL.Query().Get("assignee"), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := Of(s.Server).RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	asks, err := s.readInboxAsks(ctx, caller, credential, project, assignee, unassigned, texttrees.Wanted(r), reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	if _, atCut := asof.CutFrom(ctx); atCut {
		at := asof.ElementsOf("")
		for index := range asks {
			LeaveOutInboxEntryAtTheCut(ctx, asks[index].ApprovalGate, at(index))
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
	routing.WriteJSON(w, http.StatusOK, asks)
}

func (s *Server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project string, assignee *string, unassigned, trees bool, reader *texttrees.Reader) ([]InboxAsk, error) {
	at := asof.ElementsOf("")
	var gates map[string][]displaymodel.ApprovalGateLine
	uses, waiting := conversationkit.Of(s.Server).AskUses(), asks.Waiting(credential, project, assignee, unassigned)
	shown, err := uses.Snapshot(ctx, func(tx pgx.Tx, withoutRoutes bool) (asking.Shown, error) {
		gates = nil
		return uses.Show(ctx, tx, asks.Reader{Who: caller, Snoozes: caller.ID}, waiting, asking.Showing{
			Threads: true, AskAt: at, ThreadAt: func(index int) string { return at(index) + "/thread" }, Trees: trees, WithoutRoutes: withoutRoutes,
			Beside: func(b *pgx.Batch, answer *asks.Answer) {
				var issueKeys []string
				for _, ask := range answer.Asks {
					if ask.Issue != nil {
						issueKeys = append(issueKeys, ask.Issue.Key)
					}
				}
				gates = documentkit.QueueApprovalGates(ctx, b, issueKeys)
			},
		})
	})
	if err != nil {
		return nil, err
	}
	if shown.Viewer != nil {
		if ctx, _, err = core.WithSnapshotViewer(ctx, *shown.Viewer); err != nil {
			return nil, err
		}
	}
	for _, gate := range gates {
		documentkit.RegisterApprovalGateTrees(reader, gate)
	}
	reads := make([]InboxAskRead, len(shown.Asks))
	for index, read := range shown.Asks {
		ask := InboxAskOf(ctx, read)
		if ask.Issue != nil {
			ask.ApprovalGate = gates[ask.Issue.Key]
		}
		reads[index] = InboxAskRead{Ask: ask, Thread: shown.Threads.Of(ask.ID)}
	}
	return ShapeInboxAsks(reads, func(reach *displaymodel.AskReach) { shown.Threads.GiveReach(ctx, reach) }, reader), nil
}
