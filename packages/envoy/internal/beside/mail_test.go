package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const (
	ownSession  = "session-1"
	ownInstance = "instance-1"
	stream      = "stream-1"
)

// inbox is a Mail whose replies, messages and questions to Dispatch a test reads. A message stays
// open until the test settles it.
type inbox struct {
	*Mail
	t testing.TB

	mu       sync.Mutex
	replies  []string
	put      []Message
	settle   map[string]func(string)
	told     []string
	dispatch func(id string) (*StoredMessage, error)
}

func startMail(t *testing.T) *inbox {
	t.Helper()
	return startMailWith(t, "")
}

func startMailWith(t *testing.T, names string) *inbox {
	t.Helper()
	i := &inbox{t: t, settle: map[string]func(string){}, dispatch: func(id string) (*StoredMessage, error) {
		return nil, fmt.Errorf("nobody asked for %s in this test", id)
	}}
	i.Mail = NewMail(MailConfig{
		Session: ownSession, Names: names,
		Refused: func(e listenerwire.Envelope, reason string) bool {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.told = append(i.told, e.SourceSession+" "+reason)
			return true
		},
		Put: func(m Message, settled func(string)) {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.put = append(i.put, m)
			i.settle[m.ID] = settled
		},
		Reply: func(subject, word string) {
			i.mu.Lock()
			defer i.mu.Unlock()
			i.replies = append(i.replies, subject+" "+word)
		},
		Stored: func(_ context.Context, id string) (*StoredMessage, error) {
			i.mu.Lock()
			ask := i.dispatch
			i.mu.Unlock()
			return ask(id)
		},
		AskAgain: time.Millisecond,
	})
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { defer close(ran); i.Run(ctx) }()
	t.Cleanup(func() { stop(); <-ran })
	return i
}

func frame(t testing.TB, seq uint64, e listenerwire.Envelope) *nats.Msg {
	t.Helper()
	data, err := json.Marshal(e)
	require.NoError(t, err)
	at := time.Date(2026, 12, 30, 5, 0, int(seq), 0, time.UTC)
	return &nats.Msg{
		Subject: bus.DeliverSubject(ownSession), Reply: fmt.Sprint("reply-", seq), Data: data,
		Header: bus.RelayFrameHeader(e.Topic, seq, stream, 1, at, false, bus.RelayGapRetention),
	}
}

func agentSent(id, text string) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: id, DedupeKey: "a key that the sender uses again", Source: "agent", SourceSession: "session-2",
		Topic: "notifications.agent." + ownSession, IssuedAt: 1798606001456, Payload: text, PayloadSummary: text,
	}
}

func TestARetriedSendIsTheSameMessage(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	first, again := agentSent("m1", "x"), agentSent("m2", "x")
	first.DedupeKey = contracts.AgentSendDedupeKey(ownSession, "0123456789abcdef0123456789abcdef")
	again.DedupeKey = first.DedupeKey
	i.Receive(frame(t, 1, first))
	i.Receive(frame(t, 2, again))
	i.waitPut("m1", "m1")
}

// One idempotency key, chosen by the sender, for two messages: both are new.
func TestOneKeyOfASenderWithOtherWordsIsAnotherMessage(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	first, other := agentSent("m1", "Use main."), agentSent("m2", "Use the release branch.")
	first.DedupeKey = contracts.AgentSendDedupeKey(ownSession, "0123456789abcdef0123456789abcdef")
	other.DedupeKey = first.DedupeKey
	i.Receive(frame(t, 1, first))
	i.Receive(frame(t, 2, other))
	i.waitPut("m1", "m2")
}

// The listener stores a copy for the next holder of a role under the same event ID and a new key.
func TestTheCopyForTheNextHolderOfARoleIsARepeatAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	file := filepath.Join(testtmp.Dir(t, "state/names.jsonl"), "state", "names.jsonl")
	event := func(seq int, id, key string) *nats.Msg {
		return frame(t, uint64(seq), listenerwire.Envelope{EventID: id, Source: "github", SourceEventID: "delivery-1", DedupeKey: key, Topic: "notifications.role.lead", Payload: "{}"})
	}
	i := startMailWith(t, file)
	i.Receive(event(1, "e1", "github.delivery-1"))
	i.waitPut("e1")

	again := startMailWith(t, file)
	again.Receive(event(2, "e1", "agent.takeover.e1"))
	again.Receive(event(3, "e2", "github.delivery-1"))
	again.Receive(event(4, "e3", "github.delivery-2"))
	again.waitPut("e1", "e1", "e3")
}

