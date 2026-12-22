package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// TestAnEdgeRelaysReceiptIsStoredForAProjectItServesAlone: an edge listener runs session relays,
// and its relay publishes the receipt of a frame its session answered done (settleOwedReceipt) on
// its own NATS user, natsgrant.Edge, as main dials it (its own inbox prefix and stream message
// reads). Its grant publishes the report subject of each project it serves (bus.LegionReportSubject),
// so the receipt of a Legion daemon's role message to a role of that project is stored. The
// control is the same receipt as the daemon of a project the edge does not serve would be told it,
// on that project's report subject, which NATS refuses (bus.ErrPublishDenied); and a shared
// listener's user stores both. Each publish is the one settleOwedReceipt makes
// (client.PublishStoredAs within relayReceiptPublishBound), on a server that holds each user to
// its grant exactly (testnats.StartGranted).
func TestAnEdgeRelaysReceiptIsStoredForAProjectItServesAlone(t *testing.T) {
	t.Parallel()
	edgeSeed, edgePublic := testnkeys.User(t)
	sharedSeed, sharedPublic := testnkeys.User(t)
	edgeGrant, err := natsgrant.Edge("edge-receipt", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	asGrant := func(p natsgrant.Permissions) testnats.Grant {
		return testnats.Grant{
			Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
		}
	}
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: edgePublic, Grant: asGrant(edgeGrant)},
		testnats.GrantedUser{Public: sharedPublic, Grant: asGrant(natsgrant.Listener("shared-receipt"))},
	)
	bustest.ProvisionURL(t, server.AdminURL, 1)
	owner, err := bus.ConnectOwningStream([]string{server.AdminURL}, bus.WithName("edge-receipt-owner"), bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatalf("create the stream as the admin: %v", err)
	}
	t.Cleanup(owner.Close)
	connect := func(name, seed string, options ...bus.ConnectOption) *bus.Client {
		client, err := bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(testnats.SeedOnly(seed))}, options...)...)
		if err != nil {
			t.Fatalf("connect as %s: %v", name, err)
		}
		t.Cleanup(client.Close)
		return client
	}
	edge := connect("edge-receipt", edgeSeed, bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix("edge-receipt")), bus.WithStreamMessageReads())
	shared := connect("shared-receipt", sharedSeed)
	receiptOf := func(project string) (contracts.Envelope, string) {
		t.Helper()
		role := project + ".legion-" + project + "-architect"
		item := contracts.Envelope{
			EventID: "deadbeefdeadbeefdeadbeefdeadbeef", Source: "legion", SourceSession: "legion-daemon:" + project,
			Topic: contracts.RoleTopicPrefix + role, DedupeKey: "legion-outbox:7",
			IssuedAt: time.Now().UnixMilli(), PayloadSummary: "owner-step", Payload: "owner-step", TraceID: "t",
		}
		owed := bus.KeptReceipt{ID: receiptKeyPrefix + role + ".fwd1", Key: "legion-outbox:7", Role: role}
		receipt, msgID, daemon := keptRoleReceipt(owed, item, "ses_edge_receipt", time.Now(), time.Now())
		if !daemon || receipt.Topic != bus.LegionReportSubject(project) {
			t.Fatalf("the receipt of %s's daemon goes to %q (%t), want its report subject", project, receipt.Topic, daemon)
		}
		return receipt, msgID
	}
	publish := func(client *bus.Client, receipt contracts.Envelope, id string) error {
		ctx, cancel := context.WithTimeout(context.Background(), relayReceiptPublishBound)
		defer cancel()
		return client.PublishStoredAs(ctx, receipt.Topic, receipt, id)
	}
	served, servedID := receiptOf("PRIV")
	other, otherID := receiptOf("INFRA")
	if err := publish(edge, served, servedID); err != nil {
		t.Fatalf("the edge's receipt on %s, a project it serves: %v; want it stored", served.Topic, err)
	}
	if err := publish(edge, other, otherID); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the edge's receipt on %s, a project it does not serve: %v; want NATS to refuse it", other.Topic, err)
	}
	for _, receipt := range []struct {
		envelope contracts.Envelope
		id       string
	}{{served, servedID + ".shared"}, {other, otherID + ".shared"}} {
		if err := publish(shared, receipt.envelope, receipt.id); err != nil {
			t.Fatalf("the shared listener's receipt on %s: %v; want it stored", receipt.envelope.Topic, err)
		}
	}
}
