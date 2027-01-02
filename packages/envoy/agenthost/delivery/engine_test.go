package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestOneFrameIsShownOnceAndDoneOnlyWhenItIsSaved(t *testing.T) {
	store := &memStore{}
	r := newRig(t, store).start()
	r.sink.answer = ""
	r.engine.Receive(frameOf("stream-1", 7, "reply-1", agentMail("event-1")))
	shown := r.sink.messages()
	if len(shown) != 1 || shown[0].From != "agent:sender-1" || shown[0].Topic != "notifications.agent."+session || !strings.Contains(shown[0].Text, "hello event-1") {
		t.Fatalf("shown = %+v", shown)
	}
	if got := r.inbound.words("reply-1"); !equal(got, []string{ReplyReceived}) {
		t.Fatalf("replies before the host saved it = %v", got)
	}
	r.sink.settle(0, abi.Applied)
	if got := r.inbound.words("reply-1"); !equal(got, []string{ReplyReceived, ReplyDone}) {
		t.Fatalf("replies after the host saved it = %v", got)
	}
	if store.durable(KindDelivered) != 1 {
		t.Fatalf("durable delivered records = %d, want 1", store.durable(KindDelivered))
	}
}

func TestADuplicateInFlightIsShownOnce(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.sink.answer = ""
	mail := agentMail("event-1")
	r.engine.Receive(frameOf("stream-1", 7, "reply-1", mail))
	r.engine.Receive(frameOf("stream-1", 7, "reply-2", mail))
	other := mail
	other.Topic = "notifications.role.reviewer"
	r.engine.Receive(frameOf("stream-1", 8, "reply-3", other))
	if shown := r.sink.messages(); len(shown) != 1 {
		t.Fatalf("a copy in flight showed again: %d displays", len(shown))
	}
	for _, reply := range []string{"reply-1", "reply-2", "reply-3"} {
		if got := r.inbound.words(reply); !equal(got, []string{ReplyReceived}) {
			t.Fatalf("%s before the display settled = %v", reply, got)
		}
	}
	r.sink.settle(0, abi.Applied)
	for _, reply := range []string{"reply-1", "reply-2", "reply-3"} {
		if got := r.inbound.words(reply); !equal(got, []string{ReplyReceived, ReplyDone}) {
			t.Fatalf("%s after the display settled = %v", reply, got)
		}
	}
}

func displaysOfADuplicateAfterTheLedgerReopens(t *testing.T, kept time.Duration) int {
	dir := t.TempDir()
	first := newRig(t, diskStore(t, dir))
	first.engine.ledger = newLedger(kept, LedgerLimit)
	first.start()
	first.engine.Receive(frameOf("stream-1", 7, "reply-1", agentMail("event-1")))
	second := newRig(t, diskStore(t, dir))
	second.engine.ledger = newLedger(kept, LedgerLimit)
	second.now = first.now.Add(time.Hour)
	second.start()
	second.engine.Receive(frameOf("stream-2", 1, "reply-2", agentMail("event-1")))
	if got := second.inbound.words("reply-2"); !equal(got, []string{ReplyReceived, ReplyDone}) {
		t.Errorf("the repeat's replies = %v", got)
	}
	return len(first.sink.messages()) + len(second.sink.messages())
}

func TestADuplicateAfterTheLedgerReopensIsNotShown(t *testing.T) {
	if displays := displaysOfADuplicateAfterTheLedgerReopens(t, LedgerKept); displays != 1 {
		t.Fatalf("one message across a restart showed %d times", displays)
	}
}

func TestControlAZeroRetentionLedgerShowsTheDuplicate(t *testing.T) {
	if displays := displaysOfADuplicateAfterTheLedgerReopens(t, 0); displays != 2 {
		t.Fatalf("the control kept nothing and still showed the message %d times; the duplicate test cannot fail", displays)
	}
}

func TestOpenFramesSayTheyAreHeldEvery20Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inbound, sink, store := newInbound(), &fakeSink{}, &memStore{}
		engine, err := New(Config{Session: session, Inbound: inbound, Sink: sink, Store: store})
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = engine.Run(t.Context()) }()
		inbound.frames <- frameOf("stream-1", 1, "reply-1", agentMail("event-1"))
		synctest.Wait()
		time.Sleep(HoldEvery - time.Millisecond)
		synctest.Wait()
		if got := inbound.words("reply-1"); !equal(got, []string{ReplyReceived}) {
			t.Fatalf("replies before 20 s = %v", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		time.Sleep(HoldEvery)
		synctest.Wait()
		if got := inbound.words("reply-1"); !equal(got, []string{ReplyReceived, ReplyProgress, ReplyProgress}) {
			t.Fatalf("replies after 40 s = %v", got)
		}
		sink.settle(0, abi.Applied)
		time.Sleep(HoldEvery)
		synctest.Wait()
		if got := inbound.words("reply-1"); !equal(got, []string{ReplyReceived, ReplyProgress, ReplyProgress, ReplyDone}) {
			t.Fatalf("replies after the save = %v", got)
		}
	})
}

