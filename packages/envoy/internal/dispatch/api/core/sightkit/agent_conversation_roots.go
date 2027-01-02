package sightkit

import "github.com/sjawhar/envoy/internal/dispatch/access"

// AgentConversationRootClause passes a root of a session's agent conversation, the comments row at
// alias that is a direct post to the session sessionExpr names, that mentions it or that one of its
// deliveries names, when the viewer bound at viewerParam may read it: the viewer sees the session
// (access.SessionClause), may read its whole conversation (access.SessionContentClause) and may read
// the root itself (access.CommentClause). A viewer that is not open reads such a root also of each
// other session that it may write to (access.AddressedSessionClause), where its person, or an agent
// on a credential of theirs, wrote the root or a reply under it.
//
// It is the one spelling of the rule. The conversation page lists the roots it passes, and Steps
// names a recorded session as one with a conversation by the same roots, so Steps links no
// conversation that the page shows to the reader as empty. What it asks of the session is a scalar
// subquery: where sessionExpr names a parameter, Postgres reads it once per statement, not once per
// root.
func AgentConversationRootClause(alias, sessionExpr, viewerParam string) string {
	wrote := func(post string) string {
		return `(` + access.ViewerPerson(viewerParam) + `) = any (` + access.WriterLoginsSQL(post+".author", "'{}'::text[]") + `)`
	}
	return `(((select ` + access.SessionClause(sessionExpr, viewerParam) + ` and ` + access.SessionContentClause(sessionExpr, viewerParam) + `)
			or (select ` + access.AddressedSessionClause(sessionExpr, viewerParam) + `) and (` + wrote(alias) + `
				or exists (select from comments said where said.reply_to = ` + alias + `.id and ` + wrote("said") + ` offset 0)))
		and ` + access.CommentClause(alias, access.ItemOwnerClause(alias+`.issue_key`, alias+`.artifact_id`, viewerParam), viewerParam) + `)`
}
