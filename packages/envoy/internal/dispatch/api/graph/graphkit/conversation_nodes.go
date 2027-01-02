package graphkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var conversationNodeKinds = []string{graphstore.KindRequirement, graphstore.KindCheck}

// ConversationNodeAddress is the kind and the id that address names where it is the address of a
// requirement or a check of the conversation tree, `dispatch://<kind>/<uuid>`, which refs resolves
// no node of (DecodeNodeAddress). ok is false for every other address.
func ConversationNodeAddress(address string) (kind, id string, ok bool) {
	rest, addressed := strings.CutPrefix(address, "dispatch://")
	if !addressed {
		return "", "", false
	}
	kind, id, named := strings.Cut(rest, "/")
	if !named || !slices.Contains(conversationNodeKinds, kind) {
		return "", "", false
	}
	parsed, err := uuid.Parse(id)
	return kind, id, err == nil && parsed.String() == id
}

var conversationNodeQuery = `
	select n.state, n.visibility, coalesce(n.project_key, ''), issue.to_id
	from graph_nodes n
	left join lateral (
		` + refs.CurrentFarEndSQL(`n.kind`, `n.id`, graphstore.TupleOfIssue) + `
	) issue on issue.to_kind = '` + graphstore.KindIssue + `'
	where n.kind = $1 and n.id = $2 and ` + refs.VisibleRow("n", "$3") + ` and ` + access.ProjectClause(`n.project_key`, "$4")

// ConversationNode is the requirement or the check kind and id name, as who may see it: the node
// at any state, gone included, with its issue (its current of_issue) and the address a lens on it
// names it by. found is false where no such node stands or who may not see it.
func ConversationNode(ctx context.Context, q store.Queryer, who model.Actor, kind, id string) (model.GraphNode, bool, error) {
	viewer, err := refs.ViewerArg(who)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	node := model.GraphNode{Kind: kind, ID: id, Ref: refs.StoreRef(kind, id)}
	var issue *string
	err = q.QueryRow(ctx, conversationNodeQuery, kind, id, refs.VisibilityArg(who), viewer).
		Scan(&node.State, &node.Visibility, &node.Project, &issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.GraphNode{}, false, nil
	}
	if err != nil {
		return model.GraphNode{}, false, fmt.Errorf("read the %s %s: %w", kind, id, err)
	}
	node.IssueKey = issue
	return node, true, nil
}