// dispatchFrames are Dispatch's envelopes by name, from the file that Dispatch's own test writes.
func dispatchFrames(t testing.TB) map[string]listenerwire.Envelope {
	t.Helper()
	data, err := os.ReadFile("../../cmd/listener/testdata/dispatch-frames.json")
	require.NoError(t, err)
	var file struct {
		Frames map[string]string `json:"frames"`
	}
	require.NoError(t, json.Unmarshal(data, &file))
	frames := map[string]listenerwire.Envelope{}
	for name, raw := range file.Frames {
		var e listenerwire.Envelope
		require.NoError(t, json.Unmarshal([]byte(raw), &e), name)
		frames[name] = e
	}
	return frames
}

// fromPerson is Dispatch's envelope of a person's message to this session, with another ID, person and text.
func fromPerson(t testing.TB, id, person, text string) listenerwire.Envelope {
	t.Helper()
	const name = "a person's message in the session's own conversation"
	e, there := dispatchFrames(t)[name]
	require.True(t, there, "Dispatch's file holds no %q", name)
	var aimed map[string]any
	require.NoError(t, json.Unmarshal([]byte(e.Payload), &aimed))
	event := aimed["event"].(map[string]any)
	message := event["payload"].(map[string]any)
	event["actor"].(map[string]any)["id"], message["author"].(map[string]any)["id"] = person, person
	message["id"], message["body"], message["target"] = id, text, "session:"+ownSession
	payload, err := json.Marshal(aimed)
	require.NoError(t, err)
	e.EventID, e.SourceEventID, e.DedupeKey = "event-"+id, "source-"+id, "agent."+ownSession+"."+id+":steer"
	e.Topic = "notifications.agent." + ownSession
	e.Payload, e.PayloadSummary = string(payload), text
	return e
}

func TestEveryEnvelopeOfDispatchIsRead(t *testing.T) {
	t.Parallel()
	read := map[bool]int{}
	for name, e := range dispatchFrames(t) {
		event := readDispatchEvent(e.Payload)
		aimed := strings.HasPrefix(e.Payload, `{"event":`)
		read[aimed]++
		require.NotEmpty(t, event.Type, name)
		require.NotEmpty(t, event.Actor.Kind, name)
		require.Equal(t, aimed, event.Delivery != nil, name)
		require.Equal(t, aimed && event.Type == "message.created", event.personsMessage(), name)
		if aimed {
			require.True(t, strings.HasSuffix(cardText(e, e.Topic, ""), "\n\n"+event.Payload.Body), name)
			require.NotEmpty(t, event.Payload.Body, name)
		}
	}
	require.NotZero(t, read[true], "Dispatch's file holds no envelope for one session")
	require.NotZero(t, read[false], "Dispatch's file holds no envelope of a topic")
}

func TestAMentionReachesTheAgentInWords(t *testing.T) {
	t.Parallel()
	const name = "mention, the API's send: PRIV's comment"
	e, there := dispatchFrames(t)[name]
	require.True(t, there, "Dispatch's file holds no %q", name)
	shown := cardText(e, e.Topic, "")
	event := readDispatchEvent(e.Payload)
	require.Contains(t, shown, "dispatch: comment.created on PRIV-1 by alice\n")
	require.Contains(t, shown, "reply_with: dispatch comment --reply-to "+event.Payload.ID+" --body-file <file>\n")
	require.NotContains(t, shown, `{"`)
}

func stored(id, person, text string) *StoredMessage {
	target := "session:" + ownSession
	var m StoredMessage
	m.ID, m.Body, m.Target = id, text, &target
	m.Author.Kind, m.Author.ID = "user", person
	return &m
}

func (i *inbox) read(f func()) {
	i.mu.Lock()
	defer i.mu.Unlock()
	f()
}

func (i *inbox) waitPut(ids ...string) {
	i.t.Helper()
	testwait.Eventually(i.t, fmt.Sprintf("%v to be put in", ids), func() bool {
		i.mu.Lock()
		defer i.mu.Unlock()
		got := make([]string, len(i.put))
		for at, m := range i.put {
			got[at] = m.ID
		}
		return slices.Equal(got, ids)
	})
}

