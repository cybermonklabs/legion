package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNextStoredMessageReadsByFilterAfterASequence(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js := client.JS()
	publish := func(subject, body string) uint64 {
		t.Helper()
		ack, err := js.Publish(subject, []byte(body))
		if err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	publish("notifications.dispatch.issue.KEY-1.ask.opened", `{"n":1}`)
	publish("notifications.agent.ses_a", `{"n":2}`)
	third := publish("notifications.dispatch.issue.KEY-1.ask.answered", `{"n":3}`)
	ctx := testwait.Context(t)

	stored, err := client.NextStoredMessage(ctx, "notifications.dispatch.issue.KEY-1.>", 2)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if stored.Sequence != third || stored.Subject != "notifications.dispatch.issue.KEY-1.ask.answered" || string(stored.Data) != `{"n":3}` {
		t.Fatalf("stored = %+v, want seq %d on the answered subject with its body", stored, third)
	}
	if time.Since(stored.Time) > time.Minute || stored.Time.After(time.Now()) {
		t.Fatalf("stored time %s is not when it was stored", stored.Time)
	}

	if _, err := client.NextStoredMessage(ctx, "notifications.dispatch.issue.KEY-1.>", third+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read past the last message = %v, want nats.ErrMsgNotFound", err)
	}

	if err := js.DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	if _, err := client.NextStoredMessage(ctx, "notifications.agent.ses_a", 1); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("read without the stream = %v, want nats.ErrStreamNotFound", err)
	}
}

func TestAReadTakesNothingFromAStreamThatEndsBehindItsReach(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const subject = "notifications.agent.ses_reach"
	ack, err := client.JS().Publish(subject, []byte("{}"))
	if err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	for _, row := range []struct {
		name  string
		reach []uint64
		miss  error
	}{
		{"the stream's own end", []uint64{ack.Sequence}, nats.ErrMsgNotFound},
		{"past the stream's end", []uint64{ack.Sequence + 1}, ErrStreamWentBack},
		{"past the stream's end, then a nearer one", []uint64{ack.Sequence + 1, 1}, ErrStreamWentBack},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			for _, reach := range row.reach {
				ctx = WithStreamReach(ctx, reach)
			}
			wentBack := func(err error) bool { return errors.Is(err, ErrStreamWentBack) == (row.miss == ErrStreamWentBack) }
			if _, err := client.NextStoredMessage(ctx, subject, ack.Sequence+1); !errors.Is(err, row.miss) {
				t.Errorf("a read past the subject's end answered %v, want %v", err, row.miss)
			}
			if _, _, err := client.StoredSubjects(ctx, subject); !wentBack(err) {
				t.Errorf("the list of the subject answered %v", err)
			}
			if _, err := client.LastStoredSequence(ctx, subject); !wentBack(err) {
				t.Errorf("the read of the subject's end answered %v", err)
			}
			if stored, err := client.NextStoredMessage(ctx, subject, 1); err != nil || stored.Sequence != ack.Sequence {
				t.Errorf("a message that the server holds answered %d, %v; want it, at %d", stored.Sequence, err, ack.Sequence)
			}
		})
	}
}

func TestFirstSequenceSinceReadsEverySubjectFromATime(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	var stored []StoredMessage
	for _, subject := range []string{"notifications.agent.ses_since_a", "notifications.dispatch.issue.KEY-1.ask.opened"} {
		if _, err := client.JS().Publish(subject, []byte("{}")); err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		message, err := client.LastStoredMessage(ctx, subject)
		if err != nil {
			t.Fatalf("read the message on %s: %v", subject, err)
		}
		stored = append(stored, message)
	}
	for _, want := range stored {
		if got, err := client.FirstSequenceSince(ctx, want.Time); err != nil || got != want.Sequence {
			t.Errorf("the first message from %s on is at %d, %v; want %d", want.Time, got, err, want.Sequence)
		}
	}
	if got, err := client.FirstSequenceSince(ctx, stored[1].Time.Add(time.Nanosecond)); got != 0 || !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the first message past the stream's end is at %d, %v; want nats.ErrMsgNotFound", got, err)
	}
}

