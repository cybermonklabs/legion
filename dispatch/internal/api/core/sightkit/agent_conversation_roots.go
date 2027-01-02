package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// ConversationReader is a kind of reader of agents' conversations, which has statements of its own.
type ConversationReader int

const (
	// EveryRowReader is a viewer that sees every row (access.SeesEveryRow).
	EveryRowReader ConversationReader = iota
	// OpenReader is any other viewer that is open.
	OpenReader
	// LimitedReader is a viewer that is not open: a limited member or an agent of theirs.
	LimitedReader
)

// ConversationReaderOf is the kind of viewer.
func ConversationReaderOf(viewer model.Viewer) ConversationReader {
	switch {
	case access.SeesEveryRow(viewer):
		return EveryRowReader
	case viewer.Open:
		return OpenReader
	default:
		return LimitedReader
	}
}

// AgentConversationRootClause passes a root of a session's agent conversation, the messages row at
// alias that is targeted at the session sessionExpr names or that one of its deliveries names, when
// the viewer bound at viewerParam, which is of the kind reader, may read it. EveryRowReader reads each
// root on no issue or on an issue of a project it sees. Any other viewer reads a root only
// of a session that it sees (access.SessionClause) and whose whole conversation it may read
// (access.SessionContentClause), and only a root that it may read itself (access.MessageClause).
// LimitedReader reads such a root also of each other session that it may write to
// (access.AddressedSessionClause), where its person, or an agent on a credential of theirs, wrote the root or an answer below it.
//
// It is the one spelling of the rule. The conversation page lists the roots it passes, and Steps
// names a recorded session as one with a conversation by the same roots, so Steps links no
// conversation that the page shows to the reader as empty. The session's half is a scalar subquery:
// where sessionExpr names a parameter, Postgres reads it once per statement, not once per root.
func AgentConversationRootClause(reader ConversationReader, alias, sessionExpr, viewerParam string) string {
	if reader == EveryRowReader {
		return `(` + alias + `.issue_key is null or ` + access.IssueProjectClause(alias+`.issue_key`, viewerParam) + `)`
	}
	held := `(select ` + access.SessionClause(sessionExpr, viewerParam) + ` and ` + access.SessionContentClause(sessionExpr, viewerParam) + `)`
	if reader == LimitedReader {
		held = `(` + held + ` or (select ` + access.AddressedSessionClause(sessionExpr, viewerParam) + `) and exists (
			with recursive thread as (
				select ` + alias + `.id, ` + alias + `.author
				union all
				select answer.id, answer.author from messages answer join thread on answer.in_reply_to = thread.id
			)
			select from thread
			where (` + access.ViewerPerson(viewerParam) + `) = any (` + access.WriterLoginsSQL("thread.author", "'{}'::text[]") + `)
			offset 0))`
	}
	return `(` + held + ` and ` + access.MessageClause(alias, viewerParam) + `)`
}
