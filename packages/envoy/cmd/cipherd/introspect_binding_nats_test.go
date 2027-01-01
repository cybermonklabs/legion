//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const natsBoundElsewhereAccount = "nats:auth"

func TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		binding  string
		admitted bool
		readers  string
	}{
		{"a row bound to listed accounts alone is refused at the hub", podAccount + "=" + listenerAccount, false, listenerAccount},
		{"a row whose binding names the auth service is admitted", podAccount + "=" + listenerAccount + ",nats", true, listenerAccount + " nats"},
		{"a row bound to nothing is admitted", "", true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, github := oidctest.New(t), oidctest.New(t)
			clusterKey := cluster.PublishKey(t, "cluster-key")
			github.PublishKey(t, "github-key")
			keys := testnats.NewCalloutKeys(t)
			hub := testnats.StartWithCallout(t, keys)
			env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, keys)...)
			env = append(env, "BROKER_NATS_URLS="+hub)
			if row.binding != "" {
				env = append(env, "BROKER_EXCHANGE_INTROSPECTORS="+row.binding)
			}
			binary, giveUp := brokerGivingUp(t)
			broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, giveUp)})
			broker.Await(t, "token exchange")
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
			if row.readers == "" {
				broker.AwaitRecord(t, "introspection bindings", map[string]any{"entries": 0})
			} else {
				broker.AwaitRecord(t, "introspection bindings", map[string]any{"entries": 1})
				broker.AwaitRecord(t, "introspection binding", map[string]any{"account": podAccount, "introspectors": row.readers})
			}

			key := proofKey(t)
			live := newLiveBroker(broker.Addr, key)
			live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
			token := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))

			word := url.Values{"token": {token}, oauthwire.FormPath: {oauthwire.FormPathStored}, oauthwire.FormServes: {oauthwire.FormServesLegacy}}
			status, answer := live.post(t, live.plain, "/v1/oauth/introspect", word, accountToken(t, cluster, clusterKey, listenerAccount))
			if status != http.StatusOK || answer["envoy_stored_path"] != "legacy" || answer["envoy_path_problem"] != nil {
				t.Fatalf("the listener that the binding names and that would serve the session is told %d %v, want the path legacy, whether the hub takes the token or not", status, answer)
			}

			sign := func(nonce []byte) ([]byte, error) {
				proof, err := cipherclient.ConnectionProof(key, token, string(nonce))
				return []byte(proof), err
			}
			conn, err := nats.Connect(hub,
				nats.UserJWT(func() (string, error) { return "-", nil }, sign),
				nats.Token(token), nats.Timeout(10*time.Second), nats.NoReconnect())
			if err == nil {
				conn.Close()
			}
			switch {
			case row.admitted && err != nil:
				t.Fatalf("the session of %s's token, BROKER_EXCHANGE_INTROSPECTORS=%q, was refused at the hub: %v; want it admitted", podAccount, row.binding, err)
			case !row.admitted && err == nil:
				t.Fatalf("the session of %s's token, bound by BROKER_EXCHANGE_INTROSPECTORS=%q to %s alone, was admitted at the hub; want it refused, since the binding does not name the auth service", podAccount, row.binding, listenerAccount)
			case !row.admitted:
				if strings.Contains(broker.Log(), token) {
					t.Fatal("the broker's log holds the bound token itself")
				}
				broker.AwaitRecord(t, boundElsewhereMessage, map[string]any{
					"account": natsBoundElsewhereAccount,
					"bound":   "kubernetes:" + listenerAccount,
					"session": heldSession,
				})
			}
		})
	}
}