func TestAStoredMessageKeepsItsDirectGetHeaders(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	const bucket, key, reply = "stored_header_reads", "answered", "notifications.agent.ses_direct_get_answer"
	kv, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte(`{"topic":"notifications.agent.ses_direct_get_answer"}`)); err != nil {
		t.Fatalf("write the key: %v", err)
	}
	directGetAnswerOnto(t, client.Conn, bucket, key, reply)
	stored := storedAnswerOn(t, client, reply)
	decoded, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		t.Fatalf("decode the stored header block %q: %v", stored.HeaderBlock, err)
	}
	for header, want := range map[string]string{nats.JSStream: "KV_" + bucket, nats.JSSubject: "$KV." + bucket + "." + key, nats.JSSequence: "1"} {
		if got := decoded.Get(header); got != want {
			t.Errorf("the stored block %q holds %s %q, want %q", stored.HeaderBlock, header, got, want)
		}
	}
	if stamp := decoded.Get(nats.JSTimeStamp); stamp == "" {
		t.Errorf("the stored block %q holds no %s", stored.HeaderBlock, nats.JSTimeStamp)
	}
}

func TestSequencePresenceReadsExactSequences(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	var stored []uint64
	for _, body := range []string{"first", "deleted", "last"} {
		stored = append(stored, publishStored(t, owner, "notifications.agent.ses_exists", body))
	}
	if state := streamStateOf(t, consumers); state.numDeleted != 0 {
		t.Fatalf("the stream's state before the delete = %+v, want no message deleted from inside it", state)
	}
	if err := owner.JS().DeleteMsg(Stream, stored[1]); err != nil {
		t.Fatalf("delete %d: %v", stored[1], err)
	}
	if state := streamStateOf(t, consumers); state.numDeleted != 1 || state.firstSeq != stored[0] || state.lastSeq != stored[2] {
		t.Fatalf("the stream's state after the delete = %+v, want %d to %d with one message deleted from inside it", state, stored[0], stored[2])
	}
	presence, err := consumers.StreamPresence(testwait.Context(t))
	if err != nil || presence.StreamID == "" || presence.FirstSeq != stored[0] || presence.NumDeleted != 1 {
		t.Fatalf("StreamPresence after the delete = %+v, %v; want the stream's identity, its first sequence %d and one message deleted from inside it", presence, err, stored[0])
	}
	ctx := testwait.Context(t)
	for _, read := range []struct {
		what      string
		seq       uint64
		want      bool
		wantError bool
	}{
		{"the first message", stored[0], true, false},
		{"the message deleted from inside the stream", stored[1], false, false},
		{"the last message", stored[2], true, false},
		{"the sequence past the stream's last", stored[2] + 1, false, true},
	} {
		result := owner.ReadSequencePresence(ctx, Stream, SequenceBinding{StreamID: presence.StreamID}, []SequenceTarget{{Sequence: read.seq}})[0]
		if (result.Err != nil) != read.wantError || (result.Presence == SequencePresent) != read.want {
			t.Errorf("ReadSequencePresence of %s, %d = %+v; want present=%t, error=%t", read.what, read.seq, result, read.want, read.wantError)
		}
	}
	if err := owner.JS().DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	result := owner.ReadSequencePresence(ctx, Stream, SequenceBinding{StreamID: presence.StreamID}, []SequenceTarget{{Sequence: stored[0]}})[0]
	if !errors.Is(result.Err, nats.ErrStreamNotFound) || result.Presence != SequenceUnknown {
		t.Fatalf("ReadSequencePresence without the stream = %+v; want unresolved nats.ErrStreamNotFound", result)
	}
}

func TestAReadOfOneSequenceTellsAMessageThatLeftFromAServerThatLags(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+Stream)
	client, err := ConnectOwningStream([]string{infos.URL()}, WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	const agent, form = "notifications.agent.ses_one_sequence", "notifications.dispatch.agent.INFRA.ses_one_sequence"
	deleted, stored := publishStored(t, client, agent, "deleted"), publishStored(t, client, form, "held")
	if err := client.JS().DeleteMsg(Stream, deleted); err != nil {
		t.Fatalf("delete %d: %v", deleted, err)
	}
	ctx := testwait.Context(t)

	held, err := client.StoredCopyAt(ctx, stored)
	if err != nil || held.Sequence != stored || held.Subject != form || string(held.Data) != "held" || held.Keep.Origin != form {
		t.Errorf("the read of a held message answered %+v, %v; want the message at %d of %s", held, err, stored, form)
	}
	if _, err := client.StoredCopyAt(ctx, deleted); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the read of a deleted message answered %v, want nats.ErrMsgNotFound", err)
	}
	if _, err := client.StoredCopyAt(ctx, stored+1); !errors.Is(err, ErrStreamWentBack) || errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the read of a message past the stream's end answered %v, want ErrStreamWentBack", err)
	}
	follower, answers := testnats.Connect(t, url), "test.one-sequence-follower"
	t.Cleanup(follower.Close)
	testnats.RespondOn(t, follower, answers, `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"`+Stream+`"},"state":{"last_seq":9},"cluster":{"leader":"n1","replicas":[{"name":"n1","current":true}]}}`)
	infos.Misdirect(0, 1, answers)
	if _, err := client.StoredCopyAt(ctx, deleted); err == nil || errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("a miss that no leader confirmed answered %v, want an error that says nothing of the message", err)
	}
}

