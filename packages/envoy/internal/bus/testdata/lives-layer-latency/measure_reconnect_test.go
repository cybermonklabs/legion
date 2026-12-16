package bus

// Measurement only, handed to `go test -overlay` and never committed: the latency of bucket calls
// across a restart of a real nats-server (in-process, store and port kept, as testnats.Start's
// Stop and Start give), with the bus's watch of connection lives on, or off (livesOff, which the
// overlay's watchedBy reads: a call is then waited for until its own bound).

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

var livesOff bool

func measureEnvInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil {
			return n
		}
	}
	return def
}

func measureEnvDur(name string, def time.Duration) time.Duration {
	if v := os.Getenv(name); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil {
			return d
		}
	}
	return def
}

func pct(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := int(p*float64(len(s))+0.999999) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(s) {
		i = len(s) - 1
	}
	return s[i]
}

func summary(name string, ds []time.Duration) string {
	return fmt.Sprintf("%s n=%d p50=%v p90=%v p99=%v max=%v", name, len(ds),
		pct(ds, 0.50).Round(time.Millisecond), pct(ds, 0.90).Round(time.Millisecond),
		pct(ds, 0.99).Round(time.Millisecond), pct(ds, 1).Round(time.Millisecond))
}

func TestMeasureReconnectLatency(t *testing.T) {
	livesOff = os.Getenv("MEASURE_LIVES_OFF") == "1"
	trials := measureEnvInt("MEASURE_TRIALS", 5)
	workers := measureEnvInt("MEASURE_WORKERS", 32)
	outage := measureEnvDur("MEASURE_OUTAGE", time.Second)
	run := measureEnvDur("MEASURE_RUN", 0)
	opts := []ConnectOption{WithReplicas(1)}
	deadline := "production (10 s)"
	if d := measureEnvDur("MEASURE_DEADLINE", 0); d > 0 {
		opts = append(opts, WithRequestWait(d), WithBucketReadTimeout(d))
		deadline = d.String()
	}
	var inflight, overlapping, calm []time.Duration
	var retriedCalm, failed, total int
	var reconnects, pastBack []time.Duration
	for trial := range trials {
		srv, uri := testnats.Start(t)
		client, err := ConnectOwningStream([]string{uri}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := EnsureKeyValue(context.Background(), client.Conn, client.JS(), &nats.KeyValueConfig{Bucket: "measure_" + strconv.Itoa(trial), Storage: nats.FileStorage})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put("k", []byte("v")); err != nil {
			t.Fatal(err)
		}
		type rec struct {
			start, end time.Time
			attempts   int
			err        error
		}
		var mu sync.Mutex
		var recs []rec
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					start := time.Now()
					attempts := 0
					var err error
					for {
						attempts++
						switch (w + i) % 3 {
						case 0:
							_, err = kv.ReadStreamState(context.Background())
						case 1:
							_, err = kv.GetLatest("k")
						default:
							_, err = kv.Put("w"+strconv.Itoa(w), []byte("v"))
						}
						if err == nil || time.Since(start) > time.Minute {
							break
						}
						// A caller sends again once the connection is back (Reconnected).
						for !client.Connection().IsConnected() {
							time.Sleep(time.Millisecond)
						}
					}
					mu.Lock()
					recs = append(recs, rec{start, time.Now(), attempts, err})
					mu.Unlock()
				}
			}()
		}
		time.Sleep(time.Second)
		var dropAt, backAt time.Time
		if outage > 0 {
			dropAt = time.Now()
			srv.Stop(t)
			time.Sleep(outage)
			srv.Start(t)
			for !client.Connection().IsConnected() {
				time.Sleep(time.Millisecond)
			}
			backAt = time.Now()
			reconnects = append(reconnects, backAt.Sub(dropAt))
			time.Sleep(time.Second)
		} else {
			time.Sleep(run)
		}
		close(stop)
		wg.Wait()
		client.Close()
		srv.Terminate(t)
		var tin, tover []time.Duration
		for _, r := range recs {
			total++
			d := r.end.Sub(r.start)
			if r.err != nil {
				failed++
			}
			if outage > 0 && r.start.Before(dropAt) && r.end.After(backAt) {
				pastBack = append(pastBack, r.end.Sub(backAt))
			}
			switch {
			case outage > 0 && r.start.Before(dropAt) && r.end.After(dropAt):
				tin = append(tin, d)
				tover = append(tover, d)
			case outage > 0 && r.start.Before(backAt) && r.end.After(dropAt):
				tover = append(tover, d)
			case outage == 0:
				calm = append(calm, d)
				if r.attempts > 1 {
					retriedCalm++
				}
			}
		}
		inflight = append(inflight, tin...)
		overlapping = append(overlapping, tover...)
		if outage > 0 {
			t.Logf("trial %d: reconnected %v after the stop; %s; %s", trial, backAt.Sub(dropAt).Round(time.Millisecond), summary("in flight at the drop", tin), summary("overlapping the outage", tover))
		}
	}
	t.Logf("RESULT lives_off=%v deadline=%s outage=%v trials=%d workers=%d calls=%d failed=%d", livesOff, deadline, outage, trials, workers, total, failed)
	if outage > 0 {
		t.Logf("RESULT %s", summary("reconnect (stop to connected)", reconnects))
		t.Logf("RESULT %s", summary("in flight at the drop", inflight))
		t.Logf("RESULT %s", summary("overlapping the outage", overlapping))
		t.Logf("RESULT %s", summary("in flight at the drop, answered after the reconnect: time past the reconnect", pastBack))
	} else {
		t.Logf("RESULT %s; calls sent more than once: %d", summary("no restart", calm), retriedCalm)
	}
}