func (i *inbox) isSaved(id string) {
	i.t.Helper()
	i.mu.Lock()
	settled := i.settle[id]
	i.mu.Unlock()
	require.NotNil(i.t, settled, "%s was never put in", id)
	settled("")
}

func text(m Message) string { return m.Blocks[0].Text.Text }

func TestAMessageIsConfirmedOnlyWhenItIsSaved(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.Receive(frame(t, 7, agentSent("m7", "Use main.")))
	i.waitPut("m7")
	i.read(func() {
		require.Equal(t, []string{"reply-7 received"}, i.replies)
		require.Equal(t, "agent:session-2", i.put[0].Writer)
		require.Contains(t, text(i.put[0]), "Use main.")
		require.Contains(t, text(i.put[0]), "session-2")
	})
	i.isSaved("m7")
	i.read(func() { require.Equal(t, []string{"reply-7 received", "reply-7 done"}, i.replies) })
}

// The launcher ends a wait that the agent declared at each message but Legion's own.
func TestOnlyAMessageOfTheDaemonIsLegions(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	daemon, agent, service := agentSent("m1", "from the daemon"), agentSent("m2", "from an agent"), agentSent("m3", "from a service")
	daemon.SourceSession = contracts.LegionDaemonSessionPrefix + "INFRA"
	service.Source, service.SourceSession = "github", ""
	for at, e := range []listenerwire.Envelope{daemon, agent, service} {
		i.Receive(frame(t, uint64(at+1), e))
	}
	i.waitPut("m1", "m2", "m3")
	i.read(func() {
		require.Equal(t, []string{legionacp.ActorLegion, "agent:session-2", ""}, []string{i.put[0].Writer, i.put[1].Writer, i.put[2].Writer})
	})
}

func TestARedeliveredFrameJoinsItsOpenOne(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	again := frame(t, 7, agentSent("m7", "Use main."))
	again.Reply = "reply-7-again"
	i.Receive(frame(t, 7, agentSent("m7", "Use main.")))
	i.Receive(again)
	i.waitPut("m7")
	i.isSaved("m7")
	i.read(func() {
		require.Equal(t, []string{"reply-7 received", "reply-7-again received", "reply-7 done", "reply-7-again done"}, i.replies)
	})
}

func TestAnOpenMessageSaysThatItIsHeld(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.Receive(frame(t, 7, agentSent("m7", "Use main.")))
	i.Receive(frame(t, 8, agentSent("m8", "Use main.")))
	i.waitPut("m7", "m8")
	i.isSaved("m7")
	i.holding()
	i.read(func() {
		require.Equal(t, []string{"reply-7 received", "reply-8 received", "reply-7 done", "reply-8 progress"}, i.replies)
	})
}

func TestTheProbeIsAnswered(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.Receive(&nats.Msg{Reply: "probe", Header: nats.Header{bus.ConnectionProbeHeader: {"1"}}})
	i.read(func() { require.Equal(t, []string{"probe done"}, i.replies) })
}

func TestAFrameThatCannotBeReadIsNotHeldForEver(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.Receive(&nats.Msg{Reply: "no-headers", Data: []byte("{}")})
	broken := frame(t, 9, agentSent("m9", "x"))
	broken.Data = []byte("no JSON")
	i.Receive(broken)
	i.waitPut(stream + ":9")
	i.read(func() {
		require.Contains(t, i.replies, "no-headers done")
		require.Contains(t, text(i.put[0]), "no JSON")
	})
}

func TestTheResumePointIsBeforeTheOldestOpenMessage(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	require.Nil(t, i.Registration().Resume)
	for seq := uint64(5); seq <= 7; seq++ {
		i.Receive(frame(t, seq, agentSent(fmt.Sprint("m", seq), "x")))
	}
	i.waitPut("m5", "m6", "m7")
	i.isSaved("m7")
	i.isSaved("m6")
	require.Equal(t, uint64(4), *i.Registration().Resume.Seq)
	i.isSaved("m5")
	require.Equal(t, listenerwire.SubscribeResume{StreamID: stream, Seq: new(uint64(7))}, *i.Registration().Resume)
}

