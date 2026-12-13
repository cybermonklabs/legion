package main

// The load the kept-role sweep's takeover passes put on the stream's leader: what one pass reads,
// read off the wire, and how long a record's passes keep running.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeoverWire reads, off the wire, the JetStream API requests sent in a row's account: a connection
// of the row's own subscribes every API subject, and each stored-message read's body says what it
// reads. A mark a listener's connection publishes after a pass reaches the same channel after every
// request that connection sent before it, so a count read up to the mark holds the pass's whole.
type takeoverWire struct {
	t        *testing.T
	messages chan *natsgo.Msg
	mark     string
}

// takeoverReads counts JetStream API requests seen between two marks. previous counts next
// reads on agent subjects, and privatePrevious next reads on their private form under any project,
// and records counts newest reads on takeover subjects. walks counts
// next reads of all kept copies, walkBounds their newest reads, and readBacks the reads that
// validate the walk's start. heads counts newest reads of each role's kept lane and cursor.
// consumers and consumerLists count INFO and LIST separately. claims counts leader reads on
// the role bucket, and all includes every JetStream API request, even from other connections.
type takeoverReads struct {
	previous, privatePrevious, records, walks, walkBounds, readBacks int
	consumers, consumerLists, claims, all                            int
	heads                                                            map[string]int
}

