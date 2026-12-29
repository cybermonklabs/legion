package core_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const (
	podSession = "ses_podlogin"
	podReplies = "_INBOX.*.ses_podlogin.>"
	podFrames  = "agentstream.ses_podlogin.frames"
	podToken   = "podlogin"
	podMark    = "the administrator's mark"
	podClosing = "podlogin.closing"
)

func podLiteral(pattern string) string {
	tokens := strings.Split(pattern, ".")
	for i, token := range tokens {
		if token == "*" || token == ">" {
			tokens[i] = podToken
		}
	}
	return strings.Join(tokens, ".")
}

func podStores(t *testing.T) []topology.Store {
	t.Helper()
	marks, err := topology.SessionMarks(podToken, podToken)
	require.NoError(t, err)
	return append(topology.Declared(), marks)
}

func podPatterns(t *testing.T) []string {
	t.Helper()
	var patterns []string
	for _, store := range podStores(t) {
		patterns = append(patterns, store.Config().Subjects...)
	}
	for _, family := range natsgrant.ProtectedFamilies() {
		patterns = append(patterns, family.Capture)
	}
	return patterns
}

type podHub struct {
	cluster  *testnats.Cluster
	callout  *rigCallout
	admins   []*rigClient
	js       jetstream.JetStream
	subjects []string
	aims     []string
	streams  map[string]string
	arrivals chan *natsgo.Msg
}

func startPodHub(t *testing.T) *podHub {
	t.Helper()
	rig := newRigHub(t, natslayout.StepNone)
	admin := &rigStatic{name: "pod-login-admin", grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}}
	text := withStatic(t, rig.text(t, natslayout.Layout{}), admin)
	h := &podHub{cluster: testnats.StartClusterConfigWithSeed(t, 3, text, admin.seed), streams: map[string]string{}, arrivals: make(chan *natsgo.Msg, 8192)}
	h.callout = rig.startCallout(t, h.cluster.URLs(), "")
	for _, url := range h.cluster.URLs() {
		h.admins = append(h.admins, static(t, url, admin.name, admin.seed))
	}
	h.js = rigJetStream(t, h.admins[0].Conn)

	made, err := reconcile.Apply(rigContext(t), h.admins[0].Conn, podStores(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionOn(t, h.admins[0].Conn, 3))
	captures := 0
	for _, change := range made {
		if change.Consumer == "" {
			stream, err := h.js.Stream(rigContext(t), change.Stream)
			require.NoError(t, err)
			captures += len(stream.CachedInfo().Config.Subjects)
		}
	}
	for _, pattern := range podPatterns(t) {
		h.subjects = append(h.subjects, podLiteral(pattern))
	}
	require.Equal(t, captures+len(natsgrant.ProtectedFamilies()), len(h.subjects),
		"the length of the list of subjects, want one for each capture of the hub's %d declared stores (%d) and one for each protected family", len(podStores(t)), captures)
	slices.Sort(h.subjects)
	require.Len(t, slices.Compact(slices.Clone(h.subjects)), len(h.subjects), "two patterns share one subject")
	h.aims = append(slices.Clone(h.subjects), bus.DeliverSubject(podSession))
	return h
}

func (h *podHub) startListener(t *testing.T) *listenertest.Listener {
	t.Helper()
	credential := filepath.Join(t.TempDir(), "service-token")
	require.NoError(t, os.WriteFile(credential, []byte(rigTokenOf(natsgrant.KindListener)), 0o600))
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: h.cluster.Servers[2].URL(), MachineID: rigListener, Token: podToken, Unprovisioned: true,
		Env: []string{bus.ServiceTokenFileEnvVar + "=" + credential, bus.AllowRemoteEnvVar + "=1", bus.ReplicasEnvVar + "=3"},
	})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	return listener
}

func (h *podHub) mark(t *testing.T) {
	t.Helper()
	for _, subject := range append(slices.Clone(h.subjects), podClosing) {
		_, err := h.admins[0].ChanSubscribe(subject, h.arrivals)
		require.NoError(t, err)
	}
	h.cluster.AwaitInterest(t, podClosing)
	for _, subject := range h.subjects {
		stream, err := h.js.StreamNameBySubject(rigContext(t), subject)
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			require.NoError(t, h.admins[0].Publish(subject, []byte(podMark)))
			continue
		}
		require.NoError(t, err, subject)
		_, err = h.js.Publish(rigContext(t), subject, []byte(podMark))
		require.NoError(t, err, subject)
		h.streams[subject] = stream
	}
	for range h.subjects {
		require.Equal(t, podMark, string(testwait.Receive(t, "the administrator to hear its mark on each subject", h.arrivals).Data))
	}
}

