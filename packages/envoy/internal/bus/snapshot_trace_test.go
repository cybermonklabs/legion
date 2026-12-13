package bus

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func snapshotBucket(t *testing.T, uri string, bucket string) KeyValue {
	t.Helper()
	client := serverClient(t, uri, WithClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := EnsureKeyValue(testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatal(err)
	}
	return kv
}

func TestSnapshotBudgetEndsProofNotAcknowledgedSubscription(t *testing.T) {
	t.Parallel()
	kv := snapshotBucket(t, testnats.URL(t), "snapshot_budget")
	if _, err := kv.Put("a", []byte("a")); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	budget, cancelBudget := clock.WithShownTimeout(fake, testwait.Context(t), RequestTimeout)
	defer cancelBudget()
	life, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ctx, trace := TraceSnapshot(life, budget)
	watcher, err := kv.WatchKeys(ctx, jetstream.AllKeys)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Stop()
	if _, placed := trace.Placement(); !placed {
		t.Fatal("the real C0 acknowledgement was not recorded")
	}
	// B1 is held until the one shared budget expires, after C0's successful acknowledgement.
	fake.Advance(RequestTimeout)
	if budget.Err() == nil {
		t.Fatal("the proof budget did not expire on its owning clock")
	}
	if _, err := kv.ReadStreamState(budget); err == nil {
		t.Fatal("expired B1 produced metadata")
	}
	if !trace.Alive() {
		t.Fatal("optional proof timeout ended subscription lifetime")
	}
	if _, err := kv.Put("later", []byte("live")); err != nil {
		t.Fatal(err)
	}
	for {
		entry := testwait.Receive(t, "a put delivered after certification expiry", watcher.Updates())
		if entry != nil && entry.Key() == "later" {
			if string(entry.Value()) != "live" {
				t.Fatal("wrong value")
			}
			break
		}
	}
}

func TestSnapshotOverlapNeverReplacesC0OrClearsTaint(t *testing.T) {
	t.Parallel()
	ctx, tok := TraceSnapshot(context.Background(), context.Background())
	_ = ctx
	subject := "$JS.API.CONSUMER.CREATE.KV_test"
	request := func(deliver string) []byte {
		payload, _ := json.Marshal(map[string]any{"config": map[string]any{"deliver_subject": deliver}})
		return payload
	}
	reply := func(name, deliver string) []byte {
		payload, _ := json.Marshal(map[string]any{"name": name, "config": map[string]any{"deliver_subject": deliver}, "cluster": map[string]any{"leader": "leader"}})
		return payload
	}
	tok.sentRequest(time.Now, subject, request("C0"))
	tok.received(subject, reply("C0", "C0"), nil)
	tok.sentRequest(time.Now, subject, request("C1"))
	tok.sentRequest(time.Now, subject, request("C2"))
	tok.received(subject, reply("C2", "C2"), nil)
	tok.received(subject, reply("C1", "C1"), nil)
	placement, eligible := tok.Placement()
	if eligible || placement.Name != "C0" || placement.Deliver != "C0" {
		t.Fatalf("overlapping replies replaced C0: %+v eligible %v", placement, eligible)
	}
	if tok.Hold() {
		tok.Settle(false)
		t.Fatal("later leader placement removed permanent taint")
	}
	tok.Settle(true)
}

func TestSnapshotAuthorityModesAndExactBracketRange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	state := StreamState{Created: at, LastSeq: 10, FirstSeq: 1, Msgs: 10, Replicas: 3, ClusterName: "cluster", RaftGroup: "group", Leader: "A", LeaderSince: at}
	base := Bracket{Setup: state, Before: state, BeforeSent: at.Add(time.Second), After: state, Placement: ConsumerPlacement{Name: "C0", Deliver: "inbox", Peer: "A"}, Placed: true, ConnectedCluster: "cluster"}
	for _, row := range []struct {
		name   string
		change func(*Bracket)
		valid  bool
		// retry is whether a refused bracket leaves a new create that can still certify.
		retry bool
	}{
		{"stable_R3", func(*Bracket) {}, true, false},
		{"higher_B0_and_B1", func(b *Bracket) { b.Before.LastSeq = 12; b.After.LastSeq = 14 }, true, false},
		{"lower_B1", func(b *Bracket) { b.After.LastSeq = 9 }, false, false},
		{"changed_identity", func(b *Bracket) { b.After.RaftGroup = "other" }, false, false},
		{"follower_placement", func(b *Bracket) { b.Placement.Peer = "B" }, false, true},
		{"leaderless", func(b *Bracket) { b.After.Leader = "" }, false, true},
		{"R3_without_tenure", func(b *Bracket) { b.Before.LeaderSince = time.Time{}; b.After.LeaderSince = time.Time{} }, false, true},
		{"same_name_restart", func(b *Bracket) { b.After.LeaderSince = at.Add(time.Second) }, false, true},
		{"migration", func(b *Bracket) { b.After.Migrating = true }, false, false},
		{"clustered_R1_without_tenure", func(b *Bracket) {
			b.Before.Replicas = 1
			b.After.Replicas = 1
			b.Setup.RaftGroup = ""
			b.Before.RaftGroup = ""
			b.After.RaftGroup = ""
			b.Before.LeaderSince = time.Time{}
			b.After.LeaderSince = time.Time{}
		}, true, false},
		{"standalone", func(b *Bracket) {
			b.ConnectedCluster = ""
			b.Setup.RaftGroup = ""
			b.Before = StreamState{Created: at, LastSeq: 10, Replicas: 1}
			b.After = b.Before
			b.Placement.Peer = ""
		}, true, false},
		{"cluster_connection_not_standalone", func(b *Bracket) {
			b.Setup.RaftGroup = ""
			b.Before = StreamState{Created: at, LastSeq: 10, Replicas: 1}
			b.After = b.Before
			b.Placement.Peer = ""
		}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := base
			row.change(&b)
			certificate, refusal := b.Certify()
			if certificate.Valid() != row.valid || (refusal == Refusal{}) != row.valid || refusal.Retry != row.retry {
				t.Fatalf("certificate %+v refusal %+v, want valid %v and retry %v", certificate, refusal, row.valid, row.retry)
			}
			if row.valid && (certificate.LastSeq != b.Before.LastSeq || !certificate.Sent.Equal(b.BeforeSent)) {
				t.Fatalf("certificate postdates B0: %+v", certificate)
			}
		})
	}
}

