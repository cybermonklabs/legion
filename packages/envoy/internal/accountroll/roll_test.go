//go:build accountroll

package accountroll_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	counterSubject = "$KV.ROLES.counter"
	putSubjects    = "$KV.SESSIONS."
	requestWait    = 2 * time.Second

	lameDuck = "lame_duck_duration: \"30s\"\nlame_duck_grace_period: \"200ms\"\n"
)

func stores() []string { return []string{"EVENTS", "KV_SESSIONS", "KV_ROLES"} }

func oneAccount(admin, program string) string {
	return lameDuck + fmt.Sprintf("authorization { users: [ { nkey: %q }, { nkey: %q } ] }\n", admin, program)
}

func twoAccounts(admin, program string) string {
	var exports, imports strings.Builder
	for _, subject := range []string{"$JS.API.>", "$JS.ACK.>", "$JS.FC.>", "$KV.>", "events.>"} {
		response := ""
		if subject == "$JS.API.>" {
			response = ", response_type: stream"
		}
		fmt.Fprintf(&exports, "      { service: %q%s }\n", subject, response)
		fmt.Fprintf(&imports, "      { service: { account: \"$G\", subject: %q } }\n", subject)
	}
	return lameDuck + fmt.Sprintf(`authorization { users: [ { nkey: %q } ] }
accounts {
  "$G" {
    jetstream: enabled
    exports: [
%s      { stream: "_INBOX.>" }
    ]
  }
  CLIENTS {
    users: [ { nkey: %q } ]
    imports: [
%s      { stream: { account: "$G", subject: "_INBOX.>" } }
    ]
  }
}
`, admin, exports.String(), program, imports.String())
}

func connect(t testing.TB, hub *processhub.Hub, seed, name string, options ...nats.Option) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn, err := nats.Connect(strings.Join(hub.URLs, ","), append([]nats.Option{
		testnats.SeedOption(t, seed), nats.Name(name), nats.Timeout(requestWait),
		nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond), nats.ReconnectBufSize(-1),
	}, options...)...)
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(requestWait))
	if err != nil {
		t.Fatalf("open JetStream for %s: %v", name, err)
	}
	return conn, js
}

func makeStores(t testing.TB, admin *nats.Conn, js nats.JetStreamContext) {
	t.Helper()
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: "EVENTS", Subjects: []string{"events.>"}, Storage: nats.FileStorage, Replicas: 3})
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: "SESSIONS", History: 10, Storage: nats.FileStorage, Replicas: 3})
	testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: "ROLES", Storage: nats.FileStorage, Replicas: 3})
	for _, stream := range stores() {
		testnats.AwaitSettledStream(t, js, stream)
	}
	for _, durable := range []nats.ConsumerConfig{{Durable: "pull"}, {Durable: "push", DeliverSubject: "_INBOX.push.push"}} {
		durable.AckPolicy, durable.AckWait = nats.AckExplicitPolicy, time.Second
		if _, err := js.AddConsumer("EVENTS", &durable); err != nil {
			t.Fatalf("make durable %s: %v", durable.Durable, err)
		}
	}
	if _, err := js.Publish(counterSubject, []byte("{}")); err != nil {
		t.Fatalf("store the first counter: %v", err)
	}
}

type programs struct {
	mu       sync.Mutex
	record   record
	steps    map[string]int
	failures map[string]int

	conns       map[string]*nats.Conn
	running     context.Context
	writing     context.Context
	stopWriting context.CancelFunc
	writers     sync.WaitGroup
	readers     sync.WaitGroup
}