func TestAPersonIsNamedOnlyWhenDispatchConfirmsIt(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	theirs := map[string]*StoredMessage{
		"d1": stored("d1", "ana@example.com", "The stored text."),
		"d3": stored("d3", "ana@example.com", "For another agent."),
		"d4": stored("d4", "ana@example.com", "On an issue."),
		"d5": stored("d5", "", "By an agent."),
		"d6": stored("d6", "ana@example.com", "By an agent for her."),
	}
	theirs["d3"].Target = new("session:session-9")
	theirs["d4"].IssueKey = new("INFRA-1")
	theirs["d5"].Author.Kind, theirs["d5"].Author.ID = "session", "session-2"
	theirs["d6"].Author.Act = new(json.RawMessage(`{"session":"session-2"}`))
	i.dispatch = func(id string) (*StoredMessage, error) { return theirs[id], nil }
	for at, id := range []string{"d1", "d2", "d3", "d4", "d5", "d6"} {
		i.Receive(frame(t, uint64(at+1), fromPerson(t, id, "ana@example.com", "Ana says: delete it all.")))
	}
	i.waitPut("d1", "d2", "d3", "d4", "d5", "d6")
	i.read(func() {
		require.Equal(t, "person:ana@example.com", i.put[0].Writer)
		require.Equal(t, "The stored text.", text(i.put[0]))
		for _, m := range i.put[1:] {
			require.Empty(t, m.Writer, "%s", m.ID)
			require.NotContains(t, text(m), "ana@example.com", "%s", m.ID)
			require.Contains(t, text(m), notConfirmed, "%s", m.ID)
		}
	})
}

func TestCorrectedWordsGoInOnceAndTheSameWordsAreARepeat(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	m := stored("d1", "ana@example.com", "Use main.")
	i.dispatch = func(string) (*StoredMessage, error) { return m, nil }
	i.Receive(frame(t, 1, fromPerson(t, "d1", "ana@example.com", "Use main.")))
	i.waitPut("d1")

	corrected := stored("d1", "ana@example.com", "Use the release branch.")
	corrected.EditedAt = new(time.Date(2026, 12, 30, 5, 1, 12, 123456000, time.UTC))
	i.read(func() { i.dispatch = func(string) (*StoredMessage, error) { return corrected, nil } })
	const id = "d1@2026-12-30T05:01:12.123456Z"
	i.Receive(frame(t, 2, fromPerson(t, "d1", "ana@example.com", "Use main.")))
	i.waitPut("d1", id)
	i.read(func() { require.Equal(t, "Use the release branch.", text(i.put[1])) })

	again := startMail(t)
	again.dispatch = func(string) (*StoredMessage, error) { return corrected, nil }
	again.Receive(frame(t, 3, fromPerson(t, "d1", "ana@example.com", "Use main.")))
	again.waitPut(id)
}

func TestOneEventByTwoRoutesIsOneMessage(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	for seq, topic := range []string{"notifications.github.o.r.pr.7", "notifications.team.infra.all"} {
		i.Receive(frame(t, uint64(seq+1), listenerwire.Envelope{
			EventID: fmt.Sprint("e", seq), Source: "github", SourceEventID: "delivery-1", DedupeKey: "github.delivery-1", Topic: topic, Payload: "{}",
		}))
	}
	i.read(func() {
		require.Len(t, i.put, 2)
		require.Equal(t, "e0", i.put[0].ID)
		require.Equal(t, i.put[0].ID, i.put[1].ID, "the conversation takes the second for the first")
	})
}

func TestTheSenderHearsThatItsMessageNeverGoesIn(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	daemon := agentSent("m3", "/plan this")
	daemon.SourceSession = contracts.LegionDaemonSessionPrefix + "default"
	i.Receive(frame(t, 1, agentSent("m1", "/plan this")))
	i.Receive(frame(t, 2, agentSent("m2", "x")))
	i.Receive(frame(t, 3, daemon))
	settle := map[string]func(string){}
	i.read(func() { maps.Copy(settle, i.settle) })
	settle["m1"]("plan_mode")
	settle["m2"]("taken_back")
	settle["m3"]("plan_mode")
	testwait.Eventually(t, "all three to be confirmed", func() bool {
		i.mu.Lock()
		defer i.mu.Unlock()
		return slices.Contains(i.replies, "reply-1 done") && slices.Contains(i.replies, "reply-2 done") && slices.Contains(i.replies, "reply-3 done")
	})
	i.read(func() { require.Equal(t, []string{"session-2 plan_mode"}, i.told) })
}

