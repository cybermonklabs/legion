//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const loginDaemon = "system:serviceaccount:example-ns:example-daemon"

func connectTo(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(testwait.Context(t)) })
	return conn
}

func countRows(t *testing.T, conn *pgx.Conn, query string, args ...any) int {
	t.Helper()
	var rows int
	if err := conn.QueryRow(t.Context(), query, args...).Scan(&rows); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return rows
}

func rowsOf(t *testing.T, conn *pgx.Conn, table string) int {
	t.Helper()
	var there bool
	if err := conn.QueryRow(t.Context(), `select to_regclass($1) is not null`, table).Scan(&there); err != nil {
		t.Fatal(err)
	}
	if !there {
		return 0
	}
	return countRows(t, conn, `select count(*) from `+table)
}

func TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames(t *testing.T) {
	t.Parallel()
	loginURL := storetest.DatabaseURL(t)
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	holdKey, holdPublic := holdKeyText(t)
	settings := []string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + loginURL,
		"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic}
	s.start(t, settings)
	s.holdWriters(t, holdKey)
	s.requireOperatorWritesAndReads(t)
	p := s.session(t, "ses_moved")
	login, broker := connectTo(t, loginURL), connectTo(t, s.databaseURL)
	p.holdListForAnHour(t, login)
	s.moved(t, p.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})
	if status, answer := s.ask(t, p.name, pathAsked{Transfer: moveID(2), From: "native", To: "legacy"}); status != http.StatusConflict {
		t.Fatalf("a move from a path that the session left = %d %v, want 409", status, answer)
	}

	for table, want := range map[string]int{
		"nats_hold": 1, "nats_hold_log": 3, "connection_label_key": 1,
		"session_paths": 1, "session_path_changes": 1, "session_path_refusals": 1, "session_lists": 1, "nats_cuts": 1, "nats_login_schema_migrations": 5,
	} {
		if got := rowsOf(t, login, table); got != want {
			t.Errorf("the login's database holds %d rows of %s, want %d", got, table, want)
		}
		if got := rowsOf(t, broker, table); got != 0 {
			t.Errorf("the auth service's own database holds %d rows of %s, want none", got, table)
		}
	}

	if _, err := login.Exec(t.Context(), `insert into session_paths (session, path, link, set_at, used_at) values
		('ses_away', 'legacy', repeat('ab', 32), now() - interval '40 days', now() - interval '34 days'),
		('ses not usable', 'native', repeat('cd', 32), now(), now())`); err != nil {
		t.Fatal(err)
	}
	s.start(t, settings)
	testwait.Until(t, "the clean-up of the path that counts as none", func() (int, bool) {
		left := countRows(t, login, `select count(*) from session_paths where session = 'ses_away'`)
		return left, left == 0
	})
	testwait.Until(t, "the count of the stored session names that the session rule refuses", func() (map[string]float64, bool) {
		counted := scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_unusable_stored_session_names")
		return counted, counted[""] == 1
	})
}

func awayFrom(t *testing.T, databaseURL string) (through *forwarder, address, database string) {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	database = parsed.Host
	through = startForwarder(t)
	entry, err := url.Parse(through.url)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = entry.Host
	query := parsed.Query()
	query.Set("sslmode", "disable")
	parsed.RawQuery = query.Encode()
	return through, parsed.String(), database
}

func (s *pathStand) requireSecretReleased(t *testing.T, host string) {
	t.Helper()
	addr := s.brokers[0].Addr
	client := ciphertest.NewClient(t, "http://"+addr, addr)
	client.UIToken, client.DPoP = accountToken(t, s.cluster, s.key, apiAccount), cipherclient.NewDPoPTransport
	key, credential := machineLogin(t, client, fleetPerson, host)
	enrollment, sessionKey := client.EnrollSession(t, key, credential, host+"-1")
	grant := client.RequestAgentSecret(t, sessionKey, enrollment, "the login's database is away", sharedSecret)
	if got := client.GrantValues(t, sessionKey, enrollment, grant)[sharedSecret]; got != sharedSecretValue {
		t.Errorf("the auth service released %s = %q, want %q", sharedSecret, got, sharedSecretValue)
	}
}

func (s *pathStand) connectAccount(t *testing.T, account string) error {
	t.Helper()
	return connectService(t, s.hub, natscred.ServiceUser, s.platformToken(t, account))
}

func (s *pathStand) requireEverybodyWithinAMinute(t *testing.T, since time.Time, p pathSession, what string) {
	t.Helper()
	testwait.Eventually(t, "the hub to admit the daemon "+what, func() bool { return s.connectAccount(t, loginDaemon) == nil })
	p.requireAdmittedOn(t, "native")
	if took := time.Since(since); took > time.Minute {
		t.Errorf("everybody was admitted %s %s, want one minute at most", took, what)
	}
}

