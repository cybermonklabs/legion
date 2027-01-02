//go:build natslive && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/service"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func (c *copying) put(t *testing.T, bucket string, values map[string][]byte) {
	t.Helper()
	kv := testnats.CreateKeyValueOn(t, c.log.conn, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, Replicas: 3})
	for key, value := range values {
		if _, err := kv.Put(key, value); err != nil {
			t.Fatal(err)
		}
	}
}

// handled writes the record of a session that has received all its mail.
func (c *copying) handled(t *testing.T, session string) {
	t.Helper()
	ctx := testwait.Context(t)
	newest, err := c.mailJS.GetLastMsg(native.MailboxStream, native.SessionMailboxPrefix+session+".>", nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	loss, _, err := c.readState(t).ReadLoss(ctx, native.FanoutLossStoreMailboxes)
	if err != nil {
		t.Fatal(err)
	}
	at, _, err := c.records.ReadSession(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	record := stores.Session{
		MailboxID: look.Identity{Stream: loss.StreamID, Loss: loss.Value}.String(), LogID: c.logID, RecordsID: at.StoreID, FanoutID: "fanout",
		Place: stores.CopyPosition{Seq: newest.Sequence, LogSeq: 1},
	}
	if written, err := c.records.WriteSession(ctx, 5*time.Second, at, record, false); err != nil || written.WriteError != nil {
		t.Fatalf("the record of %s: %v %v", session, err, written.WriteError)
	}
}

func (c *copying) woken(t *testing.T) map[string][]string {
	t.Helper()
	info, err := c.logJS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	woken := map[string][]string{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		raw, err := c.logJS.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(raw.Subject, ".wake") {
			continue
		}
		var envelope contracts.Envelope
		var report struct{ Session string }
		if err := errors.Join(json.Unmarshal(raw.Data, &envelope), json.Unmarshal([]byte(envelope.Payload), &report)); err != nil {
			t.Fatal(err)
		}
		woken[raw.Subject] = append(woken[raw.Subject], report.Session)
	}
	return woken
}

func (c *copying) passed(t *testing.T, slice int, session string) {
	t.Helper()
	keys, last := c.readState(t), c.sent[session][len(c.sent[session])-1].logSeq
	await(t, c, fmt.Sprintf("the place of slice %d to pass message %d", slice, last), func() (native.FanoutPlace, bool) {
		place, _ := c.place(t, keys, slice)
		return place, place.LogSeq >= last
	})
}

func TestASessionThatRunsNowhereIsWokenForItsUnreadMail(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 2)
	c.createRecords(t)
	const slice = 5
	var names []string
	for i := 0; len(names) < 4; i++ {
		if name := fmt.Sprintf("ses_wake%d", i); topology.FanoutSliceOf(name) == slice {
			names = append(names, name)
		}
	}
	absent, secret, live, done := names[0], names[1], names[2], names[3]
	began := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: began.Add(-3 * time.Hour), Previous: began.Add(-30 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	c.put(t, native.PresenceBucket, map[string][]byte{native.ReadServiceKey: record})
	if _, err := presence.Write(testwait.Context(t), c.log.conn, live, native.Presence{SessionID: live, ClientInstanceID: "4f1c2b7e-8a7f-4b63-9f0b-0d2f5c1f7a10"}); err != nil {
		t.Fatal(err)
	}
	agents := map[string][]byte{}
	for session, project := range map[string]string{absent: "open", secret: "secret", live: "open", done: "open"} {
		if agents["session."+session], err = json.Marshal(listenerwire.LegionAgentEntry{SessionID: session, LegionProject: project}); err != nil {
			t.Fatal(err)
		}
	}
	c.put(t, bus.LegionAgentBucket, agents)

	wakes, logs, values := clocktest.New(began), &logtest.Buffer{}, c.values(c.token)
	fanout := service.New(values, slog.New(slog.NewTextHandler(logs, nil)), clock.Real(), service.CopyingWithWakesBy(values, wakes))
	fanout.Hook(service.Hooks{Rule: hubRule})
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- fanout.Run(ctx)
		close(ended)
	}()
	t.Cleanup(func() {
		stop()
		for range ended {
		}
		if t.Failed() {
			t.Logf("the program said:\n%s", logs)
		}
	})
	c.awaitPlaces(t)
	for _, session := range names {
		c.list(t, session)
		if err := c.mail(session, "to "+session); err != nil {
			t.Fatal(err)
		}
	}
	c.requireEachOnce(t)
	c.passed(t, slice, done)
	c.handled(t, done)

	wakes.AwaitArmedAt(t, "the first look", began.Add(time.Minute))
	wakes.Advance(time.Minute)
	want := map[string][]string{bus.LegionWakeTopic: {absent}, "notifications.legion.open.wake": {absent}, "private.SECRET.notifications.legion.wake": {secret}}
	await(t, c, fmt.Sprintf("the wakes %v a minute after the copies", want), func() (map[string][]string, bool) {
		woken := c.woken(t)
		return woken, maps.EqualFunc(woken, want, slices.Equal)
	})

	instruction, err := native.AgentInputSubject("acme", live, native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.publish(live, instruction, "legion-daemon", "before any border", ""); err != nil {
		t.Fatal(err)
	}
	c.passed(t, slice, live)
	stop()
	if err := testwait.Receive(t, "the program to end", ended); err != nil {
		t.Fatal(err)
	}
	if woken := c.woken(t); !maps.EqualFunc(woken, want, slices.Equal) {
		t.Errorf("until the stop %v are woken, want %v: %s runs, and %s has handled its mail", woken, want, live, done)
	}
	answer := httptest.NewRecorder()
	fanout.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for series, want := range map[string]float64{
		fmt.Sprintf(`envoy_fanout_partition_faults_total{partition="%d",fault="no_border"}`, slice): 1,
		fmt.Sprintf(`envoy_fanout_partition_copies_stored_total{partition="%d"}`, slice):            4,
	} {
		if got := servedValue(answer.Body.String(), series); got != want {
			t.Errorf("after the stop %s is %v, want %v", series, got, want)
		}
	}
}
