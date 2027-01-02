package access

// SessionProjectsSQL selects (session_id, project_key) for each project that Dispatch places a session of the text
// array sessionsExpr in: the records of HiddenSessionClause, a session_projects pair, a session_reached_projects pair
// and a credential the session used (agent_sessions). It reads tables that are closed to a request, so a statement that
// holds it runs as their owner and gives back ids alone.
func SessionProjectsSQL(sessionsExpr string) string {
	return Marker + `SessionProjectsSQL */ select placed.session_id, placed.project_key from session_projects placed
		where placed.session_id = any(` + sessionsExpr + `)
	union all select reached.session_id, reached.project_key from session_reached_projects reached
		where reached.session_id = any(` + sessionsExpr + `)
	union all select named.session_id, listed.project_key from route_roster_session_projects listener
		cross join unnest(` + sessionsExpr + `) named (session_id)
		cross join lateral jsonb_array_elements_text(listener.projects -> named.session_id) listed (project_key)
		where listener.id
	union all select used.id, held.project_key from agent_sessions used
		cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
		where used.id = any(` + sessionsExpr + `) and held.project_key is not null`
}

// HiddenSessionClause passes a session that is not the viewer's own and that Dispatch knows to work
// in a private project the viewer bound at viewerParam does not see, or to have reached it. A
// session_projects pair, a session_reached_projects pair and a credential the session used
// (agent_sessions) each place a session in a project. A session that none of them places in such a
// project does not pass, so a read that leaves out what passes keeps a session that nothing places
// yet; SessionContentClause, the rule of a session's transcript, holds that one too.
//
// It reads tables that are closed to a request, so a statement that holds it runs as their owner
// (store.OwnerReadsAccess) and gives back no content. HiddenSessionOfRequestClause is the same rule
// for a statement that runs in the request's own role.
//
// For a viewer that is not open, each other project that they do not see counts as well, unless SessionClause passes the
// session, such as an agent that also works in a project of theirs.
//
// HiddenPrivateProjectClause reads the projects of the present, so in a statement bound at a cut a
// project made after the cut hides the session as well.
func HiddenSessionClause(sessionExpr, viewerParam string) string {
	unseen := `not ` + ViewerFlag(viewerParam, "open") + ` and not ` + SessionClause(sessionExpr, viewerParam)
	return clause("HiddenSessionClause", `(`+hiddenSessionSQL(sessionExpr, viewerParam+`::jsonb->>'session'`, func(keyExpr string) string {
		return `(` + HiddenPrivateProjectClause(keyExpr, viewerParam) + ` or ` + unseen + ` and ` + unseenProjectSQL(`array[`+keyExpr+`]`, viewerParam) + `)`
	})+`)`)
}

// hiddenSessionSQL is the one text of that rule. HiddenSessionClause writes it into a statement, and the function
// dispatch_session_hidden stores it as its body. ownExpr is the reader's own session, and hidden passes a project that
// hides the session from the reader.
func hiddenSessionSQL(sessionExpr, ownExpr string, hidden func(keyExpr string) string) string {
	return `(` + sessionExpr + `) is distinct from (` + ownExpr + `) and (exists (
		select from session_projects placed
		where placed.session_id = (` + sessionExpr + `) and ` + hidden("placed.project_key") + `
		offset 0
	) or exists (
		select from session_reached_projects reached
		where reached.session_id = (` + sessionExpr + `) and ` + hidden("reached.project_key") + `
		offset 0
	) or exists (
		select from agent_sessions used
		cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
		where used.id = (` + sessionExpr + `) and ` + hidden("held.project_key") + `
		offset 0
	))`
}

// HiddenSessionOfRequestClause is HiddenSessionClause for a statement that runs in the request's own
// role, which may not read the tables of that rule: dispatch_session_hidden reads them as their owner.
//
// In the request's role the function takes the viewer from the settings of the transaction
// (store.SetViewer) and not from viewerParam, and passes every session where the transaction has no
// viewer. In any other role it takes the viewer bound at viewerParam.
func HiddenSessionOfRequestClause(sessionExpr, viewerParam string) string {
	return clause("HiddenSessionOfRequestClause", `public.dispatch_session_hidden((`+sessionExpr+`), `+viewerParam+`::jsonb)`)
}

// UnfoundSessionClause passes a session that HiddenSessionClause passes and each other one that
// SessionClause does not pass and that is not the own one of the viewer's person, such as one that
// Dispatch has no record of. So a hidden session and one that nobody knows read alike.
func UnfoundSessionClause(sessionExpr, viewerParam string) string {
	person := "(" + ViewerPerson(viewerParam) + ")"
	return clause("UnfoundSessionClause", `(`+HiddenSessionClause(sessionExpr, viewerParam)+` or (not `+SessionClause(sessionExpr, viewerParam)+`
		and not exists (select from agent_sessions used where used.id = (`+sessionExpr+`) and used.person = `+person+` offset 0)
		and not `+SessionOfPersonSQL("("+sessionExpr+")", person)+`))`)
}