const operatorAndDaemon = "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " daemon/-/*=" + loginDaemon

func TestTheAuthServiceStartsWhileTheLoginsDatabaseIsAway(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		readsStops        bool
		session, operator map[string]float64
	}{
		{"alone", false, map[string]float64{"token ok": 1, "path no_answer": 1}, map[string]float64{}},
		{"with-the-stop-read", true, map[string]float64{"token ok": 1, "stop_record no_answer": 1}, map[string]float64{"stop_record no_answer": 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			through, address, database := awayFrom(t, storetest.DatabaseURL(t))
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			settings := []string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + address, operatorAndDaemon}
			holdKey, holdPublic := holdKeyText(t)
			if row.readsStops {
				settings = append(settings, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+holdPublic)
			}
			through.route(database)
			s.start(t, settings)
			if row.readsStops {
				s.holdWriters(t, holdKey)
			}
			p := s.session(t, "ses_on_native")
			before, _, _ := p.token(t, s.brokers[0])
			p.admitted(t, before, "native").Close()
			if err := s.connectAccount(t, loginDaemon); err != nil {
				t.Fatalf("with the login's database there the hub refuses the daemon: %v", err)
			}

			through.route("")
			began := time.Now()
			s.start(t, settings)
			if took := time.Since(began); took < loginTurn {
				t.Errorf("a copy without its tables was at the hub after %s, want it to look for another one for %s first", took, loginTurn)
			}
			token, told, problem := p.token(t, s.brokers[0])
			if told != "" || problem != "try_again" {
				t.Errorf("a token names the path %q and the problem %q while the login's database is away, want none and try_again", told, problem)
			}
			for when, token := range map[string]string{"with a token from while the login's database is away": token, "with its token from before": before} {
				counted := s.reads(t)
				p.refused(t, token, when)
				s.requireCounted(t, "the refused session "+when, counted, row.session)
			}
			p.releasedToken(t, s.brokers[0])
			s.requireSecretReleased(t, "example-host")
			counted := s.reads(t)
			if err := s.connectAccount(t, loginDaemon); err == nil {
				t.Error("the hub admitted the daemon while the login's database is away, want the operator alone")
			}
			s.requireCounted(t, "the refused daemon", counted, map[string]float64{"label_key no_answer": 1})
			counted = s.reads(t)
			if err := s.connectAccount(t, pathOperator); err != nil {
				t.Errorf("the hub refused the operator while the login's database is away: %v", err)
			}
			s.requireCounted(t, "the admitted operator", counted, row.operator)

			through.route(database)
			s.requireEverybodyWithinAMinute(t, time.Now(), p, "after the login's database was back")
		})
	}
}

const migrationsLock = 8330001

func TestAFirstConnectionThatGoesSilentKeepsNobodyOutForLong(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		statement           []string
		poolsOpenBeforeThem bool
	}{
		"at-its-first-read":        {nil, true},
		"at-the-key-of-the-labels": {[]string{"select", "connection_label_key"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			login := &databaseReads{}
			loginURL := storetest.DatabaseURL(t)
			address, watch := login.relay(t, loginURL, 0), connectTo(t, loginURL)
			if row.poolsOpenBeforeThem {
				if _, err := watch.Exec(t.Context(), `select pg_advisory_lock($1)`, migrationsLock); err != nil {
					t.Fatal(err)
				}
			}
			first := login.hold(row.statement...)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			began := time.Now()
			s.brokers = []*brokerProcess{startBroker(t, brokerOptions{Binary: s.binary, Env: append(slices.Clone(s.env),
				offersNative, startsOnNative, "BROKER_SWEEP_SECONDS=60", config.NATSLoginDatabaseVariable+"="+address, operatorAndDaemon)})}
			testwait.Receive(t, "the first connection to the login's database to go silent", first.process)
			if row.poolsOpenBeforeThem {
				testwait.Until(t, "the paths' pool to be refused the statements on its 8 connections, since no table is made", func() (refused int, all bool) {
					refused = countRows(t, watch, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and query ~ 'session_(paths|lists)|nats_cuts'`)
					return refused, refused == 8
				})
				if _, err := watch.Exec(t.Context(), `select pg_advisory_unlock($1)`, migrationsLock); err != nil {
					t.Fatal(err)
				}
			}
			s.brokers[0].AwaitRecord(t, loginAnswering, nil)
			s.session(t, "ses_released").releasedToken(t, s.brokers[0])
			s.requireSecretReleased(t, "example-host")
			if err := s.connectAccount(t, pathOperator); err != nil {
				t.Errorf("the hub refused the operator after a start whose first connection went silent: %v", err)
			}
			testwait.WithinPolling(t, time.Minute, pathAskEvery, "the login's database to be ready", func() bool {
				return strings.Contains(s.brokers[0].Output.String(), `"state":"ready"`)
			})
			if _, trips := s.firstSignIn(t, login); trips != 4 {
				t.Errorf("the first sign-in took %d trips to a database whose tables were made after the start, want 4", trips)
			}
			s.requireEverybodyWithinAMinute(t, began, s.session(t, "ses_new"), "after a start whose first connection went silent")
			said := s.brokers[0].Output.String()
			if migrating, ready := strings.Index(said, `"state":"migrating"`), strings.Index(said, `"state":"ready"`); migrating < 0 || ready < migrating {
				t.Errorf("a start on an empty database logs no migration and then that the database is ready:\n%s", said)
			}
		})
	}
}

func (d *databaseReads) tripsUnused(t *testing.T) int64 {
	t.Helper()
	return testwait.Until(t, "a second without a trip to the login's database", func() (int64, bool) {
		before := d.trips.Load()
		testwait.Pause(1200 * time.Millisecond)
		return before, d.trips.Load() == before
	})
}

// tripsIn is the trips of a sign-in of p, and whether the hub admitted it at its first try: a slow
// machine can refuse one at the limit of its read, and the test then signs in again.
func (p pathSession) tripsIn(t *testing.T, login *databaseReads) (trips int64, atOnce bool) {
	t.Helper()
	token, _, problem := p.token(t, p.brokers[0])
	if problem != "" {
		t.Fatalf("the token of %s names the problem %q, want none", p.name, problem)
	}
	before, unread := login.tripsUnused(t), p.unreadPaths(t)
	p.admitted(t, token, "native").Close()
	return login.trips.Load() - before, p.unreadPaths(t) == unread
}

func (s *pathStand) firstSignIn(t *testing.T, login *databaseReads) (p pathSession, trips int64) {
	t.Helper()
	tries := 0
	trips = testwait.Until(t, "the first sign-in of a session that is in at its first try", func() (int64, bool) {
		tries++
		p = s.session(t, fmt.Sprintf("ses_first_%d", tries))
		return p.tripsIn(t, login)
	})
	return p, trips
}

func TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		readsTheHold  bool
		first, stored int64
	}{
		"without-the-hold": {false, 4, 2},
		"with-the-hold":    {true, 5, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			login := &databaseReads{}
			settings := []string{offersNative, startsOnNative, "BROKER_SWEEP_SECONDS=60", config.NATSLoginDatabaseVariable + "=" + login.relay(t, storetest.DatabaseURL(t), 0)}
			holdKey, holdPublic := holdKeyText(t)
			if row.readsTheHold {
				settings = append(settings, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+holdPublic)
			}
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			s.start(t, settings)
			if row.readsTheHold {
				s.holdWriters(t, holdKey)
			}
			s.start(t, settings)
			p, trips := s.firstSignIn(t, login)
			if trips != row.first {
				t.Errorf("the first sign-in took %d trips to the login's database, want %d", trips, row.first)
			}
			trips = testwait.Until(t, "a sign-in with a stored path that is in at its first try", func() (int64, bool) {
				s.start(t, settings)
				return p.tripsIn(t, login)
			})
			if trips != row.stored {
				t.Errorf("a sign-in with a stored path took %d trips to the login's database, want %d", trips, row.stored)
			}
		})
	}
}

func TestEachSilentConnectionToTheLoginsDatabaseRefusesOneSignInAtMost(t *testing.T) {
	t.Parallel()
	const poolSize = 4
	login := &databaseReads{}
	holdKey, holdPublic := holdKeyText(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	s.start(t, []string{
		offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + login.relay(t, storetest.DatabaseURL(t), 0),
		"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic,
		fmt.Sprintf("BROKER_NATS_HOLD_POOL_SIZE=%d", poolSize), fmt.Sprintf("BROKER_NATS_PATH_POOL_SIZE=%d", poolSize),
	})
	s.holdWriters(t, holdKey)
	sessions, tokens := make([]pathSession, 1+3*poolSize), map[string]string{}
	for i := range sessions {
		sessions[i] = s.session(t, fmt.Sprintf("ses_%d", i))
		tokens[sessions[i].name], _, _ = sessions[i].token(t, s.brokers[0])
	}
	inAfterASilence := func(groups ...[]pathSession) (refused int) {
		login.tripsUnused(t)
		silenced := login.silenceEachOpenConnection()
		if len(silenced) < 2*poolSize {
			t.Fatalf("%d connections to the login's database were open, want the %d of both pools", len(silenced), 2*poolSize)
		}
		began := time.Now()
		for _, together := range groups {
			for len(together) > 0 {
				var answers []<-chan signedIn
				for _, p := range together {
					answers = append(answers, p.signInMeanwhile(tokens[p.name]))
				}
				var out []pathSession
				for i, p := range together {
					in := testwait.Receive(t, "the hub's answer to "+p.name, answers[i])
					if in.err == nil {
						in.conn.Close()
						continue
					}
					p.requireRefused(t, in, "on a silent connection to the login's database")
					out = append(out, p)
				}
				refused += len(out)
				if since := time.Since(began); len(out) > 0 && since > time.Minute {
					t.Fatalf("%d of %d sessions were still refused %s after the connections went silent, want everybody in within one minute", len(out), len(together), since)
				}
				if together = out; len(together) > 0 {
					testwait.Pause(time.Second)
				}
			}
		}
		for _, silent := range silenced {
			if asked := silent.asked.Load(); asked > 1 {
				t.Errorf("a silent connection to the login's database was asked %d times, want once at most", asked)
			}
		}
		t.Logf("everybody was in after %s and %d refused sign-ins", time.Since(began), refused)
		return refused
	}
	if refused := inAfterASilence(sessions[:1], sessions[1:1+poolSize]); refused == 0 || refused > 4*poolSize {
		t.Errorf("the hub refused %d sign-ins over %d silent connections, want one at least, and at most two for each: one, and a slow read", refused, 2*poolSize)
	}
	inAfterASilence(sessions[1+poolSize:])
}

// slowAtASignInsTables passes each connection on, and holds the first message that names a table of a sign-in for wait.
func slowAtASignInsTables(wait time.Duration) func(ctx context.Context, client, server net.Conn) {
	return func(ctx context.Context, client, server net.Conn) {
		go func() {
			defer client.Close()
			_, _ = io.Copy(client, server)
		}()
		slowed := false
		sent := make([]byte, 64<<10)
		for {
			n, err := client.Read(sent)
			if err != nil {
				return
			}
			if !slowed && (bytes.Contains(sent[:n], []byte("session_paths")) || bytes.Contains(sent[:n], []byte("nats_hold")) || bytes.Contains(sent[:n], []byte("nats_ended"))) {
				slowed = true
				if clock.Real().Sleep(ctx, wait) != nil {
					return
				}
			}
			if _, err := server.Write(sent[:n]); err != nil {
				return
			}
		}
	}
}

// preparedStatements is what a copy prepared on each of its connections that are open. PostgreSQL shows only the last
// statement of a connection, and a later one of any kind hides the pool that the connection belongs to.
type preparedStatements struct {
	mu   sync.Mutex
	open map[net.Conn][]string
}

func (p *preparedStatements) relay(t *testing.T, databaseURL string) string {
	t.Helper()
	throughARelay, _ := storetest.Relay(t, databaseURL, "disable", p.pass)
	return throughARelay
}

func (p *preparedStatements) pass(_ context.Context, client, server net.Conn) {
	go func() {
		defer client.Close()
		_, _ = io.Copy(client, server)
	}()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.open, client)
	}()
	in := bufio.NewReader(client)
	for message, err := postgresMessage(in, false); err == nil; message, err = postgresMessage(in, true) {
		if message[0] == 'P' {
			_, rest, _ := bytes.Cut(message[5:], []byte{0})
			statement, _, _ := bytes.Cut(rest, []byte{0})
			p.add(client, string(statement))
		}
		if _, err := server.Write(message); err != nil {
			return
		}
	}
}

func (p *preparedStatements) add(conn net.Conn, statement string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open == nil {
		p.open = map[net.Conn][]string{}
	}
	p.open[conn] = append(p.open[conn], statement)
}

func (p *preparedStatements) connections(of func(statements []string) bool) (count int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, statements := range p.open {
		if of(statements) {
			count++
		}
	}
	return count
}

func hasEach(wanted []string) func(statements []string) bool {
	return func(statements []string) bool {
		return !slices.ContainsFunc(wanted, func(statement string) bool { return !slices.Contains(statements, statement) })
	}
}

func deletesPathsOrLists(statements []string) bool {
	return slices.ContainsFunc(statements, func(statement string) bool {
		return strings.Contains(statement, "delete from ") && (strings.Contains(statement, "session_paths") || strings.Contains(statement, "session_lists"))
	})
}

// preparedBy is the statements that a pool with ready prepares on each of its connections, once the tables are made.
func preparedBy(t *testing.T, databaseURL string, ready func(schema string) func(context.Context, *pgx.Conn) error) []string {
	t.Helper()
	conn := connectTo(t, databaseURL)
	var schema string
	if err := conn.QueryRow(t.Context(), `select current_schema()`, pgx.QueryExecModeExec).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the tables of a sign-in to be made", func() (string, bool) {
		err := ready(schema)(t.Context(), conn)
		return fmt.Sprint(err), err == nil
	})
	rows, err := conn.Query(t.Context(), `select statement from pg_prepared_statements`, pgx.QueryExecModeExec)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(statements) == 0 {
		t.Fatalf("a pool prepares %d statements on a connection, %v, want one at least", len(statements), err)
	}
	return statements
}

func TestACopyOpensThePoolsOfASignInWholeOnlyForAHub(t *testing.T) {
	t.Parallel()
	type opened struct{ paths, holds, ends int }
	readsTheHold := func(schema string) func(context.Context, *pgx.Conn) error {
		return natshold.Store{Schema: schema}.PrepareRead
	}
	readsTheEnds := func(schema string) func(context.Context, *pgx.Conn) error {
		return ends.Store{Schema: schema}.PrepareIsEnded
	}
	_, holdPublic := holdKeyText(t)
	sizes := []string{"BROKER_NATS_PATH_POOL_SIZE=3", "BROKER_NATS_HOLD_POOL_SIZE=4"}
	t.Run("a-hub", func(t *testing.T) {
		t.Parallel()
		loginURL, prepared := storetest.DatabaseURL(t), &preparedStatements{}
		s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
		s.start(t, slices.Concat(sizes, []string{offersNative, config.NATSLoginDatabaseVariable + "=" + prepared.relay(t, loginURL),
			"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic}))
		ofASignIn, ofTheHold, ofTheEnds := preparedBy(t, loginURL, preparesASignIn), preparedBy(t, loginURL, readsTheHold), preparedBy(t, loginURL, readsTheEnds)
		testwait.Until(t, "the pools to have the 3 and 4 connections of their settings before a sign-in, and none for the ended pods where no connection is cut", func() (opened, bool) {
			now := opened{prepared.connections(hasEach(ofASignIn)), prepared.connections(hasEach(ofTheHold)), prepared.connections(hasEach(ofTheEnds))}
			return now, now == opened{3, 4, 0}
		})
	})
	const opening = 2 * time.Second
	for name, tables := range map[string]struct {
		setting string
		slow    func(ctx context.Context, client, server net.Conn)
	}{
		"a-hub-before-its-first-sign-in": {config.NATSLoginDatabaseVariable, func(ctx context.Context, client, server net.Conn) {
			if clock.Real().Sleep(ctx, opening) == nil {
				(&databaseReads{}).pass(ctx, 0, client, server)
			}
		}},
		"a-hub-on-the-auth-services-database-before-its-first-sign-in": {"BROKER_DATABASE_URL", slowAtASignInsTables(opening)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tablesURL, prepared := storetest.DatabaseURL(t), &preparedStatements{}
			slowToOpen, _ := storetest.Relay(t, prepared.relay(t, tablesURL), "disable", tables.slow)
			holdKey, holdPublic := holdKeyText(t)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			cuts := s.cuts(t)
			settings := func(tablesURL string) []string {
				return slices.Concat(cuts, []string{offersNative, startsOnNative, tables.setting + "=" + tablesURL,
					"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic})
			}
			s.start(t, settings(tablesURL))
			s.holdWriters(t, holdKey)
			p := s.session(t, "ses_first")

			s.start(t, settings(slowToOpen))
			if readEnds := prepared.connections(hasEach(preparedBy(t, tablesURL, readsTheEnds))); readEnds != endsPoolSize {
				t.Errorf("a copy that serves has %d open connections for the read of the ended pods and accounts, want all %d, on a database that opens a connection in %s", readEnds, endsPoolSize, opening)
			}
			if !s.operatorMayWrite(t) {
				t.Errorf("the operator who signs in first after a start has no right to write at the hub during a stop, on a database that opens a connection in %s", opening)
			}
			if _, told, problem := p.token(t, s.brokers[0]); told != "native" || problem != "" {
				t.Errorf("the first token after a start names the path %q and the problem %q, want native and none, on a database that opens a connection in %s", told, problem, opening)
			}
		})
	}
	for name, settings := range map[string][]string{
		"no-hub":                         nil,
		"no-hub-with-the-paths-settings": {offersNative, "BROKER_NATS_NATIVE_SESSIONS=ses_named", "BROKER_NATS_NEW_SESSION_PATH=legacy", namesPrograms},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, prepared := newPathStandOn(t, storetest.URL(t), pathBuild("7s")), &preparedStatements{}
			s.startWithoutAHub(t, append(slices.Clone(settings), "BROKER_DATABASE_URL="+prepared.relay(t, s.databaseURL))...)
			testwait.Until(t, "the copy to delete old paths and lists, which it begins after it has opened its pools", func() (int, bool) {
				deleting := prepared.connections(deletesPathsOrLists)
				return deleting, deleting > 0
			})
			testwait.Pause(time.Second)
			pools := opened{prepared.connections(hasEach(preparedBy(t, s.databaseURL, preparesASignIn))), prepared.connections(hasEach(preparedBy(t, s.databaseURL, readsTheHold))),
				prepared.connections(hasEach(preparedBy(t, s.databaseURL, readsTheEnds)))}
			if deleting := prepared.connections(deletesPathsOrLists); pools != (opened{}) || deleting > 2 {
				t.Errorf("a copy that serves no hub keeps %d connections for a sign-in, %d for the hold and %d for the ended pods, and deletes old paths and lists on %d, want none, none, none and at most two", pools.paths, pools.holds, pools.ends, deleting)
			}
		})
	}
}

// cuts is the settings of a copy that also ends connections at the hub, for which it opens a pool of its own.
func (s *pathStand) cuts(t *testing.T) []string {
	t.Helper()
	return []string{operatorAndDaemon + " connection-cut/-/*=" + cutBroker, "BROKER_NATS_SERVER_NAMES=example-hub-0",
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n"))}
}

const namesPrograms = "BROKER_NATS_NATIVE_INSTALL=" + pathInstall

func (s *pathStand) envWithoutAHub(settings ...string) []string {
	env := slices.DeleteFunc(slices.Clone(s.env), func(setting string) bool { return strings.HasPrefix(setting, "BROKER_NATS_") })
	return append(env, settings...)
}

func (s *pathStand) startWithoutAHub(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: s.binary, Env: s.envWithoutAHub(settings...)})
}

func (p pathSession) requireToldAlike(t *testing.T, want, problem string, copies ...*brokerProcess) (tokens []string) {
	t.Helper()
	for i, broker := range copies {
		token, told, why := p.token(t, broker)
		if told != want || why != problem {
			t.Errorf("%s gives %s a token with the path %q and the problem %q, want %q and %q", []string{"a copy without a hub", "a copy at the hub"}[i], p.name, told, why, want, problem)
		}
		tokens = append(tokens, token)
	}
	return tokens
}

func TestACopyWithoutAHubTellsEachSessionThePathThatACopyAtTheHubTells(t *testing.T) {
	t.Parallel()
	loginURL := storetest.DatabaseURL(t)
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	ownTables := config.NATSLoginDatabaseVariable + "=" + loginURL
	namesTheHub := "BROKER_EXCHANGE_INTROSPECTORS=" + listedAccount + "=" + listenerAccount + "," + config.NATSAuthReaderWord
	s.start(t, []string{offersNative, startsOnNative, ownTables, namesTheHub})
	alone := s.startWithoutAHub(t, offersNative, startsOnNative, namesPrograms, ownTables, namesTheHub)
	fresh, stored, moved := s.session(t, "ses_new"), s.session(t, "ses_with_a_stored_path"), s.session(t, "ses_moved")
	if status, answer := s.ask(t, stored.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK {
		t.Fatalf("the operator's step = %d %v, want 200", status, answer)
	}
	moved.requireAdmittedOn(t, "native")
	s.move(t, moved.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})

	login, own := connectTo(t, loginURL), connectTo(t, s.databaseURL)
	for _, row := range []struct {
		name, want string
		session    pathSession
	}{
		{"new", "native", fresh}, {"with-a-stored-path", "legacy", stored}, {"moved", "legacy", moved},
		{"whose-entry-names-the-hub", "native", s.sessionOf(t, listedAccount, "ses_whose_entry_names_the_hub")},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, token := range row.session.requireToldAlike(t, row.want, "", alone, s.brokers[0]) {
				row.session.admitted(t, token, row.want).Close()
			}
			if got := rowsOf(t, own, "session_paths"); got != 0 {
				t.Errorf("the auth service's own database holds %d paths, want none", got)
			}
			if got := countRows(t, login, `select count(*) from session_paths where session = $1 and path = $2`, row.session.name, row.want); got != 1 {
				t.Errorf("the login's database holds %d rows with the path %s of %s, want 1", got, row.want, row.session.name)
			}
		})
	}

	t.Run("that-a-listener-serves", func(t *testing.T) {
		p := s.session(t, "ses_that_a_listener_serves")
		if got, want := s.storedPathOf(t, alone, p.releasedToken(t, alone), oauthwire.FormServesLegacy), (storedPathAnswer{path: "legacy"}); got != want {
			t.Errorf("the listener that serves the session is answered %+v, want %+v", got, want)
		}
		stored := countRows(t, login, `select count(*) from session_paths where session = $1 and path = 'legacy'`, p.name)
		if inOwn := rowsOf(t, own, "session_paths"); stored != 1 || inOwn != 0 {
			t.Errorf("the login's database holds %d rows and the auth service's own %d, want 1 and none", stored, inOwn)
		}
	})
	t.Run("with-a-held-list", func(t *testing.T) {
		p := s.session(t, "ses_with_a_held_list")
		p.holdListForAnHour(t, login)
		p.requireToldAlike(t, "native", "", alone, s.brokers[0])
		if _, err := login.Exec(t.Context(), `update session_lists set projects = $2 where session = $1`, p.name, []string{otherProject}); err != nil {
			t.Fatal(err)
		}
		for i, broker := range []*brokerProcess{alone, s.brokers[0]} {
			token := p.tokenWithAnotherList(t, broker, sessionlist.DiffersInProjects)
			want := storedPathAnswer{path: "native", problem: "another_list", differs: sessionlist.DiffersInProjects}
			if got := s.storedPathOf(t, broker, token); got != want {
				t.Errorf("copy %d answers the listener %+v, want %+v", i, got, want)
			}
		}
		if got := rowsOf(t, own, "session_lists"); got != 0 {
			t.Errorf("the auth service's own database holds %d lists, want none", got)
		}
	})
	t.Run("an-older-program", func(t *testing.T) {
		token, told, problem := fresh.tokenFor(t, alone, with(fresh.form(t), oauthwire.FormPaths, "legacy"))
		if told != "native" || problem != "program_too_old" {
			t.Errorf("a program that runs legacy alone is told the path %q and the problem %q, want native and program_too_old", told, problem)
		}
		if got, want := s.storedPathOf(t, alone, token), (storedPathAnswer{path: "native", problem: "program_too_old", install: pathInstall}); got != want {
			t.Errorf("the listener asks for the stored path and is answered %+v, want %+v", got, want)
		}
	})
	t.Run("not-offered", func(t *testing.T) {
		s.session(t, "ses_new_without_an_offer").requireToldAlike(t, "legacy", "", s.startWithoutAHub(t, ownTables))
	})
}

func TestDuringARestoreACopyWithoutAHubAnswersAsACopyAtTheHub(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	settings := []string{restores, config.NATSLoginDatabaseVariable + "=" + storetest.DatabaseURL(t)}
	s.start(t, settings)
	copies := []*brokerProcess{s.startWithoutAHub(t, settings...), s.brokers[0]}
	for _, row := range []struct {
		name  string
		asked pathAsked
	}{
		{name: "new"},
		{"with-a-stored-path", pathAsked{From: "any", To: "native"}},
		{"moved", pathAsked{Transfer: moveID(1), From: "any", To: "native", Place: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := s.session(t, "ses_"+row.name)
			if row.asked.From != "" {
				if status, answer := s.ask(t, p.name, row.asked); status != http.StatusOK || answer["path"] != row.asked.To {
					t.Fatalf("the path that the operator sets = %d %v, want 200 with %s", status, answer, row.asked.To)
				}
			}
			tokens := p.requireToldAlike(t, "", "try_again", copies...)
			for i, broker := range copies {
				if got, want := s.storedPathOf(t, broker, tokens[i]), (storedPathAnswer{path: "unknown", problem: "try_again"}); got != want {
					t.Errorf("copy %d answers the listener %+v, want %+v", i, got, want)
				}
				p.releasedToken(t, broker)
			}
		})
	}
}

func TestACopyWithoutAHubRefusesToStart(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	key := s.env[slices.IndexFunc(s.env, func(setting string) bool { return strings.HasPrefix(setting, "BROKER_NATS_ISSUER_SEED_FILE=") })]
	for name, row := range map[string]struct {
		settings []string
		names    string
	}{
		"with-paths-that-do-not-go-together":          {[]string{offersNative}, "BROKER_NATS_NATIVE_INSTALL"},
		"with-the-paths-and-a-key-of-the-hubs-logins": {[]string{offersNative, namesPrograms, key}, "BROKER_NATS_URLS is not"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			exit, out := startRefusedBroker(t, s.binary, s.envWithoutAHub(row.settings...))
			refusals := recordsWith(out, "broker: fatal", nil)
			if exit == 0 || len(refusals) != 1 || !strings.Contains(fmt.Sprint(refusals[0]["error"]), row.names) {
				t.Errorf("the start exited %d with %v, want a refusal that says %q", exit, refusals, row.names)
			}
		})
	}
}

func TestAStartKeepsTheRowsOfAStopFromBeforeTheLoginsOwnList(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	before, err := store.Open(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	if err := before.Migrate(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	holdKey, holdPublic := holdKeyText(t)
	row := natshold.Row{Gen: 1, Phase: "released", Reason: "from before", UpdatedBy: pathOperator, SignedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if row.Sig, err = signedrecord.Sign(holdKey, signedrecord.HoldRow(row.Gen, row.Phase, row.HoldID, row.SignedAt)); err != nil {
		t.Fatal(err)
	}
	holds := natshold.Store{Pool: before.Pool, Schema: "public"}
	stored, err := holds.Restore(t.Context(), row, natshold.RestoreJudge{
		Trust: func(*natshold.LogEntry) error { return nil },
		Admit: func([]natshold.LogEntry, []natshold.Record, natshold.Row) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	s := newPathStandOn(t, databaseURL, pathBuild("7s"))
	s.start(t, []string{offersNative, startsOnNative, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic})
	s.session(t, "ses_new").requireAdmittedOn(t, "native")
	if got, err := holds.RowSnapshot(t.Context()); err != nil || got.Row == nil || !got.Row.SignedAt.Equal(stored.SignedAt) || got.Row.Reason != stored.Reason {
		t.Errorf("after the start the stop's row is %+v (%v), want %+v", got.Row, err, stored)
	}
}

const (
	recordsAnother  = `insert into nats_login_schema_migrations (version, name, checksum) values (9001, '9001_another_branch.up.sql', repeat('ab', 32))`
	namesTheRefusal = "9001_another_branch.up.sql"
)

func TestAStartRefusesALoginDatabaseThatRecordsOtherMigrations(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ recordedBefore, anotherServes bool }{
		"recorded-before-the-start":            {recordedBefore: true},
		"recorded-after-no-copy-served":        {},
		"recorded-after-another-copy-served":   {anotherServes: true},
		"recorded-before-with-another-serving": {recordedBefore: true, anotherServes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loginURL := storetest.URL(t)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			settings := []string{operatorAndDaemon, config.NATSLoginDatabaseVariable + "=" + loginURL}
			if row.anotherServes {
				s.start(t, settings)
				s.awaitServing(t, 1)
			}
			conn := connectTo(t, loginURL)
			if row.recordedBefore {
				if _, err := conn.Exec(t.Context(), recordsAnother); err != nil {
					t.Fatal(err)
				}
			}
			held, err := conn.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Rollback(context.WithoutCancel(t.Context())) }()
			if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock($1)`, migrationsLock); err != nil {
				t.Fatal(err)
			}
			broker := s.startWaiting(t, append(settings, laterRelease(t, loginChange))...)
			if !row.recordedBefore {
				if row.anotherServes {
					requireStaysOut(t, ninetySeconds, "before its migrations could refuse the database, while another one serves", func() {}, broker)
				} else {
					broker.AwaitRecord(t, loginAnswering, nil)
				}
				if _, err := held.Exec(t.Context(), recordsAnother); err != nil {
					t.Fatal(err)
				}
				if err := held.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Receive(t, "the refused copy to end", broker.Exited)
			exit, refusals := broker.Cmd.ProcessState.ExitCode(), recordsWith(broker.Log(), "broker: fatal", nil)
			if exit == 0 || len(refusals) != 1 {
				t.Fatalf("the start exited %d with %d fatal lines, want a refusal:\n%s", exit, len(refusals), broker.Log())
			}
			if refusal := fmt.Sprint(refusals[0]["error"]); !strings.Contains(refusal, "NATS login") || !strings.Contains(refusal, namesTheRefusal) {
				t.Errorf("the start was refused with %q, want the login's tables and the other migration's name", refusal)
			}
			if row.recordedBefore && len(recordsWith(broker.Log(), loginAnswering, nil)) > 0 {
				t.Error("the copy joined the hub before the refusal that its database held from the start")
			}
			if row.anotherServes {
				s.requireOperatorAndSecret(t, "example-host")
			}
		})
	}
}

func TestARefusalAfterTheLoginsDatabaseWasAwayEndsNoCopyThatServes(t *testing.T) {
	t.Parallel()
	loginURL := storetest.URL(t)
	if _, err := connectTo(t, loginURL).Exec(t.Context(), recordsAnother); err != nil {
		t.Fatal(err)
	}
	through, address, database := awayFrom(t, loginURL)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	s.start(t, []string{operatorAndDaemon, config.NATSLoginDatabaseVariable + "=" + address, laterRelease(t, loginChange)})
	through.route(database)
	testwait.Eventually(t, "the copy to log the refusal", func() bool { return strings.Contains(s.brokers[0].Log(), namesTheRefusal) })
	testwait.Pause(time.Second)
	if err := s.connectAccount(t, pathOperator); err != nil {
		t.Errorf("the hub refused the operator after the login's database came back with another build's migration: %v", err)
	}
	s.requireSecretReleased(t, "example-host")
}

func TestANewCopyStaysOutWhileACopyOfTheReleaseBeforeServes(t *testing.T) {
	t.Parallel()
	loginURL := storetest.DatabaseURL(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	release, settings := s.binary, []string{offersNative, startsOnNative, operatorAndDaemon, config.NATSLoginDatabaseVariable + "=" + loginURL}
	s.runs(t, releaseBefore(t))
	s.start(t, settings)
	s.awaitServing(t, 1)
	p := s.session(t, "ses_during")
	p.requireAdmittedOn(t, "native")

	free := holdTable(t, loginURL, `select from session_path_changes`)
	s.runs(t, release)
	broker := s.startWaiting(t, append(settings, laterRelease(t, loginChange))...)
	requireStaysOut(t, ninetySeconds, "while a copy of the release before serves", func() { p.requireAdmittedOn(t, "native") }, broker)
	free()
	broker.AwaitRecord(t, loginAnswering, nil)
	if !loginChange.made(t, connectTo(t, loginURL)) {
		t.Error("the new copy joined the hub before it had changed the tables")
	}
}

func (s *pathStand) holdClient(t *testing.T, broker *brokerProcess, key ed25519.PrivateKey) *holdrecord.Client {
	t.Helper()
	client, err := holdrecord.New(holdrecord.Config{
		BrokerURL: "http://" + broker.Addr, HTTP: brokerHTTP,
		Token:      func(context.Context) (string, error) { return s.operatorToken(t), nil },
		SigningKey: key, VerifyKeys: []ed25519.PublicKey{key.Public().(ed25519.PublicKey)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

const loginStop = "restore-1"

func stopWriters(t *testing.T, client *holdrecord.Client) holdrecord.Row {
	t.Helper()
	ctx := testwait.Context(t)
	before, err := client.Row(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := client.MoveRow(ctx, before.Gen, natsgrant.OperatorPhasePrepare, loginStop, "a restore")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.StartJournal(ctx, loginStop, holdrecord.WorkflowStreamsCensus, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Admit(ctx, loginStop, holdrecord.Request{Command: holdrecord.CommandSet}, nil); err != nil {
		t.Fatal(err)
	}
	held, err := client.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseHeld, loginStop, "a restore")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.AppendDone(ctx, loginStop, holdrecord.CommandSet, nil); err != nil {
		t.Fatal(err)
	}
	return held
}

func endStop(t *testing.T, client *holdrecord.Client) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := client.Admit(ctx, loginStop, holdrecord.Request{Command: "streams census"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.AppendDone(ctx, loginStop, "streams census", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Admit(ctx, loginStop, holdrecord.Request{Command: holdrecord.CommandRelease}, nil); err != nil {
		t.Fatal(err)
	}
	held, err := client.Row(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, loginStop, "the restore ended"); err != nil {
		t.Fatal(err)
	}
	if err := client.AppendDone(ctx, loginStop, holdrecord.CommandRelease, nil); err != nil {
		t.Fatal(err)
	}
}

func (s *pathStand) operatorMayWrite(t *testing.T) bool {
	t.Helper()
	operator, err := nats.Connect(s.hub, nats.UserInfo(natscred.ServiceUser, s.operatorToken(t)), nats.CustomInboxPrefix(natsgrant.OperatorInbox),
		nats.NoReconnect(), nats.Timeout(10*time.Second))
	if err != nil {
		t.Fatalf("the hub refused the operator: %v", err)
	}
	defer operator.Close()
	if err := operator.Publish("$JS.API.STREAM.CREATE."+natsgrant.HoldBarrierStream, nil); err != nil {
		t.Fatal(err)
	}
	if err := operator.FlushTimeout(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	refusal := operator.LastError()
	if refusal != nil && !strings.Contains(refusal.Error(), natsgrant.HoldBarrierStream) {
		t.Fatalf("the operator's write ended with %v, want the hub's word on its right", refusal)
	}
	return refusal == nil
}

func TestACopyWithoutItsHubTakesTheOperatorsRequests(t *testing.T) {
	t.Parallel()
	for name, heldInTheBackup := range map[string]bool{"a-new-database": false, "a-backup-taken-while-a-stop-was-held": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holdKey, holdPublic := holdKeyText(t)
			loginURL := storetest.DatabaseURL(t)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			settings := []string{config.NATSLoginDatabaseVariable + "=" + loginURL,
				"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic}
			alone := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings, []string{restores, "BROKER_NATS_URLS=nats://127.0.0.1:1"})})
			testwait.Until(t, "GET /healthz of a copy whose hub does not answer to be 200", func() (int, bool) {
				status := statusOf(t, http.MethodGet, "http://"+alone.Addr+"/healthz")
				return status, status == http.StatusOK
			})
			operator := s.holdClient(t, alone, holdKey)
			if err := operator.Bootstrap(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			held := stopWriters(t, operator)
			if heldInTheBackup {
				login := connectTo(t, loginURL)
				if _, err := login.Exec(t.Context(), `delete from nats_hold`); err != nil {
					t.Fatal(err)
				}
				operator = s.holdClient(t, alone, holdKey)
				var refused *holdrecord.RouteError
				if row, err := operator.RestoreRow(testwait.Context(t), held.Gen+1, natsgrant.OperatorPhaseReleased, "", "a restore"); !errors.As(err, &refused) || refused.Code != "bad_transition" {
					t.Fatalf("released restored after a stop that has not ended = %+v, %v, want the refusal bad_transition", row, err)
				}
				if _, err := operator.RestoreRow(testwait.Context(t), held.Gen+1, natsgrant.OperatorPhaseHeld, loginStop, "a restore"); err != nil {
					t.Fatalf("the stop held again under its own id: %v", err)
				}
			}

			s.start(t, append(settings, offersNative))
			p := s.session(t, "ses_restored")
			if !s.operatorMayWrite(t) {
				t.Error("the operator has no right to write at the hub while the stop that the other copy took holds")
			}
			endStop(t, operator)
			if s.operatorMayWrite(t) {
				t.Error("the operator still has the right to write at the hub after the other copy ended the stop")
			}
			p.requireAdmittedOn(t, "legacy")
			if status, answer := s.askOf(t, alone, p.name, pathAsked{Transfer: moveID(1), From: "any", To: "native", Place: 13}); status != http.StatusOK {
				t.Fatalf("the path that the operator sets = %d %v, want 200", status, answer)
			}
			p.requireAdmittedOn(t, "native")
		})
	}
}

const commitCanStandStill = `create function example_stands_still() returns trigger language plpgsql as $$ begin
		perform set_config('lock_timeout', '0', true);
		perform pg_advisory_xact_lock_shared(hashtext(tg_table_schema));
		return null;
	end $$`

func (s *cutStand) standEveryCommitStill(t *testing.T) (holder pgx.Tx) {
	t.Helper()
	exec := func(statement string) {
		t.Helper()
		if _, err := s.db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(commitCanStandStill)
	rows, err := s.db.Query(t.Context(), `select oid::regclass::text from pg_class where relkind = 'r' and relnamespace = current_schema()::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Contains(tables, "session_lists") || !slices.Contains(tables, "nats_cuts") {
		t.Fatalf("the tables whose commits are to stand still are %v (%v), want all of the auth service's", tables, err)
	}
	for _, table := range tables {
		exec(`create constraint trigger example_stands_still after insert or update or delete on ` + table + `
			deferrable initially deferred for each row execute function example_stands_still()`)
	}
	holder, err = s.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext(current_schema()))`); err != nil {
		t.Fatal(err)
	}
	return holder
}

func TestAServiceSignsInWhileEveryCommitStandsStill(t *testing.T) {
	t.Parallel()
	s := newCutStand(t)
	p, token := s.legacySession(t, "ses_waits")
	holder := s.standEveryCommitStill(t)
	waits := p.signInMeanwhile(token)
	storetest.AwaitLockWaiters(t, s.db, holder, 1)
	for _, hub := range s.hubs {
		requireServiceIn(t, hub.URL(), s.podToken(t, "pod-of-a-service"), "a service at "+hub.Name()+" while every commit stands still")
	}
	if err := holder.Rollback(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if in := testwait.Receive(t, "the hub's answer to the session whose commit stood still", waits); in.err == nil {
		in.conn.Close()
	}
}
