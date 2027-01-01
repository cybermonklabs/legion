package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

// AgentConversationRootClause passes a root of a session's agent conversation, the messages row at
// alias that is targeted at the session sessionExpr names or that one of its deliveries names, when
// the viewer bound at viewerParam may read it. A viewer that sees every row (access.SeesEveryRow)
// reads each root on no issue or on an issue of a project it sees. Any other viewer reads a root only
// of a session that it sees (access.SessionClause) and whose whole conversation it may read
// (access.SessionContentClause), and only a root that it may read itself (access.MessageClause).
//
// It is the one spelling of the rule. The conversation page lists the roots it passes, and Steps
// names a recorded session as one with a conversation by the same roots, so Steps links no
// conversation that the page shows to the reader as empty. The session's half is a scalar subquery:
// where sessionExpr names a parameter, Postgres reads it once per statement, not once per root.
func AgentConversationRootClause(seesEveryRow bool, alias, sessionExpr, viewerParam string) string {
	if seesEveryRow {
		return `(` + alias + `.issue_key is null or ` + access.IssueProjectClause(alias+`.issue_key`, viewerParam) + `)`
	}
	return `((select ` + access.SessionClause(sessionExpr, viewerParam) + ` and ` +
		access.SessionContentClause(sessionExpr, viewerParam) + `) and ` + access.MessageClause(alias, viewerParam) + `)`
}
