//go:build testhooks

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func probeTree(err error) string {
	switch wrapped := err.(type) {
	case nil:
		return "nil"
	case interface{ Unwrap() error }:
		return fmt.Sprintf("%T(%s)", err, probeTree(wrapped.Unwrap()))
	case interface{ Unwrap() []error }:
		parts := []string{}
		for _, part := range wrapped.Unwrap() {
			parts = append(parts, probeTree(part))
		}
		return fmt.Sprintf("%T[%s]", err, strings.Join(parts, " | "))
	}
	return fmt.Sprintf("%T{%v}", err, err)
}

func probeLooks(t *testing.T, name string, client *bus.Client, looks int) {
	t.Helper()
	sides, err := newRoleSides(client, "test-machine", nil, metrics.New(), logging.New("test"), func(err error) { t.Logf("PROBE %s ENDS %v", name, err) })
	if err != nil {
		t.Fatal(err)
	}
	for i := range looks {
		for _, key := range roleKeys[:1] {
			began := time.Now()
			read, err := sides.read(testwait.Context(t), key)
			t.Logf("PROBE %s read %d %s\n  first %s\n  second %s\n  err %v", name, i, time.Since(began).Round(time.Millisecond), probeTree(read.Stores[0].Why), probeTree(read.Stores[1].Why), err)
			began = time.Now()
			lookErr := sides.look(testwait.Context(t), key)
			now := sides.now().small
			t.Logf("PROBE %s look %d %s none %t why %q\n  first %s\n  second %s\n  err %s", name, i, time.Since(began).Round(time.Millisecond), now.none, now.why, probeTree(now.stores[0].Why), probeTree(now.stores[1].Why), probeTree(lookErr))
			began = time.Now()
			others, othersErr := sides.others(testwait.Context(t))
			t.Logf("PROBE %s others %d %s %t %s", name, i, time.Since(began).Round(time.Millisecond), others, probeTree(othersErr))
		}
	}
}

func TestProbeWhatALookHears(t *testing.T) {
	t.Parallel()
	storeInfo := func(subject string) bool {
		for _, bucket := range groupStores {
			if strings.Contains(subject, "KV_"+bucket) {
				return true
			}
		}
		return false
	}
	t.Run("split", func(t *testing.T) {
		t.Parallel()
		probeLooks(t, "split-whole-no-stores", startSplitHub(t, splitListener).signIn(t), 1)
	})
	t.Run("split-without-info-imports", func(t *testing.T) {
		t.Parallel()
		hub := startSplitHubWithout(t, func(subject string) bool {
			return strings.Contains(subject, "STREAM.INFO.") && storeInfo(subject)
		}, splitListener)
		client := hub.signIn(t)
		for _, bucket := range groupStores {
			began := time.Now()
			answer, err := client.Connection().Request("$JS.API.STREAM.INFO.KV_"+bucket, nil, 3*time.Second)
			t.Logf("PROBE split-without-info-imports plain request %s %v %+v", time.Since(began), err, answer)
		}
		probeLooks(t, "split-without-info-imports, no stores", client, 2)
		hub.makeStores(t, roleServiceStore)
		probeLooks(t, "split-without-info-imports, stores there", client, 2)
	})
	t.Run("split-without-any-import", func(t *testing.T) {
		t.Parallel()
		hub := startSplitHubWithout(t, func(subject string) bool {
			return strings.Contains(subject, "KV_envoy_role")
		}, splitListener)
		probeLooks(t, "split-without-any-import", hub.signIn(t), 2)
	})
	t.Run("connection", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bus.RoleGroupsBucket)
		client, err := bus.Connect([]string{relay.URL()}, bus.WithReconnectWait(50*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		probeLooks(t, "connected", client, 1)
		relay.Cut()
		probeLooks(t, "cut", client, 3)
		relay.Restore()
		testwait.Eventually(t, "the client to be back", client.Connection().IsConnected)
		relay.Arm(1 << 30)
		go func() { time.Sleep(700 * time.Millisecond); relay.Drop() }()
		probeLooks(t, "dropped in the question", client, 2)
		client.Connection().Close()
		probeLooks(t, "closed", client, 1)
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.StartConfig(t, `authorization { users: [ { user: a, password: a, permissions: { publish: { deny: ["$JS.API.STREAM.INFO.KV_envoy_role_groups", "$JS.API.STREAM.INFO.KV_envoy_role_groups_copy"] } } } ] }`, []string{"-js"}, false)
		client, err := bus.Connect([]string{strings.Replace(url, "nats://", "nats://a:a@", 1)})
		if err != nil {
			t.Logf("PROBE refused connect %v", err)
			return
		}
		t.Cleanup(client.Close)
		probeLooks(t, "refused", client, 1)
	})
	t.Run("no-jetstream", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.StartConfig(t, "", nil, true)
		conn, err := natsgo.Connect(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		answer, err := conn.Request("$JS.API.STREAM.INFO.KV_x", nil, time.Second)
		t.Logf("PROBE no-jetstream %v %+v", err, answer)
	})
	t.Run("leaderless", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		client, err := bus.Connect([]string{cluster.Servers[0].URL()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		probeLooks(t, "cluster with a meta leader", client, 1)
		began := time.Now()
		cluster.Servers[1].Stop(t)
		cluster.Servers[2].Stop(t)
		t.Logf("PROBE leaderless: two servers stopped after %s, meta leader %d", time.Since(began), cluster.MetaLeader())
		probeLooks(t, "two servers gone", client, 4)
	})
}
