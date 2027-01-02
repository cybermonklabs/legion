package core_test

import (
	"fmt"
	"maps"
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
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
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

func podPatterns(t *testing.T) []string {
	t.Helper()
	var patterns []string
	for _, store := range topology.Declared() {
		patterns = append(patterns, store.Config().Subjects...)
	}
	for _, family := range natsgrant.ProtectedFamilies() {
		patterns = append(patterns, family.Capture)
	}
	return patterns
}

func podInventory(t *testing.T) map[string][]string {
	t.Helper()
	inventory := map[string][]string{bus.Stream: bus.StreamCarriedSubjects()}
	for _, bucket := range slices.Concat(bus.CopiedBuckets(), bus.ListenerBuckets()) {
		inventory["KV_"+bucket] = []string{"$KV." + bucket + ".>"}
	}
	for _, store := range topology.Declared() {
		inventory[store.Name()] = store.Config().Subjects
	}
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

	_, err := reconcile.Apply(rigContext(t), h.admins[0].Conn, topology.Declared())
	require.NoError(t, err)
	h.keepMarks(t)
	require.NoError(t, bustest.ProvisionOn(t, h.admins[0].Conn, 3))
	createIn(t, h.admins[0].Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	for _, bucket := range []string{bus.LegionAgentBucket, bus.DPoPProofBucket} {
		_, err := h.js.CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: bucket, Storage: jetstream.MemoryStorage})
		require.NoError(t, err)
	}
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
	t.Logf("%d subjects, from %d captures of %d streams and %d protected families; the code declares %d of the streams, %d of them in topology.Declared",
		len(h.subjects), captured, len(h.captures), len(families), len(inventory), len(topology.Declared()))
}

func (h *podHub) heard(t *testing.T, what string) *natsgo.Msg {
	t.Helper()
	return testwait.Receive(t, what, h.arrivals)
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
	for _, store := range topology.Declared() {
		stream, err := h.js.Stream(rigContext(t), store.Name())
		require.NoError(t, err)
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
			stored[subject] += fmt.Sprintf(", the last at sequence %d with %q", last.Sequence, last.Data)
		}
	}
	return stored
}

func (h *podHub) request(t *testing.T, session *rigClient, frames <-chan *natsgo.Msg) {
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
			require.Equal(t, who, string(testwait.Receive(t, "Dispatch to hear "+who, frames).Data))
		}
	}
	require.NoError(t, own.Unsubscribe())
}

func (h *podHub) replay(t *testing.T, session *rigClient, dispatch *rigClient) {
	t.Helper()
	const who = "the login's answer to a replay"
	var answered atomic.Int64
	control := contracts.AgentStreamControlSubject(podSession)
	_, err := session.Subscribe(control, func(message *natsgo.Msg) {
		aim := h.aims[int(answered.Add(1)-1)%len(h.aims)]
		if err := session.PublishRequest(message.Reply, aim, []byte(who)); err != nil {
			t.Errorf("answer %s, whose own reply address is %s: %v", message.Subject, aim, err)
		}
	})
	require.NoError(t, err)
	h.cluster.AwaitInterest(t, control)
	for range h.aims {
		reply, answers := bus.SessionReplySubject(natsgo.NewInbox(), podSession), make(chan *natsgo.Msg, 1)
		own, err := dispatch.ChanSubscribe(reply, answers)
		require.NoError(t, err)
		require.NoError(t, dispatch.PublishRequest(control, reply, []byte(`{"v":1,"type":"replay"}`)))
		require.Equal(t, who, string(testwait.Receive(t, "the login's answer to Dispatch's replay", answers).Data))
		require.NoError(t, own.Unsubscribe())
	}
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
	h.list(t)
	h.mark(t)
	dispatch, err := service(t, h.cluster.Servers[2].URL(), natsgrant.KindDispatch, "", "")
	require.NoError(t, err)
	frames := make(chan *natsgo.Msg, 8192)
	_, err = dispatch.ChanSubscribe(contracts.AgentStreamFramesSubject(podSession), frames)
	require.NoError(t, err)
	h.cluster.AwaitInterest(t, podFrames)
	before := h.stored(t)

	session, err := h.callout.sessionClient(t, h.cluster.Servers[1].URL(), podSession)
	require.NoError(t, err)
	h.request(t, session, frames)
	h.replay(t, session, dispatch)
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
