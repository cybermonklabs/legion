package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

const refusalsTestMachine = "box-refusals"

// The refusals bucket keeps a record for the stream's duplicate window, as long as a copy of its
// message can come again: the open creates it at that age, and raises a bucket an earlier build
// made at the listener state bucket's 20 minutes.
func TestTheRefusalsBucketKeepsARecordForTheStreamsDuplicateWindow(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if _, err := openRefusals(t.Context(), conn, 1, listenerStateRequestWait); err != nil {
		t.Fatalf("open the absent refusals bucket: %v", err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	stream := "KV_" + bus.RefusalsBucket
	info, err := js.StreamInfo(stream)
	if err != nil || info.Config.MaxAge != contracts.DeliveryDuplicateWindow {
		t.Fatalf("%s after the create: %v (%v), want an age of %s", stream, info, err, contracts.DeliveryDuplicateWindow)
	}
	earlier := info.Config
	earlier.MaxAge = listenerStateMaxAge
	if _, err := js.UpdateStream(&earlier); err != nil {
		t.Fatalf("shorten %s to the listener state bucket's age: %v", stream, err)
	}
	if _, err := openRefusals(t.Context(), conn, 1, listenerStateRequestWait); err != nil {
		t.Fatalf("open the shortened refusals bucket: %v", err)
	}
	if info, err := js.StreamInfo(stream); err != nil || info.Config.MaxAge != contracts.DeliveryDuplicateWindow {
		t.Fatalf("%s after the open: %v (%v), want its age raised to %s", stream, info, err, contracts.DeliveryDuplicateWindow)
	}
}

// refusalsSubject reports whether entry, a subject of a grant, is one of the refusals bucket's.
func refusalsSubject(entry string) bool {
	return strings.Contains(entry, "KV_"+bus.RefusalsBucket) || strings.HasPrefix(entry, "$KV."+bus.RefusalsBucket+".")
}

// openRefusalLedgerAs opens the refusal ledger as refusalsTestMachine's pod does, on a connection
// as a user that holds grant, and answers it with the buckets the keeper was handed and the log.
func openRefusalLedgerAs(t *testing.T, grant testnats.Grant) (dedupe.Refusals, []string, *logtest.Buffer) {
	t.Helper()
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	conn, err := testnats.ConnectSeed(t, granted.URL(), seed)
	if err != nil {
		t.Fatalf("connect as %s's user: %v", refusalsTestMachine, err)
	}
	t.Cleanup(conn.Close)
	logs := &logtest.Buffer{}
	var kept []string
	ledger := refusalLedgerOn(t.Context(), conn, 1, refusalsTestMachine, func(bucket string) { kept = append(kept, bucket) }, logging.NewWithWriter("test", logs))
	return ledger, kept, logs
}

// endOneRefusedMessage refuses and then takes one message through a unit relay over ledger, and
// answers how many refused_message_end events it emitted and how many it counted as unshared.
func endOneRefusedMessage(t *testing.T, ledger dedupe.Refusals) (events int, unshared int64) {
	t.Helper()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	m.cfg.refusals = ledger
	met := metrics.New()
	m.cfg.relayRefusalEventsUnshared = met.NewCounter("test_relay_refusal_events_unshared", "test")
	const sessionID, token = "ses_refusals_grant", "TOKENOFTHEGRANTEDREFUSAL0007"
	heldUnitFrame(m, &relayRun{sessionID: sessionID, startID: 1}, token, "stream-1", 7, 1)
	replyUnit(m, sessionID, token, "refused:busy")
	replyUnit(m, sessionID, token, relayReplyDone)
	awaitRelayWrites(t, m)
	return len(linesIn(logs.String(), refusedMessageEndRecord, nil)),
		max(counterValue(t, string(met.Text("test_relay_refusal_events_unshared")), "test_relay_refusal_events_unshared"), 0)
}

// A pod whose NATS user lacks the refusals bucket's grant, as in the window before a grant rollout
// reaches it, still starts and still emits: it keeps its refusals in its own process, logs the
// refusal at ERROR naming the bucket and the grant, hands the keeper nothing, and counts each
// event it emits as unshared, since another pod may emit the same message's end. Under the
// machine's whole grant the pod shares the bucket, has the keeper keep it, and counts nothing.
func TestAPodWhoseGrantLacksTheRefusalsBucketKeepsItsRefusalsInProcess(t *testing.T) {
	t.Parallel()
	t.Run("without the bucket's grant", func(t *testing.T) {
		t.Parallel()
		grant := testnats.ListenerGrant(t, refusalsTestMachine)
		grant.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish.Allow), refusalsSubject)
		ledger, kept, logs := openRefusalLedgerAs(t, grant)
		if !refusalLedgerUnshared(ledger) || len(kept) != 0 {
			t.Fatalf("the ledger is %T with the keeper handed %v, want the pod's own and nothing kept", ledger, kept)
		}
		lines := linesIn(logs.String(), refusalsRefusedLine, map[string]any{"bucket": bus.RefusalsBucket, "grant": listenerGrant})
		if len(lines) != 1 || lines[0]["level"] != "ERROR" {
			t.Fatalf("the open logged %v, want one ERROR naming the bucket and the grant:\n%s", lines, logs.String())
		}
		if events, unshared := endOneRefusedMessage(t, ledger); events != 1 || unshared != 1 {
			t.Fatalf("the pod emitted %d events and counted %d unshared, want one of each", events, unshared)
		}
	})
	t.Run("under the machine's grant", func(t *testing.T) {
		t.Parallel()
		ledger, kept, _ := openRefusalLedgerAs(t, testnats.ListenerGrant(t, refusalsTestMachine))
		if _, shared := ledger.(*dedupe.KVRefusals); !shared || !slices.Equal(kept, []string{bus.RefusalsBucket}) {
			t.Fatalf("the ledger is %T with the keeper handed %v, want the machine's bucket, kept", ledger, kept)
		}
		if events, unshared := endOneRefusedMessage(t, ledger); events != 1 || unshared != 0 {
			t.Fatalf("the pod emitted %d events and counted %d unshared, want one event and none unshared", events, unshared)
		}
	})
}