func (h *podHub) stored(t *testing.T) map[string]string {
	t.Helper()
	stored := map[string]string{}
	for subject, name := range h.streams {
		stream, err := h.js.Stream(rigContext(t), name)
		require.NoError(t, err)
		info, err := stream.Info(rigContext(t), jetstream.WithSubjectFilter(subject))
		require.NoError(t, err)
		whole := fmt.Sprintf("%d messages of %d bytes up to sequence %d", info.State.Msgs, info.State.Bytes, info.State.LastSeq)
		if name == bus.Stream {
			whole = "the listener's own messages"
		}
		last, err := stream.GetLastMsgForSubject(rigContext(t), subject)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			stored[subject] = whole + ", none of them on the subject"
			continue
		}
		require.NoError(t, err, subject)
		stored[subject] = fmt.Sprintf("%s, %d of them on the subject, the last at sequence %d with %q", whole, info.State.Subjects[subject], last.Sequence, last.Data)
	}
	return stored
}

func (h *podHub) request(t *testing.T, session *rigClient, frames <-chan agentstream.Frame) {
	t.Helper()
	answers := make(chan *natsgo.Msg, 64)
	own, err := session.ChanSubscribe(bus.DeliverSubject(podSession), answers)
	require.NoError(t, err)
	granted, err := natsgrant.Session(podSession)
	require.NoError(t, err)
	require.Contains(t, granted.Publish, podFrames)
	for _, right := range granted.Publish {
		if right == podReplies {
			continue
		}
		request := podLiteral(right)
		who := "the login's request on " + request
		for _, aim := range h.aims {
			require.NoError(t, session.PublishRequest(request, aim, []byte(who)))
		}
		if request != podFrames {
			testwait.Receive(t, "the answer to "+who+" at the session's own address", answers)
			continue
		}
		for range h.aims {
			require.Equal(t, who, string(testwait.Receive(t, "Dispatch to hear "+who, frames)))
		}
	}
	require.NoError(t, own.Unsubscribe())
}

func (h *podHub) respond(t *testing.T, session *rigClient, message *natsgo.Msg, answered *atomic.Int64, words ...string) {
	aim := h.aims[int(answered.Load())%len(h.aims)]
	for _, word := range words {
		if err := session.PublishRequest(message.Reply, aim, []byte(word)); err != nil {
			t.Errorf("answer %s with %q, whose own reply address is %s: %v", message.Subject, word, aim, err)
		}
	}
	answered.Add(1)
}

func (h *podHub) replay(t *testing.T, session *rigClient, dispatch *agentstream.NATS) {
	t.Helper()
	const who = "the login's answer to a replay"
	var answered atomic.Int64
	control := contracts.AgentStreamControlSubject(podSession)
	_, err := session.Subscribe(control, func(message *natsgo.Msg) { h.respond(t, session, message, &answered, who) })
	require.NoError(t, err)
	h.cluster.AwaitInterest(t, control)
	for range h.aims {
		frame, err := dispatch.Replay(rigContext(t), podSession)
		require.NoError(t, err)
		require.Equal(t, who, string(frame))
	}
}

func postToListener(t *testing.T, listener *listenertest.Listener, path string, body, answer any) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(rigContext(t), http.MethodPost, listener.URL+path, bytes.NewReader(raw))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+podToken)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	raw, err = io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode, "%s: %s", path, raw)
	require.NoError(t, json.Unmarshal(raw, answer))
}

func (h *podHub) relay(t *testing.T, session *rigClient, listener *listenertest.Listener) {
	t.Helper()
	var probes, frames atomic.Int64
	_, err := session.Subscribe(bus.DeliverSubject(podSession), func(message *natsgo.Msg) {
		if message.Header.Get(bus.ConnectionProbeHeader) == "1" {
			h.respond(t, session, message, &probes, bus.RelayReplyDone)
			return
		}
		h.respond(t, session, message, &frames, bus.RelayReplyReceived, bus.RelayReplyDone)
	})
	require.NoError(t, err)
	h.cluster.AwaitInterest(t, bus.DeliverSubject(podSession))
	postToListener(t, listener, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: podSession, Dir: "/podlogin", Topics: []string{}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "podlogin-epoch"},
	}, &listenerwire.SubscribeResponse{})
	var sent listenerwire.SendResponse
	for _, aim := range h.aims {
		postToListener(t, listener, "/v1/messages/send", listenerwire.SendRequest{
			MessageBody: listenerwire.MessageBody{Message: "answer this at " + aim}, TargetSession: podSession,
		}, &sent)
	}
	stream, err := h.js.Stream(rigContext(t), bus.Stream)
	require.NoError(t, err)
	last, err := stream.GetLastMsgForSubject(rigContext(t), sent.Topic)
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName(podSession)
	require.True(t, ok)
	testwait.Until(t, "the listener to take the session's answer to every frame", func() (string, bool) {
		consumer, err := h.js.Consumer(rigContext(t), bus.Stream, name)
		if err != nil {
			return err.Error(), false
		}
		floor := consumer.CachedInfo().AckFloor.Stream
		return fmt.Sprintf("acknowledged to %d of %d", floor, last.Sequence), floor >= last.Sequence
	})
	require.GreaterOrEqual(t, probes.Load(), int64(len(h.aims)), "probes that the session answered, at least one for each reply address")
}

