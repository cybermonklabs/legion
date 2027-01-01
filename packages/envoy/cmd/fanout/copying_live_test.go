//go:build natslive && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	sessionsOfSlice = 2
	killLimit       = 15 * time.Second
	stopLimit       = service.DrainLimit
	rights          = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

type letter struct {
	logSeq uint64
	sent   time.Time
}

type delivery struct {
	kind   string
	logSeq uint64
	stored time.Time
}

// copying is a rig with the stores as provisioning makes them. They need three servers, since the session
// records count only with three copies.
type copying struct {
	*rig
	js       nats.JetStreamContext
	token    string
	sessions map[string]int
	logID    string

	mu          sync.Mutex
	sent        map[string][]letter
	stopSending func()

	next  uint64
	stood map[string][]delivery
}

func newCopying(t *testing.T) *copying {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	ctx := testwait.Context(t)
	if err := fanouttest.MakeStores(ctx, cluster.URLs(), 64<<20); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitBucket(t, native.FanoutBucket)
	at := newSideOn(t, cluster.URLs()[0])
	c := &copying{
		rig: &rig{log: at, mailboxes: at}, token: tokenUntil(t, time.Now().Add(time.Hour)),
		sessions: map[string]int{}, sent: map[string][]letter{}, next: 1, stood: map[string][]delivery{},
	}
	var err error
	if c.js, err = at.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	records := topology.SessionRecords().Config()
	records.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	testnats.CreateStreamOn(t, at.conn, records)
	at.createPrivateProjects(t)
	testnats.CreateKeyValueOn(t, at.conn, &nats.KeyValueConfig{Bucket: topology.FanoutLivenessBucket, TTL: 7 * time.Second, Storage: nats.MemoryStorage, Replicas: 3})
	for _, reader := range topology.FanoutReaders() {
		if _, err := c.js.AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(ctx)); err != nil {
			t.Fatalf("the reader %s of %s: %v", reader.Consumer.Config.Durable, reader.Stream, err)
		}
	}
	count := map[int]int{}
	for i := 0; len(c.sessions) < native.FanoutSlices*sessionsOfSlice; i++ {
		name := fmt.Sprintf("ses_%d", i)
		if slice := topology.FanoutSliceOf(name); count[slice] < sessionsOfSlice {
			count[slice]++
			c.sessions[name] = slice
		}
	}
	return c
}

