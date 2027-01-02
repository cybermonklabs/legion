//go:build !testhooks

package goingkit

// GoingWriterTestHooks is empty: the production build gives no agent a writer through the server.
type GoingWriterTestHooks struct{}

// WritesForTest reports whether a test gave the agents beside its server a writer of changes.
func (GoingWriterTestHooks) WritesForTest() bool { return false }
