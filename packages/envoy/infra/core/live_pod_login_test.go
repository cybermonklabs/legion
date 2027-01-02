package core_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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

var podLedger = regexp.MustCompile("^" + regexp.QuoteMeta(testnats.KVSubject(bus.ListenerStateBucket, bus.ListenerLedgerPrefix(bus.ListenerDurable(rigListener)))) +
	`[0-9a-f]{32}\.` + regexp.QuoteMeta(bus.SessionKeyToken(podSession)) + "$")

// podTable is the topology table. A row whose byte limit its owners still owe takes one here: Apply makes no
// store without a limit, and the login must land nothing on it either.
func podTable(t *testing.T) []topology.Store {
	t.Helper()
	table := topology.Declared()
	for _, store := range table {
		if store.Unresolved() {
			store.Stream.MaxBytes = 64 << 20
		}
	}
	return table
}

// podStores is podTable without the stores the listener itself reads and writes during the test: a mark
// in one could change what the listener does, and its own writes change what the store holds.
func podStores(t *testing.T) []topology.Store {
	t.Helper()
	kept := []string{bus.Stream}
	for _, bucket := range append(bus.CopiedBuckets(), bus.LegionAgentBucket, bus.DPoPProofBucket) {
		kept = append(kept, "KV_"+bucket)
	}
	return slices.DeleteFunc(podTable(t), func(store topology.Store) bool { return slices.Contains(kept, store.Name()) })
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

// podInventory is what each store captures once a listener that makes its own streams has started on a hub
// that Apply made: Apply leaves the private wake lane out of the notification stream, and the listener adds it.
func podInventory(t *testing.T) map[string][]string {
	t.Helper()
	inventory := map[string][]string{}
	for _, bucket := range slices.Concat(bus.CopiedBuckets(), bus.ListenerBuckets(), []string{consumernames.SessionBucket}) {
		inventory["KV_"+bucket] = []string{"$KV." + bucket + ".>"}
	}
	for _, store := range podTable(t) {
		inventory[store.Name()] = store.CreateConfig().Subjects
	}
	inventory[bus.Stream] = append(inventory[bus.Stream], bus.PrivateLegionWakeSubjects())
	return inventory
}

type podHub struct {
	cluster  *testnats.Cluster
	callout  *rigCallout
	admins   []*rigClient
	js       jetstream.JetStream
	captures map[string][]string
	patterns []string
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

	_, err := reconcile.Apply(rigContext(t), h.admins[0].Conn, podTable(t), reconcile.Options{MakeMissing: true})
	require.NoError(t, err)
	h.keepMarks(t)
	require.NoError(t, bustest.ProvisionOn(t, h.admins[0].Conn, 3))
	_, err = consumernames.CreateSessionBucket(rigContext(t), h.admins[0].Conn, bus.ConnRequester{Conn: h.admins[0].Conn}, 3, consumernames.StoreState{Boundary: 1})
	require.NoError(t, err)
	return h
}

// keepMarks takes the age off fan-out's liveness store. Its 7 seconds would end the administrator's marks while the
// login sends its requests, and stored would read that as the login's change.
func (h *podHub) keepMarks(t *testing.T) {
	t.Helper()
	stream, err := h.js.Stream(rigContext(t), kvStream(topology.FanoutLivenessBucket))
	require.NoError(t, err)
	settings := stream.CachedInfo().Config
	require.NotZero(t, settings.MaxAge)
	settings.MaxAge = 0
	_, err = h.js.UpdateStream(rigContext(t), settings)
	require.NoError(t, err)
}

func (h *podHub) startListener(t *testing.T) *listenertest.Listener {
	t.Helper()
	credential := filepath.Join(t.TempDir(), "service-token")
	require.NoError(t, os.WriteFile(credential, []byte(rigTokenOf(natsgrant.KindListener)), 0o600))
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: h.cluster.Servers[2].URL(), MachineID: rigListener, Token: podToken, Unprovisioned: true,
		Env: []string{bus.ServiceTokenFileEnvVar + "=" + credential, bus.AllowRemoteEnvVar + "=1", bus.ReplicasEnvVar + "=3"},
	})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`, `"msg":"legion agent registry opened"`, `"msg":"listener lease acquired"`)
	return listener
}

func (h *podHub) held(t *testing.T) map[string][]string {
	t.Helper()
	held := map[string][]string{}
	streams := h.js.ListStreams(rigContext(t))
	for info := range streams.Info() {
		held[info.Config.Name] = info.Config.Subjects
	}
	require.NoError(t, streams.Err())
	return held
}

func (h *podHub) list(t *testing.T) {
	t.Helper()
	account, err := h.js.AccountInfo(rigContext(t))
	require.NoError(t, err)
	h.captures = h.held(t)
	inventory := podInventory(t)
	for name, captures := range inventory {
		require.Equal(t, captures, h.captures[name], "what %s captures on the hub, nothing where the hub lacks it; the code declares it", name)
	}
	require.Equal(t, account.Streams, len(h.captures), "the streams that the server lists, want as many as it counts on the hub")
	for _, captures := range h.captures {
		h.patterns = append(h.patterns, captures...)
	}
	families := natsgrant.ProtectedFamilies()
	for _, family := range families {
		h.patterns = append(h.patterns, family.Capture)
	}
	for _, pattern := range h.patterns {
		subject := podLiteral(pattern)
		h.subjects = append(h.subjects, subject)
		for name, captures := range h.captures {
			if slices.ContainsFunc(captures, func(capture string) bool { return natsgrant.SubjectsOverlap(capture, subject) }) {
				h.streams[subject] = name
			}
		}
	}
	declared := slices.Concat(podPatterns(t), slices.Concat(slices.Collect(maps.Values(inventory))...))
	slices.Sort(declared)
	for _, pattern := range slices.Compact(declared) {
		if !slices.Contains(h.subjects, podLiteral(pattern)) {
			t.Errorf("the list of subjects lacks %s, which the code declares", pattern)
		}
	}
	captured := len(slices.Concat(slices.Collect(maps.Values(h.captures))...))
	require.Equal(t, captured+len(families), len(h.subjects), "the length of the list, want one for each of the %d captures of the hub's %d streams and one for each protected family", captured, len(h.captures))
	slices.Sort(h.subjects)
	h.subjects = slices.Compact(h.subjects)
	h.aims = append(slices.Clone(h.subjects), bus.DeliverSubject(podSession))
	t.Logf("%d subjects, from %d captures of %d streams and %d protected families; the code declares %d of the streams, %d of them in podStores",
		len(h.subjects), captured, len(h.captures), len(families), len(inventory), len(podStores(t)))
}

func ownReport(subject string, data []byte) bool {
	var report contracts.Envelope
	return subject == bus.LegionWakeTopic && json.Unmarshal(data, &report) == nil && report.Source == "envoy" && report.Topic == subject
}

func (h *podHub) heard(t *testing.T, what string) *natsgo.Msg {
	t.Helper()
	for {
		message := testwait.Receive(t, what, h.arrivals)
		if !ownReport(message.Subject, message.Data) {
			return message
		}
	}
}

func (h *podHub) mark(t *testing.T) {
	t.Helper()
	for _, subject := range append(slices.Clone(h.subjects), podClosing) {
		_, err := h.admins[0].ChanSubscribe(subject, h.arrivals)
		require.NoError(t, err)
	}
	h.cluster.AwaitInterest(t, podClosing)
	var marked []string
	for _, pattern := range podPatterns(t) {
		marked = append(marked, podLiteral(pattern))
	}
	slices.Sort(marked)
	for _, subject := range slices.Compact(marked) {
		if h.streams[subject] == "" {
			require.NoError(t, h.admins[0].Publish(subject, []byte(podMark)))
		} else {
			_, err := h.js.Publish(rigContext(t), subject, []byte(podMark))
			require.NoError(t, err, subject)
		}
		require.Equal(t, podMark, string(h.heard(t, "the administrator to hear its mark on "+subject).Data))
	}
}

func (h *podHub) stored(t *testing.T) map[string]string {
	t.Helper()
	wholes := map[string]string{}
	for _, store := range podStores(t) {
		stream, err := h.js.Stream(rigContext(t), store.Name())
		require.NoError(t, err)
		if store.Name() == "KV_"+bus.ListenerStateBucket {
			info, err := stream.Info(rigContext(t), jetstream.WithSubjectFilter(">"))
			require.NoError(t, err)
			lease := testnats.KVSubject(bus.ListenerStateBucket, bus.ListenerLeaseKey(rigListener))
			require.Contains(t, info.State.Subjects, lease, "the lease that the listener renews by itself")
			delete(info.State.Subjects, lease)
			for subject := range info.State.Subjects {
				if podLedger.MatchString(subject) {
					delete(info.State.Subjects, subject)
				}
			}
			wholes[store.Name()] = fmt.Sprintf("%v beside the listener's own lease and its own ledger for the session, ", info.State.Subjects)
			continue
		}
		if store.Name() == "KV_"+native.PresenceBucket {
			info, err := stream.Info(rigContext(t), jetstream.WithSubjectFilter(">"))
			require.NoError(t, err)
			key, err := native.PresenceKey(podSession, "")
			require.NoError(t, err)
			delete(info.State.Subjects, testnats.KVSubject(native.PresenceBucket, key))
			wholes[store.Name()] = fmt.Sprintf("%v beside the record that the listener writes of the session, ", info.State.Subjects)
			continue
		}
		state := stream.CachedInfo().State
		wholes[store.Name()] = fmt.Sprintf("%d messages of %d bytes up to sequence %d, ", state.Msgs, state.Bytes, state.LastSeq)
	}
	stored := map[string]string{}
	for subject, name := range h.streams {
		stream, err := h.js.Stream(rigContext(t), name)
		require.NoError(t, err)
		info, err := stream.Info(rigContext(t), jetstream.WithSubjectFilter(subject))
		require.NoError(t, err)
		stored[subject] = fmt.Sprintf("%s%d on the subject", wholes[name], info.State.Subjects[subject])
		if info.State.Subjects[subject] > 0 {
			last, err := stream.GetLastMsgForSubject(rigContext(t), subject)
			require.NoError(t, err, subject)
			if subject == bus.LegionWakeTopic {
				require.True(t, string(last.Data) == podMark || ownReport(subject, last.Data), "the last message on %s: %q", subject, last.Data)
				stored[subject] = "the mark and the listener's own reports"
				continue
			}
			stored[subject] += fmt.Sprintf(", the last at sequence %d with %q", last.Sequence, last.Data)
		}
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
		for _, pattern := range h.patterns {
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
	t.Logf("%d subjects tried, %d of them of a stream on the hub or a protected family", len(tried), len(h.subjects))
}

func (h *podHub) close(t *testing.T) {
	t.Helper()
	for _, admin := range h.admins {
		require.NoError(t, admin.Publish(podClosing, nil))
	}
	for closed := 0; closed < len(h.admins); {
		message := h.heard(t, "the administrator to hear the closing message of each server")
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
	h.list(t)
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
	require.Equal(t, h.captures, h.held(t), "what each stream on the hub captures after the login's requests, want what the list of subjects was made from")
}
