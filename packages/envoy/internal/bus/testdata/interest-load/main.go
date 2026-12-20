// Command interest-load measures what each way of letting GitHub CI copies leave early costs the
// notification stream's publishers, on a stream shaped like production's:
//
//   - interest: interest retention, with a durable over every subject but CI copies (the retention
//     durable's shape) and a CI reader that acknowledges every CI copy;
//   - ttl: limits retention with per-message TTLs allowed, every CI copy published with
//     Nats-TTL 12h, and the same CI reader.
//
// It runs its own three nats-server 2.15.4 servers in a cluster in this process, three copies of
// the stream as production keeps, fills it with -stored messages of -payload bytes, and makes
// -consumers session-like consumers, each over one subject of its own. Each session consumer's ack
// floor lies -lag messages behind the stream's last message, drawn log-uniformly between 100 and
// -stored (so about 0.68 of them lie within the 100,000 messages nats-server scans under the
// stream's write lock on a delete of an interest stream; nats-server 2.15.4 server/consumer.go
// cleanupNoInterestMessages). The first -active of them receive one publish in ten and acknowledge
// each one they get. For each rate of -rates it then publishes at that rate for -for, one in ten
// a CI copy and one in ten to an active session, while it deletes an idle session consumer every
// -delete-every and makes it again at the stream's end, as a session stop and a new session do.
// It prints, for each retention and rate, the publishes made, the publish acknowledgement times,
// the session acknowledgement times, the delete times, and the slowest deletes with their lag.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

const stream = "LOAD"

type settings struct {
	stored, consumers, active, payload int
	rates                              []float64
	length, deleteEvery                time.Duration
	seed                               uint64
}

func main() {
	var s settings
	var rates, retentions string
	flag.IntVar(&s.stored, "stored", 2_500_000, "messages stored before the measurement")
	flag.IntVar(&s.consumers, "consumers", 873, "session-like consumers, each over one subject of its own")
	flag.IntVar(&s.active, "active", 50, "session consumers that receive publishes and acknowledge them")
	flag.IntVar(&s.payload, "payload", 512, "bytes of each message")
	flag.StringVar(&rates, "rates", "11.8,70.9", "publishes a second, one measurement each")
	flag.DurationVar(&s.length, "for", 2*time.Minute, "how long each rate is measured")
	flag.DurationVar(&s.deleteEvery, "delete-every", 3100*time.Millisecond, "how often an idle session consumer is deleted and made again")
	flag.StringVar(&retentions, "retentions", "interest,ttl", "the retentions measured, in order")
	flag.Uint64Var(&s.seed, "seed", 1, "the seed of the lags and the subjects")
	flag.Parse()
	for _, r := range strings.Split(rates, ",") {
		rate, err := strconv.ParseFloat(r, 64)
		if err != nil || rate <= 0 {
			fail("rate %q: %v", r, err)
		}
		s.rates = append(s.rates, rate)
	}
	for _, retention := range strings.Split(retentions, ",") {
		measure(retention, s)
	}
}

