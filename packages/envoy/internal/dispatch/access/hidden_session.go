package access

// HiddenSessionClause passes a session that is not the viewer's own and that Dispatch knows to work
// in a private project the viewer bound at viewerParam does not see, or to have reached it. A
// session_projects pair, a session_reached_projects pair, a credential the session used
// (agent_sessions) and the listener's stored list (route_roster_session_projects) each place a
// session in a project. A session that none of them places in such a project does not pass, so a
// read that leaves out what passes keeps a session that nothing places yet; SessionContentClause,
// the rule of a session's transcript, holds that one too.
//
// For a viewer that is not open, each other project that they do not see counts as well, unless SessionClause passes the
// session, such as an agent that also works in a project of theirs.
//
// HiddenPrivateProjectClause reads the projects of the present, so in a statement bound at a cut a
// project made after the cut hides the session as well.
func HiddenSessionClause(sessionExpr, viewerParam string) string {
	unseen := `not ` + ViewerFlag(viewerParam, "open") + ` and not ` + SessionClause(sessionExpr, viewerParam)
	hidden := func(keyExpr string) string {
		return `(` + HiddenPrivateProjectClause(keyExpr, viewerParam) + ` or ` + unseen + ` and ` + unseenProjectSQL(`array[`+keyExpr+`]`, viewerParam) + `)`
	}
	return clause("HiddenSessionClause", `((`+sessionExpr+`) is distinct from (`+viewerParam+`::jsonb->>'session') and (exists (
		select from session_projects placed
		where placed.session_id = (`+sessionExpr+`) and `+hidden("placed.project_key")+`
		offset 0
	) or exists (
		select from session_reached_projects reached
		where reached.session_id = (`+sessionExpr+`) and `+hidden("reached.project_key")+`
		offset 0
	) or exists (
		select from route_roster_session_projects listener
		cross join lateral jsonb_array_elements_text(listener.projects -> (`+sessionExpr+`)) listed (project_key)
		where listener.id and `+hidden("listed.project_key")+`
		offset 0
	) or exists (
		select from agent_sessions used
		cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
		where used.id = (`+sessionExpr+`) and `+hidden("held.project_key")+`
		offset 0
	)))`)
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