func TestTheLedgerForgetsAMessageAfter72Hours(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.engine.Receive(frameOf("stream-1", 1, "reply-1", agentMail("event-1")))
	r.now = r.now.Add(LedgerKept - time.Millisecond)
	r.engine.Receive(frameOf("stream-1", 2, "reply-2", agentMail("event-1")))
	if shown := r.sink.messages(); len(shown) != 1 {
		t.Fatalf("a repeat inside 72 h showed: %d displays", len(shown))
	}
	r.now = r.now.Add(time.Millisecond)
	r.engine.Receive(frameOf("stream-1", 3, "reply-3", agentMail("event-1")))
	if shown := r.sink.messages(); len(shown) != 2 {
		t.Fatalf("a message 72 h after its display is still a repeat: %d displays", len(shown))
	}
	restarted := newRig(t, r.store)
	restarted.now = r.now.Add(LedgerKept)
	restarted.start()
	if size := restarted.engine.ledger.size(); size != 0 {
		t.Fatalf("a restart kept %d entries older than 72 h", size)
	}
}

func TestTheLedgerKeepsAtMost20000Entries(t *testing.T) {
	l := newLedger(LedgerKept, LedgerLimit)
	now := time.UnixMilli(1_800_000_000_000)
	for n := range LedgerLimit + 1 {
		l.record(identity{EventID: fmt.Sprint("e", n)}, now.Add(time.Duration(n)*time.Millisecond))
	}
	if l.size() != LedgerLimit || l.has(identity{EventID: "e0"}, now.Add(time.Minute)) || !l.has(identity{EventID: "e1"}, now.Add(time.Minute)) {
		t.Fatalf("size %d; the oldest must go first", l.size())
	}
}

func TestARestartShowsWhatWasNotSavedAndNotWhatWas(t *testing.T) {
	dir := t.TempDir()
	first := newRig(t, diskStore(t, dir)).start()
	first.sink.answer = ""
	first.engine.Receive(frameOf("stream-1", 1, "r1", agentMail("saved")))
	first.engine.Receive(frameOf("stream-1", 2, "r2", agentMail("unsaved")))
	first.sink.settle(0, abi.Applied)
	second := newRig(t, diskStore(t, dir)).start()
	second.engine.Receive(frameOf("stream-1", 1, "r1b", agentMail("saved")))
	second.engine.Receive(frameOf("stream-1", 2, "r2b", agentMail("unsaved")))
	shown := second.sink.messages()
	if len(shown) != 1 || !strings.Contains(shown[0].Text, "hello unsaved") {
		t.Fatalf("after the restart the host was shown %+v; want the unsaved message alone", shown)
	}
}

func TestAFailureBetweenAppendAndFlushKeepsTheFrameOpen(t *testing.T) {
	store := &memStore{flushFails: 1}
	r := newRig(t, store).start()
	r.engine.Receive(frameOf("stream-1", 1, "reply-1", agentMail("event-1")))
	if got := r.inbound.words("reply-1"); !equal(got, []string{ReplyReceived}) {
		t.Fatalf("a message that is not durable was done: %v", got)
	}
	r.engine.Receive(frameOf("stream-1", 1, "reply-2", agentMail("event-1")))
	r.engine.Receive(frameOf("stream-1", 5, "reply-3", agentMail("event-1")))
	if shown := r.sink.messages(); len(shown) != 1 {
		t.Fatalf("a shown message that is not durable showed again: %d displays", len(shown))
	}
	if got := r.inbound.words("reply-3"); !equal(got, []string{ReplyReceived, ReplyDone}) {
		t.Fatalf("a repeat of a shown message = %v; the host has it already", got)
	}
	r.engine.holding(t.Context())
	if got := r.inbound.words("reply-1"); !equal(got, []string{ReplyReceived, ReplyProgress, ReplyDone}) {
		t.Fatalf("after the flush succeeds: %v", got)
	}
	if got := r.inbound.words("reply-2"); !equal(got, []string{ReplyReceived, ReplyProgress, ReplyDone}) {
		t.Fatalf("the redelivered frame after the flush succeeds: %v", got)
	}
	if n := store.durable(KindDelivered); n != 1 {
		t.Fatalf("durable delivered records = %d, want 1 (the append is not repeated)", n)
	}
}