func startPrograms(t testing.TB, hub *processhub.Hub, seed string) *programs {
	t.Helper()
	p := &programs{
		record: record{acknowledged: map[int]uint64{}, given: map[string][]delivery{}, put: map[string]uint64{}},
		steps:  map[string]int{}, failures: map[string]int{}, conns: map[string]*nats.Conn{},
	}
	streams := map[string]nats.JetStreamContext{}
	for _, name := range []string{"writer", "putter", "updater-a", "updater-b", "watch", "push", "pull"} {
		p.conns[name], streams[name] = connect(t, hub, seed, name,
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { p.failed(name, err) }))
	}
	running, end := context.WithCancel(context.Background())
	p.running = running
	p.writing, p.stopWriting = context.WithCancel(running)
	t.Cleanup(func() {
		end()
		p.writers.Wait()
		p.readers.Wait()
		p.mu.Lock()
		defer p.mu.Unlock()
		t.Logf("steps of each program: %v", p.steps)
		for _, failure := range slices.Sorted(maps.Keys(p.failures)) {
			t.Logf("failed %d times on the way: %s", p.failures[failure], failure)
		}
	})

	if _, err := streams["watch"].Subscribe(putSubjects+">", p.watched,
		nats.BindStream("KV_SESSIONS"), nats.OrderedConsumer(), nats.IdleHeartbeat(500*time.Millisecond)); err != nil {
		t.Fatalf("start the watch: %v", err)
	}
	if _, err := streams["push"].Subscribe("", func(m *nats.Msg) { p.given("push", m) }, nats.Bind("EVENTS", "push"), nats.ManualAck()); err != nil {
		t.Fatalf("subscribe to the durable push: %v", err)
	}
	pull, err := streams["pull"].PullSubscribe("", "pull", nats.Bind("EVENTS", "pull"))
	if err != nil {
		t.Fatalf("subscribe to the durable pull: %v", err)
	}
	p.readers.Go(func() { p.fetch(pull) })
	for name, run := range map[string]func(nats.JetStreamContext, string){
		"writer": p.write, "putter": p.put, "updater-a": p.update, "updater-b": p.update,
	} {
		p.writers.Go(func() { run(streams[name], name) })
	}
	return p
}

func (p *programs) did(name string, note func(*record)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	note(&p.record)
	p.steps[name]++
}

func (p *programs) failed(name string, err error) {
	p.mu.Lock()
	p.failures[name+": "+shape(err.Error())]++
	p.mu.Unlock()
	testwait.Pause(20 * time.Millisecond)
}

func (p *programs) publish(js nats.JetStreamContext, name, subject, data string, options ...nats.PubOpt) (uint64, bool) {
	for p.running.Err() == nil {
		ack, err := js.Publish(subject, []byte(data), options...)
		if err == nil {
			return ack.Sequence, true
		}
		p.failed(name, err)
	}
	return 0, false
}

func (p *programs) write(js nats.JetStreamContext, name string) {
	for number := 1; ; number++ {
		id := strconv.Itoa(number)
		sequence, ok := p.publish(js, name, fmt.Sprintf("events.%d", number%5), "message "+id, nats.MsgId(id))
		if !ok {
			return
		}
		p.did(name, func(r *record) { r.acknowledged[number] = sequence })
		if p.writing.Err() != nil {
			return
		}
		testwait.Pause(10 * time.Millisecond)
	}
}

func (p *programs) put(js nats.JetStreamContext, name string) {
	for n := 0; ; n++ {
		key := fmt.Sprintf("key-%d", n%20)
		sequence, ok := p.publish(js, name, putSubjects+key, strconv.Itoa(n))
		if !ok {
			return
		}
		p.did(name, func(r *record) { r.put[key] = sequence })
		if p.writing.Err() != nil {
			return
		}
		testwait.Pause(20 * time.Millisecond)
	}
}

func readCounter(js nats.JetStreamContext) (counts map[string]int, sequence uint64, err error) {
	stored, err := js.GetLastMsg("KV_ROLES", counterSubject)
	if err != nil {
		return nil, 0, err
	}
	err = json.Unmarshal(stored.Data, &counts)
	return counts, stored.Sequence, err
}

func (p *programs) update(js nats.JetStreamContext, name string) {
	made := 0
	for p.running.Err() == nil {
		counts, sequence, err := readCounter(js)
		if err != nil {
			p.failed(name, fmt.Errorf("read the counter: %w", err))
			continue
		}
		if unanswered := counts[name] - made; unanswered > 0 {
			made = counts[name]
			p.did(name, func(r *record) { r.updates += unanswered })
		}
		counts[name]++
		data, err := json.Marshal(counts)
		if err != nil {
			p.failed(name, err)
			continue
		}
		if _, err := js.Publish(counterSubject, data, nats.ExpectLastSequencePerSubject(sequence)); err != nil {
			p.failed(name, err)
			continue
		}
		made++
		p.did(name, func(r *record) { r.updates++ })
		if p.writing.Err() != nil {
			return
		}
		testwait.Pause(20 * time.Millisecond)
	}
}

func (p *programs) fetch(pull *nats.Subscription) {
	for p.running.Err() == nil {
		messages, err := pull.Fetch(50, nats.MaxWait(500*time.Millisecond))
		for _, m := range messages {
			p.given("pull", m)
		}
		if err != nil && !errors.Is(err, nats.ErrTimeout) {
			p.failed("pull", err)
		}
	}
}

