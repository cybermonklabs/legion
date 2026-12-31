package access

// HiddenSessionClause passes a session that is not the viewer's own and that Dispatch knows to work
// in a private project the viewer bound at viewerParam does not see, or to have reached it. A
// session_projects pair, a session_reached_projects pair, a credential the session used
// (agent_sessions) and the listener's stored list (route_roster_session_projects) each place a
// session in a project. A session that none of them places in such a project does not pass, so a
// read that leaves out what passes keeps a session that nothing places yet; SessionContentClause,
// the rule of a session's transcript, holds that one too.
//
// It names public.projects, so a statement bound at a cut judges a session by the projects of the
// present: one made after the cut hides it there as well.
func HiddenSessionClause(sessionExpr, viewerParam string) string {
	hidden := func(keyExpr string) string {
		return `not ` + ProjectClause(keyExpr, viewerParam) + ` and exists (
			select from public.projects hiding where hiding.key = (` + keyExpr + `) and hiding.visibility = 'private'
			offset 0)`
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
