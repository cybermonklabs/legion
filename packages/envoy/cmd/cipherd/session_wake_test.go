//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func wakingBrokerEnv(t *testing.T, databaseURL string) []string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(file, []byte(`{"secrets":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + file,
		"BROKER_SWEEP_SECONDS=1",
	}
}

func startWakeHub(t *testing.T, keys testnats.CalloutKeys, token string) (url string, js nats.JetStreamContext) {
	t.Helper()
	grant := natsgrant.BrokerWake()
	permissions := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}.Config()
	server, url := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: "admin", password: "admin" }
    { nkey: %q }
    { user: "service", password: %q, permissions: %s }
  ]
}
`, keys.ServicePublic, token, permissions), []string{"-js"}, false)
	conn, err := nats.Connect(server.URL(), nats.UserInfo("admin", "admin"))
	if err != nil {
		t.Fatalf("connect as the hub's admin: %v", err)
	}
	t.Cleanup(conn.Close)
	return url, notificationStream(t, conn)
}

func notificationStream(t *testing.T, admin *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	return js
}

func wakeTokenFile(t *testing.T, token string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "wake-token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func requireWakeOnTheLane(t *testing.T, js nats.JetStreamContext, databaseURL, session string) {
	t.Helper()
	request, owed := overdueRequest(t, databaseURL, session)
	lane := "notifications.envoy.brokerwake." + session
	stored := testwait.Until(t, "the stream to hold the wake on the session's lane", func() (*nats.RawStreamMsg, bool) {
		message, err := js.GetLastMsg("ENVOY_NOTIFICATIONS", lane)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("read the lane: %v", err)
		}
		return message, err == nil
	})
	testwait.Until(t, "the broker to owe no wake", owed)
	if !strings.HasPrefix(stored.Header.Get(nats.MsgIdHdr), "brokerwake.") || !strings.Contains(string(stored.Data), request) {
		t.Fatalf("the lane holds %s under the id %q; want the wake of request %s", stored.Data, stored.Header.Get(nats.MsgIdHdr), request)
	}
	info, err := js.StreamInfo("ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("the stream holds %d messages; want the lane's one", info.State.Msgs)
	}
}

func overdueRequest(t *testing.T, databaseURL, session string) (requestID string, owed func() (int, bool)) {
	t.Helper()
	db, err := pgxpool.New(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	requestID = uuid.NewString()
	if _, err := db.Exec(t.Context(), `insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, pending_expires_at)
		values ($1, $2, 'release a key', 'pending', 'ada@example.com', 'v', 3600, now() - interval '1 minute')`, requestID, seedEnrollmentSessionName(t, db, session)); err != nil {
		t.Fatalf("seed an overdue request: %v", err)
	}
	return requestID, func() (int, bool) {
		var state string
		var rows int
		if err := db.QueryRow(t.Context(), `select state, (select count(*) from session_wakes) from requests where id = $1`, requestID).Scan(&state, &rows); err != nil {
			t.Fatalf("read the request and the owed wakes: %v", err)
		}
		return rows, state == "expired" && rows == 0
	}
}

// The broker's own binary tells a session that its request expired: with BROKER_ENVOY_WAKE_LANE set,
// by one message on the session's wake lane and none on its agent subject, under a hub that lets the
// broker's service user do nothing else, also where another broker answers that hub's logins; with it
// empty, by one call of the listener's send route and one line that names the event and the session.
func TestTheBrokerTellsASessionThatItsRequestExpired(t *testing.T) {
	t.Parallel()
	const session = "ses-waits"
	t.Run("on the broker's lane", func(t *testing.T) {
		t.Parallel()
		const token = "example-platform-token"
		keys, database := testnats.NewCalloutKeys(t), storetest.URL(t)
		hub, js := startWakeHub(t, keys, token)
		startBroker(t, brokerOptions{Env: append(append(wakingBrokerEnv(t, database), calloutSeedEnv(t, keys)...),
			"BROKER_NATS_URLS="+hub, "BROKER_ENVOY_WAKE_LANE=brokerwake", "BROKER_ENVOY_WAKE_TOKEN_FILE="+wakeTokenFile(t, token))})
		requireWakeOnTheLane(t, js, database, session)
	})
	t.Run("on the broker's lane, at a hub whose logins another broker answers", func(t *testing.T) {
		t.Parallel()
		const account = "system:serviceaccount:example-ns:example-broker"
		keys := testnats.NewCalloutKeys(t)
		adminSeed, adminKey := testnats.User(t)
		hub := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
		admin, err := testnats.ConnectSeed(t, hub, adminSeed)
		if err != nil {
			t.Fatalf("connect as the hub's admin: %v", err)
		}
		t.Cleanup(admin.Close)
		js := notificationStream(t, admin)
		issuer := oidctest.New(t)
		token := natsToken(t, issuer, issuer.PublishKey(t, "signing-key"), account)
		startBroker(t, brokerOptions{Env: append(append(wakingBrokerEnv(t, storetest.URL(t)), calloutSeedEnv(t, keys)...),
			"BROKER_NATS_URLS="+hub,
			"BROKER_NATS_SERVICES=broker-wake/-/*="+account,
			"BROKER_NATS_K8S_AUDIENCE="+namedNATSAudience,
			"BROKER_K8S_OIDC_ISSUER="+issuer.URL(),
			"BROKER_K8S_OIDC_AUDIENCE=example-broker-pod")}).Await(t, "broker: the NATS auth service is answering")
		database := storetest.URL(t)
		startBroker(t, brokerOptions{Env: append(wakingBrokerEnv(t, database),
			"BROKER_ENVOY_WAKE_NATS_URLS="+hub, "BROKER_ENVOY_WAKE_LANE=brokerwake", "BROKER_ENVOY_WAKE_TOKEN_FILE="+wakeTokenFile(t, token))})
		requireWakeOnTheLane(t, js, database, session)
	})
	t.Run("through the listener", func(t *testing.T) {
		t.Parallel()
		sent := make(chan string, 8)
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				TargetSession string `json:"target_session"`
				Payload       string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("read a send: %v", err)
			}
			sent <- r.URL.Path + " " + body.TargetSession + " " + body.Payload
			_, _ = w.Write([]byte(`{"event_id":"event-of-the-listener"}`))
		}))
		t.Cleanup(listener.Close)
		tokenFile, database := filepath.Join(t.TempDir(), "account-token"), storetest.URL(t)
		if err := os.WriteFile(tokenFile, []byte("example-account-token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		broker := startBroker(t, brokerOptions{Env: append(wakingBrokerEnv(t, database),
			"BROKER_ENVOY_URL="+listener.URL, "BROKER_ENVOY_ACCOUNT_TOKEN_FILE="+tokenFile)})
		request, owed := overdueRequest(t, database, session)

		got := testwait.Receive(t, "the listener to be sent the wake", sent)
		if !strings.HasPrefix(got, "/v1/messages/send "+session+" ") || !strings.Contains(got, request) {
			t.Fatalf("the listener was sent %q; want the wake of request %s for %s", got, request, session)
		}
		testwait.Until(t, "the broker to owe no wake", owed)
		broker.AwaitRecord(t, "broker: a wake went out on its session's agent subject, through the listener",
			map[string]any{"event_id": "event-of-the-listener", "session": session, "request": request})
		if len(sent) != 0 {
			t.Fatalf("the listener was sent the wake again: %q", <-sent)
		}
	})
	t.Run("a hub that never answers a login hears from the auth service while the lane's login waits", func(t *testing.T) {
		t.Parallel()
		hub, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { hub.Close() })
		const authService, laneGaveUp = "the auth service's login", "the end of the lane's login"
		heard, laneDialled := make(chan string, 16), make(chan time.Time, 1)
		hear := func(conn net.Conn) {
			defer conn.Close()
			_, _ = io.WriteString(conn, `INFO {"server_id":"silent","version":"2.15.4","proto":1,"headers":true,"max_payload":1048576,"auth_required":true,"nonce":"example-nonce"}`+"\r\n")
			line, _ := bufio.NewReader(conn).ReadString('\n')
			var login struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "CONNECT ")), &login); err != nil {
				return
			}
			if strings.HasPrefix(login.Name, "envoy-broker-callout") {
				heard <- authService
				return
			}
			select {
			case laneDialled <- time.Now():
			default:
			}
			_, _ = io.Copy(io.Discard, conn)
			heard <- laneGaveUp
		}
		go func() {
			for {
				conn, err := hub.Accept()
				if err != nil {
					return
				}
				go hear(conn)
			}
		}()
		tokenFile := filepath.Join(t.TempDir(), "wake-token")
		if err := os.WriteFile(tokenFile, []byte("example-platform-token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		broker := startBroker(t, brokerOptions{NoWaitForListening: true, Env: append(append(wakingBrokerEnv(t, storetest.URL(t)), calloutSeedEnv(t, testnats.NewCalloutKeys(t))...),
			"BROKER_NATS_URLS=nats://"+hub.Addr().String(), "BROKER_ENVOY_WAKE_LANE=brokerwake", "BROKER_ENVOY_WAKE_TOKEN_FILE="+tokenFile)})
		if first := testwait.Receive(t, "the broker's logins at the hub", heard); first != authService {
			t.Fatalf("the hub heard %s first; want %s, which can be the one that admits the wake lane", first, authService)
		}
		at := testwait.Receive(t, "the lane's login at the hub", laneDialled)
		started := broker.AwaitRecord(t, "NATS auth service", map[string]any{"state": "on"})
		if logged, err := time.Parse(time.RFC3339Nano, fmt.Sprint(started["time"])); err != nil || !logged.Before(at) {
			t.Fatalf("the auth service's start is logged at %v (%v), want it before the lane's login at %s", started["time"], err, at)
		}
	})
	t.Run("a lane whose token file is missing stops the start before the auth service asks the hub", func(t *testing.T) {
		t.Parallel()
		hub, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { hub.Close() })
		var asked atomic.Int32
		go func() {
			for {
				conn, err := hub.Accept()
				if err != nil {
					return
				}
				asked.Add(1)
				conn.Close()
			}
		}()
		missing := filepath.Join(t.TempDir(), "wake-token")
		broker := startBroker(t, brokerOptions{NoWaitForListening: true, Env: append(append(wakingBrokerEnv(t, storetest.URL(t)), calloutSeedEnv(t, testnats.NewCalloutKeys(t))...),
			"BROKER_NATS_URLS=nats://"+hub.Addr().String(), "BROKER_ENVOY_WAKE_LANE=brokerwake", "BROKER_ENVOY_WAKE_TOKEN_FILE="+missing)})
		testwait.Receive(t, "the broker to exit", broker.Exited)
		log := broker.Log()
		if !strings.Contains(log, "BROKER_ENVOY_WAKE_TOKEN_FILE") {
			t.Fatalf("the broker stopped without naming the setting:\n%s", log)
		}
		if started := recordsWith(log, "NATS auth service", map[string]any{"state": "on"}); len(started) != 0 {
			t.Fatalf("the broker reached the auth service's start before it read the lane's token file: %v", started)
		}
		if got := asked.Load(); got != 0 {
			t.Fatalf("the broker connected to the hub %d times before it stopped; want none, since the hub can hand a login to an auth service that is about to end", got)
		}
	})
}
