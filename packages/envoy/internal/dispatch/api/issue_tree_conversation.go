package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const conversationView = "conversation"

func (s *server) writeIssueConversation(w http.ResponseWriter, r *http.Request, tx pgx.Tx, who model.Actor, key string, source *issuetree.StoreSource, query treeQuery) {
	answer, err := s.issueConversationPage(r, tx, who, key, source, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issueConversationPage(r *http.Request, tx pgx.Tx, who model.Actor, key string, source *issuetree.StoreSource, query treeQuery) (displaymodel.IssueTreeRead, error) {
	ctx := r.Context()
	var after *displaymodel.IssueTreeEnd
	if c := query.cursor; c != nil {
		if c.Issue != key || c.Branch != "" || c.Node == nil || c.Node.Kind == "" || c.Node.ID == "" {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
		}
		after = c.Node
	}
	page, err := source.Conversation(ctx, after, issuetree.ConversationLimit, conversationProjection(ctx))
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	if !page.Found {
		return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the conversation cursor names no node of this issue any longer: read the first page again")
	}
	if after != nil && query.cursor.Placement != page.Placement {
		return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "a requirement or check of this issue was made or moved since the cursor's page: read the first page again")
	}
	mayWrite, maySettle, err := s.mayWriteConversation(r, tx, who, key)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	for index := range page.Nodes {
		node := &page.Nodes[index]
		reader.TextIn(texttrees.ModeOfKind(node.Kind), &node.TextTree, node.Text)
		for _, field := range issueTreeProseFields(node.Kind) {
			reader.Into(pmdoc.DisplayLatest, func(tree json.RawMessage) {
				if node.AttributeTrees == nil {
					node.AttributeTrees = make(map[string]displaymodel.DisplayTree)
				}
				node.AttributeTrees[field] = displaymodel.DisplayTree(tree)
			}, node.Attributes[field])
		}
		if node.Answer != nil {
			texttrees.RegisterSelectedLabels(reader, node.Answer.Selected, &node.Answer.SelectedTrees)
			reader.TextOf(&node.Answer.TextTree, node.Answer.Text)
		}
	}
	reader.Resolve()
	answer := displaymodel.IssueTreeRead{
		Issue: key, View: conversationView, Nodes: []displaymodel.IssueTreeNode{},
		DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{},
		AgentThreads: &page.AgentThreads, MayWrite: &mayWrite, MaySettle: &maySettle,
	}
	continuation := func(node displaymodel.IssueTreeNode) *string {
		return (treeCursor{Issue: key, View: conversationView, Reader: query.reader, Placement: page.Placement,
			Node: &displaymodel.IssueTreeEnd{Kind: node.Kind, ID: node.ID}}).encode(nil)
	}
	frame, err := json.Marshal(answer)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	used := len(frame) + 64
	for index, node := range page.Nodes {
		encoded, err := json.Marshal(node)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		if index > 0 && used+len(encoded)+len(*continuation(node))+1 > issuetree.ConversationBytes {
			break
		}
		used += len(encoded) + 1
		answer.Nodes = append(answer.Nodes, node)
	}
	if remaining := page.Listed - len(answer.Nodes); remaining > 0 {
		answer.Remaining = &remaining
		answer.Cursor = continuation(answer.Nodes[len(answer.Nodes)-1])
	}
	return answer, nil
}

func conversationProjection(ctx context.Context) issuetree.ConversationProjection {
	if !core.ViewerHidesRows(ctx) {
		return func(_ model.Actor, text string) string { return text }
	}
	sees := core.ProjectSeen(ctx)
	return func(author model.Actor, text string) string {
		if contracts.IsDispatchStatusCommentActor(author.Kind, author.ID) {
			text, _ = contracts.RedactDispatchStatusComment(text, sees)
		}
		return text
	}
}

func conversationWriteRoute() core.ApiRoute {
	return core.ApiRoute{RouteRow: core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tree", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
	}}
}

func (s *server) mayWriteConversation(r *http.Request, tx pgx.Tx, who model.Actor, key string) (bool, bool, error) {
	_, open, err := core.IssueStatus(r.Context(), key, core.PooledOwnerRead(tx))
	if err != nil || !open {
		return false, false, err
	}
	admitted, err := s.conversationWriteAdmitted(r, tx)
	if err != nil || !admitted {
		return false, false, err
	}
	return true, who.Credential.Holds(model.ScopeApprove), nil
}

func (s *server) conversationWriteAdmitted(r *http.Request, q core.Queryer) (bool, error) {
	route := conversationWriteRoute()
	caller, err := s.callerOf(r)
	if err != nil {
		return false, err
	}
	refusal := core.LimitedCallerRefusal(caller.Actor, core.LimitedTokenFactsOf(&route), s.LimitedTokenMessages(), route.Method, r)
	if refusal == nil {
		refusal = core.SignInRefusal(caller.Actor, caller.Broker)
	}
	if refusal == nil {
		refusal = s.projectScopeRefusal(r.Context(), q, caller.Project, caller.Credential, func(context.Context) (model.Viewer, error) {
			return s.RequestViewer(core.RequestWithViewer(r, caller.Actor).Context())
		}, &route, r)
	}
	var refused *apicode.Refused
	if errors.As(refusal, &refused) {
		return false, nil
	}
	return refusal == nil, refusal
}