// list gives session its list as the read service does: into the log, and then into the session's record.
func (c *copying) list(t *testing.T, session string) {
	t.Helper()
	ctx := testwait.Context(t)
	store, err := stores.New(c.log.conn, stores.NewPlaces(), stores.List, new(bus.LeaderAsks))
	if err != nil {
		t.Fatal(err)
	}
	at, _, err := store.ReadListCopy(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := json.Marshal(native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com", Member: native.TokenMemberFull})
	if err != nil {
		t.Fatal(err)
	}
	change := uint64(1)
	entry := listentry.Entry{Write: id.New(), Count: 1, List: listentry.List{
		ContextID: rights, Scope: scope, ListID: "list-" + session, TakenOff: map[string][]string{}, SignIn: true, CameBy: &change,
	}}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := c.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := c.js.GetMsg(bus.Stream, ack.Sequence, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	written, err := store.WriteListCopy(ctx, 5*time.Second, at, stores.ListCopy{
		RecordsID: at.StoreID, LogID: c.logID,
		Newest: &stores.FinishedList{Seq: ack.Sequence, FirstSeq: ack.Sequence, Write: entry.Write, FirstWrite: entry.Write, Count: 1, LoggedAt: stored.Time.UnixMilli(), List: body},
	}, false)
	if err != nil || written.WriteError != nil {
		t.Fatalf("the record of the list of %s: %v %v", session, err, written.WriteError)
	}
}

type replica struct {
	command *exec.Cmd
	logs    *logtest.Buffer
	address string
	ended   chan error
}

func (c *copying) start(t *testing.T) *replica {
	t.Helper()
	p := &replica{command: exec.Command(os.Args[0]), logs: &logtest.Buffer{}, ended: make(chan error, 1)}
	p.command.Env = []string{
		childSetting + "=" + childOfMain, "TEST_TIMEOUT=", "NATS_URLS=" + c.log.url, "ENVOY_FANOUT_NATS_TOKEN_FILE=" + c.token,
		fmt.Sprintf("ENVOY_FANOUT_HEALTH_PORT=%d", freePort(t)),
	}
	p.command.Stdout, p.command.Stderr = io.Discard, p.logs
	if err := p.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.ended <- p.command.Wait() }()
	t.Cleanup(func() {
		_ = p.command.Process.Kill()
		if t.Failed() {
			t.Logf("process %d said:\n%s", p.command.Process.Pid, p.logs)
		}
	})
	p.address = testwait.Until(t, "the program to say where its health is", func() (string, bool) {
		found := regexp.MustCompile(`"health_listen":"[^"]*:(\d+)"`).FindStringSubmatch(p.logs.String())
		if found == nil {
			return p.logs.String(), false
		}
		return "http://127.0.0.1:" + found[1], true
	})
	return p
}

func (p *replica) awaitReady(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the program to be ready", func() (string, bool) {
		response, err := http.Get(p.address + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return string(body), response.StatusCode == http.StatusOK
	})
}

func (c *copying) owners(t *testing.T) map[string][]int {
	t.Helper()
	keys, held := c.readState(t), map[string][]int{}
	for slice := range native.FanoutSlices {
		owner, err := keys.ReadOwner(testwait.Context(t), slice)
		if err == nil && owner.Process != "" {
			held[owner.Process] = append(held[owner.Process], slice)
		}
	}
	return held
}

// pair starts two replicas that share the slices, with mail on its way to sessions of each slice. It returns
// them and the slices of the first.
func (c *copying) pair(t *testing.T) (first, second *replica, slicesOfFirst []int) {
	t.Helper()
	first = c.start(t)
	first.awaitReady(t)
	var own string
	testwait.Until(t, "the first replica to hold each slice", func() (map[string][]int, bool) {
		held := c.owners(t)
		for process, of := range held {
			own = process
			return held, len(of) == native.FanoutSlices
		}
		return held, false
	})
	loss, _, err := c.readState(t).ReadLoss(testwait.Context(t), native.FanoutLossStoreLog)
	if err != nil {
		t.Fatalf("the log's loss value, which a slice draws before its first copy: %v", err)
	}
	c.logID = look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String()
	for session := range c.sessions {
		c.list(t, session)
	}
	c.keepSending(t)
	second = c.start(t)
	second.awaitReady(t)
	held := testwait.Until(t, "the replicas to share the slices", func() (map[string][]int, bool) {
		held := c.owners(t)
		return held, len(held) == 2 && len(held[own]) == native.FanoutSlices/2
	})
	if c.awaitMail(t, time.Now(), 20*time.Second); t.Failed() {
		t.FailNow()
	}
	return first, second, held[own]
}

func (c *copying) keepSending(t *testing.T) {
	t.Helper()
	over, ended := make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(over); <-ended })
	t.Cleanup(stop)
	c.stopSending = stop
	go func() {
		defer close(ended)
		for n := 0; ; n++ {
			for session := range c.sessions {
				select {
				case <-over:
					return
				default:
				}
				if err := c.mail(session, fmt.Sprintf("%s-%d", session, n)); err != nil {
					t.Errorf("mail for %s: %v", session, err)
					return
				}
			}
			testwait.Pause(100 * time.Millisecond)
		}
	}()
}

func (c *copying) mail(session, text string) error {
	subject := contracts.AgentTopicPrefix + session
	body, err := json.Marshal(listenerwire.Envelope{EventID: text, Source: "agent", SourceEventID: text, Topic: subject, DedupeKey: text, IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: text})
	if err != nil {
		return err
	}
	sent := time.Now()
	ack, err := c.js.Publish(subject, body)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent[session] = append(c.sent[session], letter{logSeq: ack.Sequence, sent: sent})
	return nil
}

