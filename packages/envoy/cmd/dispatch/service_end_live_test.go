package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/serviceend/serviceendtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	endedPodWorkerAccount    = "system:serviceaccount:example:worker"
	endedPodDispatchAccount  = "system:serviceaccount:example:dispatch"
	endedPodListenerAccount  = "system:serviceaccount:example:listener"
	endedPodBrokerAccount    = "system:serviceaccount:example:broker"
	endedPodOperatorAccount  = "system:serviceaccount:example:operator"
	endedPodBrokerAudience   = "https://secrets.example"
	endedPodListenerAudience = "https://listener.example"
	endedPodHubAudience      = "envoy-nats"
)

const endedPodLargeMessage = 320 << 10

type endedPodIssuer struct {
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func (i endedPodIssuer) token(t *testing.T, account, audience, pod string) string {
	t.Helper()
	claims := i.issuer.Claims(account, audience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(30*time.Minute).Unix()
	if pod != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	}
	return i.issuer.Mint(t, i.key, claims)
}

func endedPodBroker(t *testing.T, issuer endedPodIssuer) string {
	t.Helper()
	dir := t.TempDir()
	keys := testnats.NewCalloutKeys(t)
	_, hub := testnats.StartWithCalloutServer(t, keys)
	if err := keys.WriteSeeds(dir); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-broker", Dir: "../cipherd"}))
	command.Dir = dir
	command.Env = []string{
		"HOME=" + dir,
		"BROKER_DATABASE_URL=" + storetest.Empty(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_DRAIN_SECONDS=0", "BROKER_SIGNIN=off", "BROKER_SECRETS_STORE=memory", "BROKER_SECRETS_PREFIX=example/",
		"BROKER_MEMORY_SECRETS_FILE=" + writeFile(t, "secrets.json", `{"secrets":[]}`),
		"BROKER_K8S_OIDC_ISSUER=" + issuer.issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE=" + endedPodBrokerAudience,
		"BROKER_API_ACCOUNTS=dispatch=" + endedPodDispatchAccount + " listener=" + endedPodListenerAccount,
		"BROKER_NATS_URLS=" + hub, "BROKER_NATS_K8S_AUDIENCE=" + endedPodHubAudience,
		"BROKER_NATS_SEED_FILE=" + filepath.Join(dir, "service.seed"),
		"BROKER_NATS_ISSUER_SEED_FILE=" + filepath.Join(dir, "issuer.seed"),
		"BROKER_NATS_XKEY_SEED_FILE=" + filepath.Join(dir, "xkey.seed"),
		"BROKER_NATS_LEGION_PROJECTS=TT", "BROKER_NATS_LISTENER_MACHINE_IDS=example-hub", "BROKER_NATS_SERVER_NAMES=example-hub-0",
		"BROKER_NATS_SERVICES=operator/-/*=" + endedPodOperatorAccount + " connection-cut/-/*=" + endedPodBrokerAccount,
		natscred.ServiceTokenFileEnvVar + "=" + writeFile(t, "broker-nats-token", issuer.token(t, endedPodBrokerAccount, endedPodHubAudience, "")),
	}
	process := cmdtest.Start(t, "the broker", command)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the broker:\n%s", process.Output.String())
		}
	})
	process.WaitForOutput(t, "broker listening", "broker: the NATS auth service is answering")
	for line := range strings.Lines(process.Output.Lines("broker listening")) {
		var record struct{ Message, Addr string }
		if json.Unmarshal([]byte(line), &record) == nil && record.Message == "broker listening" && record.Addr != "" {
			return "http://" + record.Addr
		}
	}
	t.Fatal("the broker names no listening address")
	return ""
}