// measure runs one retention on a cluster of its own, so the two retentions share no server state.
func measure(retention string, s settings) {
	root, err := os.MkdirTemp("", "interest-load-")
	if err != nil {
		fail("store: %v", err)
	}
	defer os.RemoveAll(root)
	servers, urls := startCluster(3, root)
	defer func() {
		for _, server := range servers {
			server.Shutdown()
		}
	}()
	nc, err := nats.Connect(strings.Join(urls, ","), nats.MaxReconnects(-1))
	if err != nil {
		fail("connect: %v", err)
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(time.Minute), nats.PublishAsyncMaxPending(4000))
	if err != nil {
		fail("jetstream: %v", err)
	}
	cfg := &nats.StreamConfig{Name: stream, Subjects: []string{"load.>"}, MaxAge: 72 * time.Hour, Replicas: 3}
	switch retention {
	case "interest":
		cfg.Retention = nats.InterestPolicy
	case "ttl":
		cfg.Retention = nats.LimitsPolicy
		cfg.AllowMsgTTL = true
	default:
		fail("retention %q: want interest or ttl", retention)
	}
	retry("create the stream", func() error { _, err := js.AddStream(cfg); return err })
	// The CI reader, and under interest the retention durable's shape, exist before any message,
	// so interest retention stores what they cover.
	add(js, &nats.ConsumerConfig{Durable: "ci-reader", FilterSubject: "load.github.ci.>", AckPolicy: nats.AckExplicitPolicy})
	if retention == "interest" {
		add(js, &nats.ConsumerConfig{Durable: "keep", FilterSubjects: []string{"load.other.>", "load.agent.>"}, AckPolicy: nats.AckExplicitPolicy, MaxDeliver: -1})
	}
	began := time.Now()
	body := make([]byte, s.payload)
	for i := range s.stored {
		if _, err := js.PublishAsync("load.other."+strconv.Itoa(i%64), body); err != nil {
			fail("store %d: %v", i, err)
		}
		if i%4000 == 3999 {
			select {
			case <-js.PublishAsyncComplete():
			case <-time.After(5 * time.Minute):
				fail("store: no acknowledgement in 5 minutes at %d", i)
			}
		}
	}
	<-js.PublishAsyncComplete()
	info, err := js.StreamInfo(stream)
	if err != nil {
		fail("stream info: %v", err)
	}
	fmt.Printf("%s: stored %d messages (%d bytes) in %s\n", retention, info.State.Msgs, info.State.Bytes, time.Since(began).Round(time.Second))

	rng := rand.New(rand.NewPCG(s.seed, 0))
	last := info.State.LastSeq
	floors := make([]uint64, s.consumers)
	inside := 0
	began = time.Now()
	for i := range s.consumers {
		lag := uint64(10)
		if i >= s.active {
			lag = uint64(math.Exp(rng.Float64()*(math.Log(float64(s.stored))-math.Log(100)) + math.Log(100)))
		}
		lag = min(lag, last-1)
		if lag < 100_000 {
			inside++
		}
		floors[i] = last - lag
		add(js, session(i, floors[i]+1))
	}
	fmt.Printf("%s: made %d session consumers in %s; %d with an ack floor within 100,000 messages of the end\n",
		retention, s.consumers, time.Since(began).Round(time.Second), inside)

	for _, rate := range s.rates {
		run(js, retention, rate, s, floors, rng)
	}
	if err := js.DeleteStream(stream); err != nil {
		fmt.Fprintf(os.Stderr, "delete the stream: %v\n", err)
	}
}

// session is session consumer i, its ack floor at start-1.
func session(i int, start uint64) *nats.ConsumerConfig {
	return &nats.ConsumerConfig{
		Durable: "s-" + strconv.Itoa(i), FilterSubject: "load.agent." + strconv.Itoa(i),
		AckPolicy: nats.AckExplicitPolicy, DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: start,
	}
}

type deleted struct {
	lag  uint64
	took time.Duration
}

type samples struct {
	mu      sync.Mutex
	acks    []time.Duration
	deletes []deleted
}