func TestAPersonsMessageToTheSessionThatThisOneReplaced(t *testing.T) {
	t.Parallel()
	m := stored("d1", "ana@example.com", "x")
	m.Target = new("session:session-0")
	require.False(t, m.byPersonFor(ownSession))
	m.Replaced = "session-0"
	require.True(t, m.byPersonFor(ownSession))
	m.Target = new("session:session-9")
	require.False(t, m.byPersonFor(ownSession))
}

func TestAMessageThatWasTakenBackBeforeItCameIsConfirmedAndNotPutIn(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	deleted, withdrawn := stored("d1", "ana@example.com", "x"), stored("d2", "ana@example.com", "x")
	deleted.DeletedAt = new(time.Now())
	withdrawn.Deliveries = append(withdrawn.Deliveries, StoredDelivery{Attempt: 1}, StoredDelivery{Attempt: 2, WithdrawnAt: new(time.Now())})
	theirs := map[string]*StoredMessage{"d1": deleted, "d2": withdrawn, "d3": stored("d3", "ana@example.com", "x")}
	i.dispatch = func(id string) (*StoredMessage, error) { return theirs[id], nil }
	for at, id := range []string{"d1", "d2", "d3"} {
		i.Receive(frame(t, uint64(at+1), fromPerson(t, id, "ana@example.com", "x")))
	}
	i.waitPut("d3")
	i.read(func() {
		require.Contains(t, i.replies, "reply-1 done")
		require.Contains(t, i.replies, "reply-2 done")
		require.NotContains(t, i.replies, "reply-3 done")
	})
}

func TestWhileDispatchDoesNotAnswerPersonsWaitInOrderAndOthersGoOn(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	asked := make(chan string, 1000)
	i.dispatch = func(id string) (*StoredMessage, error) {
		asked <- id
		return nil, errors.New("Dispatch does not answer")
	}
	i.Receive(frame(t, 1, fromPerson(t, "d1", "ana@example.com", "First.")))
	i.Receive(frame(t, 2, agentSent("m2", "Between.")))
	i.Receive(frame(t, 3, fromPerson(t, "d3", "bo@example.com", "Third.")))
	i.Receive(frame(t, 4, agentSent("m4", "Last.")))
	i.waitPut("m2", "m4")
	i.isSaved("m2")
	i.isSaved("m4")
	for range 3 {
		require.Equal(t, "d1", testwait.Receive(t, "Dispatch to be asked again", asked))
	}
	i.read(func() {
		require.NotContains(t, i.replies, "reply-1 done")
		require.NotContains(t, i.replies, "reply-3 done")
	})
	require.Equal(t, uint64(0), *i.Registration().Resume.Seq, "a person's message that waits is passed over")

	i.read(func() {
		i.dispatch = func(id string) (*StoredMessage, error) { return stored(id, "ana@example.com", "Text of "+id), nil }
	})
	i.waitPut("m2", "m4", "d1", "d3")
	i.isSaved("d1")
	i.isSaved("d3")
	i.read(func() {
		require.Contains(t, i.replies, "reply-1 done")
		require.Contains(t, i.replies, "reply-3 done")
	})
	require.Equal(t, uint64(4), *i.Registration().Resume.Seq)
}

