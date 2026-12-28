package record

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var outboxKeyCreatedAt = time.Date(2026, 12, 19, 8, 30, 0, 123456789, time.FixedZone("UTC+1", 3600))

func TestAnOutboxKeyNamesItsRowAndItsCreatedAt(t *testing.T) {
	t.Parallel()
	micros := outboxKeyCreatedAt.UnixMicro()
	if got, want := OutboxPublishKey(7, outboxKeyCreatedAt), "legion-outbox:7:"+strconv.FormatInt(micros, 10); got != want {
		t.Fatalf("OutboxPublishKey(7, %s) = %q, want %q", outboxKeyCreatedAt, got, want)
	}
	for _, tc := range []struct {
		key    string
		id     int64
		micros int64
		ok     bool
	}{
		{key: OutboxPublishKey(7, outboxKeyCreatedAt), id: 7, micros: micros, ok: true},
		{key: "legion-outbox:7:1797665400123456", id: 7, micros: 1797665400123456, ok: true},
		{key: "legion-outbox:9223372036854775807:9223372036854775807", id: 9223372036854775807, micros: 9223372036854775807, ok: true},
		{key: OutboxKey(7), id: 7, ok: true},
		{key: "legion-outbox:07"},
		{key: "legion-outbox:0"},
		{key: "legion-outbox:-7"},
		{key: "legion-outbox:+7"},
		{key: "legion-outbox:9223372036854775808"},
		{key: "legion-outbox:7:"},
		{key: "legion-outbox:7:0"},
		{key: "legion-outbox:7:-5"},
		{key: "legion-outbox:7:+5"},
		{key: "legion-outbox:7:05"},
		{key: "legion-outbox:7:x"},
		{key: "legion-outbox:7:9223372036854775808"},
		{key: "legion-outbox:7:1797665400123456:8"},
		{key: "legion-outbox::1797665400123456"},
		{key: "legion-outbox:"},
		{key: "dispatch:7"},
	} {
		id, createdAt, ok := ParseOutboxKey(tc.key)
		got := int64(0)
		if !createdAt.IsZero() {
			got = createdAt.UnixMicro()
			if createdAt.Location() != time.UTC {
				t.Errorf("ParseOutboxKey(%q) reads its time in %s, want UTC", tc.key, createdAt.Location())
			}
		}
		if id != tc.id || got != tc.micros || ok != tc.ok {
			t.Errorf("ParseOutboxKey(%q) = %d, %d µs, %t; want %d, %d µs, %t", tc.key, id, got, ok, tc.id, tc.micros, tc.ok)
		}
	}
}

func TestAnUpdateAskKeyNamesItsClaimItsRowAndItsCreatedAt(t *testing.T) {
	t.Parallel()
	const own, other = claim.Token("legion-legion-legion-208-tester"), claim.Token("legion-legion-legion-208-implementer")
	micros := strconv.FormatInt(outboxKeyCreatedAt.UnixMicro(), 10)
	key := UpdateAskKey(own, 71, outboxKeyCreatedAt)
	if want := "legion-update-ask:" + string(own) + ":71:" + micros; key != want {
		t.Fatalf("UpdateAskKey = %q, want %q", key, want)
	}
	before := "legion-update-ask:" + string(own) + ":71"
	for _, tc := range []struct {
		key   string
		token claim.Token
		want  bool
	}{
		{key, own, true},
		{"envoy.role.forward." + key, own, true},
		{before, own, true},
		{"envoy.role.forward." + before, own, true},
		{"agent.another-session." + key, own, false},
		{"envoy.role.forward.agent.another-session." + key, own, false},
		{"envoy.role.forward.envoy.role.forward." + key, own, false},
		{key, other, false},
		{before, other, false},
		{key, "", false},
		{"legion-update-ask:" + string(own) + ":71:", own, false},
		{"legion-update-ask:" + string(own) + ":71:0", own, false},
		{"legion-update-ask:" + string(own) + ":71:05", own, false},
		{"legion-update-ask:" + string(own) + ":0:" + micros, own, false},
		{"legion-update-ask:" + string(own) + ":071", own, false},
		{"legion-update-ask:" + string(own) + ":71:" + micros + ":8", own, false},
		{"legion-update-ask:" + string(own) + ":x", own, false},
	} {
		if _, got := CanonicalUpdateAskKey(tc.token, tc.key); got != tc.want {
			t.Errorf("CanonicalUpdateAskKey(%q, %q) accepted = %t, want %t", tc.token, tc.key, got, tc.want)
		}
	}
}
