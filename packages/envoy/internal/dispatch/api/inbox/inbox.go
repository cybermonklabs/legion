package inbox

import (
	"context"
	"net/http"
	"net/url"

	"strings"
	"time"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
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
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type inboxAskKey struct {
	ID           string            `json:"id"`
	IssueKey     *string           `json:"issue_key"`
	ArtifactID   *string           `json:"artifact_id"`
	ArtifactSlug string            `json:"artifact_slug,omitempty"`
	Project      string            `json:"project"`
	Kind         string            `json:"kind" enum:"approval,question"`
	CreatedAt    time.Time         `json:"created_at"`
	EditedAt     *string           `json:"edited_at" format:"date-time"`
	AskedOfAt    *string           `json:"asked_of_at,omitempty" format:"date-time"`
	Revision     int               `json:"revision"`
	Approval     *inboxApprovalKey `json:"approval,omitempty"`
	asks.ApprovalRequestKey
}

type inboxEmpty struct {
	Status string `json:"status" enum:"none_waiting"`
}

type inboxApprovalKey struct {
	ArtifactID string                     `json:"artifact_id"`
	Version    int                        `json:"version"`
	Documents  []inboxApprovalDocumentKey `json:"documents"`
}

type inboxApprovalDocumentKey struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Slug       string `json:"slug,omitempty"`
}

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

type inboxFilters struct {
	apiaccess.AskProjectScope
	assignee           *string
	unassigned         bool
	kind, waitingOn    string
	keys, confirmEmpty bool
}

func (filters inboxFilters) narrowed() bool {
	return len(filters.Project) > 1 || len(filters.ExcludeProject) > 0 ||
		filters.ExcludeQuestionPrefix != "" || filters.kind != "" || filters.waitingOn != ""
}

func (s *Server) inboxFilters(r *http.Request, query url.Values, caller model.Actor) (inboxFilters, error) {
	filters := inboxFilters{AskProjectScope: apiaccess.AskProjectScope{
		Project: apiaccess.AskProjectKeys(query["project"]), ExcludeProject: apiaccess.AskProjectKeys(query["exclude_project"]),
		ExcludeQuestionPrefix: query.Get("exclude_question_prefix"),
	}, waitingOn: query.Get("waiting_on")}
	switch view := query.Get("view"); view {
	case "keys":
		filters.keys = true
	case "":
	default:
		return filters, core.Errorf(apicode.InvalidQuery, "view must be keys")
	}
	switch query.Get("confirm_empty") {
	case "true":
		filters.confirmEmpty = true
	case "", "false":
	default:
		return filters, core.Errorf(apicode.InvalidQuery, "confirm_empty must be true or false")
	}
	switch filters.waitingOn {
	case "", "human", "agent":
	default:
		return filters, core.Errorf(apicode.InvalidQuery, "waiting_on must be human or agent")
	}
	var err error
	filters.kind, err = apiaccess.AskFilterKind(query.Get("kind"))
	if err != nil {
		return filters, err
	}
	filters.assignee, filters.unassigned, err = s.InboxAssigneeFilter(r.Context(), query.Get("assignee"), caller)
	return filters, err
}

func (filters inboxFilters) waiting(credential []byte) asks.Case {
	var project string
	projects := filters.Project
	if len(projects) == 1 {
		project, projects = projects[0], projects[:0]
	}
	waiting := asks.Waiting(credential, project, filters.assignee, filters.unassigned)
	if filters.narrowed() {
		waiting = waiting.InWaitingScope(asks.WaitingScope{
			Projects: projects, ExcludeProjects: filters.ExcludeProject, Kind: filters.kind,
			Turn: filters.waitingOn, ExcludeQuestionPrefix: filters.ExcludeQuestionPrefix,
		})
	}
	return waiting
}

func (s *Server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	filters, err := s.inboxFilters(r, r.URL.Query(), caller)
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
	waiting := filters.waiting(credential)
	if filters.keys {
		keys, err := s.readInboxKeys(ctx, waiting)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		writeInboxResult(w, keys, filters.confirmEmpty)
		return
	}
	trees := texttrees.Wanted(r)
	reader := s.ReadDisplayTrees(ctx, trees)
	asks, err := s.readInboxAsks(ctx, caller, waiting, filters.narrowed(), trees, reader)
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
	writeInboxResult(w, asks, filters.confirmEmpty)
}

func writeInboxResult[T any](w http.ResponseWriter, asks []T, confirmEmpty bool) {
	if confirmEmpty && len(asks) == 0 {
		core.WriteJSON(w, http.StatusOK, inboxEmpty{Status: "none_waiting"})
		return
	}
	core.WriteJSON(w, http.StatusOK, asks)
}

func (s *Server) readInboxKeys(ctx context.Context, waiting asks.Case) ([]inboxAskKey, error) {
	statement, args := asks.WaitingKeysStatement(ctx, waiting)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (inboxAskKey, error) {
		var ask inboxAskKey
		var editedAt, askedOfAt, requestedAt *time.Time
		var requestSeq *int
		if err := row.Scan(&ask.ID, &ask.IssueKey, &ask.ArtifactID, &ask.ArtifactSlug, &ask.Project, &ask.Kind,
			&ask.CreatedAt, &editedAt, &askedOfAt, &ask.Revision, &ask.Approval, &requestedAt, &requestSeq); err != nil {
			return inboxAskKey{}, err
		}
		ask.CreatedAt = ask.CreatedAt.UTC()
		ask.EditedAt = apiform.TimestampPtr(editedAt)
		ask.AskedOfAt = apiform.TimestampPtr(askedOfAt)
		ask.ApprovalRequestKey = asks.ApprovalRequestOf(requestedAt, requestSeq)
		return ask, nil
	})
	if keys == nil && err == nil {
		keys = []inboxAskKey{}
	}
	return keys, err
}

func (s *Server) readInboxAsks(ctx context.Context, caller model.Actor, waiting asks.Case, narrowed, trees bool, reader *texttrees.Reader) ([]InboxAsk, error) {
	at := asof.ElementsOf("")
	var gates map[string][]displaymodel.ApprovalGateLine
	uses := conversationkit.Of(s.Server).AskUses()
	shown, err := uses.Snapshot(ctx, func(tx pgx.Tx, withoutRoutes bool) (asking.Shown, error) {
		gates = nil
		return uses.Show(ctx, tx, asks.Reader{Who: caller, Snoozes: caller.ID}, waiting, asking.Showing{
			Threads: true, AskAt: at, ThreadAt: func(index int) string { return at(index) + "/thread" }, Trees: trees, WithoutRoutes: withoutRoutes,
			Beside: func(b *pgx.Batch, answer *asks.Answer) {
				if narrowed {
					return
				}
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
