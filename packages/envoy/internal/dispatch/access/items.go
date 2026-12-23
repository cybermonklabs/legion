package access

import (
	"fmt"
	"strings"
	"unicode"
)

// The read rules of what a thread is made of - an ask and a comment - over the row a statement
// reads, for the viewer that statement binds at viewerParam. A row a project owns is read through
// ProjectClause, and a row of a conversation no project owns through PartyClause over that
// conversation's parties. Each answers true or false, never NULL, as every clause here does
// (clause).

// IssueProjectClause passes the issue keyExpr names when the viewer sees the issue's project. An
// issue no row holds passes nobody.
func IssueProjectClause(keyExpr, viewerParam string) string {
	return clause("IssueProjectClause", ProjectClause(issueProjectSQL(keyExpr), viewerParam))
}

// ItemOwnerClause passes an ask or a comment, a row that an issue (issueExpr) or a document
// (artifactExpr) owns: when the viewer sees the project that owner is in - the issue's, else the
// document's - or, for a file of an agent's conversation, which no project owns, when the viewer
// may read that conversation, whose one party is the conversation's session (PartyClause, which
// holds that session to the content rule as well, SessionContentClause). It is OwnedRowClause over
// the owner it reads itself, by the issue's key and the document's id.
func ItemOwnerClause(issueExpr, artifactExpr, viewerParam string) string {
	project := `coalesce(` + issueProjectSQL(issueExpr) + `,
		(select item_document.project_key from artifacts item_document where item_document.id = ` + artifactExpr + `))`
	session := `(select item_file.session_id from artifacts item_file where item_file.id = ` + artifactExpr + `)`
	return clause("ItemOwnerClause", OwnedRowClause(project, session, viewerParam))
}

// OwnedRowClause is ItemOwnerClause's rule over an owner a statement has joined already: the
// row's project (projectExpr: its issue's, else its document's), and, for a row no project owns,
// the session whose conversation file the row sits on (sessionExpr, null where it sits on none).
// A row of a project passes where the viewer sees that project (ProjectClause); a row of none
// passes where the viewer may read the conversation whose one party is that session (PartyClause),
// and a row on no file, whose conversation names no party, as PartyClause answers a conversation
// that names none. A statement that joins the owner - each arm of search's, the present's and at a
// past time over the tables the cut gives - binds it with no read of its own.
func OwnedRowClause(projectExpr, sessionExpr, viewerParam string) string {
	// The parties expression is cast to text[], so PartyClause's `= any(...)` reads it as an
	// array, and is null, not an array of a null, for a row on no file.
	file := `(case when (` + sessionExpr + `) is not null then array['session:' || (` + sessionExpr + `)] end)::text[]`
	return clause("OwnedRowClause", `(case when (`+projectExpr+`) is not null then `+ProjectClause(projectExpr, viewerParam)+`
		else `+PartyClause(file, viewerParam)+` end)`)
}

// DocumentClause passes the artifacts row alias names: a document of an issue or of a project when
// the viewer sees that project (ProjectClause over the row's own project_key, which is its issue's
// project for an issue's document), and a file of an agent's conversation, which no project owns,
// when the viewer may read that conversation, whose one party is the file's session (PartyClause).
// A file can hold whatever its session read, so PartyClause holds that session to the content rule
// the live agent view keeps (SessionContentClause) as well as to SessionClause. It reads the row's
// own columns, so a statement that holds the row binds it rather than ItemOwnerClause, which reads
// the document again by its id. A document its reader may not read is a row the statement does not
// find, and answers exactly as an id nobody holds.
func DocumentClause(alias, viewerParam string) string {
	return clause("DocumentClause", `(case when `+alias+`.project_key is not null then `+ProjectClause(alias+`.project_key`, viewerParam)+
		` else `+PartyClause(`array['session:' || `+alias+`.session_id]`, viewerParam)+` end)`)
}

// DirectPostPartiesSQL is the parties of the conversation the comment idExpr (its id) is a post
// of, where it has no issue and no document, as its root row gives them (graphstore.ThreadParties):
// the root's author, as graphstore.AuthorOf names a stored actor, and the session that owns the
// root. A node a base process wrote names no parties, and a node's parties can lag an owner
// change, so the read rule of such a post reads its root row rather than its node.
func DirectPostPartiesSQL(idExpr string) string {
	return fragment("DirectPostPartiesSQL", `(select array_remove(array[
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

// canonicalLoginSQL is model.CanonicalLogin in SQL over the text expression login: every Unicode
// white space trimmed from both ends, as strings.TrimSpace trims it, and the ASCII letters lowered
// and nothing else, as fold.ASCII lowers them. Postgres's lower() folds non-ASCII letters too
// (U+212A KELVIN SIGN to "k"), and btrim() with no set trims the space alone, so either would name
// another person than the writer's.
func canonicalLoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + whiteSpaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

// whiteSpaceSQL is every character unicode.IsSpace reports, the set strings.TrimSpace trims, as
// the body of a SQL string literal. None of them is a quote.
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

// BroadcastClause passes the broadcast idExpr names (its uuid) - one person's post to many
// sessions, a conversation of no project with each - when the viewer may see every session it was
// sent to (SessionClause over each copy's session), and is open or is the person who sent it. A
// viewer that is not open - a restricted member - reads its own direct posts alone (R4), so it
// reads only its person's broadcasts; and a credential reads its person's broadcast only where it
// sees every recipient, since it sees what its own list lets it see and not all its person sees
// (R3). Each copy is a comment of its recipient's direct conversation (direct_session_id), a copy
// a build before release 1 writes as a message among them, which the mirror carries to the comment
// of the same id. It reads the broadcast again by its id, so a statement binds a copy it reads by
// the copy's own broadcast_id as it binds the broadcast by its id. A broadcast no row holds passes
// no viewer. SessionClause answers true or false, never NULL, so its negation lets no hidden
// recipient pass.
func BroadcastClause(idExpr, viewerParam string) string {
	return clause("BroadcastClause", fmt.Sprintf(`exists (
		select 1 from broadcasts clause_broadcast
		where clause_broadcast.id = (%[1]s)
			and (%[2]s or (clause_broadcast.author->>'kind' = 'user' and clause_broadcast.author->>'id' = %[3]s))
			and not exists (
				select 1 from comments clause_broadcast_copy
				where clause_broadcast_copy.broadcast_id = clause_broadcast.id
					and not %[4]s
				offset 0)
		offset 0)`, idExpr, ViewerFlag(viewerParam, "open"), ViewerPerson(viewerParam),
		SessionClause("clause_broadcast_copy.direct_session_id", viewerParam)))
}

// issueProjectSQL is the project of the issue keyExpr names, null where no issue holds the key.
func issueProjectSQL(keyExpr string) string {
	return `(select clause_issue.project_key from issues clause_issue where clause_issue.key = ` + keyExpr + `)`
}
