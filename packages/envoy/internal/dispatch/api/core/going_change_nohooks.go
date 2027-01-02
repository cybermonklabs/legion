//go:build !testhooks

package core

// GoingWriterTestHooks is empty: the production build gives no agent a writer through the server.
type GoingWriterTestHooks struct{}

func (GoingWriterTestHooks) writesForTest() bool { return false }
