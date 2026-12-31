package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	Revision     int               `json:"revision"`
	Approval     *inboxApprovalKey `json:"approval,omitempty"`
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

func approvalDocumentSlugsSQL(approval, project, document string) string {
	return asks.ApprovalDocumentSlugsSQL(approval, project, document)
}

type askProjectScope struct {
	Project               []string `query:"project"`
	ExcludeProject        []string `query:"exclude_project"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
}

func projectScopeValues(values []string) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		if key := strings.TrimSpace(value); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

func askProjectScopePredicate(project, included, excluded string) string {
	return `(cardinality(` + included + `::text[]) = 0 or ` + project + ` = any(` + included + `))
		and not (coalesce(` + project + `, '') = any(` + excluded + `::text[]))`
}

func inboxAskKind(kind string) (string, error) {
	switch kind {
	case "", "approval":
		return kind, nil
	case "ask":
		return "question", nil
	default:
		return "", core.Errorf(apicode.InvalidQuery, "kind must be approval or ask")
	}
}

type inboxFilters struct {
	askProjectScope
	assignee           *string
	unassigned         bool
	kind, waitingOn    string
	keys, confirmEmpty bool
}

func (filters inboxFilters) narrowed() bool {
	return len(filters.Project) > 1 || len(filters.ExcludeProject) > 0 ||
		filters.ExcludeQuestionPrefix != "" || filters.kind != "" || filters.waitingOn != ""
}

func (s *server) inboxFilters(r *http.Request, query url.Values, caller model.Actor) (inboxFilters, error) {
	filters := inboxFilters{askProjectScope: askProjectScope{
		Project: projectScopeValues(query["project"]), ExcludeProject: projectScopeValues(query["exclude_project"]),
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
	filters.kind, err = inboxAskKind(query.Get("kind"))
	if err != nil {
		return filters, err
	}
	filters.assignee, filters.unassigned, err = s.InboxAssigneeFilter(r.Context(), query.Get("assignee"), caller)
	return filters, err
}

func (filters inboxFilters) waiting() asks.WaitingFilter {
	return asks.WaitingFilter{
		Projects: filters.Project, ExcludeProjects: filters.ExcludeProject,
		Assignee: filters.assignee, Unassigned: filters.unassigned,
		Kind: filters.kind, Turn: filters.waitingOn, ExcludeQuestionPrefix: filters.ExcludeQuestionPrefix,
	}
}

func (s *server) listInbox(w http.ResponseWriter, r *http.Request) {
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
	if filters.keys {
		keys, err := s.readInboxKeys(ctx, credential, filters.waiting())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		writeInboxResult(w, keys, filters.confirmEmpty)
		return
	}
	trees := texttrees.Wanted(r)
	reader := s.ReadDisplayTrees(ctx, trees)
	asks, err := s.readInboxAsks(ctx, caller, credential, filters, trees, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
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
	writeInboxResult(w, asks, filters.confirmEmpty)
}

func writeInboxResult[T any](w http.ResponseWriter, asks []T, confirmEmpty bool) {
	if confirmEmpty && len(asks) == 0 {
		core.WriteJSON(w, http.StatusOK, inboxEmpty{Status: "none_waiting"})
		return
	}
	core.WriteJSON(w, http.StatusOK, asks)
}

func (s *server) readInboxKeys(ctx context.Context, credential []byte, waiting asks.WaitingFilter) ([]inboxAskKey, error) {
	keys, err := s.AskReads().ReadWaitingKeys(ctx, credential, waiting)
	if err != nil {
		return nil, err
	}
	result := make([]inboxAskKey, len(keys))
	for index, key := range keys {
		ask := inboxAskKey{
			ID: key.ID, IssueKey: key.IssueKey, ArtifactID: key.ArtifactID, ArtifactSlug: key.ArtifactSlug,
			Project: key.Project, Kind: key.Kind, CreatedAt: key.CreatedAt.UTC(), Revision: key.Revision,
		}
		if key.EditedAt != nil {
			ask.EditedAt = new(apiform.Timestamp(*key.EditedAt))
		}
		if key.Approval != nil {
			if err := json.Unmarshal(key.Approval, &ask.Approval); err != nil {
				return nil, err
			}
		}
		result[index] = ask
	}
	return result, nil
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, filters inboxFilters, trees bool, reader *texttrees.Reader) ([]core.InboxAsk, error) {
	at := asof.ElementsOf("")
	var gates map[string][]displaymodel.ApprovalGateLine
	uses, waiting := s.AskUses(), asks.WaitingFiltered(credential, filters.waiting())
	shown, err := uses.Snapshot(ctx, func(tx pgx.Tx, withoutRoutes bool) (asking.Shown, error) {
		gates = nil
		show := asking.Showing{
			Threads: true, AskAt: at, ThreadAt: func(index int) string { return at(index) + "/thread" }, Trees: trees, WithoutRoutes: withoutRoutes,
		}
		if !filters.narrowed() {
			show.Beside = func(b *pgx.Batch, answer *asks.Answer) {
				var issueKeys []string
				for _, ask := range answer.Asks {
					if ask.Issue != nil {
						issueKeys = append(issueKeys, ask.Issue.Key)
					}
				}
				gates = core.QueueApprovalGates(ctx, b, issueKeys)
			}
		}
		return uses.Show(ctx, tx, asks.Reader{Who: caller, Snoozes: caller.ID}, waiting, show)
	})
	if err != nil {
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
