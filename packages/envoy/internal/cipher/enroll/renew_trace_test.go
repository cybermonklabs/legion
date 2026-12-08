//go:build cipher_renew_trace

package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
)

func TestRenewTraceCapacityAndPartialSnapshot(t *testing.T) {
	t.Parallel()
	s := &renewalTraceStore{origin: time.Now(), active: 1}
	for n := range renewalTraceCapacity + 7 {
		s.add(renewalTraceRecord{id: "enrollment", ordinal: uint64(n + 1), event: "entry", at: s.origin})
	}
	var output bytes.Buffer
	s.flush(slog.New(logging.NewCloudHandler(&output)))
	lines := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
	if len(lines) != renewalTraceCapacity+1 {
		t.Fatalf("flushed %d lines, want %d", len(lines), renewalTraceCapacity+1)
	}
	for n, line := range lines {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if n == renewalTraceCapacity {
			if r["event"] != "footer" || r["dropped"] != "7" || r["active"] != "1" || r["records"] != strconv.Itoa(renewalTraceCapacity) {
				t.Fatalf("partial footer = %v", r)
			}
		} else if r["ordinal"] != strconv.Itoa(n+1) {
			t.Fatalf("record %d overwritten: %v", n, r)
		}
	}
	if !s.sealed {
		t.Fatal("flush did not seal the snapshot")
	}
	s.add(renewalTraceRecord{event: "end"})
	if s.used != renewalTraceCapacity || s.dropped != 8 {
		t.Fatalf("late event changed first records or lost its loss count: used=%d dropped=%d", s.used, s.dropped)
	}
}

func TestRenewTraceRealRenewRecordsExactIssuedExpiryAndReturns(t *testing.T) {
	// Not parallel: this test replaces the process-wide renewalTraces store.
	old := renewalTraces
	renewalTraces = &renewalTraceStore{origin: time.Now()}
	t.Cleanup(func() { renewalTraces = old })
	rig := newPodRenewalRig(t)
	token := mintPodToken(t, rig.issuer, rig.key, renewAccount, renewPodUID)
	renewal, err := rig.svc.Renew(context.Background(), rig.id, token)
	if err != nil {
		t.Fatal(err)
	}
	if !renewal.LeaseExpires.Equal(rig.lease(t)) {
		t.Fatal("actual answered and stored expiry differ")
	}
	if _, err := rig.svc.Renew(context.Background(), rig.id, "not-a-token"); err == nil {
		t.Fatal("actual invalid-token renewal unexpectedly succeeded")
	}
	s := renewalTraces
	if s.active != 0 || s.used != 6 {
		t.Fatalf("actual Renew lifecycle: active=%d stages=%d, want 0 and 6", s.active, s.used)
	}
	entry, exec, commit, end := s.records[0], s.records[1], s.records[2], s.records[3]
	if entry.event != "entry" || exec.event != "exec" || commit.event != "commit" || end.event != "end" || exec.class != "ok" || commit.class != "ok" {
		t.Fatalf("actual renewal stages: %v %v %v %v", entry.event, exec.event, commit.event, end.event)
	}
	if !exec.issued.Add(rig.svc.Lease).Truncate(time.Microsecond).Equal(renewal.LeaseExpires) || !exec.expires.Equal(renewal.LeaseExpires) {
		t.Fatal("trace did not retain the exact issuance sample used for the actual expiry")
	}
	if exec.issued.Before(entry.at) || exec.at.Before(exec.issued) || commit.at.Before(exec.at) || end.at.Before(commit.at) {
		t.Fatal("actual renewal monotonic stages are out of order")
	}
	var output bytes.Buffer
	FlushRenewalTrace(slog.New(logging.NewCloudHandler(&output)))
	var found map[string]any
	for line := range strings.Lines(output.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["event"] == "exec" {
			found = fields
		}
	}
	if found["issued_wall_ns"] != renewalNS(exec.issued.UnixNano()) || found["expires_ns"] != renewalNS(renewal.LeaseExpires.UnixNano()) || found["issued_mono_ns"] == "" {
		t.Fatalf("flushed issuance lost precision or monotonic time: %v", found)
	}
	if strings.Contains(output.String(), token) || strings.Contains(output.String(), "not-a-token") {
		t.Fatal("observer retained a credential")
	}
}