func endedPodRequest(ctx context.Context, method, target, token, body string) (httpAnswer, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if err != nil {
		return httpAnswer{}, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return httpAnswer{}, err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	return httpAnswer{status: response.StatusCode, header: response.Header, body: read}, err
}

func endedPodCall(t *testing.T, method, target, token, body string) httpAnswer {
	t.Helper()
	answer, err := endedPodRequest(testwait.Context(t), method, target, token, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	return answer
}

type endedPodFeed struct {
	*liveFrames
	done chan struct{}
	end  streamEnd
}

func endedPodOpenFeed(t *testing.T, process *dispatchProcess, token string, slow *atomic.Bool) *endedPodFeed {
	t.Helper()
	dialer := socketDialer(t)
	if slow != nil {
		dialer.NetDialContext = endedPodSlowDial(slow)
	}
	conn, response, err := dialer.DialContext(testwait.Context(t), "ws://127.0.0.1:"+strconv.Itoa(process.port)+"/ws/live", http.Header{
		"Authorization": {"Bearer " + token},
	})
	if err != nil {
		t.Fatalf("open the pod's feed: %v (%v)", err, response)
	}
	feed := &endedPodFeed{liveFrames: &liveFrames{conn: conn}, done: make(chan struct{})}
	feed.subscribe(t, "events", map[string]any{"kind": "events"})
	process.waitEventsStart(t, conn, "events")
	if slow != nil {
		slow.Store(true)
	}
	go func() {
		defer close(feed.done)
		for {
			if err := feed.read(); err != nil {
				feed.end = streamEnd{at: time.Now(), err: err}
				return
			}
		}
	}()
	t.Cleanup(func() {
		if slow != nil {
			slow.Store(false)
		}
		_ = conn.Close()
		testwait.Receive(t, "the pod's feed reader to end", feed.done)
	})
	return feed
}

func endedPodSlowDial(slow *atomic.Bool) func(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error {
		var setErr error
		if err := raw.Control(func(fd uintptr) {
			setErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 32<<10)
		}); err != nil {
			return err
		}
		return setErr
	}}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &endedPodSlowReader{Conn: conn, slow: slow}, nil
	}
}

type endedPodSlowReader struct {
	net.Conn
	slow *atomic.Bool
}

func (r *endedPodSlowReader) Read(body []byte) (int, error) {
	if r.slow.Load() {
		testwait.Pause(250 * time.Millisecond)
		if len(body) > 4096 {
			body = body[:4096]
		}
	}
	return r.Conn.Read(body)
}

func (f *endedPodFeed) closed() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

func (f *endedPodFeed) hasIssue(key string) bool {
	return slices.ContainsFunc(f.from(0), func(frame liveFrame) bool { return frame.event.IssueKey == key })
}

type endedPodWait struct {
	done   chan struct{}
	at     time.Time
	answer httpAnswer
	err    error
}

func endedPodStartWait(t *testing.T, listener *rulesListener, token, head string, number int) *endedPodWait {
	t.Helper()
	wait := &endedPodWait{done: make(chan struct{})}
	ctx := testwait.Context(t)
	target := listener.url(listenerwire.CheckWaitPath + "?repo=" + rulesRepo + "&pr=" + strconv.Itoa(number) + "&sha=" + head + "&timeout=1m")
	go func() {
		defer close(wait.done)
		wait.answer, wait.err = endedPodRequest(ctx, http.MethodGet, target, token, "")
		wait.at = time.Now()
	}()
	return wait
}

func endedPodStartSlowRead(t *testing.T, slow *atomic.Bool, method, target, token, body string) *endedPodWait {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: endedPodSlowDial(slow), DisableCompression: true, DisableKeepAlives: true}}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		_ = response.Body.Close()
		t.Fatalf("%s %s = %s, want 2xx", method, target, response.Status)
	}
	read := &endedPodWait{done: make(chan struct{})}
	go func() {
		defer close(read.done)
		defer response.Body.Close()
		read.answer.status = response.StatusCode
		read.answer.body, read.err = io.ReadAll(response.Body)
		read.at = time.Now()
	}()
	return read
}

func (w *endedPodWait) closed() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

