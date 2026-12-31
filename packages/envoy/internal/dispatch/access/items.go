package access

import (
	"strings"
	"unicode"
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

// ProjectKeyHiddenClause is true of a key that names a project which the viewer may not read. A key that no project
// holds, or null, hides nothing.
func ProjectKeyHiddenClause(keyExpr, viewerParam string) string {
	return clause("ProjectKeyHiddenClause", `exists (select 1 from projects named
		where named.key = `+keyExpr+` and not `+ProjectClause("named.key", viewerParam)+`)`)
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

func CommentPartiesSQL(idExpr string) string {
	return fragment("CommentPartiesSQL", `(select array_remove(array[
			case
				when direct_root.author->>'kind' = 'user' and coalesce(direct_root.author->>'id', '') <> ''
					then 'person:' || `+canonicalLoginSQL(`direct_root.author->>'id'`)+`
				when direct_root.author->>'kind' = 'session' and coalesce(direct_root.author->>'id', '') <> ''
					then 'session:' || (direct_root.author->>'id')
				when coalesce(direct_root.author->>'owner', '') <> ''
					then 'person:' || `+canonicalLoginSQL(`direct_root.author->>'owner'`)+`
			end,
			'session:' || direct_root.direct_session_id], null)
		from comments direct_post
		join comments direct_root on direct_root.id = coalesce(direct_post.reply_to, direct_post.id)
		where direct_post.id = (`+idExpr+`))::text[]`)
}

// CommentClause passes a comment, the comments row alias names: one of an issue or a document by
// ownedClause, its owner's own rule, and one of neither, a direct post, by the parties of its
// conversation (CommentPartiesSQL).
func CommentClause(alias, ownedClause, viewerParam string) string {
	return clause("CommentClause", `(case when `+alias+`.issue_key is null and `+alias+`.artifact_id is null
		then `+PartyClause(CommentPartiesSQL(alias+`.id`), viewerParam)+`
		else `+ownedClause+` end)`)
}

// PostClause is CommentClause of a comment of any kind, with ItemClause as its owner's rule.
func PostClause(alias, viewerParam string) string {
	return CommentClause(alias, ItemClause(alias, viewerParam), viewerParam)
}

// ItemClause passes a comment or an ask, the row alias names, as ItemOwnerClause passes its owner,
// with no read of the issue it belongs to. The two can differ only over an issue_key or an
// artifact_id that no row holds, which the foreign keys on both columns exclude.
func ItemClause(alias, viewerParam string) string {
	return clause("ItemClause", `(case when `+alias+`.issue_key is not null then `+ProjectClause(KeyProjectSQL(alias+`.issue_key`), viewerParam)+`
		else exists (select 1 from artifacts owner_document where owner_document.id = `+alias+`.artifact_id
			and `+DocumentClause("owner_document", viewerParam)+` offset 0) end)`)
}

func canonicalLoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + whiteSpaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

var whiteSpaceSQL = func() string {
	var set strings.Builder
	for _, span := range unicode.White_Space.R16 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	for _, span := range unicode.White_Space.R32 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	return set.String()
}()

// ResultClause passes a check result, the check_results row resultExpr names, when the viewer sees
// both issues it names: the issue it was recorded on and the issue that holds its check.
func ResultClause(resultExpr, viewerParam string) string {
	return clause("ResultClause", IssueProjectClause(resultExpr+`.issue_key`, viewerParam)+
		` and (`+resultExpr+`.check_issue_key is null or `+IssueProjectClause(resultExpr+`.check_issue_key`, viewerParam)+`)`)
}

// StoreNodeClause passes a node the graph store holds alone, the graph_nodes row at alias: by the project where the row
// names one, else by its conversation's party rule where it names parties. Null and empty parties alike name none (a
// scope write can store either). A node of neither passes for every reader, except a question that was asked of the command
// bar: it can hold a private project's words, and nobody can tell from its row. So once a project is private, it passes
// a person at their own sign-in and the session that asked it, and no other agent or token of the person. The caller of
// the clause holds such a question to its author.
func StoreNodeClause(alias, viewerParam string) string {
	return clause("StoreNodeClause", `(case when `+alias+`.project_key is not null then `+ProjectClause(alias+`.project_key`, viewerParam)+`
		when coalesce(cardinality(`+alias+`.parties), 0) > 0 then `+PartyClause(alias+`.parties`, viewerParam)+`
		when `+alias+`.kind = 'interaction' then `+unplacedQuestionClause(alias, viewerParam)+`
		else true end)`)
}

// The first test isn't "not ViewerFlag(private)", which would also pass a viewer that doesn't say whether a project is
// private. A run that a person started names their login as its maker, and a session can carry the same name, so the
// maker's kind counts too.
func unplacedQuestionClause(alias, viewerParam string) string {
	return `(` + viewerParam + `::jsonb->>'private' = 'false' or ` + ViewerFlag(viewerParam, "all") + ` or ` + ViewerFlag(viewerParam, "own_sign_in") + `
			or ` + alias + `.made_by->>'kind' = 'session' and ` + alias + `.made_by->>'id' = ` + viewerParam + `::jsonb->>'session')`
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
