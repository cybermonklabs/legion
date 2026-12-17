package consumerage_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/consumerage"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// durable and filters are ClickHouse's durable of the notification stream and its filter subjects,
// with the configuration the listener gives it (startRig).
const durable = "clickhouse-notifications"

var filters = []string{
	"notifications.dispatch.>",
	"notifications.legion.*.state",
	"notifications.legion.*.worker",
	"notifications.github.>",
	"notifications.envoy.refused_message_end",
}

// probeInbox is the probe's reply prefix, the one subject its grant subscribes.
const probeInbox = "_INBOX_consumer_age"

// probeGrant is the consumer-age service's grant: the info and the stored-message read of each
// stream ClickHouse reads, and the info of ClickHouse's durable on it.
func probeGrant() testnats.Grant {
	var publish []string
	for _, read := range []struct{ stream, durable string }{{bus.Stream, durable}, {"ENVOY_CI_EVENTS", "clickhouse-ci"}} {
		publish = append(publish,
			"$JS.API.STREAM.INFO."+read.stream,
			"$JS.API.STREAM.MSG.GET."+read.stream,
			"$JS.API.CONSUMER.INFO."+read.stream+"."+read.durable)
	}
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: publish},
		Subscribe: testnats.GrantRules{Allow: []string{probeInbox + ".>"}},
	}
}

// noGrant is the probe's grant removed: a deny of every subject overrides the allow, and an empty
// allow would allow everything.
var noGrant = testnats.Grant{
	Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{">"}},
	Subscribe: testnats.GrantRules{Allow: []string{probeInbox + ".>"}},
}

// rig is a JetStream server holding the notification stream and ClickHouse's durable on it, and
// the command running against it as a static user holding probeGrant, on a clock the test sets.
type rig struct {
	server   *testnats.Granted
	public   string
	js       jetstream.JetStream
	consumer jetstream.Consumer
	clock    atomic.Pointer[time.Time]
	log      syncBuffer
	client   *http.Client
	url      string
}

func startRig(t *testing.T) *rig {
	t.Helper()
	ctx := testwait.Context(t)
	seed, public := testnats.User(t)
	r := &rig{public: public}
	r.server = testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: probeGrant()})
	var err error
	r.js, err = jetstream.New(testnats.Connect(t, r.server.AdminURL))
	require.NoError(t, err)
	_, err = r.js.CreateStream(ctx, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
	})
	require.NoError(t, err)
	r.consumer, err = r.js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable:        durable,
		AckPolicy:      jetstream.AckExplicitPolicy,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
		ReplayPolicy:   jetstream.ReplayInstantPolicy,
		MaxDeliver:     -1,
		MaxAckPending:  10_000,
		AckWait:        time.Minute,
		FilterSubjects: filters,
	})
	require.NoError(t, err)

	seedFile := filepath.Join(t.TempDir(), "probe.seed")
	require.NoError(t, os.WriteFile(seedFile, []byte(seed+"\n"), 0o600))
	start := time.Now()
	r.clock.Store(&start)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	r.client = &http.Client{Transport: transport}
	run, stop := context.WithCancel(context.Background())
	exited := make(chan int, 1)
	go func() {
		exited <- consumerage.Command(run, []string{
			"--servers", r.server.URL(), "--seed-file", seedFile,
			"--consumer", bus.Stream + "/" + durable, "--listen", "127.0.0.1:0",
		}, &r.log, func() time.Time { return *r.clock.Load() })
	}()
	t.Cleanup(func() {
		stop()
		require.Equal(t, 0, testwait.Receive(t, "the probe's exit", exited), r.log.String())
	})
	address := testwait.Until(t, "the probe to serve /metrics", func() (string, bool) {
		_, after, found := strings.Cut(r.log.String(), "serving /metrics on ")
		if !found {
			return "", false
		}
		address, _, whole := strings.Cut(after, "\n")
		return address, whole
	})
	r.url = "http://" + address + "/metrics"
	return r
}

// publish stores a message on subject and returns the time the stream stored it.
func (r *rig) publish(t *testing.T, subject string) time.Time {
	t.Helper()
	ctx := testwait.Context(t)
	ack, err := r.js.Publish(ctx, subject, []byte("{}"))
	require.NoError(t, err)
	stream, err := r.js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	stored, err := stream.GetMsg(ctx, ack.Sequence)
	require.NoError(t, err)
	return stored.Time
}

