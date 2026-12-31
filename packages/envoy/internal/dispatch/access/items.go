package access

import "github.com/sjawhar/envoy/internal/dispatch/store"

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

// ItemClause passes a comment or an ask, the row alias names, as ItemOwnerClause passes its owner,
// with no read of the issue it belongs to. The two can differ only over an issue_key or an
// artifact_id that no row holds, which the foreign keys on both columns exclude.
func ItemClause(alias, viewerParam string) string {
	return clause("ItemClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else exists (select 1 from artifacts owner_document where owner_document.id = `+alias+`.artifact_id
			and `+DocumentClause("owner_document", viewerParam)+` offset 0) end)`)
}

// MessagePartiesSQL names those whom a reader of the direct message idExpr has to be allowed to see: the parties of its
// conversation and, while a project is private, the session that wrote it and the one that wrote the conversation's first
// message. The stored parties name the author and the target of the first message, and an agent that works for a person writes
// as that person, so they do not name its session.
//
// Two sessions need not see the others then, and stand there as "reader:session:<id>" too: the one that the conversation is
// addressed to, which goes on working with what it was sent, and the one that wrote the message. An agent that began a
// conversation with a hidden one is neither for its answers, and does not read them.
func MessagePartiesSQL(idExpr string) string {
	return `(select ` + withParties("message_node.parties", `
			select `+writingSession("message_node.made_by")+` as session, true as reads
			union all
			select named.session, named.reads from (
				with recursive above as (
					select m.in_reply_to, m.author, m.target from messages m
					where m.id = `+store.CastableUUID("message_node.id")+`
					union all
					select up.in_reply_to, up.author, up.target from above join messages up on up.id = above.in_reply_to
				)
				select author, target from above where in_reply_to is null
			) first cross join lateral (values (`+writingSession("first.author")+`, false), (`+addressedSession("first.target")+`, true)) named(session, reads)`) + `
		from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = ` + idExpr + `)::text[]`
}

// NodePartiesSQL is the parties of the graph_nodes row alias as MessagePartiesSQL names a message's, for StoreNodeClause. The
// last stored party is the one that the conversation is addressed to (graphstore.ThreadParties).
func NodePartiesSQL(alias string) string {
	return `(` + withParties(alias+".parties", `
			select `+writingSession(alias+".made_by")+` as session, true as reads
			union all
			select `+addressedSession(alias+".parties[cardinality("+alias+".parties)]")+`, true`) + `)`
}

func writingSession(actor string) string {
	return `coalesce(nullif(` + actor + `->'act'->>'session', ''), case when ` + actor + `->>'kind' = 'session' then nullif(` + actor + `->>'id', '') end)`
}

func addressedSession(target string) string {
	return `case when ` + target + ` like 'session:%' then nullif(substr(` + target + `, 9), '') end`
}

func withParties(stored, sessions string) string {
	return `case when coalesce(cardinality(` + stored + `), 0) = 0
				or not (select exists (select 1 from public.projects where visibility = 'private'))
			then ` + stored + ` else ` + stored + ` || array(
			select distinct stands.party from (` + sessions + `) of_session
			cross join lateral (values ('session:' || of_session.session, true), ('reader:session:' || of_session.session, of_session.reads)) stands(party, holds)
			where of_session.session is not null and stands.holds and stands.party <> all(` + stored + `)
			order by stands.party) end`
}

func MessageClause(alias, viewerParam string) string {
	return clause("MessageClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else (select `+PartyClause("stated.parties", viewerParam)+` from (select `+MessagePartiesSQL(alias+`.id::text`)+` as parties offset 0) stated) end)`)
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

func issueProjectSQL(keyExpr string) string {
	return `(select clause_issue.project_key from issues clause_issue where clause_issue.key = ` + keyExpr + `)`
}

// KeyProjectSQL is the project of the issue keyExpr names, read from the key with no read of the
// issue: an issue's key is its project's key, a hyphen and its number, which the trigger
// issues_key_has_project_prefix holds over every update. It is for a key a foreign key keeps an
// issue's, such as a comment's issue_key: it answers the prefix of any other text as a project,
// whether or not an issue holds that key.
func KeyProjectSQL(keyExpr string) string { return `split_part(` + keyExpr + `, '-', 1)` }
