package access

import "fmt"

func IssueProjectClause(keyExpr, viewerParam string) string {
	return clause("IssueProjectClause", ProjectClause(issueProjectSQL(keyExpr), viewerParam))
}

func OwnedRowClause(projectExpr, partiesExpr, viewerParam string) string {
	return clause("OwnedRowClause", `(case when (`+projectExpr+`) is not null then `+ProjectClause(projectExpr, viewerParam)+`
		else coalesce(`+PartyClause(partiesExpr, viewerParam)+`, false) end)`)
}

// StoredProjectClause passes a comment or an ask by the project its row stores. A row whose keys the key fill has not
// written yet stores none, and passes an open viewer alone.
func StoredProjectClause(projectExpr, viewerParam string) string {
	return clause("StoredProjectClause", `(case when (`+projectExpr+`) is not null then `+ProjectClause(projectExpr, viewerParam)+`
		else (`+ViewerFlag(viewerParam, "all")+` or `+ViewerFlag(viewerParam, "open")+`) end)`)
}

func DocumentClause(alias, viewerParam string) string {
	return clause("DocumentClause", OwnedRowClause(alias+`.subject_project`, alias+`.parties`, viewerParam))
}

func MessagePartiesSQL(idExpr string) string {
	return `(select clause_message_parties.parties from messages clause_message_parties
		where clause_message_parties.id = (` + idExpr + `)::uuid)::text[]`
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