func TestAReadOfOneSequenceAsksAgainPastAServerThatLags(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+Stream)
	client, err := ConnectOwningStream([]string{reads.URL()}, WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	const form = "notifications.dispatch.agent.INFRA.ses_behind_a_lag"
	stored := publishStored(t, client, form, "held")
	behind, answers := testnats.Connect(t, url), "test.one-sequence-behind"
	t.Cleanup(behind.Close)
	testnats.RespondOn(t, behind, answers, `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)
	reads.Misdirect(0, 1, answers)

	held, err := client.StoredCopyAt(testwait.Context(t), stored)

	if err != nil || held.Sequence != stored || held.Subject != form || string(held.Data) != "held" {
		t.Errorf("the message that the first server did not hold yet was read as %+v, %v; want the message at %d of %s", held, err, stored, form)
	}
	if sent := reads.Sent(); sent < 2 {
		t.Errorf("the client asked for the message %d times, want again after the server that lagged", sent)
	}
}

func TestStoredCopyAtListsFiltersAndReadsConcreteSubjectsAlone(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	var mu sync.Mutex
	var nextSubjects []string
	var unread uint64
	searched := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(nextSubjects)
	}
	relay := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+Stream, func(data []byte) ([]byte, error) {
		var req struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}
		if json.Unmarshal(data, &req) != nil {
			return data, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if req.NextFor != "" {
			nextSubjects = append(nextSubjects, req.NextFor)
		} else if unread != 0 && req.Seq == unread {
			return fmt.Appendf(nil, `{"seq":%d}`, unread+1000), nil
		}
		return data, nil
	})
	client, err := ConnectOwningStream([]string{relay.URL()}, WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	const (
		agent    = "notifications.agent.ses_copy_filter"
		form     = "notifications.dispatch.agent.INFRA.ses_copy_filter"
		wildcard = "notifications.dispatch.agent.*.ses_copy_filter"
	)
	deleted := publishStored(t, client, agent, "deleted")
	held := publishStored(t, client, form, "other")
	if _, err := client.JS().Publish(wildcard, []byte("literal wildcard")); err != nil {
		t.Fatalf("publish literal wildcard: %v", err)
	}
	if err := client.JS().DeleteMsg(Stream, deleted); err != nil {
		t.Fatalf("delete %d: %v", deleted, err)
	}

	if _, err := client.StoredCopyAt(testwait.Context(t), deleted, agent, wildcard); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("StoredCopyAt of a deleted copy answered %v, want nats.ErrMsgNotFound", err)
	}
	if seen := searched(); len(seen) != 0 {
		t.Errorf("StoredCopyAt of a deleted copy searched %v, want no search: the server holds the stream's publishes back meanwhile", seen)
	}

	mu.Lock()
	unread = held
	mu.Unlock()
	if stored, err := client.StoredCopyAt(testwait.Context(t), held, agent, wildcard); err != nil || stored.Sequence != held || stored.Subject != form {
		t.Fatalf("StoredCopyAt of a copy that no read by number returns answered %+v, %v; want the message at %d of %s", stored, err, held, form)
	}
	seen := searched()
	for _, subject := range seen {
		if !ConcreteSubject(subject) {
			t.Errorf("StoredCopyAt searched with non-concrete subject %q", subject)
		}
	}
	if !slices.Contains(seen, form) {
		t.Errorf("StoredCopyAt searched %v, want %s among concrete subjects read", seen, form)
	}
}

func TestStoredMessageExistsReadsOneSequence(t *testing.T) {
	t.Parallel()
	const subject = "notifications.agent.ses_exists"
	owner, _ := sessionConsumersOnStream(t)
	present, deleted := publishStored(t, owner, subject, "present"), publishStored(t, owner, subject, "deleted")
	publishStored(t, owner, subject, "after the deleted one")
	if err := owner.JS().DeleteMsg(Stream, deleted); err != nil {
		t.Fatalf("delete %d: %v", deleted, err)
	}
	ctx := testwait.Context(t)
	for sequence, want := range map[uint64]bool{present: true, deleted: false} {
		if exists, err := owner.StoredMessageExists(ctx, sequence); err != nil || exists != want {
			t.Errorf("StoredMessageExists of %d = %t, %v; want %t", sequence, exists, err, want)
		}
	}
	if err := owner.JS().DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	if exists, err := owner.StoredMessageExists(ctx, present); !errors.Is(err, nats.ErrStreamNotFound) || exists {
		t.Errorf("StoredMessageExists without the stream = %t, %v; want false and nats.ErrStreamNotFound", exists, err)
	}
}

var probeHeader = nats.Header{"Envoy-Probe": []string{"1"}}

func requestCoreClient(t *testing.T) (*Client, *nats.Conn) {
	t.Helper()
	uri := testnats.URL(t)
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	responder, err := Dial("request-core-responder", []string{uri}, os.LookupEnv)
	if err != nil {
		t.Fatalf("connect the responder: %v", err)
	}
	t.Cleanup(responder.Close)
	return client, responder
}

func TestARequestCoreCarriesItsHeaderAndReadsTheThreeAnswers(t *testing.T) {
	t.Parallel()
	client, responder := requestCoreClient(t)
	heard := make(chan *nats.Msg, 1)
	if _, err := responder.Subscribe(DeliverSubject("ses_answers"), func(msg *nats.Msg) {
		heard <- msg
		_ = msg.Respond(nil)
	}); err != nil {
		t.Fatalf("subscribe the answering subject: %v", err)
	}
	if _, err := responder.SubscribeSync(DeliverSubject("ses_silent")); err != nil {
		t.Fatalf("subscribe the silent subject: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	ctx := testwait.Context(t)
	reply := SessionReplySubject(nats.NewInbox(), "ses_answers")
	if _, err := client.RequestCore(ctx, &nats.Msg{Subject: DeliverSubject("ses_answers"), Reply: reply, Header: probeHeader}); err != nil {
		t.Fatalf("request to a subscriber that answers = %v, want its reply", err)
	}
	select {
	case msg := <-heard:
		if msg.Header.Get("Envoy-Probe") != "1" || len(msg.Data) != 0 || msg.Reply != reply {
			t.Fatalf("the subscriber heard header %v, %d body bytes and reply %q, want Envoy-Probe: 1, no body and reply %q", msg.Header, len(msg.Data), msg.Reply, reply)
		}
	default:
		t.Fatal("the request was answered without reaching the subscriber")
	}

	if _, err := client.RequestCore(ctx, &nats.Msg{Subject: DeliverSubject("ses_nobody"), Reply: SessionReplySubject(nats.NewInbox(), "ses_nobody"), Header: probeHeader}); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("request to a subject nobody subscribes = %v, want nats.ErrNoResponders", err)
	}

	silentCtx, silentCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer silentCancel()
	if _, err := client.RequestCore(silentCtx, &nats.Msg{Subject: DeliverSubject("ses_silent"), Reply: SessionReplySubject(nats.NewInbox(), "ses_silent"), Header: probeHeader}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request to a subscriber that keeps silent = %v, want context.DeadlineExceeded", err)
	}
}

//nolint:paralleltest // it counts the bytes the process allocated per request (runtime.ReadMemStats around them), which a test beside it would be counted into.
func TestARequestCoreAllocatesNoSubscriptionChannelOfTheDefaultSize(t *testing.T) {
	client, responder := requestCoreClient(t)
	subject := DeliverSubject("ses_allocation")
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) { _ = msg.Respond(nil) }); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	const requests = 64
	perRequest := func(request func(ctx context.Context) error) uint64 {
		t.Helper()
		ctx := testwait.Context(t)
		if err := request(ctx); err != nil {
			t.Fatalf("warm-up request: %v", err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range requests {
			if err := request(ctx); err != nil {
				t.Fatalf("request: %v", err)
			}
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / requests
	}
	probe := perRequest(func(ctx context.Context) error {
		_, err := client.RequestCore(ctx, &nats.Msg{Subject: subject, Reply: SessionReplySubject(nats.NewInbox(), "ses_allocation"), Header: probeHeader})
		return err
	})
	confirmed := perRequest(func(ctx context.Context) error {
		_, err := client.requestConfirmed(ctx, subject, nil)
		return err
	})
	t.Logf("bytes allocated per request: RequestCore %d, requestConfirmed %d", probe, confirmed)
	if confirmed < 512<<10 {
		t.Fatalf("requestConfirmed allocated %d bytes per request, under its 512 KiB channel, so this measurement cannot see the channel", confirmed)
	}
	if probe > 64<<10 {
		t.Fatalf("RequestCore allocated %d bytes per request, want at most 64 KiB", probe)
	}
}

func TestSubjectContainsFollowsNATSWildcards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, subject string
		want             bool
	}{
		{"notifications.agent.>", "notifications.agent.ses_a", true},
		{"notifications.agent.>", "notifications.agent.ses_a.more", true},
		{"notifications.agent.>", "notifications.agent.*", true},
		{"notifications.agent.>", "notifications.agent.>", true},
		{"notifications.agent.>", "notifications.agent", false},
		{"notifications.agent.>", "notifications.>", false},
		{"notifications.dispatch.>", "notifications.dispatch.issue.KEY-1.>", true},
		{"notifications.dispatch.>", "notifications.team.x.y", false},
		{"notifications.*.x", "notifications.team.x", true},
		{"notifications.*.x", "notifications.*.x", true},
		{"notifications.*.x", "notifications.>", false},
		{"notifications.*.x", "notifications.team.x.y", false},
		{"notifications.team", "notifications.*", false},
		{"notifications.team", "notifications.team", true},
		{"notifications.team.x", "notifications.team", false},
		{">", "anything.at.all", true},
	} {
		if got := SubjectContains(tc.pattern, tc.subject); got != tc.want {
			t.Errorf("SubjectContains(%q, %q) = %v, want %v", tc.pattern, tc.subject, got, tc.want)
		}
	}
}

func TestCheckFilterSubjectRefusesWhatNATSCannotFilterOn(t *testing.T) {
	t.Parallel()
	for subject, refused := range map[string]bool{
		"notifications.dispatch.issue.KEY-1.>": false,
		"notifications.*.ses_a":                false,
		"":                                     true,
		"notifications..agent":                 true,
		"notifications.agent.":                 true,
		"notifications.>.agent":                true,
		"notifications.agent.a b":              true,
	} {
		err := CheckFilterSubject(subject)
		if refused != (err != nil) {
			t.Errorf("CheckFilterSubject(%q) = %v, want refused %v", subject, err, refused)
		}
		if err != nil && !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("CheckFilterSubject(%q) = %v, want ErrInvalidSubject", subject, err)
		}
	}
}

func TestControllerNoticeRolePairsALaneWithItsRoleToken(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]string{
		"notifications.legion.ACME.controller":      "legion-ACME-controller",
		"notifications.legion.omp.controller":       "legion-omp-controller",
		"notifications.legion.ACME.LEGION-208":      "",
		"notifications.legion.*.controller":         "",
		"notifications.legion.>":                    "",
		"notifications.legion..controller":          "",
		"notifications.legion.controller":           "",
		"notifications.legion.ACME.x.controller":    "",
		"notifications.agent.ses_a":                 "",
		"notifications.role.legion-ACME-controller": "",
	} {
		role, lane := ControllerNoticeRole(topic)
		if role != want || lane != (want != "") {
			t.Errorf("ControllerNoticeRole(%q) = %q, %v; want %q, %v", topic, role, lane, want, want != "")
		}
	}
}

func TestReachesPrivateStreamSubjectBoundsInterests(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "private-stream-subjects.json"))
	if err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	var cases []struct {
		SessionID string   `json:"sessionID"`
		Topic     string   `json:"topic"`
		Roles     []string `json:"roles"`
		Want      bool     `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	if len(cases) < 37 {
		t.Fatalf("the shared cases hold %d rows, want at least 37", len(cases))
	}
	for _, tc := range cases {
		if got := ReachesPrivateStreamSubject(tc.SessionID, tc.Topic, tc.Roles); got != tc.Want {
			t.Errorf("ReachesPrivateStreamSubject(%q, %q, %v) = %v, want %v", tc.SessionID, tc.Topic, tc.Roles, got, tc.Want)
		}
	}
	t.Run("task subagent topics stay private to the parent", func(t *testing.T) {
		const parent = "ses_v"
		const agent = "notifications.agent."
		const alias = "subagent~c2VzX3Y~child"
		for _, tc := range []struct {
			session string
			topic   string
			private bool
		}{
			{parent, agent + alias, false},
			{parent, agent + "PRIV." + alias, false},
			{"ses_w", agent + alias, true},
			{"ses_w", agent + "PRIV." + alias, true},
			{alias, agent + alias, true},
			{parent, agent + "*." + alias, true},
			{parent, agent + "PRIV.subagent~c2VzX3Y~*", true},
			{parent, agent + "subagent~c2VzX3Y=~child", true},
			{parent, agent + alias + ".lookalike", true},
			{parent, agent + "ses_w", true},
			{parent, "notifications.envoy.exceptions." + agent + alias, true},
			{parent, "notifications.legion.priv.controller", true},
		} {
			if got := ReachesPrivateStreamSubject(tc.session, tc.topic, nil); got != tc.private {
				t.Errorf("ReachesPrivateStreamSubject(%q, %q, nil) = %v, want %v", tc.session, tc.topic, got, tc.private)
			}
		}
	})
}