func (p *programs) given(durable string, m *nats.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		p.failed(durable, err)
		return
	}
	p.did(durable, func(r *record) {
		r.given[durable] = append(r.given[durable], delivery{meta.Sequence.Stream, meta.NumDelivered == 1})
	})
	if err := m.Ack(); err != nil {
		p.failed(durable, err)
	}
}

func (p *programs) watched(m *nats.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		p.failed("watch", err)
		return
	}
	p.did("watch", func(r *record) {
		r.watched = append(r.watched, revision{strings.TrimPrefix(m.Subject, putSubjects), meta.Sequence.Stream})
	})
}

func (p *programs) stepsSoFar() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.steps)
}

func (p *programs) awaitMoreWork(t testing.TB, when string) {
	t.Helper()
	before := p.stepsSoFar()
	testwait.Until(t, "each program to do five more steps "+when, func() (map[string]int, bool) {
		more := p.stepsSoFar()
		enough := true
		for name := range p.conns {
			more[name] -= before[name]
			enough = enough && more[name] >= 5
		}
		return more, enough
	})
}

func (p *programs) awaitAccount(t testing.TB, account string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(p.conns)) {
		testwait.Until(t, fmt.Sprintf("%s to stand in account %s", name, account), func() (string, bool) {
			answer, err := p.conns[name].Request("$SYS.REQ.USER.INFO", nil, requestWait)
			if err != nil {
				return err.Error(), false
			}
			var user struct{ Data struct{ Account string } }
			if err := json.Unmarshal(answer.Data, &user); err != nil {
				return err.Error(), false
			}
			return user.Data.Account, user.Data.Account == account
		})
	}
}

