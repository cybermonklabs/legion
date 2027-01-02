//go:build natslive && testhooks

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestEveryCounterStandsAtZeroBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	for _, series := range []string{
		`envoy_fanout_ownership_lost_total{partition="7",reason="another_process"}`,
		`envoy_fanout_ownership_lost_total{partition="0",reason="liveness_unproven"}`,
		`envoy_fanout_silent_connections_total{servers="mailboxes",connection="read"}`,
		`envoy_fanout_openings_refused_total{login="fanout",reason="hub"}`,
		`envoy_fanout_openings_refused_total{login="fanout-answer",reason="no_end"}`,
		`envoy_fanout_hub_refused{login="fanout"}`,
		`envoy_fanout_hub_unlisted{servers="log"}`,
		`envoy_fanout_slice_untaken{partition="0"}`,
		`envoy_fanout_partition_faults_total{partition="7",fault="place_lost"}`,
	} {
		if value := p.counted(series); value != 0 {
			t.Errorf("%s stands at %v before its first event, want 0", series, value)
		}
	}
}

func TestServersThatAreAwayAreNamedAfterOneTry(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	r.mailboxes.leave(true)
	began := time.Now()
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	testwait.Until(t, "the try to be counted", func() (string, bool) {
		_, body := p.readiness()
		return body, p.counted(`envoy_fanout_openings_refused_total{login="fanout",reason="other"}`) > 0
	})
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the first refusal came after %s, want it after one try", took)
	}
	if status, body := p.readiness(); status != http.StatusServiceUnavailable || !strings.Contains(body, "sign fanout in to the servers of the mailboxes") {
		t.Errorf("/readyz %d %s, want 503 with the servers that are away", status, body)
	}
	r.mailboxes.leave(false)
	p.clock.AwaitArmed(t, "the next try", 1)
	p.clock.Advance(time.Second)
	p.awaitServing(t, native.FanoutSlices)
}

func (r *rig) released(t *testing.T) (places, ends map[string]uint64, alive int) {
	t.Helper()
	js, err := r.mailboxes.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	stream := "KV_" + native.FanoutBucket
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	places, ends = map[string]uint64{}, map[string]uint64{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(stream, seq)
		if err != nil {
			continue
		}
		kind, slice, _ := strings.Cut(strings.TrimPrefix(msg.Subject, "$KV."+native.FanoutBucket+"."), ".")
		switch {
		case kind == "place":
			places[slice] = seq
		case kind == "owner" && msg.Header.Get("KV-Operation") != "":
			ends[slice] = seq
		}
	}
	live, err := js.KeyValue(topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := live.ListKeys()
	if err != nil {
		t.Fatal(err)
	}
	for range keys.Keys() {
		alive++
	}
	return places, ends, alive
}

func TestAStopWaitsForOpenAnswersStoresThePlacesAndGivesTheSlicesBack(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	token := tokenUntil(t, start.Add(time.Hour))
	r.mailboxes.holdAnswers(native.MailboxStream)
	p := r.start(t, token, func(c *copier) { c.many = 7 })
	testwait.Eventually(t, "fifty open writes", func() bool { return r.mailboxes.answersHeld() == 7*native.FanoutSlices })
	p.stop()
	p.clock.AwaitArmedCountAt(t, "the limit of each slice's open answers", start.Add(service.AnswerLimit), native.FanoutSlices)
	if p.ready() {
		t.Error("ready while it stops")
	}
	p.clock.Advance(5 * time.Second)
	if places, ends, alive := r.released(t); len(places) != 0 || len(ends) != 0 || alive != 1 {
		t.Fatalf("with every answer open, %d places are stored, %d slices given back and %d processes alive, want 0, 0 and 1", len(places), len(ends), alive)
	}
	r.mailboxes.releaseAnswers()
	if err := testwait.Receive(t, "the stop to end", p.ended); err != nil {
		t.Fatalf("the stop ended with %v", err)
	}
	places, ends, alive := r.released(t)
	if alive != 0 {
		t.Errorf("%d liveness keys are left, want none", alive)
	}
	keys := r.readState(t)
	for slice := range native.FanoutSlices {
		name := fmt.Sprint(slice)
		if places[name] == 0 || ends[name] <= places[name] {
			t.Errorf("slice %d has its place at %d and the end of its owner key at %d, want the place first", slice, places[name], ends[name])
		}
		if place, _ := r.place(t, keys, slice); place.LogSeq != 7 || place.MailboxSeq != 7 {
			t.Errorf("slice %d was given back at %+v, want both positions behind its 7 answered writes", slice, place)
		}
	}
	testwait.Eventually(t, "every connection to close", func() bool { return r.log.open("")+r.mailboxes.open("") == 0 })
	next := r.start(t, token)
	next.awaitServing(t, native.FanoutSlices)
}

func TestAStopWaitsTwentySecondsForAnAnswerAtMost(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	r.log.holdAnswers(native.MailboxStream)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)), func(c *copier) { c.many = 1 })
	testwait.Eventually(t, "an open write of each slice", func() bool { return r.log.answersHeld() == native.FanoutSlices })
	p.stop()
	testwait.Eventually(t, "every slice to wait for its answer", func() bool {
		return !slices.ContainsFunc(slices.Collect(maps.Values(p.running())), func(c *copier) bool { return !c.settles() })
	})
	p.clock.Advance(22 * time.Second)
	select {
	case err := <-p.ended:
		if err != nil {
			t.Fatalf("the stop ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stop still waits for one answer 22 s after the signal")
	}
	if _, ends, _ := r.released(t); len(ends) != native.FanoutSlices {
		t.Fatalf("%d slices were given back, want %d", len(ends), native.FanoutSlices)
	}
}

