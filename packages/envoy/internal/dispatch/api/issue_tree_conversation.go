package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) writeIssueConversation(w http.ResponseWriter, r *http.Request, tx pgx.Tx, key string, source *issuetree.StoreSource, query apiissues.TreeQuery) {
	answer, err := s.issueConversationPage(r, tx, key, source, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issueConversationPage(r *http.Request, tx pgx.Tx, key string, source *issuetree.StoreSource, query apiissues.TreeQuery) (displaymodel.IssueTreeRead, error) {
	ctx := r.Context()
	var after *displaymodel.IssueTreeEnd
	if c := query.Cursor; c != nil {
		if c.Issue != key || c.Branch != "" || c.Node == nil || c.Node.Kind == "" || c.Node.ID == "" {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
		}
		after = c.Node
	}
	page, err := source.Conversation(ctx, after, issuetree.ConversationLimit, query.Criteria, requestkit.ConversationProjection(ctx))
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	if !page.Found {
		return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the conversation cursor names no node of this issue any longer: read the first page again")
	}
	if after != nil && query.Cursor.Placement != page.Placement {
		return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "a requirement or check of this issue was made or moved since the cursor's page: read the first page again")
	}
	listsCriteria := query.Criteria && page.Criteria
	if after != nil && query.Cursor.Criteria != listsCriteria {
		return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the cursor's page was read with another include: read the first page again")
	}
	mayWrite, maySettle, err := s.mayWriteConversation(r, tx, key)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	if err := addFailedMentions(ctx, tx, page.Nodes); err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	for index := range page.Nodes {
		node := &page.Nodes[index]
		reader.TextIn(texttrees.ModeOfKind(node.Kind), &node.TextTree, node.Text)
		for _, field := range apiissues.IssueTreeProseFields(node.Kind) {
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
		if node.Resolution != nil {
			reader.Text(&node.Resolution.ReasonTree, node.Resolution.Reason)
		}
		for index := range node.SupersededAnswers {
			answer := &node.SupersededAnswers[index]
			texttrees.RegisterSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
			reader.TextOf(&answer.TextTree, answer.Text)
		}
	}
	reader.Resolve()
	answer := displaymodel.IssueTreeRead{
		Issue: key, View: requestkit.ConversationView, Nodes: []displaymodel.IssueTreeNode{},
		DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{},
		MayWrite: &mayWrite, MaySettle: &maySettle,
	}
	if query.Criteria {
		takes, err := s.mayWriteCriteria(ctx, tx, key, mayWrite)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		answer.MayWriteCriteria = &takes
	}
	continuation := func(node displaymodel.IssueTreeNode) *string {
		return (apiissues.TreeCursor{Issue: key, View: requestkit.ConversationView, Reader: query.Reader, Placement: page.Placement,
			Criteria: listsCriteria, Node: &displaymodel.IssueTreeEnd{Kind: node.Kind, ID: node.ID}}).Encode(nil)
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

func (s *server) mayWriteCriteria(ctx context.Context, tx pgx.Tx, key string, mayWrite bool) (bool, error) {
	if !mayWrite {
		return false, nil
	}
	if s.Deps.TestHooks.OpensCriterionWrites() {
		ctx = conversationnodes.OpenCriterionWrites(ctx)
	}
	return conversationnodes.IssueTakesCriteria(ctx, tx, key)
}

const newestFailedMentionsSQL = `
	select newest.* from (
		select distinct on (comment_id, target) ` + inboxsql.CommentDeliveryColumns + `
		from comment_deliveries
		where comment_id = any($1::uuid[])
		order by comment_id, target, attempt desc
	) newest
	where state = '` + model.DeliveryStateFailed + `'
	  and not exists (
		select 1 from comments answer
		where (answer.answers = newest.comment_id::uuid or answer.reply_to = newest.comment_id::uuid)
		  and answer.author->>'kind' = 'session'
		  and (answer.author->>'id' = newest.session_id or 'session:' || (answer.author->>'id') = newest.target)
	  )
	order by comment_id, target`

func addFailedMentions(ctx context.Context, tx pgx.Tx, nodes []displaymodel.IssueTreeNode) error {
	var comments []string
	for _, node := range nodes {
		if node.Kind == graphstore.KindComment && node.DeletedAt == nil {
			comments = append(comments, node.ID)
		}
	}
	if len(comments) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, newestFailedMentionsSQL, comments)
	if err != nil {
		return err
	}
	viewer, _ := core.ViewerFrom(ctx)
	failed := map[string][]model.CommentDelivery{}
	for rows.Next() {
		attempt, err := conversationkit.ScanCommentDelivery(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if access.ReadsDelivery(viewer, attempt.Target, core.Deref(attempt.SessionID)) {
			failed[attempt.CommentID] = append(failed[attempt.CommentID], attempt)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var timed []conversationkit.FailedAttempt
	for index := range nodes {
		node := &nodes[index]
		if attempts, held := failed[node.ID]; held && node.Kind == graphstore.KindComment {
			node.FailedDeliveries = attempts
			timed = conversationkit.AppendFailedCommentAttempts(timed, node.FailedDeliveries)
		}
	}
	return conversationkit.LoadCommentAttemptTimes(ctx, tx, timed)
}

func (s *server) mayWriteConversation(r *http.Request, tx pgx.Tx, key string) (bool, bool, error) {
	ctx := r.Context()
	_, open, err := core.IssueStatus(ctx, key, core.PooledOwnerRead(tx))
	if err != nil || !open {
		return false, false, err
	}
	caller, err := requestkit.Of(s.Server).CallerOf(r)
	if err != nil {
		return false, false, err
	}
	if caller, err = caller.WithViewer(ctx, tx); err != nil {
		return false, false, err
	}
	step := &core.RuleStep{
		Route:    routeMountedAt(s.V2Routes, http.MethodPost, "/api/v2/issues/{key}/node-operations"),
		Path:     core.StepPath{"key": key},
		SentPath: "/api/v2/issues/" + url.PathEscape(key) + "/node-operations",
	}
	admitted, err := s.layersAdmit(ctx, tx, r, caller, step, requestkit.ConversationSettle, routeLayerTable())
	if err != nil || !admitted {
		return false, false, err
	}
	return true, graphstore.MaySettleConversationNode(caller.Actor), nil
}