func (p *programs) awaitEverythingRead(t testing.TB, js nats.JetStreamContext) {
	t.Helper()
	for _, durable := range []string{"pull", "push"} {
		testwait.Until(t, fmt.Sprintf("durable %s to have no message left", durable), func() (string, bool) {
			info, err := js.ConsumerInfo("EVENTS", durable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%d not given, %d not acknowledged", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
		})
	}
	bucket := testnats.AwaitSettledStream(t, js, "KV_SESSIONS")
	testwait.Until(t, fmt.Sprintf("the watch to give revision %d, the last one", bucket.State.LastSeq), func() (uint64, bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		last := p.record.watched[len(p.record.watched)-1].sequence
		return last, last == bucket.State.LastSeq
	})
}

func awaitEqualMembers(t testing.TB, hub *processhub.Hub) {
	t.Helper()
	testwait.Until(t, "every member to hold the same messages", func() (string, bool) {
		held := make([]string, len(hub.Monitors))
		for i := range hub.Monitors {
			var info struct {
				Accounts []struct {
					Streams []struct {
						Name  string
						State nats.StreamState
					} `json:"stream_detail"`
				} `json:"account_details"`
			}
			if err := hub.Monitor(i, "/jsz?acc=%24G&streams=true", &info); err != nil {
				return err.Error(), false
			}
			states := map[string]string{}
			for _, account := range info.Accounts {
				for _, stream := range account.Streams {
					states[stream.Name] = fmt.Sprintf("%d messages, %d to %d", stream.State.Msgs, stream.State.FirstSeq, stream.State.LastSeq)
				}
			}
			for _, store := range stores() {
				held[i] += fmt.Sprintf("%s: %s; ", store, states[store])
				if states[store] == "" {
					return fmt.Sprintf("member %d: %s", i+1, held[i]), false
				}
			}
		}
		return strings.Join(held, "\n"), len(slices.Compact(slices.Clone(held))) == 1
	})
}

func storedMessages(t testing.TB, js nats.JetStreamContext) []message {
	t.Helper()
	held, err := testnats.StoredMessages(js, "EVENTS")
	if err != nil {
		t.Fatalf("read back the messages: %v", err)
	}
	messages := make([]message, len(held))
	for i, m := range held {
		number, err := strconv.Atoi(m.Header.Get(nats.MsgIdHdr))
		if err != nil {
			t.Fatalf("the message at %d has no number: %v", m.Sequence, err)
		}
		messages[i] = message{m.Sequence, number}
	}
	return messages
}

func timesMade(t testing.TB, js nats.JetStreamContext) map[string]time.Time {
	t.Helper()
	made := map[string]time.Time{}
	for _, stream := range stores() {
		made[stream] = testnats.AwaitSettledStream(t, js, stream).Created
	}
	return made
}

func (p *programs) readBack(t testing.TB, js nats.JetStreamContext) record {
	t.Helper()
	p.mu.Lock()
	r := copied(p.record)
	p.mu.Unlock()
	r.stored, r.found, r.kept = storedMessages(t, js), timesMade(t, js), map[string]uint64{}
	counts, _, err := readCounter(js)
	if err != nil {
		t.Fatalf("read the counter: %v", err)
	}
	for _, count := range counts {
		r.counter += count
	}
	for key := range r.put {
		held, err := js.GetLastMsg("KV_SESSIONS", putSubjects+key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		r.kept[key] = held.Sequence
	}
	return r
}

func copied(r record) record {
	r.acknowledged, r.stored = maps.Clone(r.acknowledged), slices.Clone(r.stored)
	r.put, r.kept, r.watched = maps.Clone(r.put), maps.Clone(r.kept), slices.Clone(r.watched)
	r.made, r.found = maps.Clone(r.made), maps.Clone(r.found)
	r.given = maps.Clone(r.given)
	for durable, deliveries := range r.given {
		r.given[durable] = slices.Clone(deliveries)
	}
	return r
}

var digits = regexp.MustCompile(`[0-9]+`)

func shape(text string) string { return digits.ReplaceAllString(text, "N") }

func TestProgramsKeepTheirStoresWhileTheyMoveToAnotherAccount(t *testing.T) {
	t.Parallel()
	server := cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: filepath.Join("..", ".."), Target: "github.com/nats-io/nats-server/v2"})
	adminSeed, adminKey := testnats.User(t)
	programSeed, programKey := testnats.User(t)
	hub := processhub.Start(t, processhub.Config{
		Binaries: processhub.Binaries{Server: server}, Name: "accountroll",
		Authorization: oneAccount(adminKey, programKey), AdminSeed: adminSeed,
	})
	admin, js := connect(t, hub, adminSeed, "admin")
	makeStores(t, admin, js)
	made := timesMade(t, js)

	p := startPrograms(t, hub, programSeed)
	p.awaitAccount(t, "$G")
	p.awaitMoreWork(t, "on the first file")
	for i := range hub.Members {
		hub.Restart(t, i, twoAccounts(adminKey, programKey))
		for _, stream := range stores() {
			testnats.AwaitSettledStream(t, js, stream)
		}
		p.awaitMoreWork(t, fmt.Sprintf("with member n%d on the second file", i+1))
	}
	p.awaitAccount(t, "CLIENTS")

	p.stopWriting()
	testwait.Returns(t, "the writing programs to end", p.writers.Wait)
	p.awaitEverythingRead(t, js)
	awaitEqualMembers(t, hub)
	r := p.readBack(t, js)
	r.made = made
	t.Logf("%d messages, %d updates of the counter, %d revisions given by the watch", len(r.stored), r.updates, len(r.watched))
	if problems := r.problems(); len(problems) > 0 {
		t.Fatalf("%d problems:\n%s", len(problems), strings.Join(problems, "\n"))
	}

	for _, fault := range faults {
		planted := copied(r)
		fault.plant(&planted)
		if problems := planted.problems(); len(problems) != 1 || shape(problems[0]) != shape(fault.want) {
			t.Errorf("planted in this run's record, %s: problems %q, want one like %q", fault.name, problems, fault.want)
		}
	}
	deleted := r.stored[len(r.stored)/2]
	if err := js.DeleteMsg("EVENTS", deleted.sequence); err != nil {
		t.Fatalf("delete the message at %d: %v", deleted.sequence, err)
	}
	r.stored = storedMessages(t, js)
	want := fmt.Sprintf("message %d was acknowledged at %d and is not stored", deleted.number, deleted.sequence)
	if problems := r.problems(); !slices.Equal(problems, []string{want}) {
		t.Errorf("after a message was deleted: problems %q, want only %q", problems, want)
	}

	_, program := connect(t, hub, programSeed, "filler")
	_, err := program.AddConsumer("EVENTS", &nats.ConsumerConfig{Durable: "filler", DeliverSubject: "$KV.ROLES.filler", AckPolicy: nats.AckNonePolicy})
	if refusal := new(nats.APIError); !errors.As(err, &refusal) || refusal.ErrorCode != 10081 {
		t.Errorf("a durable that delivers into another stream was answered %v, want the refusal with error 10081", err)
	}
}
