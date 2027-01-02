package beside

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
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

type inbox struct {
	*Mail
	t testing.TB

	mu       sync.Mutex
	replies  []string
	put      []Message
	settle   map[string]func(string)
	told     []string
	pictures func(text string) []acp.ContentBlock
	log      bytes.Buffer
}

func startMail(t *testing.T) *inbox {
	t.Helper()
	return startMailWith(t, "")
}

func startMailWith(t *testing.T, names string) *inbox {
	t.Helper()
	i := &inbox{t: t, settle: map[string]func(string){}, pictures: func(string) []acp.ContentBlock { return nil }}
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
		Pictures: func(text string) []acp.ContentBlock { return i.pictures(text) },
		Log:      slog.New(slog.NewTextHandler(&i.log, nil)),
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
	subject := e.Topic
	if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		subject = contracts.AgentTopicPrefix + ownSession
	}
	return &nats.Msg{
		Subject: bus.DeliverSubject(ownSession), Reply: fmt.Sprint("reply-", seq), Data: data,
		Header: bus.RelayFrameHeader(subject, seq, stream, 1, at, false, bus.RelayGapRetention),
	}
}

func agentSent(id, text string) listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: id, DedupeKey: "a key that the sender uses again", Source: "agent", SourceSession: "session-2",
		Topic: "notifications.agent." + ownSession, IssuedAt: 1798606001456, Payload: text, PayloadSummary: text,
	}
}

func TestAMessageToARoleNamesIt(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	published, old, sent := agentSent("m2", "for the role"), agentSent("m3", "for the role"), agentSent("m4", "for the role")
	published.Topic, old.Topic, sent.Role = "notifications.role._.infra-lead", "notifications.role.infra-lead", "infra-lead"
	for n, e := range []listenerwire.Envelope{agentSent("m1", "for the session"), published, old, sent} {
		i.Receive(frame(t, uint64(n+1), e))
	}
	i.waitPut("m1", "m2", "m3", "m4")
	i.read(func() {
		require.Empty(t, i.put[0].Role)
		for _, m := range i.put[1:] {
			require.Equal(t, "infra-lead", m.Role, m.ID)
		}
	})
}

