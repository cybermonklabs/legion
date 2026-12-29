package access

func IssueProjectClause(keyExpr, viewerParam string) string {
	return clause("IssueProjectClause", ProjectClause(issueProjectSQL(keyExpr), viewerParam))
}

// IssueKeyHiddenClause is true of an issue key the viewer may not read: a key an issue holds, by
// that issue's project (IssueProjectClause), and a key no issue holds, by the project its prefix
// names, so that a key of a project the viewer may not read is hidden whether or not an issue
// holds it and a reader cannot tell a hidden issue from a missing one. It stands only in an owner's
// read: the request role sees no row of a hidden project, so there it hides no key.
func IssueKeyHiddenClause(keyExpr, viewerParam string) string {
	return clause("IssueKeyHiddenClause", `(case when exists (select 1 from issues held_issue where held_issue.key = `+keyExpr+`)
		then not `+IssueProjectClause(keyExpr, viewerParam)+`
		else exists (select 1 from projects named
			where named.key = substring(`+keyExpr+` from '^(.*)-[^-]*$') and not `+ProjectClause("named.key", viewerParam)+`) end)`)
}

func ItemOwnerClause(issueExpr, artifactExpr, viewerParam string) string {
	return clause("ItemOwnerClause", `(case when (`+issueExpr+`) is not null then `+IssueProjectClause(issueExpr, viewerParam)+`
		else exists (select from artifacts item_document where item_document.id = (`+artifactExpr+`)
			and `+DocumentClause("item_document", viewerParam)+` offset 0) end)`)
}

func ConversationFilePostClause(projectExpr, sessionExpr, viewerParam string) string {
	return clause("ConversationFilePostClause", `(case when `+projectExpr+` is null then `+sessionExpr+` is not null
		else `+ProjectClause(projectExpr, viewerParam)+` end)`)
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

// ItemClause passes a comment or an ask, the row alias names, as ItemOwnerClause passes its owner,
// with no read of the issue it belongs to. The two can differ only over an issue_key or an
// artifact_id that no row holds, which the foreign keys on both columns exclude.
func ItemClause(alias, viewerParam string) string {
	return clause("ItemClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else exists (select 1 from artifacts owner_document where owner_document.id = `+alias+`.artifact_id
			and `+DocumentClause("owner_document", viewerParam)+` offset 0) end)`)
}

func MessagePartiesSQL(idExpr string) string {
	return `(select clause_message_parties.parties from messages clause_message_parties
		where clause_message_parties.id = (` + idExpr + `)::uuid)::text[]`
}

func MessageClause(alias, viewerParam string) string {
	return clause("MessageClause", `(case when `+alias+`.issue_key is not null then `+IssueProjectClause(alias+`.issue_key`, viewerParam)+`
		else `+OwnedRowClause(alias+`.project_key`, MessagePartiesSQL(alias+`.id`), viewerParam)+` end)`)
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

// EventIssueClause passes the events row alias on no issue, and one whose own issue the viewer sees. The policy of events
// also shows a child's event that a hidden parent logged to a reader of the child. A read that shows the event conceals
// the parent (api's projectChildEventParent); one that tells no more than its id, its time or a count asks this clause.
func EventIssueClause(alias, viewerParam string) string {
	return clause("EventIssueClause", `(`+alias+`.issue_key is null or `+IssueProjectClause(alias+`.issue_key`, viewerParam)+`)`)
}

func issueProjectSQL(keyExpr string) string {
	return `(select clause_issue.project_key from issues clause_issue where clause_issue.key = ` + keyExpr + `)`
}

// KeyProjectSQL is the project of the issue keyExpr names, read from the key with no read of the
// issue: an issue's key is its project's key, a hyphen and its number, which the trigger
// issues_key_has_project_prefix holds over every update. It is for a key a foreign key keeps an
// issue's, such as a comment's issue_key: it answers the prefix of any other text as a project,
// whether or not an issue holds that key.
func KeyProjectSQL(keyExpr string) string { return `split_part(` + keyExpr + `, '-', 1)` }