func TestTheCompiledBrokerBoundsProvisionalNATSSessions(t *testing.T) {
	for _, row := range []struct {
		name  string
		saved bool
		held  bool
		late  bool
	}{
		{name: "held reply with saved not held answer", saved: true, held: true},
		{name: "held reply with no saved answer", held: true},
		{name: "not held reply allows automatic reconnect", saved: true},
		{name: "late token read with saved not held answer", saved: true, held: true, late: true},
		{name: "late token read with no saved answer", held: true, late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			cluster, github := oidctest.New(t), oidctest.New(t)
			clusterKey := cluster.PublishKey(t, "cluster-key")
			github.PublishKey(t, "github-key")
			dsn := storetest.URL(t)
			base := exchangeEnv(t, dsn, cluster, github, longAccessSeconds)
			minting := startBroker(t, brokerOptions{Env: base})
			minting.Await(t, "token exchange")
			key := proofKey(t)
			live := newLiveBroker(minting.Addr, key)
			live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), heldSession, accountToken(t, cluster, clusterKey, registrarAccount))
			token := live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), heldSession))
			stopBroker(t, minting)

			const bearer = "compiled-nats-dispatch-account"
			type personAsk struct {
				at    time.Time
				valid bool
			}
			asked := make(chan personAsk, 4)
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				valid := r.Method == http.MethodGet && r.URL.Path == "/api/v2/access/person" &&
					r.URL.Query().Get("person") == person && r.Header.Get("Authorization") == "Bearer "+bearer
				if !valid {
					t.Error("the broker did not ask its authenticated Dispatch person route for the token's person")
				}
				at := time.Now()
				select {
				case asked <- personAsk{at: at, valid: valid}:
				default:
				}
				if !valid {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				delay := time.NewTimer(2 * time.Second)
				defer delay.Stop()
				select {
				case <-delay.C:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"person":%q,"member_kind":"full","member_kind_as_of":%[3]q,"held":%[2]t,"as_of":%[3]q}`,
					person, row.held, at.UTC().Format(time.RFC3339Nano))
			}))
			t.Cleanup(dispatch.Close)
			keys := testnats.NewCalloutKeys(t)
			hub, hubURL := testnats.StartWithCalloutServer(t, keys)
			env := append(base, calloutSeedEnv(t, keys)...)
			env = append(env, "BROKER_NATS_URLS="+hubURL, "BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
				"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-account", []byte(bearer+"\n")))
			env = append(env, emptyProfilesAt(t, 1))
			broker := startBroker(t, brokerOptions{Env: env})
			broker.AwaitRecord(t, "broker: the NATS auth service is answering", nil)
			st, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			refresh := time.Now().Add(-56 * time.Second)
			awaitAsk := func(what string) {
				t.Helper()
				ask := testwait.Receive(t, what, asked)
				if !ask.valid {
					t.FailNow()
				}
				if elapsed := ask.at.Sub(refresh); elapsed <= 55*time.Second {
					t.Fatalf("the hold check began at R+%s, want it after R+55s", elapsed)
				}
			}
			if row.saved {
				notHeld := false
				seen := refresh.Add(15*time.Second - time.Millisecond)
				if _, err := st.KeepPersonAnswer(ctx, person, "full", seen, &notHeld, seen, nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			if saved, found, err := st.PersonStanding(ctx, person); err != nil || found != row.saved || saved.Held {
				t.Fatalf("before the admission, kept standing = %+v, found=%t, error=%v; want saved=%t and no hold", saved, found, err, row.saved)
			}

			disconnected, reconnected := make(chan time.Time, 2), make(chan struct{}, 2)
			dial := func() (*nats.Conn, error) {
				return nats.Connect(hubURL,
					nats.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
						signed, err := cipherclient.ConnectionProof(key, token, string(nonce))
						return []byte(signed), err
					}),
					nats.Token(token), nats.IgnoreAuthErrorAbort(), nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond),
					nats.DisconnectErrHandler(func(*nats.Conn, error) {
						select {
						case disconnected <- time.Now():
						default:
						}
					}),
					nats.ReconnectHandler(func(*nats.Conn) {
						select {
						case reconnected <- struct{}{}:
						default:
						}
					}))
			}
			var nc *nats.Conn
			var dialErr error
			if row.late {
				tx, err := st.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `lock table oauth_access_tokens in access exclusive mode`); err != nil {
					t.Fatal(err)
				}
				var holder int32
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
					t.Fatal(err)
				}
				dialed := make(chan struct{})
				t.Cleanup(func() {
					<-dialed
					if nc != nil {
						nc.Close()
					}
				})
				go func() {
					defer close(dialed)
					nc, dialErr = dial()
				}()
				awaitTokenReadBehindLock(t, st.Pool, holder, 30*time.Second)
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the provisional CONNECT", dialed)
			} else {
				nc, dialErr = dial()
				if nc != nil {
					t.Cleanup(nc.Close)
				}
			}
			if dialErr != nil {
				t.Fatalf("the compiled callout refused the first CONNECT instead of granting a provisional session: %v", dialErr)
			}
			admitted := time.Now()
			if !row.late {
				awaitAsk("the broker to start a fresh hold check")
			}
			cid, err := nc.GetClientID()
			if err != nil {
				t.Fatal(err)
			}
			select {
			case at := <-disconnected:
				if elapsed := at.Sub(admitted); elapsed > 5*time.Second {
					t.Fatalf("the provisional connection closed after %s, want within 5s", elapsed)
				}
			case <-time.After(time.Until(admitted.Add(5 * time.Second))):
				t.Fatalf("the compiled callout's connection was still open 5s after admission; flush: %v", nc.FlushTimeout(time.Second))
			}
			if row.late {
				awaitAsk("the late callout to start a fresh hold check")
			}
			closed := readCompiledClosedNATSSession(t, hub, cid)
			if elapsed := closed.Stop.Sub(admitted); closed.Reason != "Authentication Expired" || elapsed > 5*time.Second {
				t.Fatalf("the hub closed the provisional connection for %q after %s, want authentication expiry within 5s", closed.Reason, elapsed)
			}
			t.Logf("the compiled callout's provisional session expired after %s", closed.Stop.Sub(admitted))
			if row.held {
				testwait.Until(t, "the compiled callout to refuse the reconnect as membership_held", func() (float64, bool) {
					var n float64
					for labels, value := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
						if strings.Contains(labels, `reason="membership_held"`) {
							n += value
						}
					}
					return n, n > 0
				})
				if nc.IsConnected() {
					t.Fatal("the held session connected again")
				}
			} else {
				testwait.Receive(t, "the not-held session to reconnect on its own", reconnected)
				if again, err := nc.GetClientID(); err != nil || again == cid {
					t.Fatalf("the Go client did not obtain a new session: original %d, new %d, error %v", cid, again, err)
				}
				if err := nc.FlushTimeout(time.Second); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

type compiledClosedNATSSession struct {
	CID    uint64    `json:"cid"`
	Stop   time.Time `json:"stop"`
	Reason string    `json:"reason"`
}

func readCompiledClosedNATSSession(t *testing.T, hub *testnats.Server, cid uint64) compiledClosedNATSSession {
	t.Helper()
	return testwait.Until(t, "the hub to report the original connection's close reason", func() (compiledClosedNATSSession, bool) {
		req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, fmt.Sprintf("%s/connz?state=closed&cid=%d", hub.MonitorURL(), cid), nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var report struct {
			Connections []compiledClosedNATSSession `json:"connections"`
		}
		if err := json.NewDecoder(res.Body).Decode(&report); err != nil {
			t.Fatal(err)
		}
		for _, closed := range report.Connections {
			if closed.CID == cid && !closed.Stop.IsZero() {
				return closed, true
			}
		}
		return compiledClosedNATSSession{}, false
	})
}

// awaitTokenReadBehindLock waits until a backend has waited at least 1.05 seconds, the callout's ask
// budget, for a read lock (AccessShareLock) on oauth_access_tokens that holder, this test's
// transaction, blocks. It reads pg_locks, not the read's SQL text, so a reworded token read still
// matches; only a read that no longer touches the table stops matching, and then the wait fails
// within bound, naming every backend that waits on a lock.
func awaitTokenReadBehindLock(t *testing.T, pool *pgxpool.Pool, holder int32, bound time.Duration) {
	t.Helper()
	ctx := testwait.Context(t)
	began := time.Now()
	testwait.Until(t, "the compiled callout to spend its ask budget on a token read behind this test's lock", func() (struct{}, bool) {
		var ready bool
		err := pool.QueryRow(ctx, `select exists(select from pg_locks l
			where l.locktype = 'relation' and l.relation = 'oauth_access_tokens'::regclass
			and l.database = (select oid from pg_database where datname = current_database())
			and l.mode = 'AccessShareLock' and not l.granted and $1 = any(pg_blocking_pids(l.pid))
			and l.waitstart <= clock_timestamp() - interval '1.05 seconds')`, holder).Scan(&ready)
		if err != nil {
			t.Fatal(err)
		}
		if !ready && time.Since(began) > bound {
			var waiting string
			if err := pool.QueryRow(ctx, `select coalesce(string_agg(format('pid %s waits %s for %s on %s since %s: %s', a.pid,
					coalesce(l.mode, a.wait_event), coalesce(l.locktype, a.wait_event_type), coalesce(l.relation::regclass::text, '-'),
					coalesce(l.waitstart::text, '-'), left(a.query, 120)), '; '), 'none')
				from pg_stat_activity a left join pg_locks l on l.pid = a.pid and not l.granted
				where a.datname = current_database() and a.wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			t.Fatalf("no backend waited 1.05s for a read of oauth_access_tokens behind this test's lock (pid %d) within %s; backends waiting on locks: %s",
				holder, bound, waiting)
		}
		return struct{}{}, ready
	})
}