// acknowledge takes the durable's next n messages and acknowledges each, and returns once the
// durable's floor stands at the last of them.
func (r *rig) acknowledge(t *testing.T, n int) {
	t.Helper()
	ctx := testwait.Context(t)
	var last uint64
	for left := n; left > 0; {
		require.NoError(t, ctx.Err(), "%d of %d messages were never delivered", left, n)
		batch, err := r.consumer.Fetch(left, jetstream.FetchMaxWait(5*time.Second))
		require.NoError(t, err)
		for msg := range batch.Messages() {
			meta, err := msg.Metadata()
			require.NoError(t, err)
			require.NoError(t, msg.DoubleAck(ctx))
			last = meta.Sequence.Stream
			left--
		}
		require.NoError(t, batch.Error())
	}
	testwait.Until(t, "the durable's floor to reach the last message acknowledged", func() (uint64, bool) {
		info, err := r.consumer.Info(ctx)
		require.NoError(t, err)
		return info.AckFloor.Stream, info.AckFloor.Stream == last
	})
}

// floorPoint is what the hub's exporter reads of the durable at one moment of a test's story: its
// acknowledgement floor, and the messages it has not settled (num_pending + num_ack_pending).
type floorPoint struct {
	at      time.Time
	floor   uint64
	waiting uint64
}

// point reads the durable's floor once it counts waiting messages unsettled: the server counts a
// stored message as pending only once it has signalled the durable, after the publish's ack.
func (r *rig) point(t *testing.T, at time.Time, waiting uint64) floorPoint {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "the durable to count its unsettled messages", func() (floorPoint, bool) {
		info, err := r.consumer.Info(ctx)
		require.NoError(t, err)
		read := floorPoint{at: at, floor: info.AckFloor.Stream, waiting: info.NumPending + uint64(info.NumAckPending)}
		return read, read.waiting == waiting
	})
}

// v212Fires evaluates at at the alert rule this probe replaces,
// changes(max(nats_consumer_ack_floor_stream_seq)[24h:5m]) == 0 and
// (nats_consumer_num_pending + nats_consumer_num_ack_pending) > 0, over trace, whose points are in
// time order and each hold their values until the next, as the exporter's series do.
func v212Fires(trace []floorPoint, at time.Time) bool {
	valueAt := func(when time.Time) (floorPoint, bool) {
		var value floorPoint
		found := false
		for _, point := range trace {
			if !point.at.After(when) {
				value, found = point, true
			}
		}
		return value, found
	}
	now, found := valueAt(at)
	if !found || now.waiting == 0 {
		return false
	}
	changes, seen, last := 0, false, uint64(0)
	for step := int(24*time.Hour/(5*time.Minute)) - 1; step >= 0; step-- {
		point, found := valueAt(at.Add(-time.Duration(step) * 5 * time.Minute))
		if !found {
			continue
		}
		if seen && point.floor != last {
			changes++
		}
		seen, last = true, point.floor
	}
	return changes == 0
}

// sample is one scrape's answer for the durable: its age, when a sample of it was served, and
// read_ok.
type sample struct {
	age    float64
	hasAge bool
	readOK float64
}

// scrape sets the probe's clock to at and reads /metrics once.
func (r *rig) scrape(t *testing.T, at time.Time) sample {
	t.Helper()
	r.clock.Store(&at)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.url, nil)
	require.NoError(t, err)
	response, err := r.client.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, string(body))
	series := `{stream="` + bus.Stream + `",consumer="` + durable + `"} `
	var got sample
	readOKs := 0
	for _, line := range strings.Split(string(body), "\n") {
		if value, found := strings.CutPrefix(line, "envoy_consumer_oldest_unacked_age_seconds"+series); found {
			require.False(t, got.hasAge, "two age samples of the durable:\n%s", body)
			got.age, err = strconv.ParseFloat(value, 64)
			require.NoError(t, err)
			got.hasAge = true
		}
		if value, found := strings.CutPrefix(line, "envoy_consumer_age_read_ok"+series); found {
			readOKs++
			got.readOK, err = strconv.ParseFloat(value, 64)
			require.NoError(t, err)
		}
	}
	require.Equal(t, 1, readOKs, "the scrape holds no one read_ok sample of the durable:\n%s", body)
	return got
}

