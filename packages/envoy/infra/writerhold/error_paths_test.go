package writerhold

import (
	"context"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// errorPathData reads physical stream state through monitoring, not through the operator's
// grant or the hold row being tested. Every protected R3 stream must be present on every member,
// with the same incarnation, sequence range, message count and byte count on all three.
// It remains usable after the unknown-row case deletes the broker's row.
type errorPathState struct {
	Messages uint64 `json:"messages"`
	Bytes    uint64 `json:"bytes"`
	FirstSeq uint64 `json:"first_seq"`
	LastSeq  uint64 `json:"last_seq"`
}

type errorPathStream struct {
	Name    string         `json:"name"`
	Created time.Time      `json:"created"`
	State   errorPathState `json:"state"`
}

func errorPathData(t *testing.T, h *heldStack) map[string]errorPathStream {
	t.Helper()
	var data map[string]errorPathStream
	testwait.Eventually(t, "every protected stream's physical state agrees on every member", func() bool {
		var first map[string]errorPathStream
		for i := range h.s.Cluster.Servers {
			monitor, stop, err := h.op.Hub.Monitor(t.Context(), holdtest.Pod(i))
			if err != nil {
				return false
			}
			var answer struct {
				Accounts []struct {
					Streams []errorPathStream `json:"stream_detail"`
				} `json:"account_details"`
			}
			err = monitor.Get(t.Context(), "/jsz?accounts=true&streams=true", &answer)
			stop()
			if err != nil {
				return false
			}
			now := map[string]errorPathStream{}
			for _, account := range answer.Accounts {
				for _, stream := range account.Streams {
					if isProtectedStream(t.Context(), stream.Name) {
						now[stream.Name] = stream
					}
				}
			}
			for _, name := range streamset.HoldStreams() {
				if stream, ok := now[name]; !ok || stream.Created.IsZero() {
					return false
				}
			}
			if first == nil {
				first = now
			} else if !maps.Equal(first, now) {
				return false
			}
		}
		data = first
		return true
	})
	return data
}

func newErrorPathStack(t *testing.T) *heldStack {
	t.Helper()
	h := newHeldStack(t)
	h.seedProtectedStreams()
	listener, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]), nats.NoReconnect())
	require.NoError(t, err)
	js, err := jetstream.New(listener)
	require.NoError(t, err)
	_, err = js.Publish(t.Context(), "$KV."+bus.SessionBucket+".error-path-sentinel", []byte("protected before the refused operation"))
	require.NoError(t, err)
	listener.Close()
	h.awaitStreamLeaders()
	return h
}

// The unaware replica admits a real ordinary listener under held, then leaves. The listener's
// granted connection survives; an enforcing replica is back before Report. Thus only the
// ordinary connection, not the unaware replica's name or an admitted probe, causes this refusal.
// Removing Report.Run's persistent-unresolved-connection refusal makes requireRefusal fail.
func TestHoldStopsWhenAnOrdinaryClientIsAdmittedDuringTheHold(t *testing.T) {
	h := newErrorPathStack(t)
	ctx := rowContext(t)
	before := errorPathData(t, h)
	render, err := Precondition(ctx, h.op.Hub.Host)
	require.NoError(t, err)
	declared, err := Discover(ctx, h.op.Hub)
	require.NoError(t, err)
	id := h.prepared(holdrecord.WorkflowBucketsCreate)
	h.heldWithoutTheSteps(id)
	for _, server := range h.s.Cluster.Servers {
		server.Stop(t)
		server.Start(t)
	}
	h.s.Cluster.AwaitReady(t)
	h.s.Auth.Close()
	off := h.s.StartReplica(t, holdtest.ReplicaConfig{NoHoldRead: true})
	listener, err := connectListener(h.s)
	require.NoError(t, err, "the controllable replica must actually admit the ordinary client while held")
	defer listener.Close()
	off.Close()
	h.s.StartReplica(t, holdtest.ReplicaConfig{})
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	defer nc.Close()
	_, err = (Report{Hub: h.op.Hub, Declared: declared, AuthUser: render.AuthUser, Wait: (&waits{}).wait}).Run(ctx, nc)
	requireRefusal(t, err, StepReport, "stayed listed across two readings", "listener/")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.Equal(t, before, errorPathData(t, h), "the refused report changed protected data")
}