func watchTakeoverWire(t *testing.T, url string) *takeoverWire {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	wire := &takeoverWire{t: t, messages: make(chan *natsgo.Msg, 1<<16), mark: "takeoverwire.mark." + id.New()}
	for _, subject := range []string{"$JS.API.>", wire.mark} {
		if _, err := conn.ChanSubscribe(subject, wire.messages); err != nil {
			t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the wire reading's subscriptions: %v", err)
	}
	return wire
}

// count is what the wire carried since the last count, read up to a mark client publishes now.
func (w *takeoverWire) count(client *bus.Client) takeoverReads {
	w.t.Helper()
	return w.countAfter(func() error {
		if err := client.Conn.Publish(w.mark, nil); err != nil {
			return err
		}
		return client.Conn.Flush()
	})
}

// countAfter is what the wire carried since the last count, read up to the mark that publishMark
// publishes, on the connection whose requests the count is of.
func (w *takeoverWire) countAfter(publishMark func() error) takeoverReads {
	w.t.Helper()
	if err := publishMark(); err != nil {
		w.t.Fatalf("publish the wire mark: %v", err)
	}
	what := "the wire mark " + w.mark + ", published after the requests the count is of"
	reads := takeoverReads{heads: map[string]int{}}
	for {
		msg := testwait.Receive(w.t, what, w.messages)
		if msg.Subject == w.mark {
			return reads
		}
		reads.all++
		if strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.INFO."+bus.Stream+".") {
			reads.consumers++
			continue
		}
		switch msg.Subject {
		case "$JS.API.CONSUMER.LIST." + bus.Stream:
			reads.consumerLists++
			continue
		case "$JS.API.STREAM.MSG.GET.KV_" + bus.RoleClaimBucket:
			reads.claims++
			continue
		}
		if msg.Subject != "$JS.API.STREAM.MSG.GET."+bus.Stream {
			continue
		}
		var read struct {
			Seq  uint64 `json:"seq"`
			Next string `json:"next_by_subj"`
			Last string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(msg.Data, &read); err != nil {
			w.t.Fatalf("decode a stored-message read %q: %v", msg.Data, err)
		}
		switch {
		case read.Seq > 0 && strings.HasPrefix(read.Next, "notifications.agent."):
			reads.previous++
		case read.Seq > 0 && strings.HasPrefix(read.Next, contracts.PrivateSubject("*", "notifications.agent.")):
			reads.privatePrevious++
		case strings.HasPrefix(read.Last, bus.TakeoverSubjectPrefix):
			reads.records++
		case read.Next == bus.KeptRoleSubject(">"):
			reads.walks++
		case read.Last == bus.KeptRoleSubject(">"):
			reads.walkBounds++
		case read.Next == bus.KeptTopicPrefix+">":
			reads.readBacks++
		default:
			for _, prefix := range []string{bus.KeptRoleSubjectPrefix, bus.KeptRoleCursorSubject("")} {
				if role, found := strings.CutPrefix(read.Last, prefix); found {
					reads.heads[role]++
				}
			}
		}
	}
}

// burstRecords writes n takeover records as production's sweeps find them: each of a role
// prefix-<i mod roles>, taken from a session of its own whose agent subject holds one message to
// that session alone, claimed age before the rig's clock, with Next one past that message, as the
// pass that read to the subject's end leaves it. With pastNext, each previous holder's subject also
// holds a forward of a role message of the record's role at Next, which a pass copies. It returns
// the roles.
//
// The writes are pipelined (natsgo.JetStreamContext.PublishAsync) on one connection, the rig's lane,
// so the stream stores them in the order they are written: first each previous holder's message
// and, with pastNext, the forward after it, then, once the stream has acknowledged those, each
// record, whose Next is one past its message's sequence. Each write stores what the bus.Client call
// that writes the same thing one acknowledgement at a time stores - the subject, the body and the
// Nats-Msg-Id header, or none: the forward as lateForward's PublishStoredAs stores it
// (lateForwardOf), and the record as WriteTakeoverRecord stores a record of a takeover subject, its
// body the record's JSON.
func (rig *crashRig) burstRecords(prefix string, n, roles int, age time.Duration, pastNext bool) []string {
	rig.t.Helper()
	js, err := rig.lane.JetStream()
	if err != nil {
		rig.t.Fatalf("open JetStream: %v", err)
	}
	names := make([]string, roles)
	for i := range names {
		names[i] = prefix + "-" + strconv.Itoa(i)
	}
	previous := make([]string, n)
	messages := make([]natsgo.PubAckFuture, 0, n)
	var forwards []natsgo.PubAckFuture
	for i := range n {
		previous[i] = "ses_" + prefix + "_" + strconv.Itoa(i)
		subject := contracts.LegacyAgentSubject(previous[i])
		data, err := json.Marshal(newEnvelope("agent", subject, "to the session itself"))
		if err != nil {
			rig.t.Fatal(err)
		}
		message, err := js.PublishAsync(subject, data)
		if err != nil {
			rig.t.Fatalf("store a message to %s: %v", previous[i], err)
		}
		messages = append(messages, message)
		if pastNext {
			forward, msgID := lateForwardOf(subject, newEnvelope("agent", contracts.RoleTopicPrefix+names[i%roles], "a role message past the record's Next"))
			data, err := json.Marshal(forward)
			if err != nil {
				rig.t.Fatal(err)
			}
			future, err := js.PublishAsync(subject, data, natsgo.MsgId(msgID))
			if err != nil {
				rig.t.Fatalf("store the late forward on %s: %v", subject, err)
			}
			forwards = append(forwards, future)
		}
	}
	acks := burstAcks(rig.t, js, fmt.Sprintf("the stream's acknowledgement of the %d messages and %d forwards stored to the previous holders", len(messages), len(forwards)), append(messages, forwards...))
	claimedAt := rig.clock.Now().Add(-age).UnixMilli()
	records := make([]natsgo.PubAckFuture, 0, n)
	for i := range n {
		role := names[i%roles]
		subject := bus.TakeoverSubject(role, previous[i], id.New())
		data, err := json.Marshal(bus.TakeoverRecord{Role: role, Previous: previous[i], ClaimedAt: claimedAt, Next: acks[i].Sequence + 1})
		if err != nil {
			rig.t.Fatal(err)
		}
		record, err := js.PublishAsync(subject, data)
		if err != nil {
			rig.t.Fatalf("write the takeover record of %s from %s: %v", role, previous[i], err)
		}
		records = append(records, record)
	}
	burstAcks(rig.t, js, fmt.Sprintf("the stream's acknowledgement of the %d takeover records", n), records)
	return names
}

// lateForwardOf is what lateForward stores on subject, a previous holder's own subject, for the role
// message item: item under the forward mark, and the forward's message id.
func lateForwardOf(subject string, item contracts.Envelope) (contracts.Envelope, string) {
	forward := item
	forward.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
	return forward, bus.ForwardMsgID(item.EventID, subject)
}

// burstAcks waits until the stream has answered every publish js made, with the test binary's
// deadline as its only bound (testwait.Receive), and returns the acknowledgement of each of
// futures, in order, failing the row on a publish the stream refused. js closes the channel it
// waits on only once every future has its answer, so each one has its acknowledgement or its error
// by then.
func burstAcks(t *testing.T, js natsgo.JetStreamContext, what string, futures []natsgo.PubAckFuture) []*natsgo.PubAck {
	t.Helper()
	testwait.Receive(t, what, js.PublishAsyncComplete())
	acks := make([]*natsgo.PubAck, len(futures))
	for i, future := range futures {
		select {
		case ack := <-future.Ok():
			acks[i] = ack
		case err := <-future.Err():
			t.Fatalf("%s: the stream refused the write on %s: %v", what, future.Msg().Subject, err)
		default:
			t.Fatalf("%s: the write on %s has no answer once every write was answered", what, future.Msg().Subject)
		}
	}
	return acks
}

// takeoverAPIErrors is the count of JetStream API errors server has answered, read from its
// monitor's /jsz with the test binary's deadline as the read's only bound (testwait.Context).
func takeoverAPIErrors(t *testing.T, server *testnats.Server) uint64 {
	t.Helper()
	monitor := server.MonitorURL()
	if monitor == "" {
		t.Fatal("isolated NATS server did not expose a monitoring URL")
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, monitor+"/jsz", nil)
	if err != nil {
		t.Fatalf("build the /jsz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read /jsz: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/jsz HTTP status: %d", response.StatusCode)
	}
	var status struct {
		API struct {
			Errors *uint64 `json:"errors"`
		} `json:"api"`
	}
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatalf("decode /jsz: %v", err)
	}
	if status.API.Errors == nil {
		t.Fatal("/jsz did not expose api.errors")
	}
	return *status.API.Errors
}

