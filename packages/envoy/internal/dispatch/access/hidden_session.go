package access

// SessionProjectsSQL selects (session_id, project_key) for each project that Dispatch places a session of the text
// array sessionsExpr in. A session_projects pair, a session_reached_projects pair, the listener's stored list
// (route_roster_session_projects) and a credential the session used (agent_sessions) each place a session in a project.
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

// HiddenSessionClause passes a session that is not the viewer's own and that Dispatch places
// (SessionProjectsSQL) in a private project the viewer bound at viewerParam does not see. A session
// that nothing places in such a project does not pass, so a read that leaves out what passes keeps a
// session that nothing places yet; SessionContentClause, the rule of a session's transcript, holds
// that one too.
//
// For a viewer that is not open, each other project that they do not see counts as well, unless SessionClause passes the
// session, such as an agent that also works in a project of theirs.
//
// HiddenPrivateProjectClause reads the projects of the present, so in a statement bound at a cut a
// project made after the cut hides the session as well.
func HiddenSessionClause(sessionExpr, viewerParam string) string {
	unseen := `not ` + ViewerFlag(viewerParam, "open") + ` and not ` + SessionClause(sessionExpr, viewerParam)
	return clause("HiddenSessionClause", `((`+sessionExpr+`) is distinct from (`+viewerParam+`::jsonb->>'session') and exists (
		select from (`+SessionProjectsSQL(`array[(`+sessionExpr+`)]::text[]`)+`) placed
		where (`+HiddenPrivateProjectClause("placed.project_key", viewerParam)+` or `+unseen+` and `+unseenProjectSQL(`array[placed.project_key]`, viewerParam)+`)
		offset 0
	))`)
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
