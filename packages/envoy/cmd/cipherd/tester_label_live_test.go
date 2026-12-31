//go:build unix

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testpool"
)

// tagsOf is what the hub shows as the tags of a connection.
func (s *cutStand) tagsOf(t *testing.T, conn *nats.Conn) []string {
	t.Helper()
	id, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	for _, hub := range s.hubs {
		if hub.Name() != conn.ConnectedServerName() {
			continue
		}
		response, err := http.Get(hub.MonitorURL() + "/connz?auth=1&limit=4096")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var list natsserver.Connz
		if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
			t.Fatal(err)
		}
		for _, each := range list.Conns {
			if each.Cid == id {
				return each.Tags
			}
		}
	}
	t.Fatalf("UNKNOWN: the hub lists no connection %d at %s", id, conn.ConnectedServerName())
	return nil
}

func hasLabel(tags []string) bool {
	return slices.ContainsFunc(tags, func(tag string) bool { return strings.HasPrefix(tag, "envoy-pod:") })
}

func TestTesterAConnectionWithoutALabel(t *testing.T) {
	const what = "NO LABEL"
	s := testerStand(t)
	loginURL := storetest.DatabaseURL(t)
	s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL)
	db, err := testpool.NewPool(t.Context(), loginURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s.db = db
	s.startCutting(t, []string{offersNative}, []string{offersNative})
	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
	s.brokers = nil
	lock, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(t.Context()) }()
	if _, err := lock.Exec(t.Context(), `lock table connection_label_key in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	s.start(t, []string{offersNative}, []string{offersNative})
	type operator struct {
		name, pod string
		w         *watched
		url       string
	}
	enter := func(name, pod, url string) *operator {
		return &operator{name, pod, watch(requireServiceIn(t, url, s.tokenOfPod(t, pathOperator, pod), name)), url}
	}
	bad := []*operator{enter("the pod that ends, over TCP", uuid.NewString(), s.hubs[0].URL()), enter("the pod that ends, over WebSocket", uuid.NewString(), s.hubs[1].WebSocketURL())}
	other := enter("the pod that does not end", uuid.NewString(), s.hubs[2].URL())
	commandConn, err := nats.Connect(s.door.url, nats.Name("envoy-infra-topology"), nats.Timeout(10*time.Second), nats.MaxReconnects(0), nats.SkipHostLookup(),
		nats.UserInfo(natscred.ServiceUser, s.tokenOfPod(t, pathOperator, uuid.NewString())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(commandConn.Close)
	command := &operator{name: "a running command of the operator, whose pod does not end", w: watch(commandConn)}
	for _, each := range append(slices.Clone(bad), other, command) {
		tags := s.tagsOf(t, each.w.conn)
		t.Logf("SEEN | %s: %s is in with the tags %v", what, each.name, tags)
		if hasLabel(tags) {
			t.Fatalf("UNKNOWN: %s has a label, so this case shows nothing", each.name)
		}
	}
	if conn, err := serviceAt(s.hubs[0].URL(), s.podToken(t, uuid.NewString())); err == nil {
		conn.Close()
		t.Errorf("UNMET | %s: a service gets in without a label", what)
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	unlocked := time.Now()
	for _, broker := range s.brokers {
		for _, hub := range s.hubs {
			testwait.WithinPolling(t, 90*time.Second, 50*time.Millisecond, "an auth process to sign in at "+hub.Name()+" to cut", func() bool {
				return len(recordsWith(broker.Log(), cutSignedIn, map[string]any{"server": hub.Name()})) > 0
			})
		}
	}
	t.Logf("SEEN | %s: both processes cut %s after the key could be read", what, time.Since(unlocked).Round(time.Millisecond))
	labelled := []*operator{enter("a labelled pod of the operator", uuid.NewString(), s.hubs[0].URL())}
	reader := uuid.NewString()
	labelled = append(labelled, &operator{"a labelled pod of the reader", reader, watch(requireServiceIn(t, s.hubs[1].URL(), s.podToken(t, reader), "the reader")), s.hubs[1].URL()})
	for _, each := range labelled {
		if !hasLabel(s.tagsOf(t, each.w.conn)) {
			t.Fatalf("UNKNOWN: %s has no label", each.name)
		}
	}
	sessions := s.members(t, "label", 12, func(int) bool { return false })
	s.mailToAll(t, sessions)

	end := func(each *operator) (time.Time, int64) {
		asked := time.Now()
		_, number := s.end(t, map[string]any{"pod_uid": each.pod})
		return asked, number
	}
	gone := func(each *operator, asked time.Time, number int64) {
		for each.w.open() && time.Since(asked) < 20*time.Second {
			time.Sleep(5 * time.Millisecond)
		}
		if closed := each.w.closed.Load(); closed == nil || closed.Sub(asked) > cutBound {
			done := valueOf[bool](t, s, `select finished_at is not null from nats_cuts where number = $1`, number)
			t.Errorf("UNMET | %s: %s still stands %s after its end; its row is done: %t", what, each.name, time.Since(asked).Round(time.Millisecond), done)
			return
		}
		t.Logf("SEEN | %s: %s is gone %s after its end", what, each.name, each.w.closed.Load().Sub(asked).Round(time.Millisecond))
	}
	asked, number := end(bad[0])
	gone(bad[0], asked, number)
	s.awaitCutOf(t, number)
	t.Logf("SEEN | %s: beside it, %s, also without a label: stands %t", what, other.name, other.w.open())
	if !other.w.open() {
		again := enter(other.name+", in again", other.pod, other.url)
		t.Logf("SEEN | %s: %s signs in again with the tags %v", what, other.name, s.tagsOf(t, again.w.conn))
		labelled = append(labelled, again)
	}
	t.Logf("SEEN | %s: %s: its connection stands %t, closed for good %t, last error %v", what, command.name, command.w.conn.IsConnected(), command.w.conn.IsClosed(), command.w.conn.LastError())
	last := enter("a pod of the operator that ends last", uuid.NewString(), s.hubs[2].URL())
	asked, number = end(last)
	gone(last, asked, number)
	s.awaitCutOf(t, number)
	for _, each := range labelled {
		if !each.w.open() || each.w.conn.FlushTimeout(5*time.Second) != nil {
			t.Errorf("UNMET | %s: %s, whose right has not ended, is cut", what, each.name)
		}
	}
	requireStay(t, what, sessions, nil)
	for process, broker := range s.brokers {
		t.Logf("SEEN | %s: process %d counts %v connections without a label", what, process, scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_cut_unlabelled_total"))
	}
}
