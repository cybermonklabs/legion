package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The known-session bucket deleted under a running listener, the one copied bucket a listener
// serves without (optionalCopiedBucket): the self-health monitor's ticks hold it missing, so
// /healthz names it as 200 "degraded", but they log it once at WARN and never missingBucketLine at
// ERROR, which pages, and fail no tick (missingBuckets.err). They do so on a tracker with no
// topology report and on the tracker main attaches, which carries one; there the report also
// names the bucket's stream missing and envoy_topology_store_missing reads 1 for it. A
// registration's admission and write both answer session.ErrKnownSessionsUnavailable. An interest
// change's write answers nil and writes nothing, and nothing creates the bucket. The control is
// the same two ticks over the session bucket deleted instead: missingBucketLine at ERROR at each
// tick, and a failed tick. Beside a topology report, once provisioning makes either bucket again
// (testnats.ProvisionedConn, as the provisioning step applies the table), the next tick clears
// what it held, the report and the gauge.
// The known-session rows fail if the listener treats its bucket the same way, or if the store
// returns bus.ErrBucketMissing instead of ErrKnownSessionsUnavailable, which would make the
// registration route return 503.
func TestAKnownSessionBucketLostUnderARunningListenerIsNamedOnceAndFailsNoTick(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		bucket   string
		optional bool
		topology bool
	}{
		{bus.KnownSessionBucket, true, true},
		{bus.KnownSessionBucket, true, false},
		{bus.SessionBucket, false, true},
		{bus.SessionBucket, false, false},
	} {
		tracker := "bare tracker"
		if row.topology {
			tracker = "topology report"
		}
		t.Run(row.bucket+", "+tracker, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			bustest.ProvisionURL(t, uri, 1)
			known, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, uri))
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
			missing, registry := &missingBuckets{}, metrics.New()
			if row.topology {
				missing = &missingBuckets{topology: newListenerTopology(listenerTopologyStores(false)), sessionAge: &deployedSessionAge{}}
				missing.topology.registerMetrics(registry)
			}
			tick := func() {
				checkMonitoredBuckets(context.Background(), logger, js, listenerCopiedBuckets(false), known, missing)
			}
			for range 2 {
				tick()
			}
			if names := missing.list(); !slices.Equal(names, []string{row.bucket}) {
				t.Fatalf("missing after two ticks = %v, want [%s]: /healthz names what this holds", names, row.bucket)
			}
			stream := "KV_" + row.bucket
			if row.topology {
				report, observed := missing.topology.snapshot()
				if !observed || len(report.Missing) != 1 {
					t.Fatalf("topology report after two ticks = %+v (observed %t), want %s missing alone", report, observed, stream)
				}
				requireTopologyMissing(t, report, stream, "missing")
				requireTopologyMetric(t, registry, "envoy_topology_store_missing", `store="`+stream+`"`, "1")
			}
			// provisioned has provisioning make the deleted bucket again, and checks that the next
			// tick clears what the tracker, its topology report and its gauge held.
			provisioned := func() {
				t.Helper()
				testnats.ProvisionedConn(t, operator, testnats.WithReplicas(1), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap), testnats.WithoutSessionConsumersBucket())
				tick()
				report, _ := missing.topology.snapshot()
				if names := missing.list(); len(names) != 0 || len(report.Missing) != 0 || missing.err() != nil {
					t.Fatalf("a tick after provisioning made %s again = missing %v, topology missing %+v, tick error %v, want nothing missing", row.bucket, names, report.Missing, missing.err())
				}
				requireTopologyMetric(t, registry, "envoy_topology_store_missing", `store="`+stream+`"`, "0")
			}
			errorLines := countLogLines(logs.String(), "ERROR", missingBucketLine)
			warnLines := countLogLines(logs.String(), "WARN", optionalBucketMissingLine)
			if !row.optional {
				if missing.err() == nil || errorLines != 2 || warnLines != 0 {
					t.Fatalf("control: two ticks over %s missing = tick error %v, %d ERROR and %d WARN lines, want a tick error, 2 and 0", row.bucket, missing.err(), errorLines, warnLines)
				}
				if row.topology {
					provisioned()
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
			if row.topology {
				provisioned()
			}
		})
	}
}