// The sweep's burst: each pass of each shared listener read every takeover record's previous holder
// past Next, for the record's whole life, and each such read of a subject holding nothing new is a
// 404 the stream's leader answers and counts as an API error. 600 records whose copy window ended,
// as most of production's had, are ended by the first sweep with no read of a previous holder's
// subject past Next and no JetStream API error the server counts (takeoverAPIErrors); the sweep
// after it reads each finished record once, and the third reads none: a pass reads no previous
// holder of a finished record, and the client reads a finished record again only when its
// subject's message count moves, which no age-limit removal does within the row
// (bus.Client.TakeoverRecords). A control read of an absent subject first shows that the server
// counts such a 404.
//
// The control is 600 records inside their copy window, each previous holder's subject holding a role
// message past Next: the pass reads each subject - the forward, then the end - and copies every
// message to its role's kept lane, so the wire reading sees a pass's reads when it makes them.
func TestASweepPassReadsNoPreviousHolderOfARecordPastItsLife(t *testing.T) {
	t.Parallel()
	const records, roles = 600, 60
	t.Run("600 expired records finish without adding JetStream API errors", func(t *testing.T) {
		t.Parallel()
		server, url := testnats.Start(t)
		rig := newCrashRigOn(t, url)
		beforeControl := takeoverAPIErrors(t, server)
		answer, err := rig.lane.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.MSG.GET."+bus.Stream,
			[]byte(`{"seq":1,"next_by_subj":"notifications.agent.burst-control-absent"}`))
		if err != nil {
			t.Fatalf("read an absent subject for the control: %v", err)
		}
		var missing struct {
			Error *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &missing); err != nil || missing.Error == nil || missing.Error.Code != 404 {
			t.Fatalf("control must return an API 404, got %s (decode: %v)", answer.Data, err)
		}
		if after := takeoverAPIErrors(t, server); after != beforeControl+1 {
			t.Fatalf("the control must add one API error, got %d → %d", beforeControl, after)
		}
		rig.burstRecords("burst", records, roles, 2*time.Hour, false)
		wire := watchTakeoverWire(t, rig.url)
		cfg := rig.cfg()
		pass := func() takeoverReads {
			t.Helper()
			sweepOnce(rig.ctx, cfg)
			return wire.count(cfg.client)
		}
		before := takeoverAPIErrors(t, server)
		first := pass()
		if after := takeoverAPIErrors(t, server); after != before {
			t.Errorf("the first sweep must add no API errors, got %d → %d", before, after)
		}
		if first.claims != 0 || first.previous != 0 || len(first.heads) != 0 || first.walks != 0 {
			t.Errorf("the first sweep read claims, previous holders past Next, lane heads or empty kept copies: %+v", first)
		}
		second, third := pass(), pass()
		t.Logf("API requests per pass at %d records: first %+v, second %+v, third %+v", records, first, second, third)
		if second.previous != 0 || third.previous != 0 {
			t.Fatalf("the passes after the first read %d and %d previous holders' subjects, want none: a record past its copy window is ended by the pass that reads its subject to the end", second.previous, third.previous)
		}
		if third.records != 0 {
			t.Fatalf("the third pass read %d takeover records, want none: each finished record was read once, by the second", third.records)
		}
		listed, err := cfg.client.TakeoverRecords(testwait.Context(t), "")
		if err != nil || len(listed) != records {
			t.Fatalf("read %d finished records: got %d records, error %v", records, len(listed), err)
		}
		for _, stored := range listed {
			if !stored.Record.Finished {
				t.Errorf("the expired record %s did not finish: %+v", stored.Subject, stored.Record)
			}
		}
	})
	t.Run("control: 600 records inside their copy window, each with a role message past Next: the pass reads every previous holder and copies each message", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		names := rig.burstRecords("young", records, roles, 10*time.Minute, true)
		wire := watchTakeoverWire(t, rig.url)
		cfg := rig.cfg()
		sweepOnce(rig.ctx, cfg)
		reads := wire.count(cfg.client)
		t.Logf("API requests of the pass at %d young records: %+v", records, reads)
		if reads.previous < 2*records {
			t.Fatalf("the pass read %d previous holders' subjects, want at least %d: the forward and the end of each", reads.previous, 2*records)
		}
		copies := 0
		for _, role := range names {
			copies += len(rig.kept(role))
		}
		if copies != records {
			t.Fatalf("the kept lanes hold %d copies, want one of each of the %d forwards", copies, records)
		}
	})
}