func TestSettledClusteredR1SnapshotCertifiesWithoutRaftTenure(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	var options []ConnectOption
	if end, bounded := testwait.GiveUpAt(t); bounded {
		options = append(options, WithBucketReadTimeout(time.Until(end)))
	}
	client := serverClient(t, cluster.URL(), options...)
	conn := client.Connection()
	raw := cluster.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: "snapshot_R1", Replicas: 1})
	kv, err := OpenKeyValue(testwait.Context(t), conn, mustSnapshotJS(t, conn), raw.Bucket())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put("a", []byte("a")); err != nil {
		t.Fatal(err)
	}
	setup, err := kv.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if setup.ClusterName == "" || setup.Leader == "" || setup.Replicas != 1 || !setup.LeaderSince.IsZero() || setup.RaftGroup != "" {
		t.Fatalf("not the required settled R1 fixture: %+v", setup)
	}
	budget, end := kv.CertificationBudget(testwait.Context(t))
	defer end()
	life, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ctx, trace := TraceSnapshot(life, budget)
	watcher, err := kv.WatchKeys(ctx, jetstream.AllKeys)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Stop()
	after, err := kv.ReadStreamState(budget)
	if err != nil {
		t.Fatal(err)
	}
	before, sent, observed := trace.Before()
	placement, placed := trace.Placement()
	cert, refusal := (Bracket{Setup: setup, Before: before, BeforeSent: sent, After: after, Placement: placement, Placed: placed, ConnectedCluster: kv.ConnectedCluster()}).Certify()
	if !observed || refusal != (Refusal{}) || !cert.Covers(setup) {
		t.Fatalf("settled R1 failed: %+v %+v %+v %+v certificate %+v refusal %q", setup, before, after, placement, cert, refusal.Reason)
	}
	for {
		if e := testwait.Receive(t, "R1 snapshot completion", watcher.Updates()); e == nil {
			break
		}
	}
	if !trace.Hold() {
		trace.Settle(false)
		t.Fatal("real R1 token lost eligibility")
	}
	trace.Settle(true)
}
func mustSnapshotJS(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}
