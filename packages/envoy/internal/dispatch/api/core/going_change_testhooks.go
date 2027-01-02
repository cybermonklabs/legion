//go:build testhooks

package core

// GoingWriterTestHooks holds the stand-in that writes a planned change's words for the agents that a
// test starts beside its server (testserver.AgentOf), a goingagent.Writer: the server calls no
// writer. A test server with one plans changes, as WritesChanges says of the agent in production.
type GoingWriterTestHooks struct {
	ChangeWriter any
}

func (h GoingWriterTestHooks) writesForTest() bool { return h.ChangeWriter != nil }
