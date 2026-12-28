//go:build unix

package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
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

func countRows(t *testing.T, conn *pgx.Conn, query string) int {
	t.Helper()
	var rows int
	if err := conn.QueryRow(t.Context(), query).Scan(&rows); err != nil {
		t.Fatal(err)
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
	p.requireAdmittedOn(t, "native")
	s.moved(t, p.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})
	if status, answer := s.ask(t, p.name, pathAsked{Transfer: moveID(2), From: "native", To: "legacy"}); status != http.StatusConflict {
		t.Fatalf("a move from a path that the session left = %d %v, want 409", status, answer)
	}

	login, broker := connectTo(t, loginURL), connectTo(t, s.databaseURL)
	for table, want := range map[string]int{
		"nats_hold": 1, "nats_hold_log": 3, "connection_label_key": 1,
		"session_paths": 1, "session_path_changes": 1, "session_path_refusals": 1, "nats_login_schema_migrations": 2,
	} {
		if got := rowsOf(t, login, table); got != want {
			t.Errorf("the login's database holds %d rows of %s, want %d", got, table, want)
		}
		if got := rowsOf(t, broker, table); got != 0 {
			t.Errorf("the auth service's own database holds %d rows of %s, want none", got, table)
		}
	}

	if _, err := login.Exec(t.Context(), `insert into session_paths (session, path, link, set_at, used_at) values
		('ses_away', 'legacy', repeat('ab', 32), now() - interval '40 days', now() - interval '32 days'),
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

// awayFrom is the login's address through a forwarder that has no way to the database until it gets a
// route.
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

func TestTheAuthServiceStartsWhileTheLoginsDatabaseIsAway(t *testing.T) {
	t.Parallel()
	through, address, database := awayFrom(t, storetest.DatabaseURL(t))
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	settings := []string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + address,
		"BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " daemon/-/*=" + loginDaemon}
	service := func(subject string) error {
		return connectService(t, s.hub, natscred.ServiceUser, s.hubToken(t, subject))
	}
	through.route(database)
	s.start(t, settings)
	p := s.session(t, "ses_on_native")
	before, _, _ := p.token(t, s.brokers[0])
	p.admitted(t, before, "native").Close()
	if err := service(loginDaemon); err != nil {
		t.Fatalf("with the login's database there the hub refuses the daemon: %v", err)
	}

	through.route("")
	s.start(t, settings)
	token, told, problem := p.token(t, s.brokers[0])
	if told != "" || problem != "try_again" {
		t.Errorf("a token names the path %q and the problem %q while the login's database is away, want none and try_again", told, problem)
	}
	p.refused(t, token, "with a token from while the login's database is away")
	p.refused(t, before, "with its token from before")
	p.releasedToken(t, s.brokers[0])
	s.requireSecretReleased(t, "example-host")
	if err := service(loginDaemon); err == nil {
		t.Error("the hub admitted the daemon while the login's database is away, want the operator alone")
	}
	if err := service(pathOperator); err != nil {
		t.Errorf("the hub refused the operator while the login's database is away: %v", err)
	}

	through.route(database)
	back := time.Now()
	testwait.Until(t, "the hub to admit the daemon again", func() (string, bool) {
		err := service(loginDaemon)
		return fmt.Sprint(err), err == nil
	})
	p.requireAdmittedOn(t, "native")
	if took := time.Since(back); took > time.Minute {
		t.Errorf("everybody was admitted again %s after the login's database was back, want one minute at most", took)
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
	if got, found, err := holds.Row(t.Context()); err != nil || !found || !got.SignedAt.Equal(stored.SignedAt) || got.Reason != stored.Reason {
		t.Errorf("after the start the stop's row is %+v (found %t, %v), want %+v", got, found, err, stored)
	}
}

func TestAStartRefusesALoginDatabaseThatRecordsOtherMigrations(t *testing.T) {
	t.Parallel()
	loginURL := storetest.URL(t)
	conn := connectTo(t, loginURL)
	if _, err := conn.Exec(t.Context(), `update nats_login_schema_migrations set name = '0001_another_branch.up.sql' where version = 1`); err != nil {
		t.Fatal(err)
	}
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	exit, out := startRefusedBroker(t, s.binary, append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL))
	refusals := recordsWith(out, "broker: fatal", nil)
	if exit == 0 || len(refusals) != 1 {
		t.Fatalf("the start exited %d with %d fatal lines, want a refusal:\n%s", exit, len(refusals), out)
	}
	if refusal := fmt.Sprint(refusals[0]["error"]); !strings.Contains(refusal, "NATS login") || !strings.Contains(refusal, "0001_another_branch.up.sql") {
		t.Errorf("the start was refused with %q, want the login's tables and the other migration's name", refusal)
	}
}

// holdClient is the operator's client of the writers' hold in a process that has just started.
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

// stopWriters holds the writers by the steps of the operator's `hold set`.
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

// endStop frees the writers by the steps of the operator's `hold release`.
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

// operatorMayWrite is whether the operator's new login has the right of a held stop: to create the
// stream of the hold's barrier.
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
			if status := statusOf(t, http.MethodGet, "http://"+alone.Addr+"/healthz"); status != http.StatusOK {
				t.Fatalf("GET /healthz of a copy whose hub does not answer = %d, want 200", status)
			}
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
