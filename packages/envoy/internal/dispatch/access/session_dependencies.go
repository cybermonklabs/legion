package access

import "fmt"

const liveRosterSQL = `(select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())`

const sessionShortcutFormat = `%[3]s or (%[1]s) = %[2]s::jsonb->>'session'
		or (%[4]s and not %[5]s)`

// SessionAccessRequired reports whether the session clauses consult persisted access inputs.
func SessionAccessRequired(sessionExpr, viewerParam string) string {
	return `not coalesce((` + sessionShortcuts(sessionExpr, viewerParam) + `), false)`
}

func sessionShortcuts(sessionExpr, viewerParam string) string {
	return fmt.Sprintf(sessionShortcutFormat, sessionExpr, viewerParam,
		ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), ViewerFlag(viewerParam, "private"))
}

// LiveRosterSQL is the content rule's listener list in the statement's database time domain.
func LiveRosterSQL() string { return liveRosterSQL }
