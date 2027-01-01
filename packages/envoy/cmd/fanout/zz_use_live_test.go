//go:build natslive && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func (c *copying) follow(t *testing.T, session string, topics ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	at, _, err := c.records.ReadListCopy(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	scope, _ := json.Marshal(native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com", Member: native.TokenMemberFull})
	change := uint64(1)
	entry := listentry.Entry{Write: id.New(), Count: 1, List: listentry.List{
		ContextID: rights, Scope: scope, Topics: topics, ListID: "list-" + session, TakenOff: map[string][]string{}, SignIn: true, CameBy: &change,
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
		t.Fatalf("record: %v %v", err, written.WriteError)
	}
}

func (c *copying) event(t *testing.T, project string) uint64 {
	t.Helper()
	subject, event := fmt.Sprintf("notifications.dispatch.issue.%s.%s-1.issue.updated", project, project), id.New()
	body, err := json.Marshal(listenerwire.Envelope{EventID: event, Source: "dispatch", SourceEventID: event, Topic: subject, DedupeKey: event, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: "something changed", TraceID: event, Payload: fmt.Sprintf(`{"project":%q,"type":"issue.updated","issue_key":"%s-1","actor":{"kind":"user","id":"alice"},"payload":{}}`, project, project)})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := c.logJS.Publish(subject, body)
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (c *copying) holds(t *testing.T, session string, what string, want ...uint64) {
	t.Helper()
	await(t, c, what, func() (string, bool) {
		c.readMailboxes(t)
		var got []uint64
		for _, d := range c.stood[session] {
			got = append(got, d.logSeq)
		}
		return fmt.Sprint(got), fmt.Sprint(got) == fmt.Sprint(want)
	})
	t.Logf("%s: the mailbox holds %v", what, want)
}

func (c *copying) privateKey(t *testing.T, key string, value []byte) {
	t.Helper()
	subject := "$KV." + topology.PrivateProjectsBucket + "." + key
	var last uint64
	if raw, err := c.logJS.GetLastMsg("KV_"+topology.PrivateProjectsBucket, subject); err == nil {
		last = raw.Sequence
	}
	if value == nil {
		if err := c.logJS.PurgeStream("KV_"+topology.PrivateProjectsBucket, &nats.StreamPurgeRequest{Subject: subject}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := kvpublish.Update(testnats.Context(t), c.log.conn, subject, value, last); err != nil {
		t.Fatal(err)
	}
}

func TestUseAProjectTurnsPrivateBetweenTwoLogins(t *testing.T) {
	c := newCopying(t, 1)
	c.createRecords(t)
	p := c.start(t)
	p.awaitReady(t)
	c.awaitPlaces(t)
	const session = "ses_0"
	c.follow(t, session, "notifications.dispatch.issue.>")
	first := c.event(t, "ACME")
	c.holds(t, session, "before the change", first)

	c.log.holdAnswers(native.MailboxStream)
	open := c.event(t, "BETA")
	testwait.Until(t, "the copy whose answer is held", func() (int, bool) { n := c.log.answersHeld(); return n, n > 0 })
	waits := c.event(t, "BETA")
	testwait.Pause(time.Second)
	c.privateKey(t, "BETA", []byte(start.Format(time.RFC3339)))
	c.log.with(func() { c.log.held, c.log.acks = "", nil })
	c.log.end("")
	after := c.event(t, "ACME")
	c.holds(t, session, fmt.Sprintf("after the login (%d waited while its project turned private)", waits), first, open, after)

	c.log.holdAnswers(native.MailboxStream)
	open = c.event(t, "ACME")
	testwait.Until(t, "the copy whose answer is held", func() (int, bool) { n := c.log.answersHeld(); return n, n > 0 })
	gamma := c.event(t, "GAMMA")
	testwait.Pause(time.Second)
	c.privateKey(t, bus.PrivateProjectsSyncedKey, nil)
	c.log.with(func() { c.log.held, c.log.acks = "", nil })
	c.log.end("")
	p.awaitReady(t)
	testwait.Pause(3 * time.Second)
	c.holds(t, session, fmt.Sprintf("after a login whose private list is not whole (%d waits)", gamma), first, waits-1, after, open)
	c.privateKey(t, bus.PrivateProjectsSyncedKey, []byte(start.Format(time.RFC3339)))
	c.holds(t, session, "once the list is whole again", first, waits-1, after, open, gamma)
}
