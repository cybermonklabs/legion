//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func startStoredRoleService(t *testing.T, hub brokerHub) {
	t.Helper()
	address, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dial := func(inbox string) func() (*nats.Conn, error) {
		return func() (*nats.Conn, error) {
			return testnats.ConnectSeed(t, hub.natsURL, hub.adminSeed, nats.CustomInboxPrefix(inbox), nats.NoReconnect())
		}
	}
	logs := &logtest.Buffer{}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- server.RunOn(ctx, address, &server.Shifts{
			Calls: dial(natsgrant.RoleServiceInbox), Stores: dial(natsgrant.RoleStorageInbox), Open: rolestore.Open,
			Hub:  func(context.Context, *nats.Conn) error { return nil },
			Left: func(context.Context, *nats.Conn) (time.Duration, error) { return time.Hour, nil },
		}, func() {}, slog.New(slog.NewJSONHandler(logs, nil)))
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the role service's log:\n%s", logs)
		}
		stop()
		if err := testwait.Receive(t, "the role service to end", ended); err != nil {
			t.Errorf("the role service: %v", err)
		}
	})
	testwait.Until(t, "the role service to be ready", func() (string, bool) {
		response, err := http.Get("http://" + address.Addr().String() + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return string(body) + "\n" + logs.String(), response.StatusCode == http.StatusOK
	})
}

func awaitListenerServes(t *testing.T, listenerURL string) {
	t.Helper()
	testwait.Until(t, "the listener to have read that it serves the role", func() (string, bool) {
		response, err := http.Get(listenerURL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body), strings.Contains(string(body), `envoy_listener_role_group_number{group="`+bus.RoleGroupRest+`",side="`+string(roles.GroupListener)+`"}`)
	})
}

func TestTheThirdSessionAloneProvesItsOwnMailAndItsRoleWhileTheRoleServiceServesIt(t *testing.T) {
	t.Parallel()
	const session, role = "ses_probe_role_third", "ACME.probe-role-third"
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	var admin *nats.Conn
	var js nats.JetStreamContext
	atService, atListener := roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupListener}
	admits := admitsNative(broker, session)
	admits.ServiceToken = func(ctx context.Context, raw string) (identity.Caller, error) {
		account, _, issued, expiry, err := readServiceToken(ctx, raw)
		return identity.Caller{Account: identity.Account{Kind: kubernetes.Kind, Address: account}, IssuedAt: issued, Expiry: expiry}, err
	}
	s := startBrokerStack(t, "probe-role", broker, admits, func(hub brokerHub) {
		var err error
		if admin, err = testnats.ConnectSeed(t, hub.natsURL, hub.adminSeed); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(admin.Close)
		if js, err = admin.JetStream(testnats.MaxWait(t)); err != nil {
			t.Fatal(err)
		}
		if err := rolestoretest.ProvisionOn(js); err != nil {
			t.Fatal(err)
		}
		rolestoretest.Private(t, admin)
		rolestoretest.Serve(t, admin, atListener, atService)
	})
	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	stream.Config.Subjects = append(stream.Config.Subjects, native.SessionListPrefix+">")
	if _, err := js.UpdateStream(&stream.Config); err != nil {
		t.Fatal(err)
	}
	startStoredRoleService(t, s.brokerHub)
	contextID := nativeContext(t, session)
	service := startReadService(t, s.brokerHub, session, contextID)
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, true), listenerURL: s.listener.URL, natsURL: s.natsURL, observed: true,
		env: append(tradesWith(t, brokerBeside(t, broker, session, namesNative)), probe.NativeSessionSetting+"="+session, probe.NativeRoleSetting+"="+role),
	})
	heard := testwait.Receive(t, "the first heartbeat", service.heard)
	if heard.Presence == nil {
		t.Fatalf("the read service heard %+v, want the session's presence", heard)
	}
	if _, err := presence.Write(testwait.Context(t), admin, session, *heard.Presence); err != nil {
		t.Fatalf("store the session's presence: %v", err)
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: listentry.List{
		ContextID: contextID, ListID: "list-1", Scope: json.RawMessage(nativeAuthority), Topics: []string{}, TakenOff: map[string][]string{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}); err != nil {
		t.Fatalf("store the session's list: %v", err)
	}
	p.await(t, "that the session stands", func(l probeLine) bool { return l.Event == "native" && l.Result == probe.NativeStands })

	now, ticks, sends := p.clock(t).Now, 0, 0
	said := func() probeLine {
		all := p.matching(func(l probeLine) bool { return l.Event == "role" })
		if len(all) == 0 {
			return probeLine{}
		}
		return all[len(all)-1]
	}
	tickUntil := func(result string) {
		t.Helper()
		testwait.Until(t, "the probe to say "+result+" of its role", func() (probeLine, bool) {
			held := said().Result == probe.RoleHeld
			now, ticks = now.Add(probe.DefaultInterval), ticks+1
			p.step(t, now)
			if l := p.await(t, "the receipt of its direct message", received(probe.PathNativeSession, ticks)); l.MailPath != probe.MailPathNative {
				t.Fatalf("direct message %d came over the path %s: %+v", ticks, l.MailPath, l)
			}
			testwait.Until(t, "the answer to each heartbeat", func() (float64, bool) {
				answered := sample(t, p.scrape(t), probe.NativeHeartbeatsMetric+`{result="`+probe.NativeStands+`"}`)
				return answered, int(answered) == len(service.heard)+1
			})
			if held || said().Result == probe.RoleHeld {
				testwait.Until(t, "a send to the role, or word that the probe holds it no more", func() (probeLine, bool) {
					p.requireRunning(t)
					return said(), said().Result == probe.RoleNotHeld || len(p.matching(sent(probe.PathNativeRole, sends+1))) == 1
				})
			}
			if len(p.matching(sent(probe.PathNativeRole, sends+1))) == 1 {
				sends++
				if l := p.await(t, "the receipt of its role message", received(probe.PathNativeRole, sends)); l.MailPath != probe.MailPathNative {
					t.Fatalf("role message %d came over the path %s: %+v", sends, l.MailPath, l)
				}
			}
			return said(), said().Result == result
		})
	}
	requireSends := func(when string, atLeast int) {
		t.Helper()
		body := p.scrape(t)
		require(t, body, probe.SendsMetric+`{path="`+probe.PathNativeRole+`",result="`+probe.ResultAccepted+`"}`, float64(sends))
		require(t, body, series(probe.SendToReceiptMetric+"_count", probe.PathNativeRole), float64(sends))
		require(t, body, series(probe.OverdueTotalMetric, probe.PathNativeRole), 0)
		if sends < atLeast {
			t.Errorf("%s the probe has sent %d messages to its role, want at least %d", when, sends, atLeast)
		}
	}

	tickUntil(probe.RoleHeld)
	tickUntil(probe.RoleHeld)
	requireSends("while the role service serves the role", 2)

	rolestoretest.Serve(t, admin, atListener, atListener)
	awaitListenerServes(t, s.listener.URL)
	tickUntil(probe.RoleNotHeld)
	before := sends
	for range 3 {
		tickUntil(probe.RoleNotHeld)
	}
	if sends != before {
		t.Errorf("the probe sent %d messages to its role while a listener served it, want none", sends-before)
	}
	requireSends("after the way back", before)

	rolestoretest.Serve(t, admin, atListener, atService)
	tickUntil(probe.RoleHeld)
	tickUntil(probe.RoleHeld)
	requireSends("once the role service serves the role again", before+2)
}
