//go:build multiprocess

package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	mpNodeLossSessions     = "ENVOY_TEST_NODE_LOSS_SESSIONS"
	mpNodeLossPullExpires  = "ENVOY_TEST_NODE_LOSS_PULL_EXPIRES"
	mpNodeLossAdoptMargin  = time.Second
	mpNodeLossBuiltExpires = 30 * time.Second
	mpNodeLossInMemory     = 128
)

// The node of the active pod of a pair on three NATS servers, whose stores replicate three times,
// is lost while ENVOY_TEST_NODE_LOSS_SESSIONS sessions are idle, each with its relay's pull request
// on the server, once the standby has followed each session's lineage for longer than a pull
// request lives and relayAdoptMargin. Messages go to one session after the other every 10 ms from
// the loss until a request's life and 5 s after it, and another client stores a message every 20 ms
// on another subject all through. Each message must reach its session once, in order and within
// 15 s of the loss or of its publish, whichever is later, no publish of either client may take a
// second, and the standby makes no session's consumer again: a take-over that writes each
// session's consumer again makes the servers' disks the queue of both. With
// ENVOY_TEST_NODE_LOSS_PULL_EXPIRES set, the pods' pull requests last that long and their adoption
// margin is mpNodeLossAdoptMargin, so the standby adopts within a CI test's minute; a request then
// still outlives the take-over. The servers' stores are in memory only with requests set shorter
// and at most mpNodeLossInMemory sessions, and otherwise on the disk: at 950 sessions and 30 s
// requests they hold about 27 MB, past what a test cluster may keep in /dev/shm.
func TestTwoPodsANodeLossAtScaleTakesNoMessageOfAnIdleSession(t *testing.T) {
	mpIdleSessionsAtScaleTakenOver(t, mpNodeLoss)
}

// The active pod of the same pair is sent SIGTERM, as a rolling deploy does, while
// ENVOY_TEST_NODE_LOSS_SESSIONS sessions are idle; each message must reach its session as across
// a node loss.
func TestTwoPodsAHandBackAtScaleTakesNoMessageOfAnIdleSession(t *testing.T) {
	mpIdleSessionsAtScaleTakenOver(t, mpHandBack)
}