// KeepProcess acknowledges the last pod's eviction without restarting its nats-server.
// Removing Restart.proveOnce's same-id refusal changes the required step/message (or passes),
// so this test cannot pass merely because Report later catches the same missing restart.
func TestHoldStopsWhenAServerRestartIsSkipped(t *testing.T) {
	h := newErrorPathStack(t)
	before := errorPathData(t, h)
	id := h.prepared(holdrecord.WorkflowBucketsCreate)
	h.s.Kube.KeepProcess(2)
	_, err := Set(rowContext(t), h.s.Records, h.op, id, "last restart omitted", nil, nil, nil)
	requireRefusal(t, err, StepProof, holdtest.Pod(2), "kept its step-1 id")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.Equal(t, holdrecord.StateStop, h.lastEntry(id).State)
	require.Equal(t, before, errorPathData(t, h), "the incomplete restart changed protected data")
}

// The bucket is full with discard-new, so the server refuses the barrier publish.
// ReadBucket returns that publish error without running the deletion callback or changing
// protected data.
//
// The full bucket is made under a setup hold of its own, released before the hold under test is
// prepared, as TestHoldStopsOnAnAllowedServerOriginatedWrite makes its republish. The session
// consumers' records are no copied bucket, so no phase of natsgrant.Operator holds a
// STREAM.UPDATE of their stream; the held grant's STREAM.DELETE.* and STREAM.CREATE of it remake it
// with a one-message limit, and its $KV. keys take the sentinel that fills it.
func TestHoldStopsWhenAStreamBarrierIsSkipped(t *testing.T) {
	h := newErrorPathStack(t)
	ctx := rowContext(t)
	stream := kvStreamPrefix + bus.SessionConsumersBucket
	setup := h.prepared(holdrecord.WorkflowStreamsUpdate)
	h.heldWithoutTheSteps(setup)
	seed, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	seedJS, err := jetstream.New(seed)
	require.NoError(t, err)
	current, err := seedJS.Stream(ctx, stream)
	require.NoError(t, err, "read %s", stream)
	full := current.CachedInfo().Config
	full.MaxMsgs = 1
	full.Discard = jetstream.DiscardNew
	require.NoError(t, seedJS.DeleteStream(ctx, stream), "setup: delete %s to remake it", stream)
	_, err = seedJS.CreateStream(ctx, full)
	require.NoError(t, err, "setup: make %s with one message", stream)
	_, err = seedJS.Publish(ctx, "$KV."+bus.SessionConsumersBucket+".error-path-sentinel", []byte("keep this value"))
	require.NoError(t, err)
	seed.Close()
	h.s.Release(t, setup)
	id := h.prepared(holdrecord.WorkflowBucketsCreate)
	h.heldWithoutTheSteps(id)
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	before := errorPathData(t, h)
	called := false
	err = ReadBucket(ctx, nc, bus.SessionConsumersBucket, id, func(ctx context.Context) error {
		called = true
		return js.DeleteStream(ctx, stream)
	})
	requireUnknown(t, err, StepBarrier, "the bucket barrier of "+bus.SessionConsumersBucket, "attempt 1 of 3")
	require.ErrorContains(t, err, "holdrecord: the barrier put to $KV."+bus.SessionConsumersBucket+".hold.barrier")
	var publishErr *jetstream.APIError
	require.ErrorAs(t, err, &publishErr)
	require.Contains(t, publishErr.Description, "maximum messages exceeded")
	require.False(t, called, "the read ran without an acknowledged barrier")
	require.Equal(t, before, errorPathData(t, h), "a failed barrier changed protected data")
}

