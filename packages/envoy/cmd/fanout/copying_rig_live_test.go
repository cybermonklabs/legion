//go:build natslive && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	sessionsOfSlice = 2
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

// copying is a rig with the stores as provisioning makes them, on one or two sets of servers. Each set has
// three, since the session records count only with three copies.
type copying struct {
	*rig
	logJS    nats.JetStreamContext
	mailJS   nats.JetStreamContext
	records  *stores.Store
	token    string
	sessions map[string]int
	logID    string

	mu          sync.Mutex
	sent        map[string][]letter
	stopSending func()

	next  uint64
	stood map[string][]delivery
}

func newCopying(t *testing.T, sets int) *copying {
	t.Helper()
	ctx := testwait.Context(t)
	first := testnats.StartCluster(t, 3)
	at := &fanouttest.Rig{URLs: first.URLs()}
	servers, mailboxes := &fanouttest.Sets{Log: at, Mailboxes: at}, first
	if sets == 2 {
		mailboxes = testnats.StartCluster(t, 3)
		servers.Mailboxes = &fanouttest.Rig{URLs: mailboxes.URLs()}
	}
	if err := servers.MakeStores(ctx, 64<<20); err != nil {
		t.Fatal(err)
	}
	mailboxes.AwaitBucket(t, native.FanoutBucket)
	c := &copying{
		rig: &rig{log: newSideOn(t, first.URLs()[0])}, token: tokenUntil(t, time.Now().Add(time.Hour)),
		sessions: map[string]int{}, sent: map[string][]letter{}, stopSending: func() {}, next: 1, stood: map[string][]delivery{},
	}
	c.mailboxes = c.log
	if sets == 2 {
		c.mailboxes = newSideOn(t, mailboxes.URLs()[0])
	}
	streams := func(of *side) nats.JetStreamContext {
		js, err := of.conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		return js
	}
	c.logJS, c.mailJS = streams(c.log), streams(c.mailboxes)
	recordsConn := testnats.Connect(t, mailboxes.URLs()[0], nats.ReconnectBufSize(-1))
	t.Cleanup(recordsConn.Close)
	var err error
	if c.records, err = stores.New(recordsConn, stores.NewPlaces(), stores.List, new(bus.LeaderAsks)); err != nil {
		t.Fatal(err)
	}
	c.log.createPrivateProjects(t)
	testnats.CreateKeyValueOn(t, c.mailboxes.conn, &nats.KeyValueConfig{Bucket: topology.FanoutLivenessBucket, TTL: 7 * time.Second, Storage: nats.MemoryStorage, Replicas: 3})
	for _, reader := range topology.FanoutReaders() {
		js := c.mailJS
		if reader.Stream == bus.Stream {
			js = c.logJS
		}
		if _, err := js.AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(ctx)); err != nil {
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

func (c *copying) createRecords(t *testing.T) {
	t.Helper()
	records := topology.SessionRecords().Config()
	records.Metadata = map[string]string{bus.StreamIDMetadataKey: id.New()}
	testnats.CreateStreamOn(t, c.mailboxes.conn, records)
}

// awaitPlaces waits for the first place of each slice, since a slice that finds lists in the log and no place
// has lost it. It reads the log's loss value, which the first slice has drawn by then.
func (c *copying) awaitPlaces(t *testing.T) {
	t.Helper()
	keys := c.readState(t)
	for slice := range native.FanoutSlices {
		testwait.Until(t, fmt.Sprintf("the first place of slice %d", slice), func() (error, bool) {
			_, _, err := keys.ReadPlace(testwait.Context(t), slice)
			return err, err == nil
		})
	}
	loss, _, err := keys.ReadLoss(testwait.Context(t), native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	c.logID = look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String()
}

// list gives session its list as the read service does: into the log, and then into the session's record.
func (c *copying) list(t *testing.T, session string) {
	t.Helper()
	ctx := testwait.Context(t)
	at, _, err := c.records.ReadListCopy(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := json.Marshal(native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com", Member: native.TokenMemberFull})
	if err != nil {
		t.Fatal(err)
	}
	change := uint64(1)
	entry := listentry.Entry{Write: id.New(), Count: 1, List: listentry.List{
		ContextID: rights, Scope: scope, Topics: []string{}, ListID: "list-" + session, TakenOff: map[string][]string{}, SignIn: true, CameBy: &change,
	}}
	header, body, err := listentry.Encode(entry)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := c.logJS.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := c.logJS.GetMsg(bus.Stream, ack.Sequence, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	written, err := c.records.WriteListCopy(ctx, 5*time.Second, at, stores.ListCopy{
		RecordsID: at.StoreID, LogID: c.logID,
		Newest: &stores.FinishedList{Seq: ack.Sequence, FirstSeq: ack.Sequence, Write: entry.Write, FirstWrite: entry.Write, Count: 1, LoggedAt: stored.Time.UnixMilli(), List: body},
	}, false)
	if err != nil || written.WriteError != nil {
		t.Fatalf("the record of the list of %s: %v %v", session, err, written.WriteError)
	}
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
			testwait.Pause(250 * time.Millisecond)
		}
	}()
}

func (c *copying) mail(session, text string) error {
	return c.publish(session, contracts.AgentTopicPrefix+session, "agent", text)
}

func (c *copying) publish(session, subject, source, text string) error {
	body, err := json.Marshal(listenerwire.Envelope{EventID: text, Source: source, SourceEventID: text, Topic: subject, DedupeKey: text, IssuedAt: time.Now().UnixMilli(), PayloadSummary: text, TraceID: text})
	if err != nil {
		return err
	}
	sent := time.Now()
	ack, err := c.logJS.Publish(subject, body)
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
		raw, err := c.mailJS.GetMsg(native.MailboxStream, c.next)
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
