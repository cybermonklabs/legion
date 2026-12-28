//go:build testhooks

package main

import (
	"testing"
)

type causeRow struct {
	name  string
	plant func(t *testing.T)
}

const (
	causeRelayPausedNoConsumer = "session relay paused: the session has no consumer; its next registration creates one"
	causeFilterUnjudged        = "session consumer filter written and left unjudged"
	causeFormerUnnarrowed      = "listener role takeover left the former holder's consumer filter unnarrowed"
	causeRecordStands          = "listener known-session record not written; the record that stands names this registration's principal"
	causeRepairReadFailed      = "listener could not read the record of a session whose consumer it is repairing"
)