func TestAnExpiredTakeoverOfAnEmptySubjectFinishesWithoutAPIErrors(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newCrashRigOn(t, url)
	const role, previous = "empty-takeover", "ses_empty_takeover"
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: rig.clock.Now().Add(-2 * time.Hour).UnixMilli()}
	cfg := rig.cfg()
	ctx := testwait.Context(t)
	if err := cfg.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatal(err)
	}
	before := takeoverAPIErrors(t, server)
	sweepOnce(ctx, cfg)
	if after := takeoverAPIErrors(t, server); after != before {
		t.Errorf("a sweep of an expired record with no previous holder messages must add no API errors, got %d → %d", before, after)
	}
	if finished := rig.onlyRecord(role, previous); !finished.Finished {
		t.Errorf("the record of the empty subject did not finish: %+v", finished)
	}
}

func TestAFirstExpiredSweepCopiesTheLastForwardWithoutReadingPastIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		scanMax int
	}{
		{name: "default budget"},
		{name: "one-read budget", scanMax: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			rig := newCrashRigOn(t, url)
			// A forward resolved before the claim was stored at claim+50m. The first sweep runs
			// at claim+61m, when the record expired but the copy is still eligible.
			names := rig.burstRecords("delayed", 1, 1, 50*time.Minute, true)
			role, previous := names[0], "ses_delayed_0"
			original := rig.onlyRecord(role, previous)
			rig.clock.advance(11 * time.Minute)
			cfg := rig.cfg()
			cfg.keptScanMax = row.scanMax
			var writes atomic.Int32
			setTakeoverFaults(t, cfg, takeoverFaultSet{beforeRecordWrite: func(r, p string, _ uint64, _ bool) {
				if r == role && p == previous {
					writes.Add(1)
				}
			}})
			wire := watchTakeoverWire(t, url)
			ctx := testwait.Context(t)
			sweepOnce(ctx, cfg)
			if reads := wire.count(cfg.client); reads.previous != 1 {
				t.Errorf("the expired sweep read the agent subject from Next %d times, want one for the forward and no read past it", reads.previous)
			}
			if copies := rig.kept(role); len(copies) != 1 {
				t.Errorf("the first sweep at claim+61m stored copies %v, want the forward from claim+50m", copies)
			}
			if finished := rig.onlyRecord(role, previous); !finished.Finished || finished.Next <= original.Next {
				t.Errorf("the record did not finish past the forward at %d: %+v", original.Next, finished)
			}
			// The sweep can run another takeover pass if the copy's pass leaves the record open.
			if got := writes.Load(); got != 1 {
				t.Errorf("the sweep wrote the record %d times, want one terminal write in the pass that copied", got)
			}
		})
	}
}