func mpIdleSessionsAtScaleTakenOver(t *testing.T, kind mpTakeOver) {
	t.Helper()
	raw := os.Getenv(mpNodeLossSessions)
	if raw == "" {
		t.Skipf("%s is not set", mpNodeLossSessions)
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count <= 0 {
		t.Fatalf("%s is %q, want a positive count of sessions", mpNodeLossSessions, raw)
	}
	expires, margin := mpNodeLossBuiltExpires, relayAdoptMargin
	var binary string
	if raw := os.Getenv(mpNodeLossPullExpires); raw != "" {
		takeOver := leaseTTL + leaseMargin + leaseStandbyPoll
		if expires, err = time.ParseDuration(raw); err != nil || expires <= takeOver {
			t.Fatalf("%s is %q, want a duration longer than a take-over's %s, so a request outlives the take-over", mpNodeLossPullExpires, raw, takeOver)
		}
		margin = mpNodeLossAdoptMargin
		binary = listenertest.Binary(t, listenertest.Build{X: []string{
			"main.sessionPullExpiresBuild=" + expires.String(),
			"main.relayAdoptMarginBuild=" + margin.String(),
		}})
	} else {
		binary = cmdtest.Build(t, "envoy-listener")
	}
	start := testnats.StartClusterOnDisk
	if expires < mpNodeLossBuiltExpires && count <= mpNodeLossInMemory {
		start = testnats.StartCluster
	}
	cluster := start(t, 3)
	urls := cluster.URLs()
	listenertest.Provision(t, strings.Join(urls, ","), []string{"ENVOY_NATS_REPLICAS=3"})
	link := startListenerRelay(t, urls[0])
	a := mpStartUngrantedPod(t, binary, link.relayed, "pod-a")
	a.relay = link
	mpWaitActive(t, a, 60*time.Second)
	b := mpStartUngrantedPod(t, binary, urls[1], "pod-b")
	mpWaitStandby(t, b, 60*time.Second)
	serving := mpStartNATSSessions(t, urls[2])
	publisher := mpConnectPublisher(t, urls[2])
	other := mpConnectPublisher(t, urls[1])

	sessions := make([]string, count)
	for index := range sessions {
		sessions[index] = fmt.Sprintf("ses_mp_scale_%04d", index)
	}
	began := time.Now()
	slots := make(chan struct{}, 16)
	var refused atomic.Int64
	var registering sync.WaitGroup
	for _, sessionID := range sessions {
		slots <- struct{}{}
		registering.Go(func() {
			defer func() { <-slots }()
			for range 5 {
				if a.call(http.MethodPost, "/v1/interests/subscribe", mpNATSRegistration(t, serving, sessionID)).status == http.StatusOK {
					return
				}
				time.Sleep(time.Second)
			}
			refused.Add(1)
		})
	}
	registering.Wait()
	registered := time.Since(began)
	if refused.Load() > 0 {
		t.Fatalf("%d of %d sessions could not register", refused.Load(), count)
	}
	for _, sessionID := range sessions {
		publisher.mustPublish(t, sessionID)
	}
	serving.awaitAll(t, publisher.all(), 60*time.Second)
	time.Sleep(time.Until(began.Add(registered + expires + margin + time.Second)))

	var storedMu sync.Mutex
	var storedMax time.Duration
	var storedFailed int
	stopOther, otherDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(otherDone)
		var each sync.WaitGroup
		defer each.Wait()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-stopOther:
				return
			case <-tick.C:
			}
			each.Go(func() {
				at := time.Now()
				_, err := other.client.JS().Publish(contracts.LegacyAgentSubject(fmt.Sprintf("ses_mp_elsewhere_%d", n%50)), []byte("elsewhere"))
				took := time.Since(at)
				storedMu.Lock()
				defer storedMu.Unlock()
				storedMax = max(storedMax, took)
				if err != nil {
					storedFailed++
				}
			})
		}
	}()
	time.Sleep(3 * time.Second)
	var unwaited []string
	for _, sessionID := range sessions {
		if !testwait.Holds(5*time.Second, 50*time.Millisecond, func() bool { return mpWaitingRequests(publisher, sessionID) > 0 }) {
			unwaited = append(unwaited, sessionID)
		}
	}
	if len(unwaited) > 0 {
		t.Fatalf("before the take-over %d of %d sessions' consumers had no pull request waiting, want %s's request on each, for the take-over to adopt: %v", len(unwaited), count, a.instance, unwaited[:min(len(unwaited), 10)])
	}
	pulls := mpWatchPulls(t, publisher.client.Conn)

	lost := time.Now()
	pulls.from(lost)
	kind.begin(t, a)
	stop := publisher.every(10*time.Millisecond, sessions...)
	mpWaitActive(t, b, mpHardBound)
	active := time.Since(lost)
	publisher.awaitPublishedThrough(t, lost.Add(expires+5*time.Second))
	stop()
	messages := publisher.since(lost)
	testwait.Holds(mpHardBound, 100*time.Millisecond, func() bool { return serving.tookAll(messages) })
	close(stopOther)
	<-otherDone

	var madeAgain []string
	for _, line := range strings.Split(b.Output.String(), "\n") {
		if strings.Contains(line, "a relay restart makes the session's consumer again") {
			madeAgain = append(madeAgain, line)
		}
	}
	adopted := map[string]bool{}
	for _, record := range linesIn(b.Output.String(), relayLogRecord, map[string]any{"event": relayEventStart}) {
		if id, _ := record["session_id"].(string); record["adopted_requests"] == true {
			adopted[id] = true
		}
	}
	var unadopted []string
	for _, sessionID := range sessions {
		if !adopted[sessionID] {
			unadopted = append(unadopted, sessionID)
		}
	}
	t.Logf("%d sessions registered in %s; %s was active %s after the loss; %d consumers made again; %d of %d relays started adopting their lineage's requests",
		count, registered.Round(100*time.Millisecond), b.instance, active.Round(time.Millisecond), len(madeAgain), count-len(unadopted), count)
	if len(madeAgain) > 0 {
		t.Errorf("%s made %d session consumers again, want each kept with its waiting request; the first of its lines:\n%s", b.instance, len(madeAgain), strings.Join(madeAgain[:min(len(madeAgain), 10)], "\n"))
	}
	if len(unadopted) > 0 {
		t.Errorf("%s started %d of %d sessions' relays without adopting their lineage's requests, want each relay_start with adopted_requests: %v", b.instance, len(unadopted), count, unadopted[:min(len(unadopted), 10)])
	}
	t.Log(serving.deliveryTable(messages, mpHardBound, lost))
	every := publisher.all()
	t.Logf("of the %d messages of the test, %d reached their session other than once: %v", len(every), len(serving.notOnce(every)), serving.notOnce(every))
	t.Log(pulls.table(sessions))
	storedMu.Lock()
	t.Logf("the other client's longest publish took %s; %d of its publishes failed", storedMax.Round(time.Millisecond), storedFailed)
	if storedMax > time.Second || storedFailed > 0 {
		t.Errorf("the other client's longest publish took %s and %d failed, want each within 1s", storedMax.Round(time.Millisecond), storedFailed)
	}
	storedMu.Unlock()
	serving.requireWithin(t, messages, mpHardBound, lost)
	mpRequireEachSessionSent(t, sessions, messages)
	serving.requireOrder(t, messages)
	serving.requireOnceFor(t, messages, mpQuiet)
	mpRequirePublishesWithin(t, messages, time.Second)
	kind.end(t, a)
}

