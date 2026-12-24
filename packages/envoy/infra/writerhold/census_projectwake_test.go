package writerhold

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// A held census keeps each Legion daemon's project wake durable, legion-go-<P>-wake-project, under
// both its names, the first and the first followed by %2, unchanged, as the daemon opens it (a pull
// consumer with explicit acknowledgement from a start sequence over its project's wake lane), when
// a --daemon-consumer names each with that lane: notifications.legion.<token>.wake for a public
// project and private.<P>.notifications.legion.<token>.wake for a private one
// (listenerwire.ProjectWakeSubject). The configuration decides, not the name: a durable of that name
// over its project's other lane is removed, naming its filter subjects. The control is the same
// census without those --daemon-consumer inputs, which removes each durable, naming that its name
// matches no declared consumer.
func TestHoldTheCensusKeepsEachProjectsWakeDurable(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }

	// A private project's durable exists only on a stream that captures the private wake lane.
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		stream, err := js.Stream(ctx, bus.Stream)
		require.NoError(t, err)
		config := stream.CachedInfo().Config
		if privateLane := "private.*.notifications.legion.*.wake"; !slices.Contains(config.Subjects, privateLane) {
			config.Subjects = append(config.Subjects, privateLane)
			_, err = js.UpdateStream(ctx, config)
			require.NoError(t, err)
		}
	})

	type durable struct{ name, filter string }
	lane := func(project string, private bool) string {
		subject, err := listenerwire.ProjectWakeSubject(project, private)
		require.NoError(t, err)
		return subject
	}
	var kept []durable
	for _, p := range []struct {
		project string
		private bool
	}{{"PUB", false}, {"PRIV", true}} {
		first := "legion-go-" + p.project + "-wake-project"
		for _, name := range []string{first, first + "%2"} {
			kept = append(kept, durable{name, lane(p.project, p.private)})
		}
	}
	declaredMix := durable{"legion-go-MIX-wake-project", lane("MIX", true)}
	plantedMix := durable{declaredMix.name, lane("MIX", false)}

	listener, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]), nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	ljs, err := jetstream.New(listener)
	require.NoError(t, err)
	for _, d := range append(append([]durable(nil), kept...), plantedMix) {
		_, err = ljs.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
			Durable: d.name, FilterSubject: d.filter, AckPolicy: jetstream.AckExplicitPolicy, AckWait: 30 * time.Second,
			DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: 1,
		})
		require.NoError(t, err, "setup: %s", d.name)
	}
	listener.Close()

	info := func(name string) (*jetstream.ConsumerInfo, error) {
		t.Helper()
		nc, err := h.s.ConnectOperator(ctx)
		require.NoError(t, err)
		defer nc.Close()
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		consumer, err := js.Consumer(ctx, bus.Stream, name)
		if err != nil {
			return nil, err
		}
		return consumer.CachedInfo(), nil
	}
	before := map[string]*jetstream.ConsumerInfo{}
	for _, d := range kept {
		before[d.name], err = info(d.name)
		require.NoError(t, err, "setup: %s", d.name)
	}
	census := func(id string, declared ...durable) (int, string) {
		args := []string{"census"}
		if id != "" {
			args = append(args, "--hold", id, "--family", "session")
		}
		for _, d := range declared {
			args = append(args, "--daemon-consumer", d.name+"="+d.filter)
		}
		code, stdout, _ := h.streamsRunWith(stub, noStores, args...)
		return code, stdout
	}

	// The first census sets its hold and stops at its convert check; the session family's cutover
	// row is then written done under that hold.
	code, _ := census("")
	require.Equal(t, 1, code, "the census before the family is converted")
	id := h.row().HoldID
	_, err = h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)

	code, stdout := census(id, append(append([]durable(nil), kept...), declaredMix)...)
	require.Equal(t, 1, code, "the census that removes MIX's durable over its public lane")
	require.Contains(t, stdout, fmt.Sprintf("FAIL %s consumer %s: named for %s, but its filter subjects are [%s], want [%s]",
		bus.Stream, plantedMix.name, plantedMix.name, plantedMix.filter, declaredMix.filter))
	require.Contains(t, stdout, fmt.Sprintf("CHANGED %s consumer %s: removed", bus.Stream, plantedMix.name))
	_, err = info(plantedMix.name)
	require.ErrorIs(t, err, jetstream.ErrConsumerNotFound, "the census kept a durable whose filter is not its declared one")
	for _, d := range kept {
		require.NotContains(t, stdout, d.name+":", "the census named a declared durable")
		after, err := info(d.name)
		require.NoError(t, err, "the census removed %s", d.name)
		require.Equal(t, before[d.name].Created, after.Created, "the census made %s again", d.name)
		require.Equal(t, before[d.name].Config, after.Config, "%s", d.name)
		require.Equal(t, before[d.name].Delivered, after.Delivered, "%s", d.name)
		require.Equal(t, before[d.name].AckFloor, after.AckFloor, "%s", d.name)
	}

	code, stdout = census(id)
	require.Equal(t, 1, code, "control: the census without the project wake durables' inputs")
	for _, d := range kept {
		require.Contains(t, stdout, fmt.Sprintf("FAIL %s consumer %s: its name matches no declared consumer", bus.Stream, d.name),
			"control: the census did not name %s", d.name)
		_, err := info(d.name)
		require.ErrorIs(t, err, jetstream.ErrConsumerNotFound, "control: a census without its input kept %s", d.name)
	}
}