func TestAMessageKeepsTheKeyOfItsSender(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	sent, without := agentSent("m1", "x"), agentSent("m3", "y")
	without.DedupeKey = ""
	i.Receive(frame(t, 1, sent))
	i.waitPut("m1")
	i.Receive(frame(t, 2, fromPerson(t, "c1", "ana@example.com", "hello")))
	i.waitPut("m1", "c1")
	i.Receive(frame(t, 3, without))
	i.waitPut("m1", "c1", "m3")
	i.read(func() {
		require.Equal(t, sent.DedupeKey, i.put[0].Key)
		require.Equal(t, "agent."+ownSession+".c1:steer", i.put[1].Key)
		require.Empty(t, i.put[2].Key)
	})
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

func dispatchFrame(t testing.TB, name string) listenerwire.Envelope {
	t.Helper()
	e, there := dispatchFrames(t)[name]
	require.True(t, there, "Dispatch's file holds no %q", name)
	e.Payload = strings.NewReplacer("session:ses_v", "session:"+ownSession, `"ses_v"`, `"`+ownSession+`"`).Replace(e.Payload)
	e.Topic = "notifications.agent." + ownSession
	return e
}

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

func changed(t testing.TB, e listenerwire.Envelope, change func(event, message, delivery map[string]any)) listenerwire.Envelope {
	t.Helper()
	var aimed struct {
		Event    map[string]any `json:"event"`
		Delivery map[string]any `json:"delivery"`
	}
	require.NoError(t, json.Unmarshal([]byte(e.Payload), &aimed))
	change(aimed.Event, aimed.Event["payload"].(map[string]any), aimed.Delivery)
	payload, err := json.Marshal(aimed)
	require.NoError(t, err)
	e.Payload = string(payload)
	return e
}

const personsMessage = "a person's message in the session's own conversation"

func fromPerson(t testing.TB, id, person, text string) listenerwire.Envelope {
	t.Helper()
	e := changed(t, dispatchFrame(t, personsMessage), func(event, message, _ map[string]any) {
		event["actor"].(map[string]any)["id"], message["author"].(map[string]any)["id"] = person, person
		message["id"], message["body"] = id, text
	})
	e.EventID, e.SourceEventID, e.DedupeKey, e.PayloadSummary = "event-"+id, "source-"+id, "agent."+ownSession+"."+id+":steer", text
	return e
}

func TestEveryEnvelopeOfDispatchIsRead(t *testing.T) {
	t.Parallel()
	read := map[bool]int{}
	for name, e := range dispatchFrames(t) {
		var written map[string]any
		require.NoError(t, json.Unmarshal([]byte(e.Payload), &written), name)
		event := readDispatchEvent(e.Payload)
		_, aimed := written["delivery"]
		read[aimed]++
		if aimed {
			written = written["event"].(map[string]any)
		}
		require.NotEmpty(t, event.Type, name)
		require.Equal(t, written["type"], event.Type, name)
		require.NotEmpty(t, event.Actor.Kind, name)
		require.Equal(t, aimed, event.Delivery != nil, name)
		if !aimed {
			require.False(t, event.personsMessage(), name)
			continue
		}
		post := written["payload"].(map[string]any)
		if event.Type != "message.created" && event.Type != "comment.created" {
			require.False(t, event.personsMessage(), name)
			continue
		}
		direct := event.Type == "message.created" || post["direct_session_id"] != nil
		require.Equal(t, direct && post["author"].(map[string]any)["kind"] == "user", event.personsMessage(), name)
		shown := cardText(e, e.Topic)
		if post["payload_omitted"] == true {
			command := "dispatch read --" + strings.TrimSuffix(event.Type, ".created") + " " + post["id"].(string)
			require.Contains(t, shown, "\ncut: this is not all of it; read it with: "+command+"\n", name)
			want := "(This is not all of it. Read it with: " + command + ")"
			if strings.HasSuffix(name, ", which keeps its text") {
				require.NotEmpty(t, post["body"], name)
				want = post["body"].(string) + "\n\n" + want
			} else {
				require.Empty(t, post["body"], name)
			}
			require.Equal(t, want, event.text(), name)
			continue
		}
		require.NotEmpty(t, post["body"], name)
		require.True(t, strings.HasSuffix(shown, "\n\n"+post["body"].(string)), name)
	}
	require.NotZero(t, read[true], "Dispatch's file holds no envelope for one session")
	require.NotZero(t, read[false], "Dispatch's file holds no envelope of a topic")
}

func TestAMentionReachesTheAgentInWords(t *testing.T) {
	t.Parallel()
	e := dispatchFrame(t, "mention, the API's send: PRIV's comment")
	shown := cardText(e, e.Topic)
	require.Contains(t, shown, "dispatch: comment.created on PRIV-1 by alice\n")
	require.Contains(t, shown, "reply_with: dispatch comment --reply-to "+readDispatchEvent(e.Payload).Payload.ID+" --body-file <file>\n")
	require.NotContains(t, shown, `{"`)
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

func (i *inbox) one() Message {
	i.t.Helper()
	var put []Message
	testwait.Eventually(i.t, "a message to be put in", func() bool {
		i.read(func() { put = slices.Clone(i.put) })
		return len(put) > 0
	})
	require.Len(i.t, put, 1)
	return put[0]
}

func TestAPersonIsNamedOnlyForTheirOwnWordsToThisSession(t *testing.T) {
	t.Parallel()
	quoted := agentSent("m1", "")
	quoted.Payload = dispatchFrame(t, personsMessage).Payload
	const post = "a direct post: a reply in the conversation"
	toAnother := changed(t, dispatchFrame(t, post), func(_, comment, _ map[string]any) { comment["direct_session_id"] = "session-2" })
	handedOn := toAnother
	handedOn.DedupeKey = contracts.TakeoverKeyPrefix + toAnother.EventID
	for _, row := range []struct {
		name         string
		e            listenerwire.Envelope
		writer, says string
	}{
		{"a message", dispatchFrame(t, personsMessage), "person:alice", ""},
		{"a reply", dispatchFrame(t, "a reply in the session's own conversation"), "person:alice", ""},
		{"a message to many sessions", dispatchFrame(t, "a broadcast's copy to the session"), "", "dispatch: message.created by alice\n"},
		{"a message to another session", dispatchFrame(t, "a message on no issue aimed at another session"), "", "dispatch: message.created by alice\n"},
		{"a post", dispatchFrame(t, post), "person:alice", ""},
		{"a post to many sessions", dispatchFrame(t, "a direct post: a broadcast's copy to the session"), "", "dispatch: comment.created by alice\n"},
		{"a post to another session", toAnother, "", "dispatch: comment.created by alice\n"},
		{"a post to the session that held the role before", handedOn, "person:alice", ""},
		{"a post of no person", dispatchFrame(t, "a direct post: an Ask Rewrite side question"), "", "dispatch: comment.created by dispatch-reviewer\n"},
		{"a message on an issue", dispatchFrame(t, "targeted message: PRIV's issue's message"), "", "dispatch: message.created on PRIV-1 by alice\n"},
		{"a program with the person's login", dispatchFrame(t, "a message that an agent wrote with a person's login"), "", "dispatch: message.created by a program with the login of alice\n"},
		{"a comment of such a program", dispatchFrame(t, "a comment that an agent wrote with a person's login"), "", "dispatch: comment.created on PRIV-1 by a program with the login of alice\n"},
		{"an agent that sends Dispatch's own text", quoted, "agent:session-2", "from: session-2\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			i := startMail(t)
			i.Receive(frame(t, 1, row.e))
			put := i.one()
			require.Equal(t, row.writer, put.Writer)
			body := readDispatchEvent(row.e.Payload).Payload.Body
			if row.says == "" {
				require.Equal(t, body, text(put))
				return
			}
			require.Contains(t, text(put), row.says)
			require.Contains(t, text(put), body)
		})
	}
}

func TestATextThatDispatchCutSaysHowToReadTheRest(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"Look at the build.", ""} {
		i := startMail(t)
		e := changed(t, dispatchFrame(t, "a message whose body the event cut short"), func(_, message, _ map[string]any) { message["body"] = body })
		i.Receive(frame(t, 1, e))
		put := i.one()
		require.Equal(t, "person:alice", put.Writer)
		require.Equal(t, strings.TrimLeft(body+"\n\n", "\n")+"(This is not all of it. Read it with: dispatch read --message "+put.ID+")", text(put))
	}
}