// Five messages stored at T, the first two acknowledged at T + 24 h 50 min, read at T + 25 h: the
// oldest unacknowledged message, the third, is 25 hours old though the floor moved 10 minutes ago.
// Control: the rule this probe replaces stays quiet on the same trace, since the floor changed
// within its 24 hours, so this backlog is one the old measure misses.
func TestAMovingFloorInFrontOfA25HourOldBacklogReads25Hours(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	var stored [5]time.Time
	for i := range stored {
		stored[i] = r.publish(t, "notifications.dispatch.LINUX-1.comment")
	}
	at := stored[2]
	var trace []floorPoint
	var ages []float64
	read := func(when time.Time, waiting uint64) {
		trace = append(trace, r.point(t, when, waiting))
		got := r.scrape(t, when)
		require.Equal(t, 1.0, got.readOK)
		require.True(t, got.hasAge)
		ages = append(ages, got.age)
	}
	read(at, 5)
	r.acknowledge(t, 2)
	read(at.Add(24*time.Hour+50*time.Minute), 3)
	read(at.Add(25*time.Hour), 3)
	require.Equal(t, []float64{
		at.Sub(stored[0]).Seconds(),
		(24*time.Hour + 50*time.Minute).Seconds(),
		(25 * time.Hour).Seconds(),
	}, ages, "the ages read at T, at T + 24 h 50 min and at T + 25 h")
	require.False(t, v212Fires(trace, at.Add(25*time.Hour)), "the old rule fires on this trace, so the trace does not show what it misses")
}

// One message stored and acknowledged at T; 30 hours later a new message stored, read 5 s after it:
// the age is 5 s. T is 30 hours before the first message's stored time, since a stream stores each
// message at the server's present, and an acknowledged message's stored time is read nowhere.
// Control: the rule this probe replaces fires on the same trace, since the floor has not moved for
// 30 hours while one message waits.
func TestAFreshMessageAfter30IdleHoursReadsSeconds(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	first := r.publish(t, "notifications.legion.legion.state")
	r.acknowledge(t, 1)
	at := first.Add(-30 * time.Hour)
	trace := []floorPoint{r.point(t, at, 0)}
	idle := r.scrape(t, at)
	second := r.publish(t, "notifications.legion.legion.state")
	readAt := second.Add(5 * time.Second)
	trace = append(trace, r.point(t, second, 1), r.point(t, readAt, 1))
	fresh := r.scrape(t, readAt)
	require.Equal(t, []sample{{age: 0, hasAge: true, readOK: 1}, {age: 5, hasAge: true, readOK: 1}}, []sample{idle, fresh},
		"the samples read at T and 5 s after the new message")
	require.True(t, v212Fires(trace, readAt), "the old rule stays quiet on this trace, so the trace does not show its false alarm")
}

// A durable that has acknowledged every message reads an age of 0, read_ok 1. With the probe's
// grant removed, its read is refused: read_ok reads 0 and no age is served, so a probe that cannot
// read never reads as a clean 0.
func TestAnEmptyDurableReadsZeroAndAProbeWithoutItsGrantServesNoAge(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	r.publish(t, "notifications.github.acme.widgets.issue.1.comment")
	last := r.publish(t, "notifications.github.acme.widgets.issue.1.comment")
	r.acknowledge(t, 2)
	at := last.Add(time.Minute)
	require.Equal(t, sample{age: 0, hasAge: true, readOK: 1}, r.scrape(t, at), "the empty durable's sample")
	r.server.Regrant(t, testnats.GrantedUser{Public: r.public, Grant: noGrant})
	require.Equal(t, sample{readOK: 0}, r.scrape(t, at), "the sample of a probe without its grant")
	require.Contains(t, r.log.String(), `Permissions Violation for Publish to "$JS.API.CONSUMER.INFO.`+bus.Stream+"."+durable+`"`)
}

// A message above the floor on a subject no filter of the durable takes is not the oldest
// unacknowledged message: the oldest is the first one a filter takes, and of those taken by two
// filters, the lower sequence.
func TestAMessageNoFilterTakesIsNotTheOldestUnacknowledged(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	untaken := r.publish(t, "notifications.agent.ses_probe")
	oldest := r.publish(t, "notifications.dispatch.LINUX-2.comment")
	r.publish(t, "notifications.github.acme.widgets.pull.2.review")
	require.True(t, untaken.Before(oldest), "the stream stored the first two messages at one time, so their ages cannot tell them apart")
	require.Equal(t, sample{age: time.Hour.Seconds(), hasAge: true, readOK: 1}, r.scrape(t, oldest.Add(time.Hour)))
}

// syncBuffer is the probe's log, which its scrapes and nats.go's callbacks write while the test
// reads it.
type syncBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}