func mpWaitingRequests(p *mpPublisher, sessionID string) int {
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return -1
	}
	info, err := p.client.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		return -1
	}
	return info.NumWaiting
}

func mpRequireEachSessionSent(t *testing.T, sessions []string, messages []mpMessage) {
	t.Helper()
	sent := map[string]int{}
	for _, m := range messages {
		sent[m.session]++
	}
	var none []string
	for _, sessionID := range sessions {
		if sent[sessionID] == 0 {
			none = append(none, sessionID)
		}
	}
	if len(none) > 0 {
		t.Fatalf("%d of %d sessions were sent no message after the take-over began, so the test shows no delivery after the cut for them: %v", len(none), len(sessions), none[:min(len(none), 10)])
	}
}

type mpPullWatch struct {
	mu    sync.Mutex
	since time.Time
	first map[string]time.Time
}

func mpWatchPulls(t *testing.T, conn *natsgo.Conn) *mpPullWatch {
	t.Helper()
	w := &mpPullWatch{first: map[string]time.Time{}}
	sub, err := conn.Subscribe("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".*", func(msg *natsgo.Msg) {
		at := time.Now()
		name := msg.Subject[strings.LastIndexByte(msg.Subject, '.')+1:]
		w.mu.Lock()
		defer w.mu.Unlock()
		if _, seen := w.first[name]; !seen && !w.since.IsZero() && !at.Before(w.since) {
			w.first[name] = at
		}
	})
	if err != nil {
		t.Fatalf("watch the pull requests: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the pull requests' watch: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return w
}

func (w *mpPullWatch) from(at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.since, w.first = at, map[string]time.Time{}
}

func (w *mpPullWatch) table(sessions []string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	pulled := 0
	var last time.Duration
	for _, sessionID := range sessions {
		name, _ := bus.SessionConsumerName(sessionID)
		if at, ok := w.first[name]; ok {
			pulled++
			last = max(last, at.Sub(w.since))
		}
	}
	return fmt.Sprintf("take-over table: pulled=%d of %d last_pull=%s", pulled, len(sessions), last.Round(time.Millisecond))
}

func mpStartUngrantedPod(t *testing.T, binary, dial, instance string) *mpPod {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + mpMachine,
		"ENVOY_INSTANCE_ID=" + instance,
		"NATS_URLS=" + dial,
		"ENVOY_API_TOKEN=" + mpToken,
		"ENVOY_NATS_REPLICAS=3",
		"ENVOY_RELAY_LOG=1",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	pod := &mpPod{Process: cmdtest.Start(t, "the listener "+instance, cmd), instance: instance, port: held.Port}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s's output, but for each delivery's lines (last 150 lines):\n%s", instance, mpTail(mpLinesWithout(pod.Output.String()), 150))
		}
	})
	return pod
}
