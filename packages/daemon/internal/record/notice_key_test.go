package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// TestNoticeRowOfKeyReadsEachKeyTheRunnerPublishesUnder: Envoy's report of a notice the daemon
// published - its dead letter or its receipt - names the key the daemon published it under
// (source_dedupe_key), and NoticeRowOfKey reads the outbox row from it: the row key OutboxKey
// writes, and an update ask's UpdateAskKey. Every other key names no row of the daemon's: one with
// a prefix of its own, one whose row is not a positive number, and one a listener prefixed.
func TestNoticeRowOfKeyReadsEachKeyTheRunnerPublishesUnder(t *testing.T) {
	t.Parallel()
	token := claim.Token("legion-legion-LEGION-208-implementer")
	for _, row := range []struct {
		key  string
		want int64
		ok   bool
	}{
		{OutboxKey(13), 13, true},
		{UpdateAskKey(token, 41), 41, true},
		{"legion-outbox:0", 0, false},
		{"legion-outbox:-3", 0, false},
		{"legion-outbox:013", 0, false},
		{"legion-outbox:13x", 0, false},
		{"legion-update-ask:" + string(token) + ":", 0, false},
		{"legion-update-ask::41", 0, false},
		{"publish.legion-outbox:13", 0, false},
		{"conflict:LEGION-1:abc", 0, false},
		{"", 0, false},
	} {
		got, ok := NoticeRowOfKey(row.key)
		if got != row.want || ok != row.ok {
			t.Errorf("NoticeRowOfKey(%q) = %d, %v; want %d, %v", row.key, got, ok, row.want, row.ok)
		}
	}
}