func TestCorrectedWordsGoInOnceAndTheSameWordsAreARepeat(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.Receive(frame(t, 1, fromPerson(t, "d1", "ana@example.com", "Use main.")))
	i.waitPut("d1")

	corrected := changed(t, fromPerson(t, "d1", "ana@example.com", "Use the release branch."), func(_, message, delivery map[string]any) {
		message["edited_at"], delivery["attempt"] = "2026-12-30T06:01:12.123456+01:00", 2
	})
	const id = "d1@2026-12-30T05:01:12.123456Z"
	i.Receive(frame(t, 2, corrected))
	i.waitPut("d1", id)
	i.read(func() { require.Equal(t, "Use the release branch.", text(i.put[1])) })

	again := startMail(t)
	again.Receive(frame(t, 3, corrected))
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
	given := i.log.String()
	require.Contains(t, given, "message=m3 topic=notifications.agent."+ownSession+" reason=plan_mode", "nobody hears of this one, so the log names it")
	require.Equal(t, 1, strings.Count(given, "\n"), "%s", given)
}

func TestASlowPictureHoldsUpOnlyTheLaterWordsOfPersons(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		i := startMail(t)
		read := make(chan struct{})
		i.pictures = func(text string) []acp.ContentBlock {
			if text == "First." {
				<-read
			}
			return nil
		}
		toMany := changed(t, dispatchFrame(t, "a broadcast's copy to the session"), func(_, message, _ map[string]any) { message["id"] = "d4" })
		i.Receive(frame(t, 1, fromPerson(t, "d1", "ana@example.com", "First.")))
		i.Receive(frame(t, 2, agentSent("m2", "Between.")))
		i.Receive(frame(t, 3, fromPerson(t, "d3", "bo@example.com", "Third.")))
		i.Receive(frame(t, 4, toMany))
		i.Receive(frame(t, 5, agentSent("m5", "Last.")))
		wantPut := func(ids ...string) {
			t.Helper()
			synctest.Wait()
			i.read(func() {
				var put []string
				for _, m := range i.put {
					put = append(put, m.ID)
				}
				require.Equal(t, ids, put)
			})
		}
		wantPut("m2", "m5")
		i.isSaved("m2")
		i.isSaved("m5")
		i.read(func() {
			for _, waits := range []string{"reply-1 done", "reply-3 done", "reply-4 done"} {
				require.NotContains(t, i.replies, waits)
			}
		})
		require.Equal(t, uint64(0), *i.Registration().Resume.Seq, "a person's message that waits is passed over")

		close(read)
		wantPut("m2", "m5", "d1", "d3", "d4")
		for _, id := range []string{"d1", "d3", "d4"} {
			i.isSaved(id)
		}
		synctest.Wait()
		require.Equal(t, uint64(5), *i.Registration().Resume.Seq)
	})
}

