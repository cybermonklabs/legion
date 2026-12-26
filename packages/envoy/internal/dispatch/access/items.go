package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Each read route's own test of one item (api's sight): one row, true where the viewer whose
// VisibilityArgument is bound at $2 may read the item whose key or id is bound at $1, and no row
// where the store holds no such item.
var (
	SightIssue    = `select ` + IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`
	SightDocument = `select ` + DocumentClause("a", "$2") + ` from artifacts a where a.id = $1`
	SightAsk      = `select ` + ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + ` from asks a where a.id = $1`
	SightComment  = `select ` + ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + ` from comments c where c.id = $1`
	SightMessage  = `select ` + MessageClause("m", "$2") + ` from messages m where m.id = $1`
)

// Item names one item by the kind a search hit gives it (issue, document, ask, comment or message)
// and its key or id.
type Item struct{ Kind, ID string }

// SeesItems reports whether viewer may read every item, each by its read route's own test. An
// item of another kind, one the store no longer holds, or one whose id its table cannot read is
// not seen.
func SeesItems(ctx context.Context, q store.Queryer, viewer model.Viewer, items []Item) (bool, error) {
	argument := VisibilityArgument(viewer)
	for _, item := range items {
		var row pgx.Row
		switch item.Kind {
		case "issue":
			row = q.QueryRow(ctx, SightIssue, item.ID, argument)
		case "document":
			row = q.QueryRow(ctx, SightDocument, item.ID, argument)
		case "ask":
			row = q.QueryRow(ctx, SightAsk, item.ID, argument)
		case "comment":
			row = q.QueryRow(ctx, SightComment, item.ID, argument)
		case "message":
			row = q.QueryRow(ctx, SightMessage, item.ID, argument)
		default:
			return false, nil
		}
		var sees bool
		err := row.Scan(&sees)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || store.ReadSQLState(err).DataException():
			return false, nil
		case err != nil:
			return false, err
		case !sees:
			return false, nil
		}
	}
	return true, nil
}

func IssueProjectClause(keyExpr, viewerParam string) string {
	return clause("IssueProjectClause", ProjectClause(issueProjectSQL(keyExpr), viewerParam))
}

func ItemOwnerClause(issueExpr, artifactExpr, viewerParam string) string {
	project := `coalesce(` + issueProjectSQL(issueExpr) + `,
		(select item_document.project_key from artifacts item_document where item_document.id = ` + artifactExpr + `))`
	session := `(select item_file.session_id from artifacts item_file where item_file.id = ` + artifactExpr + `)`
	return clause("ItemOwnerClause", OwnedRowClause(project, session, viewerParam))
}

func OwnedRowClause(projectExpr, sessionExpr, viewerParam string) string {
	file := `(case when (` + sessionExpr + `) is not null then array['session:' || (` + sessionExpr + `)] end)::text[]`
	return clause("OwnedRowClause", `(case when (`+projectExpr+`) is not null then `+ProjectClause(projectExpr, viewerParam)+`
		else `+PartyClause(file, viewerParam)+` end)`)
}

func ConversationFilePostClause(projectExpr, sessionExpr, viewerParam string) string {
	return clause("ConversationFilePostClause", `(case when `+projectExpr+` is null then `+sessionExpr+` is not null
		else `+ProjectClause(projectExpr, viewerParam)+` end)`)
}

func DocumentClause(alias, viewerParam string) string {
	return clause("DocumentClause", `(case when `+alias+`.project_key is not null then `+ProjectClause(alias+`.project_key`, viewerParam)+
		` else `+PartyClause(`array['session:' || `+alias+`.session_id]`, viewerParam)+` end)`)
}

func MessagePartiesSQL(idExpr string) string {
	return `(select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = ` + idExpr + `)::text[]`
}

func MessageClause(alias, viewerParam string) string {
	return clause("MessageClause", `(case when `+alias+`.issue_key is not null then `+IssueProjectClause(alias+`.issue_key`, viewerParam)+`
		else `+PartyClause(MessagePartiesSQL(alias+`.id::text`), viewerParam)+` end)`)
}

func BroadcastClause(idExpr, viewerParam string) string {
	return clause("BroadcastClause", fmt.Sprintf(`exists (
		select 1 from broadcasts clause_broadcast
		where clause_broadcast.id = (%[1]s)
			and (%[2]s or (clause_broadcast.author->>'kind' = 'user' and clause_broadcast.author->>'id' = %[3]s))
			and not exists (
				select 1 from messages clause_broadcast_copy
				where clause_broadcast_copy.broadcast_id = clause_broadcast.id
					and not %[4]s
				offset 0)
		offset 0)`, idExpr, ViewerFlag(viewerParam, "open"), ViewerPerson(viewerParam),
		SessionClause("substr(clause_broadcast_copy.target, 9)", viewerParam)))
}

func issueProjectSQL(keyExpr string) string {
	return `(select clause_issue.project_key from issues clause_issue where clause_issue.key = ` + keyExpr + `)`
}