func TestAnUnreadableStoreIsNeverAnEmptyLedger(t *testing.T) {
	dir := t.TempDir()
	first := newRig(t, diskStore(t, dir)).start()
	first.engine.Receive(frameOf("stream-1", 1, "r1", agentMail("event-1")))
	store := &memStore{loadErr: errors.New("the disk is away")}
	loaded, err := diskStore(t, dir).Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	store.kept = loaded
	second := newRig(t, store).start()
	second.engine.Receive(frameOf("stream-1", 1, "r2", agentMail("event-1")))
	second.engine.Receive(frameOf("stream-1", 2, "r3", agentMail("event-2")))
	if shown := second.sink.messages(); len(shown) != 0 {
		t.Fatalf("with unreadable records the host was shown %d messages", len(shown))
	}
	if got := second.inbound.words("r2"); !equal(got, []string{ReplyReceived}) {
		t.Fatalf("a held frame = %v", got)
	}
	second.engine.holding(t.Context())
	if got := second.inbound.words("r2"); !equal(got, []string{ReplyReceived, ReplyProgress}) {
		t.Fatalf("a held frame after 20 s = %v", got)
	}
	store.mu.Lock()
	store.loadErr = nil
	store.mu.Unlock()
	second.engine.holding(t.Context())
	shown := second.sink.messages()
	if len(shown) != 1 || !strings.Contains(shown[0].Text, "hello event-2") {
		t.Fatalf("once the records load, the host was shown %+v; want event-2 alone", shown)
	}
	if got := second.inbound.words("r2"); got[len(got)-1] != ReplyDone {
		t.Fatalf("the repeat is not done after the records load: %v", got)
	}
}

func TestAGapIsShownOnceAcrossARestartAndConfirmed(t *testing.T) {
	dir := t.TempDir()
	first := newRig(t, diskStore(t, dir)).start()
	gapped := frameOf("stream-1", 9, "r1", agentMail("event-1"))
	gapped.Header[HeaderGap] = []string{"true"}
	gapped.Header[HeaderGapStreamID] = []string{"stream-1"}
	gapped.Header[HeaderGapStreamSeq] = []string{"4"}
	first.engine.Receive(gapped)
	first.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1", GapKey: &listenerwire.GapKey{StreamID: "stream-1", Sequence: 4}}})
	gaps := 0
	for _, m := range first.sink.messages() {
		if m.ID == "envoy-gap:stream-1:4" {
			gaps++
			if !strings.HasPrefix(m.Text, GapText) {
				t.Fatalf("gap text = %q", m.Text)
			}
		}
	}
	if gaps != 1 {
		t.Fatalf("the gap showed %d times in one process", gaps)
	}
	if asked := first.engine.Registration(); asked.ConfirmedGap == nil || *asked.ConfirmedGap != (listenerwire.GapKey{StreamID: "stream-1", Sequence: 4}) || !asked.ConfirmsGap {
		t.Fatalf("the registration does not confirm the gap: %+v", asked)
	}
	second := newRig(t, diskStore(t, dir))
	second.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1", GapKey: &listenerwire.GapKey{StreamID: "stream-1", Sequence: 4}}})
	second.start()
	if shown := second.sink.messages(); len(shown) != 0 {
		t.Fatalf("after a restart the gap showed again: %+v", shown)
	}
	if asked := second.engine.Registration(); asked.ConfirmedGap == nil || asked.ConfirmedGap.Sequence != 4 {
		t.Fatalf("after a restart the echoed gap is not confirmed: %+v", asked)
	}
}

func TestAGapRetiresWhenTheAnswerNoLongerEchoesIt(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	key := listenerwire.GapKey{StreamID: "stream-1", Sequence: 4}
	r.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1", GapKey: &key}})
	if asked := r.engine.Registration(); asked.ConfirmedGap == nil {
		t.Fatal("the gap is not queued for confirmation")
	}
	r.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1", GapKey: &key}})
	if asked := r.engine.Registration(); asked.ConfirmedGap == nil {
		t.Fatal("a gap the answer still echoes was retired")
	}
	r.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1"}})
	if asked := r.engine.Registration(); asked.ConfirmedGap != nil {
		t.Fatalf("a gap the answer no longer echoes is still confirmed: %+v", asked.ConfirmedGap)
	}
	if n := len(r.sink.messages()); n != 1 {
		t.Fatalf("the gap showed %d times", n)
	}
}