//nolint:paralleltest // Holds a wall-clock bound across three real servers and a slow receiver.
func TestAnEndedPodSendsAndGetsNothingOverHTTPTenSecondsAfterItsEnd(t *testing.T) {
	serviceendtest.NeedsUnsentCount(t)
	issuer := endedPodIssuer{issuer: oidctest.New(t)}
	issuer.key = issuer.issuer.PublishKey(t, "cluster-key")
	broker := endedPodBroker(t, issuer)
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_SERVER_URL":                       "http://dispatch.example",
		"DISPATCH_OIDC_ISSUER":                      issuer.issuer.URL(),
		"DISPATCH_OIDC_AUDIENCE":                    issuerDownAudience,
		"DISPATCH_TEST_OIDC_GIVE_UP":                clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		"DISPATCH_AGENT_SECRETS_URL":                broker,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account", issuer.token(t, endedPodDispatchAccount, endedPodBrokerAudience, "")),
	}})
	logOutputOnFailure(t, "envoy-dispatch", process)
	waitReadyz(t, process)
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionURL(t, natsURL, 1)
	listener := startRulesListener(t, natsURL,
		"ENVOY_OIDC_ISSUER="+issuer.issuer.URL(), "ENVOY_OIDC_AUDIENCE="+endedPodListenerAudience, "ENVOY_OIDC_ACCOUNTS="+endedPodWorkerAccount,
		"ENVOY_AGENT_SECRETS_URL="+broker,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+writeFile(t, "listener-account", issuer.token(t, endedPodListenerAccount, endedPodBrokerAudience, "")),
	)
	publisher, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	issue, _ := process.createIssue(t)
	commentURL := process.url("/api/v1/issues/" + issue + "/comments")
	comment := func(token, text string) httpAnswer {
		return endedPodCall(t, http.MethodPost, commentURL, token, encodedBody(t, map[string]any{
			"body": text, "actor": map[string]string{"kind": "session", "id": "ses_pod"},
		}))
	}
	publish := func(token, topic, text string) httpAnswer {
		return endedPodCall(t, http.MethodPost, listener.url("/v1/messages/publish"), token, encodedBody(t, map[string]string{"topic": topic, "message": text}))
	}
	type pod struct {
		uid, dispatchToken, listenerToken, topic, head string
		feed                                           *endedPodFeed
		wait, dispatchRead, listenerRead               *endedPodWait
	}
	pods := make([]pod, 2)
	for index := range pods {
		p := &pods[index]
		p.uid, p.topic, p.head = uuid.NewString(), "notifications.team.pod-"+strconv.Itoa(index), rulesObjectID("pod-"+strconv.Itoa(index))
		p.dispatchToken = issuer.token(t, endedPodWorkerAccount, issuerDownAudience, p.uid)
		p.listenerToken = issuer.token(t, endedPodWorkerAccount, endedPodListenerAudience, p.uid)
		p.feed = endedPodOpenFeed(t, process, p.dispatchToken, nil)
		p.wait = endedPodStartWait(t, listener, p.listenerToken, p.head, index+1)
		if answer := comment(p.dispatchToken, "before-"+p.uid); answer.status != http.StatusCreated {
			t.Fatalf("pod %d before its end: comment = %s", index, answer)
		}
		if answer := publish(p.listenerToken, p.topic, "before"); answer.status < 200 || answer.status > 299 {
			t.Fatalf("pod %d before its end: publish = %s", index, answer)
		}
	}
	testwait.Until(t, "both pods to hold an in-flight listener call", func() (int, bool) {
		waiting := 0
		for info := range publisher.JS().ConsumersInfo(testnatsstream.NotificationsStream) {
			if strings.HasPrefix(info.Name, "ci-wait-") && info.NumWaiting > 0 &&
				(info.Config.FilterSubject == contracts.GithubSubject(rulesOwner, rulesName, "pr.1.checks") ||
					info.Config.FilterSubject == contracts.GithubSubject(rulesOwner, rulesName, "pr.2.checks")) {
				waiting++
			}
		}
		return waiting, waiting == 2
	})
	ended, other := &pods[0], &pods[1]
	storedBefore, err := publisher.JS().GetLastMsg(testnatsstream.NotificationsStream, ended.topic)
	if err != nil {
		t.Fatal(err)
	}
	var slow atomic.Bool
	slowFeed := endedPodOpenFeed(t, process, ended.dispatchToken, &slow)
	for index := range 12 {
		if answer := comment(other.dispatchToken, fmt.Sprintf("%02d", index)+strings.Repeat("x", contracts.DispatchEventBodyMax-2)); answer.status != http.StatusCreated {
			t.Fatalf("fill the slow receiver's queue: %s", answer)
		}
	}
	before, _ := process.createIssueIn(t, "STOP", "Before the end", "")
	other.feed.await(t, "the other pod's feed to reach the event before the end", func(frame liveFrame) bool { return frame.event.IssueKey == before })
	ended.feed.await(t, "the pod's feed to work before its end", func(frame liveFrame) bool { return frame.event.IssueKey == before })
	large := strings.Repeat("y", endedPodLargeMessage)
	for index := range pods {
		p := &pods[index]
		p.dispatchRead = endedPodStartSlowRead(t, &slow, http.MethodGet, commentURL, p.dispatchToken, "")
		p.listenerRead = endedPodStartSlowRead(t, &slow, http.MethodPost, listener.url("/v1/messages/publish"), p.listenerToken,
			encodedBody(t, map[string]string{"topic": p.topic + "-large", "message": large}))
	}
	if ended.feed.closed() || other.feed.closed() || slowFeed.closed() || ended.wait.closed() || other.wait.closed() || slowFeed.hasIssue(before) {
		t.Fatal("the setup did not leave two admitted pods, their in-flight calls and an unread backlog")
	}
	for _, p := range pods {
		if p.dispatchRead.closed() || p.listenerRead.closed() {
			t.Fatalf("pod %s had its large answers before the end: Dispatch's %t, the listener's %t", p.uid, p.dispatchRead.closed(), p.listenerRead.closed())
		}
	}
	sent := time.Now()
	answer := endedPodCall(t, http.MethodPost, broker+"/v1/nats/ends", issuer.token(t, endedPodOperatorAccount, endedPodHubAudience, ""),
		encodedBody(t, map[string]string{"pod_uid": ended.uid, "reason": "example"}))
	if answer.status != http.StatusOK {
		t.Fatalf("the real operator end = %s, want 200", answer)
	}
	bound := sent.Add(10 * time.Second)
	testwait.Span(t, time.Until(bound), "nothing new may pass ten seconds after the real end, including queued bytes for a slow receiver")
	slow.Store(false)
	for _, p := range []*pod{ended, other} {
		for _, read := range []struct {
			from   string
			least  int
			answer *endedPodWait
		}{
			{"Dispatch", 12 * contracts.DispatchEventBodyMax, p.dispatchRead},
			{"the listener", endedPodLargeMessage, p.listenerRead},
		} {
			testwait.Receive(t, "the end of a large answer from "+read.from, read.answer.done)
			whole := read.answer.err == nil && len(read.answer.answer.body) >= read.least && json.Valid(read.answer.answer.body)
			if whole != (p == other) {
				t.Errorf("pod %s, ended: %t, read %d bytes of a large answer from %s that began before the end, and then %v; want the whole answer: %t",
					p.uid, p == ended, len(read.answer.answer.body), read.from, read.answer.err, p == other)
			}
		}
	}
	after, _ := process.createIssueIn(t, "STOP", "After the end", "")
	other.feed.await(t, "the other pod's existing socket to get the event after the end", func(frame liveFrame) bool { return frame.event.IssueKey == after })
	testwait.Until(t, "each socket of the ended pod to close or to get the event after the end", func() (string, bool) {
		return fmt.Sprintf("closed: %t, slow %t; got it: %t, slow %t", ended.feed.closed(), slowFeed.closed(), ended.feed.hasIssue(after), slowFeed.hasIssue(after)),
			(ended.feed.closed() || ended.feed.hasIssue(after)) && (slowFeed.closed() || slowFeed.hasIssue(after))
	})
	if !ended.feed.closed() || ended.feed.hasIssue(after) {
		t.Errorf("ten seconds after its end the pod's socket is closed: %t, and got a later event: %t", ended.feed.closed(), ended.feed.hasIssue(after))
	} else if ended.feed.end.at.After(bound) || !gws.IsCloseError(ended.feed.end.err, gws.ClosePolicyViolation) {
		t.Errorf("the ended pod's socket ended at %s with %v, want 1008 by %s", ended.feed.end.at, ended.feed.end.err, bound)
	}
	if !slowFeed.closed() || slowFeed.hasIssue(before) || slowFeed.hasIssue(after) {
		t.Errorf("ten seconds after its end the pod's slow socket is closed: %t, read the end of its backlog: %t, and got a later event: %t", slowFeed.closed(), slowFeed.hasIssue(before), slowFeed.hasIssue(after))
	}
	if !ended.wait.closed() {
		t.Error("the ended pod's in-flight call is still open after ten seconds")
	} else if ended.wait.err != nil || ended.wait.at.After(bound) || ended.wait.answer.status != http.StatusUnauthorized || errorCodeOf(string(ended.wait.answer.body)) != listenerwire.CodeServiceEnded {
		t.Errorf("the ended pod's in-flight call ended at %s with %s, %v; want 401 service_ended by %s", ended.wait.at, ended.wait.answer, ended.wait.err, bound)
	}
	for _, p := range []*pod{ended, other} {
		answer := comment(p.dispatchToken, "after-"+p.uid)
		status := http.StatusCreated
		if p == ended {
			status = http.StatusUnauthorized
		}
		if answer.status != status || p == ended && errorCodeOf(string(answer.body)) != "SERVICE_CALLER_ENDED" {
			t.Errorf("pod %s after the end: comment = %s, want %d", p.uid, answer, status)
		}
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2`, issue, "after-"+p.uid).Scan(&count); err != nil {
			t.Fatal(err)
		}
		want := 1
		if p == ended {
			want = 0
		}
		if count != want {
			t.Errorf("pod %s stored %d comments after the end, want %d", p.uid, count, want)
		}
		answer = publish(p.listenerToken, p.topic, "after")
		if p == ended {
			if answer.status != http.StatusUnauthorized || errorCodeOf(string(answer.body)) != listenerwire.CodeServiceEnded {
				t.Errorf("the ended pod's publish = %s, want 401 service_ended", answer)
			}
		} else if answer.status < 200 || answer.status > 299 {
			t.Errorf("the other pod's publish = %s, want 2xx", answer)
		}
		stored, err := publisher.JS().GetLastMsg(testnatsstream.NotificationsStream, p.topic)
		if err != nil {
			t.Fatal(err)
		}
		if p == ended {
			if stored.Sequence != storedBefore.Sequence || string(stored.Data) != string(storedBefore.Data) {
				t.Errorf("the ended pod changed the stored mail: before %s, after %s", storedBefore.Data, stored.Data)
			}
		} else {
			var envelope listenerwire.Envelope
			if err := json.Unmarshal(stored.Data, &envelope); err != nil || envelope.PayloadSummary != "after" {
				t.Errorf("the other pod's mail was not stored: %s, %v", stored.Data, err)
			}
		}
	}
	if other.feed.closed() || other.wait.closed() {
		t.Fatal("ending one pod also ended the other pod's existing socket or in-flight call")
	}
	listener.postCheckRuns(t, rulesRepo, other.head, 2, rulesCheckRun(12, "test", "success", rulesOwnCIApp, rulesOwnCIAppSlug))
	testwait.Receive(t, "the other pod's existing call to get its settlement", other.wait.done)
	if other.wait.err != nil || other.wait.answer.status != http.StatusOK || !strings.Contains(string(other.wait.answer.body), other.head) {
		t.Errorf("the other pod's existing call = %s, %v; want 200 with its head", other.wait.answer, other.wait.err)
	}
}