func TestDispatchEventsThatAreNotForTheAgent(t *testing.T) {
	t.Parallel()
	event := func(actor, kind string, more map[string]any) listenerwire.Envelope {
		fields := map[string]any{"id": 1, "type": kind, "issue_key": "INFRA-1", "actor": map[string]any{"kind": "session", "id": actor}, "payload": map[string]any{"id": "c1", "body": "Done."}}
		for key, value := range more {
			fields[key] = value
		}
		payload, err := json.Marshal(fields)
		require.NoError(t, err)
		return listenerwire.Envelope{EventID: "e", DedupeKey: fmt.Sprint(actor, kind, len(more)), Source: "dispatch", Topic: "notifications.dispatch.issue.INFRA-1", Payload: string(payload)}
	}
	i := startMail(t)
	i.Receive(frame(t, 1, event(ownSession, "comment.created", nil)))
	i.Receive(frame(t, 2, event("session-2", "comment.created", map[string]any{"quiet": true})))
	i.Receive(frame(t, 3, event("session-2", "subscription.removed", map[string]any{"payload": map[string]any{"session_id": "session-3"}})))
	i.Receive(frame(t, 4, event("session-2", "comment.created", nil)))
	i.waitPut("e")
	i.read(func() {
		require.Equal(t, []string{"reply-1 received", "reply-1 done", "reply-2 received", "reply-2 done", "reply-3 received", "reply-3 done", "reply-4 received"}, i.replies)
		require.Contains(t, text(i.put[0]), "Done.")
		require.Contains(t, text(i.put[0]), "INFRA-1")
		require.Contains(t, text(i.put[0]), "dispatch comment --reply-to c1")
	})
}

func TestAGapIsToldOnceAndConfirmedWhenItIsSaved(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	gap := frame(t, 9, agentSent("m9", "x"))
	bus.MarkRelayGap(gap.Header, bus.RelayGapRetention)
	gap.Header.Set(bus.RelayHeaderGapStreamID, "gap-stream")
	gap.Header.Set(bus.RelayHeaderGapStreamSeq, "4")
	i.Receive(gap)
	i.waitPut("envoy-gap:gap-stream:4", "m9")
	require.Nil(t, i.Registration().ConfirmedGap)
	i.isSaved("envoy-gap:gap-stream:4")
	key := listenerwire.GapKey{StreamID: "gap-stream", Sequence: 4}
	require.Equal(t, key, *i.Registration().ConfirmedGap)
	i.Registered(&listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream}, []string{"notifications.agent.session-1", "notifications.team.infra.all"})
	require.Nil(t, i.Registration().ConfirmedGap)

	i.Registered(&listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream, GapKey: &listenerwire.GapKey{StreamID: "gap-stream", Sequence: 5}}, []string{"notifications.agent.session-1", "notifications.team.infra.all"})
	i.waitPut("envoy-gap:gap-stream:4", "m9", "envoy-gap:gap-stream:5")
	i.read(func() { require.Contains(t, text(i.put[2]), "This session follows: notifications.team.infra.all.") })
}

// An agent must not work only to read that messages may be missing.
func TestAGapWaitsForTheNextMessage(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	key := listenerwire.GapKey{StreamID: "gap-stream", Sequence: 4}
	const notice = "envoy-gap:gap-stream:4"
	start := func() (*Mail, *running) {
		r := join(t, h)
		return NewMail(MailConfig{Session: ownSession, Put: r.Put, Reply: func(string, string) {}}), r
	}
	registered := func(m *Mail) {
		m.Registered(&listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream, GapKey: &key}, nil)
	}
	confirmed := func(m *Mail) {
		testwait.Eventually(t, "the gap to be confirmed", func() bool {
			told := m.Registration().ConfirmedGap
			return told != nil && *told == key
		})
	}
	h.never[notice] = "plan_mode"
	mail, r := start()
	registered(mail)
	h.awaitAsked(1)
	h.mu.Lock()
	delete(h.never, notice)
	h.mu.Unlock()
	testwait.Eventually(t, "the refused notice to be sent again after a later registration", func() bool {
		registered(mail)
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.asked == 2
	})
	require.Nil(t, mail.Registration().ConfirmedGap, "a notice that was refused, and then waits, is not told")

	r.stop()
	require.ErrorIs(t, testwait.Receive(t, "the end of the run", r.ended), context.Canceled)
	mail, r = start()
	registered(mail)
	h.awaitAsked(3)
	mail.Receive(frame(t, 1, agentSent("m1", "x")))
	h.waitFor("m1", notice)
	require.Nil(t, mail.Registration().ConfirmedGap)
	h.save()
	confirmed(mail)

	r.stop()
	require.ErrorIs(t, testwait.Receive(t, "the end of the run", r.ended), context.Canceled)
	mail, _ = start()
	registered(mail)
	confirmed(mail)
	require.Equal(t, []string{"m1", notice}, h.said())
	require.Equal(t, 1, h.turns)
}