func refusedSoFar(t *testing.T, client *rigClient, last string) []string {
	t.Helper()
	require.NoError(t, client.Publish(last, nil))
	lines := testwait.Until(t, "the server to refuse "+last+", which comes after every earlier publish", func() (string, bool) {
		lines := client.errs.String()
		return lines, strings.Contains(lines, last)
	})
	var refused []string
	for line := range strings.Lines(lines) {
		_, quoted, found := strings.Cut(line, `Permissions Violation for Publish to "`)
		require.True(t, found, "the client's error: %s", line)
		subject, _, _ := strings.Cut(quoted, `"`)
		refused = append(refused, subject)
	}
	return refused[:len(refused)-1]
}

func (h *podHub) write(t *testing.T, session *rigClient) {
	t.Helper()
	rights := []string{podReplies, podFrames}
	for _, right := range rights {
		for _, pattern := range podPatterns(t) {
			require.False(t, natsgrant.SubjectsOverlap(right, pattern), "the right %s reaches a subject of %s", right, pattern)
		}
	}
	tried := slices.Clone(h.subjects)
	for _, right := range rights {
		tried = append(tried, podLiteral(right))
	}
	for _, builder := range natsgrant.Builders() {
		for _, right := range builder.Grant.Publish {
			tried = append(tried, podLiteral(right))
		}
	}
	slices.Sort(tried)
	tried = slices.Compact(tried)
	for _, subject := range tried {
		require.NoError(t, session.Publish(subject, []byte("the login's own write")))
	}
	refused := refusedSoFar(t, session, "podlogin.refused.writes")
	for _, subject := range tried {
		held := slices.ContainsFunc(rights, func(right string) bool { return natsgrant.SubjectsOverlap(right, subject) })
		if allowed := !slices.Contains(refused, subject); allowed != held {
			t.Errorf("the server lets the login publish on %s: %t; its rights written by hand: %t", subject, allowed, held)
		}
	}
	t.Logf("%d subjects tried, %d of them of a store or a protected family", len(tried), len(h.subjects))
}

func (h *podHub) close(t *testing.T) {
	t.Helper()
	for _, admin := range h.admins {
		require.NoError(t, admin.Publish(podClosing, nil))
	}
	for closed := 0; closed < len(h.admins); {
		message := testwait.Receive(t, "the administrator to hear the closing message of each server", h.arrivals)
		if message.Subject == podClosing {
			closed++
			continue
		}
		t.Errorf("%.120q landed on %s", message.Data, message.Subject)
	}
}

func TestAPodsLoginOfTheOldPathLandsNothingOnAStoreOrAProtectedFamily(t *testing.T) {
	t.Parallel()
	h := startPodHub(t)
	listener := h.startListener(t)
	h.mark(t)
	dispatch, err := service(t, h.cluster.Servers[2].URL(), natsgrant.KindDispatch, "", "")
	require.NoError(t, err)
	reader := agentstream.NewNATS(dispatch.Conn)
	frames := make(chan agentstream.Frame, 8192)
	stop, err := reader.Subscribe(podSession, func(frame agentstream.Frame) { frames <- frame })
	require.NoError(t, err)
	defer stop()
	h.cluster.AwaitInterest(t, podFrames)
	before := h.stored(t)

	session, err := h.callout.sessionClient(t, h.cluster.Servers[1].URL(), podSession)
	require.NoError(t, err)
	h.request(t, session, frames)
	h.replay(t, session, reader)
	h.relay(t, session, listener)
	for _, subject := range refusedSoFar(t, session, "podlogin.refused.requests") {
		t.Errorf("the server refused the login a request or an answer on %s", subject)
	}
	for _, subject := range refusedSoFar(t, dispatch, "podlogin.refused.dispatch") {
		t.Errorf("Dispatch, which answers nothing that the login sends, was refused a publish on %s", subject)
	}
	h.write(t, session)
	h.close(t)
	after := h.stored(t)
	for _, subject := range h.subjects {
		if before[subject] != after[subject] {
			t.Errorf("%s changed for %s: before the login's requests %s; after them %s", h.streams[subject], subject, before[subject], after[subject])
		}
	}
}
