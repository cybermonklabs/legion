//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// An auth replica built before the list scans no list from the row, so its view of the row is this
// build's view of the row without it.
func TestAnAuthServiceFromBeforeTheListAdmitsOnlyTheReleasedOperatorUnderOne(t *testing.T) {
	t.Parallel()
	now := time.Now()
	signer := newHoldSigner(t)
	stub := &holdStub{}
	beforeTheList := func(ctx context.Context) (natshold.Reading, bool, error) {
		reading, found, err := stub.read(ctx)
		reading.PausedConsumers = nil
		return reading, found, err
	}
	deps := func(read func(context.Context) (natshold.Reading, bool, error)) Deps {
		return Deps{
			ServiceToken: serviceTokens(map[string]platformToken{
				"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(10 * time.Minute)},
				"listener-token": {account: listenerAccount, issued: now, expiry: now.Add(10 * time.Minute)},
			}),
			Now:  func() time.Time { return now },
			Hold: NewHoldView(read, signer.HoldKeys, nil, nil),
		}
	}
	older, current := deps(beforeTheList), deps(stub.read)
	requireRefused := func(deps Deps, label string) {
		t.Helper()
		_, err := Decide(t.Context(), deps, holdServices, serviceRequest("listener-token"))
		var refused *Refusal
		require.True(t, errors.As(err, &refused), "the listener was admitted under a held row")
		require.Equal(t, label, refused.Label)
	}
	requireOperator := func(deps Deps, want natsgrant.Permissions) {
		t.Helper()
		operator, err := Decide(t.Context(), deps, holdServices, serviceRequest("operator-token"))
		require.NoError(t, err)
		require.Equal(t, want, operator.Grant)
	}

	stub.set(rowOf(signer.reading(t, 3, natsgrant.OperatorPhaseHeld, "hold-1")))
	for _, deps := range []Deps{older, current} {
		requireRefused(deps, labelHeld)
		requireOperator(deps, noTagOperatorGrant(t, natsgrant.OperatorPhaseHeld))
	}

	paused := signedrecord.PausedConsumer{Stream: bus.Stream, Consumer: "clickhouse-notifications"}
	stub.set(rowOf(signer.reading(t, 4, natsgrant.OperatorPhaseHeld, "hold-1", paused)))
	requireRefused(current, labelHeld)
	wantPaused := withPublish(natsgrant.Operator(natsgrant.OperatorPhaseHeld, paused), globalSourceAdditions(t))
	requireOperator(current, wantPaused)
	requireRefused(older, labelHoldUnknown)
	requireOperator(older, natsgrant.Operator(natsgrant.OperatorPhaseReleased))
}

func TestTheHeldOperatorResumesOnlyTheConsumersItsRowLists(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	const listed, other, otherStream = "clickhouse-notifications", "delivery-events", "EXAMPLE_OTHER"
	pause := func(stream, consumer string) string { return "$JS.API.CONSUMER.PAUSE." + stream + "." + consumer }
	paused := func(stream, consumer string) bool {
		t.Helper()
		var info struct {
			Paused bool `json:"paused"`
		}
		require.NoError(t, json.Unmarshal(succeeds(t, admin, "$JS.API.CONSUMER.INFO."+stream+"."+consumer, nil).raw, &info))
		return info.Paused
	}
	consumers := []struct{ stream, consumer string }{{bus.Stream, listed}, {bus.Stream, other}, {otherStream, listed}}
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: otherStream, Subjects: []string{"example.other.>"}, Storage: nats.MemoryStorage})
	for _, c := range consumers {
		_, err := js.AddConsumer(c.stream, &nats.ConsumerConfig{Durable: c.consumer, AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
		succeeds(t, admin, pause(c.stream, c.consumer), map[string]any{"pause_until": time.Now().Add(time.Hour)})
		require.True(t, paused(c.stream, c.consumer))
	}

	signer, stub := newHoldSigner(t), &holdStub{}
	settings := serviceSettings(t, url, keys)
	settings.Services = holdServices
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, Hold: NewHoldView(stub.read, signer.HoldKeys, nil, nil)}, Decide)
	resume := map[string]any{"pause_until": time.Now().Add(-time.Minute)}

	stub.set(rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseHeld, "hold-1")))
	operator := connectService(t, url, hourLong(operatorAccount), natsgrant.OperatorInbox)
	operator.refused(t, pause(bus.Stream, listed), resume)
	for generation, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseReleased} {
		stub.set(rowOf(signer.reading(t, uint64(generation+2), phase, "hold-1", signedrecord.PausedConsumer{Stream: bus.Stream, Consumer: listed})))
		operator.reconnect(t)
		for _, c := range consumers {
			operator.refused(t, pause(c.stream, c.consumer), resume)
			require.True(t, paused(c.stream, c.consumer), "the operator resumed %s/%s outside held", c.stream, c.consumer)
		}
	}

	stub.set(rowOf(signer.reading(t, 4, natsgrant.OperatorPhaseHeld, "hold-2", signedrecord.PausedConsumer{Stream: bus.Stream, Consumer: listed})))
	operator.reconnect(t)
	operator.refused(t, pause(bus.Stream, other), resume)
	operator.refused(t, pause(otherStream, listed), resume)
	succeeds(t, operator.Conn, pause(bus.Stream, listed), resume)
	testwait.Eventually(t, "the listed consumer to be resumed", func() bool { return !paused(bus.Stream, listed) })
	require.True(t, paused(bus.Stream, other), "the operator resumed a consumer its row does not list")
	require.True(t, paused(otherStream, listed), "the operator resumed the listed name on another stream")
}