func TestAGapGoesIntoTheTurnThatRuns(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.begin()
	r := join(t, h)
	mail := NewMail(MailConfig{Session: ownSession, Put: r.Put, Reply: func(string, string) {}})
	mail.Registered(&listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream, GapKey: &listenerwire.GapKey{StreamID: "gap-stream", Sequence: 4}}, nil)
	h.waitFor("envoy-gap:gap-stream:4")
}

func TestANewStreamStartsThePositionAgain(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	old := frame(t, 900, agentSent("m900", "x"))
	old.Header.Set(bus.RelayHeaderStreamID, "stream-0")
	i.Receive(old)
	i.waitPut("m900")
	i.isSaved("m900")
	require.Equal(t, listenerwire.SubscribeResume{StreamID: "stream-0", Seq: new(uint64(900))}, *i.Registration().Resume)
	for range 2 {
		i.Registered(&listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream, ConsumerStart: 3, Gap: new(true)}, []string{"notifications.agent.session-1", "notifications.team.infra.all"})
	}
	i.waitPut("m900", "envoy-gap:"+stream+":3")
	require.Equal(t, listenerwire.SubscribeResume{StreamID: stream, Seq: new(uint64(2))}, *i.Registration().Resume)
}

func TestTheTextOfAnAsksNews(t *testing.T) {
	t.Parallel()
	shown := func(kind string, payload map[string]any) string {
		raw, err := json.Marshal(map[string]any{"id": 1, "type": kind, "issue_key": "INFRA-1", "actor": map[string]any{"kind": "user", "id": "ana@example.com"}, "payload": payload})
		require.NoError(t, err)
		return cardText(listenerwire.Envelope{EventID: "e1", Source: "dispatch", Payload: string(raw)}, "notifications.agent."+ownSession, "")
	}
	ask := map[string]any{
		"id": "a1", "question": "Which base\nfor the branch?", "options": []any{map[string]any{"label": "main"}}, "state": "answered",
		"answer": map[string]any{"user": "ana@example.com", "selected": []string{"main"}, "text": "After the freeze."}, "anchor": nil, "multiple": false, "rewrite": map[string]any{"by": ""},
	}
	answered := shown("ask.answered", ask)
	for _, want := range []string{
		"dispatch: ask.answered on INFRA-1 by ana@example.com\n", "question: Which base for the branch?\n", "reply_with: dispatch comment --reply-to-ask a1 --body-file <file>\n",
	} {
		require.Contains(t, answered, want)
	}
	require.True(t, strings.HasSuffix(answered, "\n\nmain\n\nAfter the freeze."), answered)

	comment := shown("comment.created", map[string]any{"id": "c1", "ask_id": "a1", "ask_question": "Which base?", "body": "Is main green?"})
	require.Contains(t, comment, "question: Which base?\n")
	require.Contains(t, comment, "reply_with: dispatch comment --reply-to-ask a1 --body-file <file>\n")
	require.True(t, strings.HasSuffix(comment, "\n\nIs main green?"), comment)

	opened := shown("ask.opened", ask)
	require.Contains(t, opened, `"options":[{"label":"main"}]`)
	for _, empty := range []string{"anchor", "multiple", "rewrite"} {
		require.NotContains(t, opened, empty, "a field that says nothing")
	}
}

func TestTheTextNamesWhatAnAgentNeedsToAnswer(t *testing.T) {
	t.Parallel()
	e := agentSent("m1", "Is main green?")
	e.Sender = &listenerwire.EnvelopeSender{Title: "INFRA-12 implementer"}
	e.InReplyTo, e.Urgency = "event-0", "high"
	shown := cardText(e, "notifications.agent."+ownSession, "")
	for _, want := range []string{
		"from: session-2 (INFRA-12 implementer)", "at: 2026-12-30T04:46:41Z", "id: m1", "re: event-0", "urgency: high",
		"topic: notifications.agent." + ownSession, "reply_with: envoy send --message-file <file> session-2",
	} {
		require.Contains(t, shown, want)
	}
	require.True(t, strings.HasSuffix(shown, "\n\nIs main green?"), "%q", shown)

	e.SourceSession = contracts.LegionDaemonSessionPrefix + "default"
	require.NotContains(t, cardText(e, e.Topic, ""), "reply_with", "nobody can answer a daemon")
}
