package bus

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role lane subscribes the private form of every role lane (private.*.notifications.role.>,
// D13) beside the public one, in the same queue group, so a role message a private project's
// writer sends over core NATS reaches the lane's handler. A hub whose static grant names no
// private subject refuses that second subscription: the lane logs the refusal once, its public
// lane serves as before (CoreSubOK) and delivers, and the refused subscription is asked again as
// a refused public lane is (ResendRefusedCore), so a reload that grants it makes it deliver. The
// lane presents no credential, as on an open test server, and the server admits it as the user
// the grant holds (no_auth_user): a lane that connects by a seed asks for no private role lane
// (TestARoleLaneThatConnectsBySeedAsksForNoPrivateRoleLane).
func TestTheRoleLaneSubscribesThePrivateRoleLanesBesideThePublicOnes(t *testing.T) {
	t.Parallel()
	_, public := testnats.User(t)
	anonymous := fmt.Sprintf("no_auth_user: %q\n", public)
	refusedGrant := testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+RoleLaneQueue) + anonymous
	server, uri := testnats.StartConfig(t, refusedGrant, []string{"-js"}, true)
	noCredential := WithEnvironment(testnats.SeedOnly(""))
	logs := captureLogs()
	received := make(chan string, 4)
	lane, queue, err := ConnectRoleLane([]string{uri}, "example machine", func(msg *nats.Msg) { received <- msg.Subject }, WithLogger(logs.logger), noCredential)
	if err != nil {
		t.Fatalf("connect the role lane under a grant with no private subject: %v", err)
	}
	t.Cleanup(lane.Close)
	if lane.ConnectsBySeed() {
		t.Fatal("a role lane that presents no credential reads as connecting by a seed")
	}
	if queue != RoleLaneQueue {
		t.Fatalf("the role lane subscribed in %q, want %q", queue, RoleLaneQueue)
	}
	if !lane.CoreSubOK() {
		t.Fatal("CoreSubOK is false while only the private role lanes are refused: the public lane serves")
	}
	if records := logs.recordsWithMsg(t, privateRoleLaneRefusedLine); len(records) != 1 || records[0]["subject"] != privateRoleLane || records[0]["queue"] != RoleLaneQueue {
		t.Fatalf("the refusal of the private role lanes was logged as %v, want once, naming %s in %s", records, privateRoleLane, RoleLaneQueue)
	}

	publisher, err := Dial("role-publisher", []string{uri}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	publish := func(topic string) {
		t.Helper()
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish %s: %v", topic, err)
		}
		if err := publisher.Flush(); err != nil {
			t.Fatalf("flush %s: %v", topic, err)
		}
	}
	publicTopic := contracts.RoleTopicPrefix + "reviewer"
	publish(publicTopic)
	if got := testwait.Receive(t, "the public role lane to receive a role message", received); got != publicTopic {
		t.Fatalf("the role lane received %s, want %s", got, publicTopic)
	}

	grantedConfig := testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+RoleLaneQueue, privateRoleLane+" "+RoleLaneQueue) + anonymous
	if err := server.Reload(t, grantedConfig); err != nil {
		t.Fatalf("reload with the private role lanes granted: %v", err)
	}
	if err := lane.ResendRefusedCore(); err != nil {
		t.Fatalf("send the refused private role lanes again: %v", err)
	}
	privateTopic := contracts.PrivateSubject("PRIV", contracts.RoleTopicPrefix+"legion-priv-reviewer")
	publish(privateTopic)
	if got := testwait.Receive(t, "the private role lane to receive a role message once its grant is given", received); got != privateTopic {
		t.Fatalf("the role lane received %s, want %s", got, privateTopic)
	}
	if records := logs.recordsWithMsg(t, privateRoleLaneRefusedLine); len(records) != 1 {
		t.Fatalf("the refusal of the private role lanes was logged %d times, want once", len(records))
	}
	if !lane.CoreSubOK() {
		t.Fatal("CoreSubOK is false once both role lanes serve")
	}
}