func TestDispatchEventsThatAreNotForTheAgent(t *testing.T) {
	t.Parallel()
	events := eventsNotForTheAgent(t)
	i := startMail(t)
	for n, e := range events {
		i.Receive(frame(t, uint64(n+1), e))
	}
	i.waitPut("e")
	i.read(func() {
		require.Equal(t, []string{"reply-1 received", "reply-1 done", "reply-2 received", "reply-2 done", "reply-3 received", "reply-3 done", "reply-4 received"}, i.replies)
		require.Contains(t, text(i.put[0]), "Done.")
		require.Contains(t, text(i.put[0]), "INFRA-1")
		require.Contains(t, text(i.put[0]), "dispatch comment --reply-to c1")
	})
}

func TestTheControllerSeesEachDispatchEvent(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.cfg.EveryEvent, i.cfg.Unfollowed = true, func(topics []string) {
		t.Errorf("another session stopped following %q, and the controller left them too", topics)
	}
	for n, e := range eventsNotForTheAgent(t) {
		e.EventID = fmt.Sprint("e", n+1)
		i.Receive(frame(t, uint64(n+1), e))
	}
	i.waitPut("e1", "e2", "e3", "e4")
}

func eventsNotForTheAgent(t *testing.T) []listenerwire.Envelope {
	t.Helper()
	event := func(actor, kind string, more map[string]any) listenerwire.Envelope {
		fields := map[string]any{"id": 1, "type": kind, "issue_key": "INFRA-1", "actor": map[string]any{"kind": "session", "id": actor}, "payload": map[string]any{"id": "c1", "body": "Done."}}
		for key, value := range more {
			fields[key] = value
		}
		payload, err := json.Marshal(fields)
		require.NoError(t, err)
		return listenerwire.Envelope{EventID: "e", DedupeKey: fmt.Sprint(actor, kind, len(more)), Source: "dispatch", Topic: "notifications.dispatch.issue.INFRA-1", Payload: string(payload)}
	}
	return []listenerwire.Envelope{
		event(ownSession, "comment.created", nil),
		event("session-2", "comment.created", map[string]any{"quiet": true}),
		event("session-2", "subscription.removed", map[string]any{"payload": map[string]any{"session_id": "session-3"}}),
		event("session-2", "comment.created", nil),
	}
}

func TestAQuietEventOfDispatchForTheSessionStartsNoTurn(t *testing.T) {
	t.Parallel()
	event := func(id string, more map[string]any) listenerwire.Envelope {
		fields := map[string]any{"id": 1, "type": "check_in.changed", "actor": map[string]any{"kind": "session", "id": "session-2"}, "payload": map[string]any{"session_id": ownSession}}
		for key, value := range more {
			fields[key] = value
		}
		payload, err := json.Marshal(fields)
		require.NoError(t, err)
		return listenerwire.Envelope{EventID: id, DedupeKey: id, Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: string(payload)}
	}
	i := startMail(t)
	i.Receive(frame(t, 1, event("quiet", map[string]any{"quiet": true})))
	i.Receive(frame(t, 2, event("unnotified", map[string]any{"notify": false})))
	i.Receive(frame(t, 3, event("loud", nil)))
	i.waitPut("quiet", "unnotified", "loud")
	i.read(func() {
		quiet := map[string]bool{}
		for _, m := range i.put {
			quiet[m.ID] = m.Quiet
		}
		require.Equal(t, map[string]bool{"quiet": true, "unnotified": true, "loud": false}, quiet)
	})
	controller := startMail(t)
	controller.cfg.EveryEvent = true
	controller.Receive(frame(t, 1, event("quiet", map[string]any{"quiet": true})))
	controller.waitPut("quiet")
	controller.read(func() { require.False(t, controller.put[0].Quiet, "a quiet event did not wake the controller") })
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
		return cardText(listenerwire.Envelope{EventID: "e1", Source: "dispatch", Payload: string(raw)}, "notifications.agent."+ownSession)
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
	shown := cardText(e, "notifications.agent."+ownSession)
	for _, want := range []string{
		"from: session-2 (INFRA-12 implementer)", "at: 2026-12-30T04:46:41Z", "id: m1", "re: event-0", "urgency: high",
		"topic: notifications.agent." + ownSession, "reply_with: envoy session send session-2 --in-reply-to m1 --message-file <file>\n",
	} {
		require.Contains(t, shown, want)
	}
	require.True(t, strings.HasSuffix(shown, "\n\nIs main green?"), "%q", shown)

	e.SourceSession = contracts.LegionDaemonSessionPrefix + "default"
	require.NotContains(t, cardText(e, e.Topic), "reply_with", "nobody can answer a daemon")
}