// The callback is a real protected-stream deletion, not a no-op. These schedules exercise both
// RunHeld error exits: failed Set, and failed Admit after an operator connected while held.
// Ignoring either error in RunHeld either reaches the deletion or loses the exact refusal below.
func TestHoldRunsNoCallbackAfterAFailedProof(t *testing.T) {
	for _, name := range []string{"unknown_row", "unenforcing_replica", "incomplete_restart", "unsupported_topology"} {
		t.Run(name, func(t *testing.T) {
			h := newErrorPathStack(t)
			ctx := rowContext(t)
			id := h.prepared(holdrecord.WorkflowBucketsCreate)
			before := errorPathData(t, h)
			switch name {
			case "unknown_row":
				h.heldWithoutTheSteps(id)
				connect := h.op.Connect
				h.op.Connect = func(ctx context.Context) (*nats.Conn, error) {
					nc, err := connect(ctx)
					if err == nil {
						_, err = h.s.Broker.Pool.Exec(ctx, `delete from nats_hold`)
						if err != nil {
							nc.Close()
						}
					}
					return nc, err
				}
			case "unenforcing_replica":
				connect := h.op.Connect
				calls := 0
				h.op.Connect = func(ctx context.Context) (*nats.Conn, error) {
					calls++
					if calls == 2 { // Set finished preflight and moved the real row to held.
						h.s.Auth.Close()
						h.s.StartReplica(t, holdtest.ReplicaConfig{NoHoldRead: true})
					}
					return connect(ctx)
				}
			case "incomplete_restart":
				h.s.Kube.KeepProcess(2)
			case "unsupported_topology":
				cm, err := h.s.Kube.Client.CoreV1().ConfigMaps(holdtest.Namespace).Get(ctx, holdtest.ConfigMap, metav1.GetOptions{})
				require.NoError(t, err)
				cm.Data["nats.conf"] = strings.Replace(cm.Data["nats.conf"], `"http_port": 8222,`,
					`"websocket": {"port": 8080, "no_tls": true, "authorization": {"user": "ws", "password": "x"}}, "http_port": 8222,`, 1)
				_, err = h.s.Kube.Client.CoreV1().ConfigMaps(holdtest.Namespace).Update(ctx, cm, metav1.UpdateOptions{})
				require.NoError(t, err)
			}
			called := false
			_, err := RunHeld(ctx, h.s.Records, h.op, HeldCommand{
				Workflow: holdrecord.WorkflowBucketsCreate, Command: "buckets create", HoldID: id,
				Reason: "refuse before the callback",
				Change: func(ctx context.Context, nc *nats.Conn, _ string) (map[string]Change, map[string]string, error) {
					called = true
					js, err := jetstream.New(nc)
					if err != nil {
						return nil, nil, err
					}
					return nil, nil, js.DeleteStream(ctx, kvStreamPrefix+bus.SessionBucket)
				},
			}, io.Discard)
			switch name {
			case "unknown_row":
				var refusal *holdrecord.RouteError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, "no_row", refusal.Code)
			case "unenforcing_replica":
				requireRefusal(t, err, StepProbe, "admitted the hold's probe under a held row")
			case "incomplete_restart":
				requireRefusal(t, err, StepProof, holdtest.Pod(2), "kept its step-1 id")
			case "unsupported_topology":
				requireRefusal(t, err, StepPreflight, "websocket")
			}
			require.False(t, called, "RunHeld called Change after %s failed", name)
			require.Equal(t, before, errorPathData(t, h), "failed proof %s changed protected data", name)
		})
	}
}

// A protected stream is allowed to republish onto another protected bucket. No new message is
// sent while this setting exists: both the preflight and the writer census must refuse the
// possibility before a held command can mutate. Removing serverWriters fails the preflight's
// exact-step assertion; removing writersInside fails the census's refusal assertion.
func TestHoldStopsOnAnAllowedServerOriginatedWrite(t *testing.T) {
	h := newErrorPathStack(t)
	ctx := rowContext(t)
	setup := h.prepared(holdrecord.WorkflowStreamsUpdate)
	h.heldWithoutTheSteps(setup)
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	stream := kvStreamPrefix + bus.SessionBucket
	updateStream(t, js, stream, func(cfg *jetstream.StreamConfig) {
		cfg.RePublish = &jetstream.RePublish{Source: "$KV." + bus.SessionBucket + ".republish-input", Destination: "$KV." + bus.SessionConsumersBucket + ".injected"}
	})
	nc.Close()
	h.s.Release(t, setup)
	before := errorPathData(t, h)
	id := h.prepared(holdrecord.WorkflowBucketsCreate)
	t.Run("preflight", func(t *testing.T) {
		_, err := Set(ctx, h.s.Records, h.op, id, "server-originated writer", nil, nil, nil)
		requireRefusal(t, err, StepPreflight, stream, "republish")
		require.Equal(t, natsgrant.OperatorPhasePrepare, h.row().Phase)
		require.Equal(t, before, errorPathData(t, h))
	})
	t.Run("census", func(t *testing.T) {
		h.heldWithoutTheSteps(id)
		nc, err := h.s.ConnectOperator(ctx)
		require.NoError(t, err)
		defer nc.Close()
		_, err = TakeCensus(ctx, nc, streamset.HoldStreams(), nil)
		requireRefusal(t, err, StepCensus, stream, "republish", "protected subject")
		require.Equal(t, before, errorPathData(t, h))
	})
}
