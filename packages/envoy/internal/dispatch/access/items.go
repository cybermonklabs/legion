package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func IssueProjectClause(keyExpr, viewerParam string) string {
	return clause("IssueProjectClause", ProjectClause(issueProjectSQL(keyExpr), viewerParam))
}

// ReleasedSourcesVisible checks source identities and the actor's current visibility in one statement.
func ReleasedSourcesVisible(ctx context.Context, q store.Queryer, actor model.Actor, issues, projects, people []string) (bool, error) {
	credential, err := CredentialArgument(actor)
	if err != nil {
		return false, err
	}
	var visible bool
	err = q.QueryRow(ctx, `
		with viewer as materialized (select `+ResolveArgumentSQL("$1")+` as argument)
		select not exists (
			select from unnest($2::text[]) source(key), viewer
			where not `+IssueProjectClause("source.key", "viewer.argument")+`
			union all
			select from unnest($3::text[]) source(key), viewer
			where not `+ProjectClause("source.key", "viewer.argument")+`
			union all
			select from unnest($4::text[]) source(email)
			where not exists (select from people where people.email = source.email)
		)
	`, credential, issues, projects, people).Scan(&visible)
	return visible, err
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
