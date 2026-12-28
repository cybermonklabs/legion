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

// IssueKeyHiddenClause is true of an issue key the viewer may not read: a key an issue holds, by
// that issue's project (IssueProjectClause), and a key no issue holds, by the project its prefix
// names, so that a key of a project the viewer may not read is hidden whether or not an issue
// holds it and a reader cannot tell a hidden issue from a missing one.
func IssueKeyHiddenClause(keyExpr, viewerParam string) string {
	return clause("IssueKeyHiddenClause", `(case when exists (select 1 from issues held_issue where held_issue.key = `+keyExpr+`)
		then not `+IssueProjectClause(keyExpr, viewerParam)+`
		else exists (select 1 from projects named
			where named.key = substring(`+keyExpr+` from '^(.*)-[^-]*$') and not `+ProjectClause("named.key", viewerParam)+`) end)`)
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

// ResultClause passes a check result, the check_results row resultExpr names, when the viewer sees
// both issues it names: the issue it was recorded on and the issue that holds its check.
func ResultClause(resultExpr, viewerParam string) string {
	return clause("ResultClause", IssueProjectClause(resultExpr+`.issue_key`, viewerParam)+
		` and (`+resultExpr+`.check_issue_key is null or `+IssueProjectClause(resultExpr+`.check_issue_key`, viewerParam)+`)`)
}

// StoreNodeClause passes a node the graph store holds alone, by its graph_nodes row's project and
// parties: by the project where the row names one, else by its conversation's party rule where it
// names parties, else to every reader. Null and empty parties alike name none (a scope write can
// store either), so a node of neither, such as a command-bar run asked of every project, is every
// reader's.
func StoreNodeClause(projectExpr, partiesExpr, viewerParam string) string {
	return clause("StoreNodeClause", `(case when (`+projectExpr+`) is not null then `+ProjectClause(projectExpr, viewerParam)+`
		when coalesce(cardinality(`+partiesExpr+`), 0) > 0 then `+PartyClause(partiesExpr, viewerParam)+`
		else true end)`)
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
