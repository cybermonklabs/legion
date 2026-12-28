//go:build testhooks

package main

import ()

const (
	causeRelayPullEnded = "session relay pull ended; restarting at the ack floor"
	causeRelayPaused    = "session relay paused: the session has no consumer; its next registration creates one"
)