func run(js nats.JetStreamContext, retention string, rate float64, s settings, floors []uint64, rng *rand.Rand) {
	ctx, cancel := context.WithTimeout(context.Background(), s.length)
	defer cancel()
	// The delete loop draws from a source of its own: a rand.Rand is not safe for two goroutines.
	pick := rand.New(rand.NewPCG(s.seed, uint64(rate*10)))
	var got samples
	var wg sync.WaitGroup
	pull := func(durable, subject string) {
		sub, err := js.PullSubscribe(subject, durable, nats.Bind(stream, durable))
		if err != nil {
			fail("bind %s: %v", durable, err)
		}
		defer sub.Unsubscribe()
		for ctx.Err() == nil {
			msgs, err := sub.Fetch(16, nats.MaxWait(time.Second))
			if err != nil && !errors.Is(err, nats.ErrTimeout) && !errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			for _, m := range msgs {
				start := time.Now()
				if err := m.AckSync(nats.Context(ctx)); err == nil {
					got.mu.Lock()
					got.acks = append(got.acks, time.Since(start))
					got.mu.Unlock()
				}
			}
		}
	}
	for i := range s.active {
		wg.Go(func() { pull("s-"+strconv.Itoa(i), "load.agent."+strconv.Itoa(i)) })
	}
	wg.Go(func() { pull("ci-reader", "load.github.ci.>") })
	wg.Go(func() {
		// -delete-every 0 deletes nothing: the control that tells a delete's stall from the cost
		// of the publishes and acknowledgements alone.
		if s.deleteEvery <= 0 {
			return
		}
		tick := time.NewTicker(s.deleteEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			info, err := js.StreamInfo(stream)
			if err != nil {
				continue
			}
			i := s.active + pick.IntN(len(floors)-s.active)
			lag := info.State.LastSeq - floors[i]
			start := time.Now()
			if err := js.DeleteConsumer(stream, "s-"+strconv.Itoa(i)); err != nil {
				fmt.Fprintf(os.Stderr, "delete s-%d: %v\n", i, err)
				continue
			}
			took := time.Since(start)
			got.mu.Lock()
			got.deletes = append(got.deletes, deleted{lag: lag, took: took})
			got.mu.Unlock()
			floors[i] = info.State.LastSeq
			add(js, session(i, floors[i]+1))
		}
	})
	body := make([]byte, s.payload)
	var publishes []time.Duration
	tick := time.NewTicker(time.Duration(float64(time.Second) / rate))
	defer tick.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
		if ctx.Err() != nil {
			break
		}
		msg := nats.NewMsg("load.other." + strconv.Itoa(n%64))
		switch n % 10 {
		case 0:
			msg.Subject = "load.agent." + strconv.Itoa(rng.IntN(s.active))
		case 1:
			msg.Subject = "load.github.ci." + strconv.Itoa(n%16)
			if retention == "ttl" {
				msg.Header.Set("Nats-TTL", "12h")
			}
		}
		msg.Data = body
		start := time.Now()
		if _, err := js.PublishMsg(msg); err != nil {
			fail("publish %d: %v", n, err)
		}
		publishes = append(publishes, time.Since(start))
	}
	wg.Wait()
	got.mu.Lock()
	defer got.mu.Unlock()
	took := make([]time.Duration, len(got.deletes))
	for i, d := range got.deletes {
		took[i] = d.took
	}
	fmt.Printf("%s at %.1f/s for %s: %d publishes (%.1f/s), publish ack p50 %s p99 %s max %s; %d session acks, p50 %s p99 %s max %s; %d deletes, p50 %s p99 %s max %s\n",
		retention, rate, s.length, len(publishes), float64(len(publishes))/s.length.Seconds(),
		quantile(publishes, 0.5), quantile(publishes, 0.99), quantile(publishes, 1),
		len(got.acks), quantile(got.acks, 0.5), quantile(got.acks, 0.99), quantile(got.acks, 1),
		len(got.deletes), quantile(took, 0.5), quantile(took, 0.99), quantile(took, 1))
	slices.SortFunc(got.deletes, func(a, b deleted) int { return int(b.took - a.took) })
	for _, d := range got.deletes[:min(5, len(got.deletes))] {
		fmt.Printf("  %s at %.1f/s: a delete %d messages behind the end took %s\n", retention, rate, d.lag, d.took.Round(time.Millisecond))
	}
}

// startCluster starts n servers of one cluster in this process, each with its JetStream store
// under root, and returns them with their client URLs once the cluster answers.
func startCluster(n int, root string) ([]*natsserver.Server, []string) {
	ports := make([]int, n)
	var holds []net.Listener
	for i := range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fail("port: %v", err)
		}
		holds = append(holds, l)
		ports[i] = l.Addr().(*net.TCPAddr).Port
	}
	var routes []*url.URL
	for _, p := range ports {
		routes = append(routes, &url.URL{Scheme: "nats", Host: "127.0.0.1:" + strconv.Itoa(p)})
	}
	for _, l := range holds {
		_ = l.Close()
	}
	var servers []*natsserver.Server
	var urls []string
	for i := range n {
		opts := &natsserver.Options{
			ServerName: "load-" + strconv.Itoa(i), Host: "127.0.0.1", Port: natsserver.RANDOM_PORT,
			JetStream: true, StoreDir: filepath.Join(root, strconv.Itoa(i)),
			JetStreamMaxMemory: 1 << 30, JetStreamMaxStore: 64 << 30,
			Cluster: natsserver.ClusterOpts{Name: "load", Host: "127.0.0.1", Port: ports[i]},
			Routes:  routes, NoLog: true, NoSigs: true,
		}
		server, err := natsserver.NewServer(opts)
		if err != nil {
			fail("server %d: %v", i, err)
		}
		go server.Start()
		servers = append(servers, server)
	}
	for i, server := range servers {
		if !server.ReadyForConnections(time.Minute) {
			fail("server %d is not ready", i)
		}
		urls = append(urls, server.ClientURL())
	}
	return servers, urls
}

func add(js nats.JetStreamContext, cfg *nats.ConsumerConfig) {
	retry("create "+cfg.Durable, func() error { _, err := js.AddConsumer(stream, cfg); return err })
}

// retry calls f until it succeeds, for at most two minutes: a new cluster elects its leaders first.
func retry(what string, f func() error) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			fail("%s: %v", what, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func quantile(values []time.Duration, q float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted)-1)+0.5))].Round(time.Microsecond)
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