func TestTheResumePointAfterAReconnect(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-1", ConsumerStart: 5}})
	asked := r.engine.Registration()
	if asked.Resume == nil || *asked.Resume.Seq != 4 || asked.Resume.StreamID != "stream-1" || !asked.Consumer {
		t.Fatalf("the floor is ConsumerStart-1: %+v", asked.Resume)
	}
	r.engine.Receive(frameOf("stream-1", 10, "r10", agentMail("e10")))
	r.sink.answer = ""
	r.engine.Receive(frameOf("stream-1", 12, "r12", agentMail("e12")))
	r.sink.answer = abi.Applied
	r.engine.Receive(frameOf("stream-1", 14, "r14", agentMail("e14")))
	if asked := r.engine.Registration(); *asked.Resume.Seq != 11 {
		t.Fatalf("resume = %d; want one before the earliest open seq, 11", *asked.Resume.Seq)
	}
	r.sink.settle(1, abi.Applied)
	if asked := r.engine.Registration(); *asked.Resume.Seq != 14 {
		t.Fatalf("resume = %d; want the highest saved seq, 14", *asked.Resume.Seq)
	}
	epoch := r.engine.Registration().Epoch
	r.engine.Reconnected()
	if again := r.engine.Registration().Epoch; again == epoch || again == "" {
		t.Fatalf("a reconnect kept the epoch %q", epoch)
	}
	r.engine.Registered(abi.Answer{Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: "stream-2"}})
	if asked := r.engine.Registration(); asked.Resume != nil {
		t.Fatalf("a new stream kept the old cursor: %+v", asked.Resume)
	}
	fresh := newRig(t, &memStore{}).start()
	fresh.sink.answer = ""
	fresh.engine.Receive(frameOf("stream-3", 0, "r0", agentMail("e0")))
	if asked := fresh.engine.Registration(); asked.Resume != nil {
		t.Fatalf("an open frame at seq 0 gave resume %d", *asked.Resume.Seq)
	}
}

func TestTheInboxKeepsTheNewest50NewestFirst(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.sink.answer = ""
	for n := range 60 {
		r.engine.Receive(frameOf("stream-1", uint64(n+1), fmt.Sprint("r", n), agentMail(fmt.Sprintf("event-%02d", n))))
	}
	inbox := r.engine.Recent(100)
	if len(inbox) != RecentMost || !strings.Contains(inbox[0].Text, "event-59") || !strings.Contains(inbox[49].Text, "event-10") {
		t.Fatalf("inbox = %d rows, first %q", len(inbox), inbox[0].ID)
	}
	if inbox[0].State != "waiting" || inbox[0].From != "agent:sender-1" || inbox[0].Topic == "" || inbox[0].At != "2027-01-15T07:43:20Z" {
		t.Fatalf("row = %+v", inbox[0])
	}
	r.sink.settle(59, abi.Applied)
	if row := r.engine.Recent(1)[0]; row.State != "saved" {
		t.Fatalf("a saved message's row = %+v", row)
	}
	if rows := r.engine.Recent(2); len(rows) != 2 {
		t.Fatalf("Recent(2) = %d rows", len(rows))
	}
}

func TestAProbeAndAFrameThatCannotBeReadAreDone(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.engine.Receive(abi.Frame{Reply: "probe", Header: map[string][]string{HeaderProbe: {"1"}}})
	r.engine.Receive(abi.Frame{Reply: "bad", Header: map[string][]string{HeaderSubject: {"t"}, HeaderStreamID: {"s"}, HeaderStreamSeq: {"x"}}})
	r.engine.Receive(abi.Frame{Reply: "bare", Header: map[string][]string{HeaderStreamSeq: {"3"}}})
	for _, reply := range []string{"probe", "bad", "bare"} {
		if got := r.inbound.words(reply); !equal(got, []string{ReplyDone}) {
			t.Fatalf("%s = %v", reply, got)
		}
	}
	if n := len(r.sink.messages()); n != 0 {
		t.Fatalf("%d messages shown", n)
	}
}

