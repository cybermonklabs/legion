package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAKnownSessionBucketLostUnderARunningListenerIsNamedOnceAndFailsNoTick(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		bucket   string
		optional bool
	}{
		{bus.KnownSessionBucket, true},
		{bus.SessionBucket, false},
	} {
		t.Run(row.bucket, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			bustest.ProvisionURL(t, uri, 1)
			known, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, uri), session.WithKnownSessionReplicas(1))
			if err != nil {
				t.Fatalf("open the known-session store: %v", err)
			}
			t.Cleanup(known.StopWatch)
			if !testwait.Holds(10*time.Second, 50*time.Millisecond, known.Opened) {
				t.Fatal("control: the store never opened its bucket, so this test says nothing about a bucket lost under an open store")
			}
			operator := testnats.Connect(t, uri)
			js, err := operator.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			if err := js.DeleteKeyValue(row.bucket); err != nil {
				t.Fatalf("delete the %s bucket under the running store: %v", row.bucket, err)
			}

			logs := &cmdtest.LockedBuffer{}
			logger := logging.NewWithWriter("test-machine", logs)
			missing := &missingBuckets{}
			for range 2 {
				checkMonitoredBuckets(context.Background(), logger, js, listenerCopiedBuckets(false), known, missing)
			}
			if names := missing.list(); !slices.Equal(names, []string{row.bucket}) {
				t.Fatalf("missing after two ticks = %v, want [%s]: /healthz names what this holds", names, row.bucket)
			}
			errorLines := countLogLines(logs.String(), "ERROR", missingBucketLine)
			warnLines := countLogLines(logs.String(), "WARN", optionalBucketMissingLine)
			if !row.optional {
				if missing.err() == nil || errorLines != 2 || warnLines != 0 {
					t.Fatalf("control: two ticks over %s missing = tick error %v, %d ERROR and %d WARN lines, want a tick error, 2 and 0", row.bucket, missing.err(), errorLines, warnLines)
				}
				return
			}
			if err := missing.err(); err != nil || errorLines != 0 || warnLines != 1 {
				t.Fatalf("two ticks over the known-session bucket missing = tick error %v, %d ERROR and %d WARN lines, want none, 0 and 1", err, errorLines, warnLines)
			}
			ctx := t.Context()
			record := session.KnownSession{
				SessionID: "ses_lost_bucket",
				Principal: "principal-a",
				Topics:    []string{"notifications.team.lost"},
			}
			admission, err := known.AdmitRegistration(ctx, record.SessionID, record.Principal, nil, nil)
			if !errors.Is(err, session.ErrKnownSessionsUnavailable) {
				t.Fatalf("a registration's admission over the lost bucket = %v, want %v", err, session.ErrKnownSessionsUnavailable)
			}
			if err := known.RecordRegistrationWithin(ctx, admission, record, nil); !errors.Is(err, session.ErrKnownSessionsUnavailable) {
				t.Fatalf("a registration's write over the lost bucket = %v, want %v", err, session.ErrKnownSessionsUnavailable)
			}
			if err := known.RecordWithin(ctx, session.KnownSession{SessionID: record.SessionID, Topics: record.Topics}, nil); err != nil {
				t.Fatalf("an interest change's write over the lost bucket = %v, want nil: the store writes nothing and its caller is answered", err)
			}
			if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("the known-session bucket after the write = %v, want it still missing: nothing creates it", err)
			}
		})
	}
}
