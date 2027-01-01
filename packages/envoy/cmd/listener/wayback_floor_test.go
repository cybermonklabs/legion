//go:build multiprocess

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const waybackSession = "ses_wayback_mailbox"

type waybackFloor struct {
	Name      string
	Created   time.Time
	AckFloor  jetstream.SequenceInfo
	Delivered jetstream.SequenceInfo
}

type waybackRig struct {
	server    *testnats.Granted
	seed      string
	js        jetstream.JetStream
	publisher *bus.Client
	dispatch  *bus.Client
	db        *dispatchstore.Store
	gate      *dispatchstore.ControllerDeliveryGate
	plain     string
	relayed   *waybackRelays
}

type waybackRelays struct {
	mu   sync.Mutex
	seqs []uint64
}

func (r *waybackRelays) since(n int) []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seqs[min(n, len(r.seqs)):])
}

func (r *waybackRelays) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.seqs)
}

// On the way back from this build to a released listener (ENVOY_LISTENER_OLD_BINARY, built from
// legion-envoy-v70.0.0 or legion-envoy-v82.0.0), the released listener owns the session mailbox under
// the cluster listener's grant, and this build's Dispatch delivers an inventory-only historical copy
// through the floor-only process (envoy-listener serve-historical-mail-floor, this build, under the
// same grant). Each row runs once with no floor-only process, where the delivery is UNKNOWN and binds
// nothing, then with it, where the copy is delivered once, the repeat reports it already delivered and
// the mailbox's consumer keeps its name, creation time, acknowledgement floor and delivered position.
// The released listener then starts again: it relays the replacement, and the session must not get
// the original as well. A later pair of copies near their expiry is delivered earliest first, before
// the first one expires.
// The rows are the first window, where no listener of this build ever served, and the way back after
// a listener of this build served the mailbox. Without ENVOY_LISTENER_OLD_BINARY the test skips.
func TestTheWayBackDeliversHistoricalMailBesideAReleasedListenerThroughTheFloorOnlyProcess(t *testing.T) {
	old := os.Getenv("ENVOY_LISTENER_OLD_BINARY")
	if old == "" {
		t.Skip("ENVOY_LISTENER_OLD_BINARY names no released listener to go back to")
	}
	for _, row := range []struct {
		name    string
		tServed bool
	}{
		{name: "first window with no listener of this build", tServed: false},
		{name: "after a listener of this build served the mailbox", tServed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := startWaybackRig(t)
			if row.tServed {
				current := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build")
				mpWaitActive(t, current, 30*time.Second)
				rig.enableAtomicPublish(t)
				current.registerNATS(t, nil, waybackSession)
				rig.requireTaken(t, rig.publishPlain(t, "this-build"))
				current.Terminate(t)
				current.WaitExit(t, "SIGTERM")
			}
			previous := mpStartPod(t, old, rig.server.AdminURL, "pod-released")
			mpWaitActive(t, previous, 30*time.Second)
			if row.tServed {
				rig.requireAtomicPublish(t, "after the released listener started on the stream this build's listener served")
			} else {
				rig.enableAtomicPublish(t)
			}
			previous.registerNATS(t, nil, waybackSession)
			rig.requireTaken(t, rig.publishPlain(t, "released"))
			previous.Terminate(t)
			previous.WaitExit(t, "SIGTERM")

			copySeq := rig.plantAside(t, "ACME-71")
			report := rig.inventory(t)
			rig.requireCustodyRow(t, report.StreamID, copySeq)
			before := rig.floor(t)

			last := rig.lastSeq(t)
			_, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(report.StreamID, copySeq))
			require.ErrorIs(t, err, dispatchstore.ErrHistoricalDispatchMailUnknown, "with no floor-only process the delivery must be UNKNOWN")
			require.Equal(t, last, rig.lastSeq(t), "an UNKNOWN delivery must publish nothing")
			var bound bool
			require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
				select permit_id is not null or operator_quarantined_at is not null from historical_dispatch_mail
				where stream_id = $1 and stream_sequence = $2`, report.StreamID, copySeq).Scan(&bound))
			require.False(t, bound, "an UNKNOWN delivery must bind no permit")

			rig.startFloorOnly(t)
			replacement := rig.requireDelivered(t, report.StreamID, copySeq)
			require.Equal(t, before, rig.floor(t), "the floor-only process and the delivery must not move the released listener's consumer")

			seen := rig.relayed.count()
			restored := mpStartPod(t, old, rig.server.AdminURL, "pod-released-again")
			mpWaitActive(t, restored, 30*time.Second)
			restored.registerNATS(t, nil, waybackSession)
			relayed := testwait.Until(t, "the released listener started again to relay the replacement", func() ([]uint64, bool) {
				relayed := rig.relayed.since(seen)
				return relayed, slices.Contains(relayed, replacement)
			})
			rig.requireTaken(t, replacement)
			t.Logf("WAYBACK-RESTART the released listener started again relayed %v: original %d, replacement %d", relayed, copySeq, replacement)
			if slices.Contains(relayed, copySeq) {
				t.Errorf("the released listener started again relayed the replayed original %d beside its replacement %d: the session got the message twice", copySeq, replacement)
			}
			restored.Terminate(t)
			restored.WaitExit(t, "SIGTERM")

			first, second := rig.plantAside(t, "ACME-72"), rig.plantAside(t, "ACME-73")
			firstStored, err := rig.publisher.StoredCopyAt(t.Context(), first)
			require.NoError(t, err)
			const keep = 45 * time.Second
			rig.expireAfter(t, keep)
			deadline := firstStored.Time.Add(keep)
			report = rig.inventory(t)
			rig.requireCustodyRow(t, report.StreamID, first)
			rig.requireCustodyRow(t, report.StreamID, second)
			held := rig.floor(t)
			rig.requireDelivered(t, report.StreamID, first)
			require.True(t, time.Now().Before(deadline), "the earliest copy was delivered after its expiry at %s", deadline)
			rig.requireDelivered(t, report.StreamID, second)
			require.Equal(t, held, rig.floor(t), "the deliveries near expiry must not move the released listener's consumer")
		})
	}
}

func startWaybackRig(t *testing.T) *waybackRig {
	t.Helper()
	listenerSeed, listenerPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	asUser := func(key string, grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{Public: key, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	server := testnats.StartGranted(t,
		asUser(listenerPublic, natsgrant.Listener(mpMachine, storeWords)),
		asUser(dispatchPublic, natsgrant.Dispatch(mpMachine, storeWords)),
	)
	bustest.ProvisionURL(t, server.AdminURL, 1)
	mpSeeds.Store(server.AdminURL, listenerSeed)
	t.Cleanup(func() { mpSeeds.Delete(server.AdminURL) })
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	relayed := &waybackRelays{}
	_, err = admin.Subscribe(bus.DeliverSubject(waybackSession), func(msg *nats.Msg) {
		if seq, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64); err == nil {
			relayed.mu.Lock()
			relayed.seqs = append(relayed.seqs, seq)
			relayed.mu.Unlock()
		}
		for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
			_ = admin.Publish(msg.Reply, []byte(word))
		}
		_ = admin.Flush()
	})
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	db := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(db.Pool)
	dispatch := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))...)
	serveControllerDeliveryAuthority(t, dispatch, gate)
	return &waybackRig{
		server: server, seed: listenerSeed, js: js,
		publisher: bustest.Client(t, server.AdminURL, answeredClient(t, bus.WithEnvironment(testnats.SeedOnly("")))...),
		dispatch:  dispatch, db: db, gate: gate, plain: cmdtest.Build(t, "envoy-listener"), relayed: relayed,
	}
}

func (rig *waybackRig) enableAtomicPublish(t *testing.T) {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, info.Config.Metadata[bus.StreamIDMetadataKey], "the listener made %s with no stream identity", bus.Stream)
	info.Config.AllowAtomicPublish = true
	_, err = rig.js.UpdateStream(t.Context(), info.Config)
	require.NoError(t, err)
}

func (rig *waybackRig) requireAtomicPublish(t *testing.T, when string) {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	require.True(t, info.Config.AllowAtomicPublish, "%s lost allow_atomic %s", bus.Stream, when)
}

func (rig *waybackRig) expireAfter(t *testing.T, keep time.Duration) {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	info.Config.MaxAge = keep
	info.Config.Duplicates = min(info.Config.Duplicates, keep)
	_, err = rig.js.UpdateStream(t.Context(), info.Config)
	require.NoError(t, err)
}

func (rig *waybackRig) publishPlain(t *testing.T, event string) uint64 {
	t.Helper()
	before := rig.lastSeq(t)
	require.NoError(t, rig.publisher.Publish(contracts.Envelope{
		EventID: "wayback-" + event, Source: "agent", SourceEventID: "wayback-" + event,
		Topic: contracts.LegacyAgentSubject(waybackSession), DedupeKey: "wayback." + event, IssuedAt: contracts.NowMillis(),
		PayloadSummary: "way back message " + event, TraceID: "trace-wayback-" + event,
	}))
	stored, err := rig.publisher.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(waybackSession))
	require.NoError(t, err)
	require.Greater(t, stored.Sequence, before)
	return stored.Sequence
}

func (rig *waybackRig) requireTaken(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, "the mailbox's consumer to acknowledge the message the listener relayed", func() (uint64, bool) {
		floor, ok := rig.floorIf(t)
		return floor.AckFloor.Stream, ok && floor.AckFloor.Stream >= seq
	})
}

func (rig *waybackRig) plantAside(t *testing.T, issue string) uint64 {
	t.Helper()
	payload, key := servingDispatchAside(t, waybackSession, issue)
	ack, err := storeServingDispatchSend(t, rig.publisher, contracts.AgentSendEnvelope(waybackSession, key, contracts.Message{
		Source: "dispatch", Text: "Please take this manuscript.", Payload: payload,
	}))
	require.NoError(t, err)
	require.False(t, ack.Duplicate)
	return ack.Sequence
}

func (rig *waybackRig) inventory(t *testing.T) inventoryFixtureReport {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), rig.plain, "inventory-historical-controller-mail")
	cmd.Env = []string{"NATS_URLS=" + rig.server.URL(), "NATS_NKEY_SEED=" + rig.seed, "ENVOY_MACHINE_ID=" + mpMachine}
	output, err := cmd.Output()
	var stderr []byte
	if exited, ok := err.(*exec.ExitError); ok {
		stderr = exited.Stderr
	}
	require.NoError(t, err, "%s\n%s", output, stderr)
	var report inventoryFixtureReport
	require.NoError(t, json.Unmarshal(output, &report), "%s", output)
	require.Equal(t, "complete", report.Status, "%s", output)
	return report
}

func (rig *waybackRig) requireCustodyRow(t *testing.T, streamID string, seq uint64) {
	t.Helper()
	var pending bool
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select delivered_sequence is null from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		streamID, seq).Scan(&pending), "the inventory recorded no custody row for sequence %d", seq)
	require.True(t, pending)
}

func (rig *waybackRig) startFloorOnly(t *testing.T) {
	t.Helper()
	cmd := exec.Command(rig.plain, "serve-historical-mail-floor")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"NATS_URLS=" + rig.server.URL(), "NATS_NKEY_SEED=" + rig.seed, "ENVOY_MACHINE_ID=" + mpMachine}
	process := cmdtest.Start(t, "the floor-only process", cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the floor-only process:\n%s", process.Output.String())
		}
	})
	testwait.Until(t, "the floor-only process's ready line", func() (string, bool) {
		select {
		case <-process.Exited:
			return process.Output.String(), true
		default:
		}
		return process.Output.String(), strings.Contains(process.Output.String(), "historical mailbox floor ready")
	})
	require.Contains(t, process.Output.String(), "historical mailbox floor ready", "the floor-only process exited before its ready line")
}

func (rig *waybackRig) requireDelivered(t *testing.T, streamID string, seq uint64) uint64 {
	t.Helper()
	result, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(streamID, seq))
	require.NoError(t, err)
	require.False(t, result.AlreadyDelivered)
	require.Greater(t, result.Sequence, seq)
	stored, err := rig.publisher.StoredCopyAt(t.Context(), result.Sequence)
	require.NoError(t, err)
	require.Equal(t, contracts.LegacyAgentSubject(waybackSession), stored.Subject)
	var delivered uint64
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select delivered_sequence from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		streamID, seq).Scan(&delivered))
	require.Equal(t, result.Sequence, delivered)
	last := rig.lastSeq(t)
	again, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(streamID, seq))
	require.NoError(t, err)
	require.True(t, again.AlreadyDelivered)
	require.Equal(t, result.Sequence, again.Sequence)
	require.Equal(t, last, rig.lastSeq(t), "the repeated delivery must publish nothing")
	return result.Sequence
}

func waybackDelivery(streamID string, seq uint64) dispatchstore.HistoricalDispatchMailDelivery {
	return dispatchstore.HistoricalDispatchMailDelivery{
		StreamID: streamID, Sequence: seq, Operator: "wayback-fixture-operator",
		AuthorizationKind: "owner-disposition", AuthorizationRef: "dispatch://ACME-71/comment/5b0f7f0e-52d9-4a55-9d5e-1f0a0c3c6e21",
	}
}

func (rig *waybackRig) lastSeq(t *testing.T) uint64 {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	return info.State.LastSeq
}

func (rig *waybackRig) floorIf(t *testing.T) (waybackFloor, bool) {
	t.Helper()
	name, ok := bus.SessionConsumerName(waybackSession)
	require.True(t, ok)
	consumer, err := rig.js.Consumer(t.Context(), bus.Stream, name)
	if err != nil {
		return waybackFloor{}, false
	}
	info, err := consumer.Info(t.Context())
	if err != nil {
		return waybackFloor{}, false
	}
	return waybackFloor{Name: info.Name, Created: info.Created, AckFloor: info.AckFloor, Delivered: info.Delivered}, true
}

func (rig *waybackRig) floor(t *testing.T) waybackFloor {
	t.Helper()
	floor, ok := rig.floorIf(t)
	require.True(t, ok, "the mailbox has no consumer named %s", waybackSession)
	return floor
}