func (c *copying) readMailboxes(t *testing.T) {
	t.Helper()
	for last := c.copies(t); c.next <= last; c.next++ {
		raw, err := c.js.GetMsg(native.MailboxStream, c.next)
		if err != nil {
			t.Fatal(err)
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			t.Fatal(err)
		}
		session, _, _ := strings.Cut(strings.TrimPrefix(raw.Subject, native.SessionMailboxPrefix), ".")
		c.stood[session] = append(c.stood[session], delivery{kind: header.Kind, logSeq: header.LogSeq, stored: raw.Time})
	}
}

// awaitMail waits until each session has mail that was sent after since, and returns how long after since the
// last of them got its first such message.
func (c *copying) awaitMail(t *testing.T, since time.Time, limit time.Duration) time.Duration {
	t.Helper()
	latest := testwait.Until(t, fmt.Sprintf("mail sent after %s to stand in each mailbox", since.Format(time.StampMilli)), func() (map[string]time.Duration, bool) {
		c.readMailboxes(t)
		took := map[string]time.Duration{}
		c.mu.Lock()
		defer c.mu.Unlock()
		for session := range c.sessions {
			first := slices.IndexFunc(c.sent[session], func(l letter) bool { return l.sent.After(since) })
			if first < 0 {
				continue
			}
			for _, d := range c.stood[session] {
				if d.logSeq >= c.sent[session][first].logSeq {
					took[session] = d.stored.Sub(since)
					break
				}
			}
		}
		return took, len(took) == len(c.sessions) || time.Since(since) > limit+5*time.Second
	})
	var longest time.Duration
	for session, slice := range c.sessions {
		if took, stands := latest[session]; !stands || took > limit {
			t.Errorf("slice %d goes on for %s after %s (0 is never), want at most %s", slice, session, took, limit)
		}
		longest = max(longest, latest[session])
	}
	return longest
}

// requireEachOnce stops the mail and requires every message in its mailbox, once and in the log's order.
func (c *copying) requireEachOnce(t *testing.T) {
	t.Helper()
	c.stopSending()
	total := 0
	for session, sent := range c.sent {
		want := make([]string, len(sent))
		for i, l := range sent {
			want[i] = fmt.Sprintf("%s %d", native.SessionMailCopyKindMessage, l.logSeq)
		}
		got := testwait.Until(t, "the mailbox of "+session+" to hold all its mail", func() ([]string, bool) {
			c.readMailboxes(t)
			got := make([]string, len(c.stood[session]))
			for i, d := range c.stood[session] {
				got[i] = fmt.Sprintf("%s %d", d.kind, d.logSeq)
			}
			return got, len(got) >= len(want) || !slices.Equal(got, want[:len(got)])
		})
		if !slices.Equal(got, want) {
			t.Errorf("the mailbox of %s holds %v, want %v", session, got, want)
		}
		total += len(want)
	}
	t.Logf("%d messages for %d sessions stand in their mailboxes once", total, len(c.sent))
}

func TestTheOtherReplicaGoesOnWithinFifteenSecondsOfAKill(t *testing.T) {
	t.Parallel()
	c := newCopying(t)
	first, second, held := c.pair(t)
	killed := time.Now()
	if err := first.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	t.Logf("each slice goes on %s after the kill of the owner of %v at the latest", c.awaitMail(t, killed, killLimit), held)
	c.requireEachOnce(t)
	second.awaitReady(t)
}

func TestAReplicaThatIsStoppedHandsItsSlicesOverWithinTwentyFiveSeconds(t *testing.T) {
	t.Parallel()
	c := newCopying(t)
	first, _, held := c.pair(t)
	told := time.Now()
	if err := first.command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the replica to end", first.ended); err != nil {
		t.Errorf("the replica ended with %v, want every slice given back", err)
	}
	ended := time.Since(told)
	if ended > stopLimit {
		t.Errorf("the replica ended %s after the signal, want at most %s", ended, stopLimit)
	}
	t.Logf("the owner of %v ended %s after the signal, and each slice goes on %s after it at the latest", held, ended, c.awaitMail(t, told, stopLimit))
	c.requireEachOnce(t)
}