// A closing or private project's message to a session is stored in that project's private form of
// the session's agent subject (private.<P>.notifications.agent.<session>), and a pass reads the
// previous holder's subject in either form. So the bound an expired record's pass reads to is the
// newest message of that subject in either form (readBoundedForms): a forward of the
// record's role stored in PRIV's form past Next, and past the newest message of the public form,
// is copied by the first sweep past the record's life, and the record finishes past it. The
// negative control is a bound of the public form alone, which ends the pass before Next and
// finishes the record with the forward never copied.
func TestAnExpiredTakeoverCopiesAForwardStoredInAPrivateForm(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	names := rig.burstRecords("private", 1, 1, 50*time.Minute, false)
	role, previous := names[0], "ses_private_0"
	original := rig.onlyRecord(role, previous)
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "a role message of PRIV past the record's Next")
	forward := item
	forward.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
	subject := contracts.PrivateSubject("PRIV", contracts.LegacyAgentSubject(previous))
	ctx := testwait.Context(t)
	if err := rig.harness.client.PublishStoredAs(ctx, subject, forward, bus.ForwardMsgID(item.EventID, subject)); err != nil {
		t.Fatalf("store the forward on %s: %v", subject, err)
	}
	rig.clock.advance(11 * time.Minute)
	sweepOnce(ctx, rig.cfg())
	if copies := rig.kept(role); len(copies) != 1 || copies[0] != item.EventID {
		t.Errorf("the first sweep past the record's life kept %v of %s, want the forward stored in PRIV's form, %s", copies, role, item.EventID)
	}
	if finished := rig.onlyRecord(role, previous); !finished.Finished || finished.Next <= original.Next {
		t.Errorf("the record did not finish past the forward after %d: %+v", original.Next, finished)
	}
}

// In an all-public stream an expired takeover pass reads the private form of the previous holder's
// subject not at all: each form is read through its own newest sequence (boundedForms), and the
// private form holds none. The forward of the record's role is stored past Next, behind the
// record itself, so the public form's read at Next answers a later message, after which a read of
// both forms at once would read the private form as well, a read JetStream answers with an API
// error; the wire counts each read of the private form. The forward is copied and the record
// finishes past it. The negative control is the pass reading both forms unbounded
// (bus.NextInEitherForm on the client): it reads the private form once.
func TestAnExpiredTakeoverInAnAllPublicStreamReadsNoPrivateForm(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCrashRigOn(t, url)
	names := rig.burstRecords("public", 1, 1, 50*time.Minute, false)
	role, previous := names[0], "ses_public_0"
	original := rig.onlyRecord(role, previous)
	forward := rig.lateForward(previous, role, "a role message past the record's Next")
	forwards := rig.stored(contracts.LegacyAgentSubject(previous))
	if len(forwards) != 2 || forwards[1].seq <= original.Next {
		t.Fatalf("the previous holder's subject holds %+v, want its message and then the forward past Next %d", forwards, original.Next)
	}
	rig.clock.advance(11 * time.Minute)
	cfg := rig.cfg()
	wire := watchTakeoverWire(t, url)
	ctx := testwait.Context(t)
	sweepOnce(ctx, cfg)
	reads := wire.count(cfg.client)
	if reads.privatePrevious != 0 {
		t.Errorf("the expired pass read the private form of %s's subject %d times in an all-public stream, want none: %+v", previous, reads.privatePrevious, reads)
	}
	if copies := rig.kept(role); len(copies) != 1 || copies[0] != forward {
		t.Errorf("the expired pass kept %v of %s, want the forward %s", copies, role, forward)
	}
	if finished := rig.onlyRecord(role, previous); !finished.Finished || finished.Next <= forwards[1].seq {
		t.Errorf("the record did not finish past the forward at %d: %+v", forwards[1].seq, finished)
	}
}

