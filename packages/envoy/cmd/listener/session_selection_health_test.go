package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

func TestHealthzFollowsTheSessionsSelectionWithNoSessionCall(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	user := func(denied ...string) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish: testnats.GrantRules{Allow: []string{">"}, Deny: denied}, Subscribe: testnats.GrantRules{Allow: []string{">"}}}}
	}
	hub := testnats.StartGranted(t, user())
	owner, err := bus.ConnectOwningStream([]string{hub.AdminURL}, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), owner.Conn, bustest.ConnRequester{Conn: owner.Conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	delivery, err := connectSessionDelivery([]string{hub.URL()}, bus.SessionConsumerInactiveThreshold, owner, logging.NewWithWriter("test", io.Discard),
		heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("open the session-consumer connection: %v", err)
	}
	t.Cleanup(delivery.close)
	rig := newHealthzRepairRig(t, "healthz-selection")
	rig.deps.consumers = delivery
	reports := reportsOver(rig.deps)
	becomes := func(when, status string) {
		t.Helper()
		testwait.Until(t, "/healthz to answer "+status+" "+when, func() (string, bool) {
			answer := reports.health(t, when)
			reported, _ := answer.body["error"].(string)
			named := strings.Contains(reported, consumernames.SessionBucket)
			return fmt.Sprintf("%d %v", answer.code, answer.body), answer.code == http.StatusOK && answer.body["status"] == status && named == (status == "degraded")
		})
	}

	becomes("with the selection readable", "healthy")
	stream := "KV_" + consumernames.SessionBucket
	hub.Regrant(t, user("$JS.API.STREAM.MSG.GET."+stream, "$JS.API.DIRECT.GET."+stream+".>"))
	becomes("once the grant refuses the read", "degraded")
	hub.Regrant(t, user())
	becomes("once the grant allows the read again", "healthy")
	selection, err := owner.JS().KeyValue(consumernames.SessionBucket)
	if err != nil {
		t.Fatalf("open the selection bucket: %v", err)
	}
	if err := selection.Delete(consumernames.SentinelKey); err != nil {
		t.Fatalf("delete the sentinel: %v", err)
	}
	becomes("once the sentinel is lost", "degraded")
}
