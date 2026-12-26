package record

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var outboxKeyCreatedAt = time.Date(2026, 12, 19, 8, 30, 0, 123456789, time.FixedZone("UTC+1", 3600))

func TestAnOutboxKeyOfEitherFormNamesItsRow(t *testing.T) {
	t.Parallel()
	micros := outboxKeyCreatedAt.UnixMicro()
	first := "legion-outbox:7:" + strconv.FormatInt(micros, 10)
	if got := OutboxPublishKey(7, outboxKeyCreatedAt); got != first {
		t.Fatalf("OutboxPublishKey(7, %s) = %q, want %q", outboxKeyCreatedAt, got, first)
	}
	for refusals, want := range map[int]string{0: first, 1: first + ":r1", 12: first + ":r12"} {
		if got := AfterRefusals(first, refusals); got != want {
			t.Errorf("AfterRefusals(%q, %d) = %q, want %q", first, refusals, got, want)
		}
	}
	for _, tc := range []struct {
		key      string
		id       int64
		micros   int64
		refusals int
		ok       bool
	}{
		{key: OutboxPublishKey(7, outboxKeyCreatedAt), id: 7, micros: micros, ok: true},
		{key: "legion-outbox:7:1797665400123456", id: 7, micros: 1797665400123456, ok: true},
		{key: "legion-outbox:9223372036854775807:9223372036854775807", id: 9223372036854775807, micros: 9223372036854775807, ok: true},
		{key: AfterRefusals(OutboxPublishKey(7, outboxKeyCreatedAt), 1), id: 7, micros: micros, refusals: 1, ok: true},
		{key: "legion-outbox:7:1797665400123456:r12", id: 7, micros: 1797665400123456, refusals: 12, ok: true},
		{key: "legion-outbox:7:1797665400123456:r9223372036854775807", id: 7, micros: 1797665400123456, refusals: 9223372036854775807, ok: true},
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
		{key: "legion-outbox:7:1797665400123456:r"},
		{key: "legion-outbox:7:1797665400123456:r0"},
		{key: "legion-outbox:7:1797665400123456:r01"},
		{key: "legion-outbox:7:1797665400123456:r-1"},
		{key: "legion-outbox:7:1797665400123456:r+1"},
		{key: "legion-outbox:7:1797665400123456:rx"},
		{key: "legion-outbox:7:1797665400123456:R1"},
		{key: "legion-outbox:7:1797665400123456:r9223372036854775808"},
		{key: "legion-outbox:7:1797665400123456:r1:r2"},
		{key: "legion-outbox:7:1797665400123456:r1:x"},
		{key: "legion-outbox:7:r1"},
		{key: "legion-outbox::1797665400123456"},
		{key: "legion-outbox:"},
		{key: "dispatch:7"},
	} {
		id, createdAt, refusals, ok := ParseOutboxKey(tc.key)
		got := int64(0)
		if !createdAt.IsZero() {
			got = createdAt.UnixMicro()
			if createdAt.Location() != time.UTC {
				t.Errorf("ParseOutboxKey(%q) reads its time in %s, want UTC", tc.key, createdAt.Location())
			}
		}
		if id != tc.id || got != tc.micros || refusals != tc.refusals || ok != tc.ok {
			t.Errorf("ParseOutboxKey(%q) = %d, %d µs, %d refusals, %t; want %d, %d µs, %d refusals, %t",
				tc.key, id, got, refusals, ok, tc.id, tc.micros, tc.refusals, tc.ok)
		}
	}
	for _, tc := range []struct {
		name     string
		resendOf int64
		refusals int
		legacy   bool
		want     string
	}{
		{"a notice", 0, 0, false, "legion-outbox:11:1797665400123456"},
		{"a timestamped copy", 7, 0, false, "legion-outbox:7:1797665400123456"},
		{"a legacy copy", 7, 0, true, "legion-outbox:7"},
		{"a legacy copy after one refusal", 7, 1, true, "legion-outbox:7:1797665400123456:r1"},
		{"a legacy copy after two refusals", 7, 2, true, "legion-outbox:7:1797665400123456:r2"},
		{"an original notice with no copy identity", 0, 0, true, "legion-outbox:11:1797665400123456"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := OutboxRow{ID: 11, CreatedAt: time.UnixMicro(1797665400123456), Refusals: tc.refusals}
			got, err := SendKey(row, Notice{ResendOf: tc.resendOf}, "legion", tc.legacy)
			if err != nil || got != tc.want {
				t.Fatalf("SendKey = %q (%v), want %q", got, err, tc.want)
			}
		})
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
	refused := AfterRefusals(key, 3)
	for _, tc := range []struct {
		key   string
		token claim.Token
		want  bool
	}{
		{key, own, true},
		{"envoy.role.forward." + key, own, true},
		{before, own, true},
		{"envoy.role.forward." + before, own, true},
		{refused, own, true},
		{"envoy.role.forward." + refused, own, true},
		{refused, other, false},
		{key, other, false},
		{before, other, false},
		{key, "", false},
		{"legion-update-ask:" + string(own) + ":71:", own, false},
		{"legion-update-ask:" + string(own) + ":71:0", own, false},
		{"legion-update-ask:" + string(own) + ":71:05", own, false},
		{"legion-update-ask:" + string(own) + ":0:" + micros, own, false},
		{"legion-update-ask:" + string(own) + ":071", own, false},
		{"legion-update-ask:" + string(own) + ":71:" + micros + ":8", own, false},
		{"legion-update-ask:" + string(own) + ":71:" + micros + ":r0", own, false},
		{"legion-update-ask:" + string(own) + ":71:" + micros + ":r", own, false},
		{"legion-update-ask:" + string(own) + ":71:" + micros + ":r01", own, false},
		{refused + ":r2", own, false},
		{refused + ":x", own, false},
		{before + ":r1", own, false},
		{"legion-update-ask:" + string(own) + ":x", own, false},
	} {
		if got := IsUpdateAskKey(tc.token, tc.key); got != tc.want {
			t.Errorf("IsUpdateAskKey(%q, %q) = %t, want %t", tc.token, tc.key, got, tc.want)
		}
	}
}