func TestAnExpiredTakeoverFinishesWhenItsLastForwardDisappears(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const role, previous = "takeover-lost-tail", "ses_takeover_lost_tail"
	first := rig.lateForward(previous, role, "the forward the pass copies")
	rig.lateForward(previous, role, "the forward removed during the pass")
	forwards := rig.stored(contracts.LegacyAgentSubject(previous))
	if len(forwards) != 2 {
		t.Fatalf("the previous holder's subject holds %d forwards, want two", len(forwards))
	}
	firstSeq, lastSeq := forwards[0].seq, forwards[1].seq
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: rig.clock.Now().Add(-50 * time.Minute).UnixMilli(), Next: firstSeq}
	cfg := rig.cfg()
	ctx := testwait.Context(t)
	if err := cfg.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatal(err)
	}
	rig.clock.advance(11 * time.Minute)

	js := rig.harness.client.JS()
	var writes atomic.Int32
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		beforeCopy: func(r, p string, seq uint64) error {
			if r == role && p == previous && seq == firstSeq {
				// The pass already read the tail. Its next read now finds no message.
				return js.DeleteMsg(bus.Stream, lastSeq, natsgo.Context(ctx))
			}
			return nil
		},
		beforeRecordWrite: func(r, p string, _ uint64, _ bool) {
			if r == role && p == previous {
				writes.Add(1)
			}
		},
	})
	sweepOnce(ctx, cfg)
	if copies := rig.kept(role); len(copies) != 1 || copies[0] != first {
		t.Errorf("the kept lane holds %v, want just the first forward %s", copies, first)
	}
	if finished := rig.onlyRecord(role, previous); !finished.Finished {
		t.Errorf("the takeover record did not finish in the pass that copied the first forward: %+v", finished)
	}
	if got := writes.Load(); got != 1 {
		t.Errorf("the sweep wrote the record %d times, want one terminal write in the pass that copied", got)
	}
}

// A takeover record's passes ran for 71 hours, the stream's age limit less one, and every pass of
// every shared listener read its previous holder past Next all that time. A record ends now within
// its life, one hour, and one sweep interval, while two listeners' sweeps keep running every
// interval; no pass writes it after it ended. A forward that resolved the previous holder before the
// claim and is stored inside the fence (roles.ForwardFenceAge) is still copied to the new holder,
// which is what the record's hour is for.
func TestATakeoverRecordEndsWithinItsLifeWhilePassesKeepRunning(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role = "ses_life_a", "ses_life_b", "life"
	// bound is the record's life and one sweep interval; lateAt, when the row stores its late
	// forward, is inside the fence after the claim and before the record's hour ends.
	const bound, lateAt = time.Hour + roleWakeInterval, 50 * time.Minute
	rig.gone(a)
	rig.claim(rig.away, a, role)
	first := rig.sendTo(a, role, 1, "before the takeover")
	next := rig.relayed(b, answerDone)
	rig.claim(rig.mux, b, role)
	crashAwaitEvents(t, next, first, nil, "the new holder, from the claim's own pass")
	rig.idle(rig.cfg(), role)
	var ended atomic.Bool
	var afterEnd atomic.Int32
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{beforeRecordWrite: func(r, previous string, _ uint64, finished bool) {
		if r != role || previous != a {
			return
		}
		if ended.Load() {
			afterEnd.Add(1)
		}
		if finished {
			ended.Store(true)
		}
	}})
	listeners := []listenerDeliveryHandlerConfig{rig.cfg(), rig.anotherListener()}
	var late string
	var endedBy time.Duration
	for elapsed := roleWakeInterval; elapsed <= bound+3*roleWakeInterval; elapsed += roleWakeInterval {
		rig.clock.advance(roleWakeInterval)
		if elapsed == lateAt {
			late = rig.lateForward(a, role, "a forward that resolved the previous holder before the claim")
		}
		for _, cfg := range listeners {
			rig.sweep(cfg, role)
		}
		if endedBy == 0 && rig.onlyRecord(role, a).Finished {
			endedBy = elapsed
		}
	}
	if endedBy == 0 || endedBy > bound {
		t.Fatalf("the record ended %s after its claim (0: not at all within %s), want within %s: its passes ran on while the sweeps kept running", endedBy, bound+3*roleWakeInterval, bound)
	}
	if n := afterEnd.Load(); n != 0 {
		t.Fatalf("passes wrote the record %d times after the write that ended it, want none", n)
	}
	crashAwaitEvents(t, next, []string{late}, crashKeptCopy, "the forward stored inside the fence, copied before the record ended")
}
