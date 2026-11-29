package bus

import (
	"os"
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
// a refused public lane is (ResendRefusedCore), so a reload that grants it makes it deliver.
func TestTheRoleLaneSubscribesThePrivateRoleLanesBesideThePublicOnes(t *testing.T) {
	seed, public := testnats.User(t)
	refusedGrant := testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+RoleLaneQueue)
	server, uri := testnats.StartConfig(t, refusedGrant, []string{"-js"}, false)
	t.Setenv(NkeySeedEnvVar, seed)
	logs := captureLogs()
	received := make(chan string, 4)
	lane, queue, err := ConnectRoleLane([]string{uri}, "example machine", func(msg *nats.Msg) { received <- msg.Subject }, WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect the role lane under a grant with no private subject: %v", err)
	}
	t.Cleanup(lane.Close)
	if queue != RoleLaneQueue {
		t.Fatalf("the role lane subscribed in %q, want %q", queue, RoleLaneQueue)
	}
	if !lane.CoreSubOK() {
		t.Fatal("CoreSubOK is false while only the private role lanes are refused: the public lane serves")
	}
	if records := logs.recordsWithMsg(t, privateRoleLaneRefusedLine); len(records) != 1 || records[0]["subject"] != privateRoleLane || records[0]["queue"] != RoleLaneQueue {
		t.Fatalf("the refusal of the private role lanes was logged as %v, want once, naming %s in %s", records, privateRoleLane, RoleLaneQueue)
	}

	publisher, err := Dial("role-publisher", []string{uri}, os.LookupEnv)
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

	grantedConfig := testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+RoleLaneQueue, privateRoleLane+" "+RoleLaneQueue)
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

// On a hub that grants both forms the lane takes a role message of either at once.
func TestTheRoleLaneDeliversARoleMessageOfEitherForm(t *testing.T) {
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