func TestAStopThatCannotStoreAPlaceEndsInTimeAndSaysSo(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	stores := make(chan struct{}, native.FanoutSlices)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)), func(c *copier) {
		if c.Slice == 3 {
			c.hang = func(ctx context.Context) {
				stores <- struct{}{}
				<-ctx.Done()
			}
		}
	})
	p.awaitServing(t, native.FanoutSlices)
	p.stop()
	testwait.Receive(t, "slice 3 to store its place", stores)
	testwait.Eventually(t, "the other slices to have stored theirs", func() bool {
		stored := 0
		for _, c := range p.running() {
			if c.places() {
				stored++
			}
		}
		return stored == native.FanoutSlices-1
	})
	p.clock.Advance(3 * time.Second)
	if err := testwait.Receive(t, "the stop to end", p.ended); err == nil {
		t.Fatal("a stop that left a slice behind ended without an error")
	}
	_, ends, _ := r.released(t)
	if ends["3"] != 0 || len(ends) != native.FanoutSlices-1 {
		t.Fatalf("the slices %v were given back, want all but 3, whose place was not stored", ends)
	}
}

const childOfMain = "main"

func init() {
	child = func() int {
		ctx, stop := serviceboot.SignalContext(context.Background())
		defer stop()
		return run(ctx, nil, os.Environ(), os.Stdout, os.Stderr, func(values service.Values, logger *slog.Logger) *service.Service {
			if os.Getenv(childSetting) == childOfMain {
				s := newFanout(values, logger)
				s.Hook(service.Hooks{Rule: hubRule})
				return s
			}
			s := service.New(values, logger, clock.Real(), func(ctx context.Context, taken service.Taken) service.Slice {
				return &copier{ctx: ctx, Taken: taken, on: taken.Stores, deaf: true}
			})
			s.Hook(service.Hooks{Rule: hubRule, Pace: pace})
			return s
		})
	}
}

func TestASecondSignalEndsTheProcessAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	logs := &logtest.Buffer{}
	command := exec.Command(os.Args[0])
	command.Env = []string{
		childSetting + "=1", "TEST_TIMEOUT=", "NATS_URLS=" + r.log.url, "NATIVE_NATS_URLS=" + r.mailboxes.url,
		"ENVOY_FANOUT_NATS_TOKEN_FILE=" + tokenUntil(t, time.Now().Add(time.Hour)), fmt.Sprintf("ENVOY_FANOUT_HEALTH_PORT=%d", freePort(t)),
	}
	command.Stdout, command.Stderr = io.Discard, logs
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	t.Cleanup(func() { _ = command.Process.Kill() })
	address := testwait.Until(t, "the program to say where its health is", func() (string, bool) {
		found := regexp.MustCompile(`"health_listen":"[^"]*:(\d+)"`).FindStringSubmatch(logs.String())
		if found == nil {
			return logs.String(), false
		}
		return "http://127.0.0.1:" + found[1], true
	})
	get := func(path string) (int, string) {
		response, err := http.Get(address + path)
		if err != nil {
			return 0, err.Error()
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	testwait.Until(t, "the program to be ready with its slices", func() (string, bool) {
		status, body := get("/readyz")
		keys := r.readState(t)
		for slice := range native.FanoutSlices {
			if owner, err := keys.ReadOwner(testwait.Context(t), slice); err != nil || owner.Process == "" {
				return fmt.Sprintf("slice %d is free, %s", slice, body), false
			}
		}
		return body + logs.String(), status == http.StatusOK
	})
	if status, body := get("/healthz"); status != http.StatusOK {
		t.Fatalf("/healthz %d %s", status, body)
	}
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the program to stop", func() (string, bool) {
		status, body := get("/readyz")
		return body, status == http.StatusServiceUnavailable && strings.Contains(body, "stopping")
	})
	if status, body := get("/healthz"); status != http.StatusOK {
		t.Errorf("/healthz %d %s while the program stops", status, body)
	}
	sent := time.Now()
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := testwait.Receive(t, "the program to end", ended)
	if took := time.Since(sent); err == nil || took > 10*time.Second {
		t.Fatalf("the second signal ended the program after %s with %v, want its end at once", took, err)
	}
}
