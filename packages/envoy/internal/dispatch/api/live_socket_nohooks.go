//go:build !testhooks

package api

// liveSocketShut is empty: no test hook asks the production build's writer to close a socket.
type liveSocketShut struct{}

// open does nothing: the production build makes no channel for an ask that never comes.
func (*liveSocketShut) open() {}

// asked answers nil, a channel that never delivers, so the writer's select never picks it.
func (*liveSocketShut) asked() <-chan struct{} { return nil }

// codeAndReason answers the zero close; the writer never reads it, since asked never delivers.
func (*liveSocketShut) codeAndReason() (int, string) { return 0, "" }
