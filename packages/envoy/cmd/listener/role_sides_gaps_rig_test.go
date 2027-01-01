//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var groupStores = []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}

// newLateSidesRig is newSidesRig with a listener that starts once before has written the stores, and with no role
// service yet. The listener alone reaches the hub by the URL that via gives, so a relay there can keep an answer from
// it and from nobody else.
func newLateSidesRig(t *testing.T, via func(url string) string, before func(admin *natsgo.Conn)) *sidesRig {
	t.Helper()
	rig := newStillSidesRig(t, via, before)
	rig.followSides(t)
	return rig
}

func newStillSidesRig(t *testing.T, via func(url string) string, before func(admin *natsgo.Conn)) *sidesRig {
	t.Helper()
	hub, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	rig := &sidesRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: via(url)}), serviceLogs: &logtest.Buffer{}}
	rig.url = url
	rig.admin = testnats.Connect(t, url)
	rolestoretest.ProvisionMissing(t, &testnats.Cluster{Servers: []*testnats.Server{hub}}, rig.admin)
	rolestoretest.Private(t, rig.admin)
	before(rig.admin)
	return rig
}

func straight(url string) string { return url }

// silent gives the URL of the hub where the reads of these stores of the groups' records can hang, and nothing else.
func silent(t *testing.T, url string, buckets []string) (through string, hang func(bool)) {
	t.Helper()
	var relays []*testnats.UnansweredRelay
	for _, bucket := range buckets {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bucket)
		relays, url = append(relays, relay), relay.URL()
	}
	return url, func(hangs bool) {
		for _, relay := range relays {
			if hangs {
				relay.Arm(1 << 30)
			} else {
				relay.Arm(0)
			}
		}
	}
}

// timePasses moves clk to the next moment that the listener waits for. A look asks a store that answers a few questions,
// one after the other, and before the clock moves the hub answers twenty of the same kind on the same connection. So the
// time for an answer grows with the load of the machine, as no pause would.
func (r *sidesRig) timePasses(clk *clocktest.Fake) {
	for range 20 {
		_, _ = r.harness.client.JS().StreamInfo("KV_" + bus.RoleClaimBucket)
	}
	clk.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
}

func (r *sidesRig) whileTimePasses(clk *clocktest.Fake, do func()) {
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				r.timePasses(clk)
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
	}()
	do()
}

func numbered(group roles.Group, number uint64) roles.Group {
	group.Number = number
	return group
}

// putRest writes the record of the group without a list of roles into both stores by hand.
func putRest(t *testing.T, admin *natsgo.Conn, group roles.Group) {
	t.Helper()
	for _, bucket := range groupStores {
		rolestoretest.PutGroup(t, admin, bucket, bus.RoleGroupRest, group)
	}
}

func (r *sidesRig) looksAgain(t *testing.T, key string) {
	t.Helper()
	if err := r.deps.sides.look(testwait.Context(t), key); err != nil {
		t.Errorf("the read of the record of %s: %v", key, err)
	}
}

// ages makes the last good read of a group as old as if by had gone by since.
func (r *sidesRig) ages(key string, by time.Duration) {
	sides := r.deps.sides
	sides.mu.Lock()
	defer sides.mu.Unlock()
	read := sides.keys[key]
	read.asked = read.asked.Add(-by)
	sides.keys[key] = read
}

func (r *sidesRig) storeSays(group, bucket, said string) bool {
	return strings.Contains(r.metrics(), fmt.Sprintf("envoy_listener_role_group_store{group=%q,store=%q,said=%q} 1\n", group, bucket, said))
}

func (r *sidesRig) triedAgain() []string {
	return metricSamples(r.metrics(), "envoy_listener_role_try_again_total{")
}

func metricSamples(metrics, prefix string) []string {
	found := []string{}
	for line := range strings.Lines(metrics) {
		if strings.HasPrefix(line, prefix) {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return found
}

// heard gives the calls of the listener that calls has got since the last look. The newest one can still be on its way
// to the connection that watches, so a call of the test's own follows it on the listener's connection.
func (r *sidesRig) heard(t *testing.T, calls <-chan *natsgo.Msg) []*natsgo.Msg {
	t.Helper()
	const own = "the test's own call"
	service := r.deps.sides.service
	subject, err := native.RoleServiceSubject(native.RoleCallVerbRead, native.RoleCallerListener, service.identity, service.contextID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.conn().Publish(subject, []byte(own)); err != nil {
		t.Fatal(err)
	}
	var before []*natsgo.Msg
	for {
		call := testwait.Receive(t, own, calls)
		if string(call.Data) == own {
			return before
		}
		before = append(before, call)
	}
}

func (r *sidesRig) heardNothing(t *testing.T, what string, calls <-chan *natsgo.Msg) {
	t.Helper()
	for _, call := range r.heard(t, calls) {
		t.Errorf("%s reached the role service with %s", what, call.Subject)
	}
}

func lastOf(t *testing.T, conn *natsgo.Conn, stream string) string {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(stream)
	switch {
	case errors.Is(err, natsgo.ErrStreamNotFound):
		return "no such stream"
	case err != nil:
		t.Fatalf("read %s: %v", stream, err)
	}
	return fmt.Sprintf("its last write is number %d", info.State.LastSeq)
}

func lastIn(t *testing.T, conn *natsgo.Conn, bucket, key string) uint64 {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read %s of %s: %v", key, bucket, err)
	}
	return stored.Sequence
}