// A role lane that connects by an nkey seed, a user the hub's own configuration lists, subscribes
// no private role lane and never asks for one (ConnectsBySeed): a hub that stores a client's seed
// holds no private project (dispatch://INFRA-3862/spec#b-r-envoy-isolation), so it could only
// refuse the subscription. On the grant of TestTheRoleLaneSubscribesThePrivateRoleLanesBesideThePublicOnes,
// which names no private subject, the server's trace holds the public lane's subscribe and no
// private one, and the lane logs nothing of the private lanes. After a reload that grants them,
// ResendRefusedCore still sends none, and a role message on a private lane, published before one
// on a public lane, never reaches the lane: the public one is the first it takes. That test is
// the control, where the lane presents no credential and subscribes the private lanes.
func TestARoleLaneThatConnectsBySeedAsksForNoPrivateRoleLane(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	publicLane := contracts.RoleTopicPrefix + "> " + RoleLaneQueue
	server, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", publicLane), []string{"-DV", "-js"}, false)
	logs := captureLogs()
	received := make(chan string, 4)
	lane, _, err := ConnectRoleLane([]string{uri}, "example machine", func(msg *nats.Msg) { received <- msg.Subject }, WithLogger(logs.logger), WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the role lane by a seed: %v", err)
	}
	t.Cleanup(lane.Close)
	if !lane.ConnectsBySeed() {
		t.Fatal("a role lane that connects by a seed does not read as connecting by one")
	}
	if err := lane.Conn.Flush(); err != nil {
		t.Fatalf("flush the role lane: %v", err)
	}
	sent := func(subscription string) int { return strings.Count(server.Log(), "<<- [SUB "+subscription+" ") }
	if sent(publicLane) != 1 {
		t.Fatalf("the server's trace holds the public lane's subscribe %d times, want once:\n%s", sent(publicLane), server.Log())
	}
	if sent(privateRoleLane) != 0 {
		t.Fatalf("a role lane that connects by a seed subscribed %s", privateRoleLane)
	}
	if records := logs.recordsWithMsg(t, privateRoleLaneRefusedLine); len(records) != 0 {
		t.Fatalf("a role lane that connects by a seed logged a refusal of the private role lanes: %v", records)
	}

	granted := testnats.SubscribeGrantConfig(public, "_INBOX.>", publicLane, privateRoleLane+" "+RoleLaneQueue)
	if err := server.Reload(t, granted); err != nil {
		t.Fatalf("reload with the private role lanes granted: %v", err)
	}
	if err := lane.ResendRefusedCore(); err != nil {
		t.Fatalf("ask again for what the server refused: %v", err)
	}
	publisher, err := Dial("role-publisher", []string{uri}, testnats.SeedOnly(seed))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	publicTopic := contracts.RoleTopicPrefix + "reviewer"
	for _, topic := range []string{contracts.PrivateSubject("PRIV", contracts.RoleTopicPrefix+"legion-priv-reviewer"), publicTopic} {
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish %s: %v", topic, err)
		}
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	if got := testwait.Receive(t, "the public role lane to receive a role message", received); got != publicTopic {
		t.Fatalf("the role lane received %s first, want %s: it took a private role message", got, publicTopic)
	}
	if sent(privateRoleLane) != 0 {
		t.Fatalf("a role lane that connects by a seed subscribed %s once the grant named it", privateRoleLane)
	}
}

// On a hub that grants both forms the lane takes a role message of either at once.
func TestTheRoleLaneDeliversARoleMessageOfEitherForm(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	received := make(chan string, 4)
	lane, _, err := ConnectRoleLane([]string{uri}, "example machine", func(msg *nats.Msg) { received <- msg.Subject })
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	publisher := testnats.Connect(t, uri)
	for _, topic := range []string{
		contracts.RoleTopicPrefix + "reviewer",
		contracts.PrivateSubject("PRIV", contracts.RoleTopicPrefix+"legion-priv-reviewer"),
	} {
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish %s: %v", topic, err)
		}
		if got := testwait.Receive(t, "the role lane to receive "+topic, received); got != topic {
			t.Fatalf("the role lane received %s, want %s", got, topic)
		}
	}
}