func TestMalformedJSONShowsAnErrorCard(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	f := frameOf("stream-1", 3, "r", agentMail("x"))
	f.Data = []byte("{not json")
	r.engine.Receive(f)
	shown := r.sink.messages()
	if len(shown) != 1 || !strings.HasPrefix(shown[0].Text, "Envoy sent a message that cannot be read (") || !strings.HasSuffix(shown[0].Text, "It says:\n\n{not json") {
		t.Fatalf("shown = %+v", shown)
	}
	if got := r.inbound.words("r"); !equal(got, []string{ReplyReceived, ReplyDone}) {
		t.Fatalf("replies = %v", got)
	}
}

func TestAWaitingResultSendsNoDone(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.sink.answer = abi.Waiting
	r.engine.Receive(frameOf("stream-1", 1, "r", agentMail("event-1")))
	if got := r.inbound.words("r"); !equal(got, []string{ReplyReceived}) {
		t.Fatalf("a waiting result = %v", got)
	}
	if row := r.engine.Recent(1)[0]; row.State != "waiting" {
		t.Fatalf("a waiting row = %+v", row)
	}
	r.sink.settle(0, abi.Applied)
	if got := r.inbound.words("r"); !equal(got, []string{ReplyReceived, ReplyDone}) {
		t.Fatalf("after the host proves it shown = %v", got)
	}
}

func TestAHostRefusalAsksForRedelivery(t *testing.T) {
	r := newRig(t, &memStore{}).start()
	r.sink.refuse = errors.New("the host is closing")
	r.engine.Receive(frameOf("stream-1", 1, "r", agentMail("event-1")))
	if got := r.inbound.words("r"); !equal(got, []string{ReplyReceived, ReplyNak}) {
		t.Fatalf("a refused message = %v", got)
	}
	if rows := r.engine.Recent(10); len(rows) != 0 {
		t.Fatalf("a refused message stays in the inbox: %+v", rows)
	}
	r.sink.refuse = nil
	r.engine.Receive(frameOf("stream-1", 1, "r2", agentMail("event-1")))
	if n := len(r.sink.messages()); n != 1 {
		t.Fatalf("the redelivered frame showed %d times", n)
	}
}

func dispatchMail(eventID, key string) listenerwire.Envelope {
	event, _ := json.Marshal(map[string]any{"type": "issue.updated", "issue_key": "INFRA-1", "actor": map[string]any{"kind": "user", "id": "person@example.com"}, "payload": map[string]any{"id": "INFRA-1"}})
	return listenerwire.Envelope{EventID: eventID, Source: "dispatch", Topic: "notifications.dispatch.issue.INFRA.INFRA-1.updated", DedupeKey: key, IssuedAt: 1_799_999_000_000, Payload: string(event)}
}

func TestOneEventByTwoRoutesKeepsItsNameAfterARestart(t *testing.T) {
	dir := t.TempDir()
	first := newRig(t, diskStore(t, dir)).start()
	first.sink.answer = ""
	first.engine.Receive(frameOf("stream-1", 1, "r1", dispatchMail("event-a", "dispatch.delivery-1")))
	if id := first.sink.messages()[0].ID; id != "event-a" {
		t.Fatalf("the first name is the event id, got %q", id)
	}
	second := newRig(t, diskStore(t, dir)).start()
	second.sink.answer = ""
	second.engine.Receive(frameOf("stream-1", 2, "r2", dispatchMail("event-b", "dispatch.delivery-1")))
	if got := second.sink.messages()[0].ID; got != "event-a" {
		t.Fatalf("after a restart the second route of the event is named %q, not event-a", got)
	}
	old := newRig(t, diskStore(t, dir))
	old.now = first.now.Add(NamesKept + time.Hour)
	old.start()
	old.sink.answer = ""
	old.engine.Receive(frameOf("stream-1", 3, "r3", dispatchMail("event-c", "dispatch.delivery-1")))
	if got := old.sink.messages()[0].ID; got != "event-c" {
		t.Fatalf("a name older than 7 days came back: %q", got)
	}
}

func personMail(id, body string) listenerwire.Envelope {
	event, _ := json.Marshal(map[string]any{
		"event": map[string]any{
			"type": "message.created", "actor": map[string]any{"kind": "user", "id": "person@example.com"},
			"payload": map[string]any{"id": id, "body": body, "direct_session_id": session, "author": map[string]any{"kind": "user", "id": "person@example.com"}},
		},
		"delivery": map[string]any{"id": "d-" + id},
	})
	return listenerwire.Envelope{EventID: "ev-" + id, Source: "dispatch", Topic: "notifications.dispatch.session." + session, DedupeKey: "dispatch." + id, IssuedAt: 1_799_999_000_000, Payload: string(event)}
}
