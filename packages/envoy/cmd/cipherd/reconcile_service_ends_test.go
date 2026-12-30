package main

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	loginEnds  = "nats_ended"
	brokerEnds = "service_ends"
)

func loginDatabaseWithTables(t *testing.T) string {
	t.Helper()
	databaseURL := storetest.DatabaseURL(t)
	makeLoginTables(t, databaseURL)
	return databaseURL
}

// makeLoginTables makes in a login's database what a copy's start makes there.
func makeLoginTables(t *testing.T, databaseURL string) {
	t.Helper()
	login, err := logindb.Open(testwait.Context(t), config.NATSLoginDatabaseVariable, databaseURL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer login.Close()
	if err := login.Migrate(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

// runReconcile starts the command with the addresses alone.
func runReconcile(t *testing.T, binary string, addresses []string, args ...string) ranAtStart {
	t.Helper()
	return runAtStart(t, "broker "+reconcileServiceEndsCommand, binary, append([]string{"PATH=" + os.Getenv("PATH")}, addresses...),
		append([]string{reconcileServiceEndsCommand}, args...)...)
}

func endsChanged(login, broker, logins, enrollments int) string {
	return fmt.Sprintf("ends stored in the login's database: %d\nends stored in the broker's database: %d\nmachine logins ended: %d\nenrollments ended: %d\n",
		login, broker, logins, enrollments)
}

func storeEndIn(t *testing.T, db *pgx.Conn, table string, end serviceends.End) {
	t.Helper()
	if _, err := db.Exec(testwait.Context(t), `insert into `+table+` (kind, record, ended_at, reason, ended_by) values ($1, $2, $3, $4, $5)
		on conflict (kind, record) do update set ended_at = excluded.ended_at, reason = excluded.reason`,
		end.Kind, end.Record, end.At, end.Reason, end.By); err != nil {
		t.Fatal(err)
	}
}

func endsIn(t *testing.T, db *pgx.Conn, table string) map[string]string {
	t.Helper()
	rows, err := db.Query(testwait.Context(t), `select kind || ' ' || record, ended_at, reason || ' by ' || ended_by from `+table)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]string{}
	var record, why string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&record, &at, &why}, func() error {
		stored[record] = at.UTC().Format(time.RFC3339Nano) + " " + why
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestEachDatabaseGetsTheEndsOfTheOther(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	early := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
	late, never := early.Add(time.Hour), time.Time{}
	const byLogin, byBroker = "stored at the login", "stored at the broker"
	for _, databases := range []string{"two databases", "one database"} {
		t.Run(databases, func(t *testing.T) {
			t.Parallel()
			brokerURL := storetest.URL(t)
			loginURL, settings := brokerURL, []string{"BROKER_DATABASE_URL=" + brokerURL}
			if databases == "two databases" {
				loginURL = loginDatabaseWithTables(t)
				settings = append(settings, config.NATSLoginDatabaseVariable+"="+loginURL)
			}
			login, broker := connectTo(t, loginURL), connectTo(t, brokerURL)
			want, cut := map[string]string{}, []string{}
			for _, row := range []struct {
				kind, record  string
				login, broker time.Time
				at            time.Time
				reason        string
				cut           bool
			}{
				{"pod", "only-the-login", early, never, early, byLogin, false},
				{"pod", "only-the-broker", never, early, early, byBroker, true},
				{"pod", "earlier-at-the-login", early, late, early, byLogin, false},
				{"pod", "earlier-at-the-broker", late, early, early, byBroker, false},
				{"service", "only-the-login@example.com", early, never, early, byLogin, false},
				{"service", "only-the-broker@example.com", never, early, early, byBroker, true},
				{"service", "later-at-the-login@example.com", late, early, late, byLogin, false},
				{"service", "later-at-the-broker@example.com", early, late, late, byBroker, true},
			} {
				for _, side := range []struct {
					db     *pgx.Conn
					table  string
					at     time.Time
					reason string
				}{{login, loginEnds, row.login, byLogin}, {broker, brokerEnds, row.broker, byBroker}} {
					if !side.at.IsZero() {
						storeEndIn(t, side.db, side.table, serviceends.End{Kind: row.kind, Record: row.record, At: side.at, Reason: side.reason, By: pathOperator})
					}
				}
				want[row.kind+" "+row.record] = row.at.Format(time.RFC3339Nano) + " " + row.reason + " by " + pathOperator
				if row.cut {
					cut = append(cut, row.kind+" "+row.record)
				}
			}
			slices.Sort(cut)
			for run, printed := range []string{endsChanged(4, 4, 0, 0), endsChanged(0, 0, 0, 0)} {
				if ran := runReconcile(t, binary, settings); ran.exit != 0 || ran.stdout != printed {
					t.Errorf("run %d exited %d and printed %q (%s), want 0 and %q", run+1, ran.exit, ran.stdout, ran.stderr, printed)
				}
				for side, stored := range map[string]map[string]string{"login's": endsIn(t, login, loginEnds), "broker's": endsIn(t, broker, brokerEnds)} {
					for record, end := range want {
						if stored[record] != end {
							t.Errorf("after run %d the %s database has the end of %s as %q, want %q", run+1, side, record, stored[record], end)
						}
					}
				}
				rows, err := login.Query(testwait.Context(t), `select kind || ' ' || record from nats_cuts order by 1`)
				if err != nil {
					t.Fatal(err)
				}
				if cuts, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(cuts, cut) {
					t.Errorf("after run %d the hub has to cut the connections of %q (%v), want %q", run+1, cuts, err, cut)
				}
			}
		})
	}
}

func TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished(t *testing.T) {
	t.Parallel()
	binary, brokerURL, loginURL := buildBroker(t), storetest.URL(t), loginDatabaseWithTables(t)
	settings := []string{"BROKER_DATABASE_URL=" + brokerURL, config.NATSLoginDatabaseVariable + "=" + loginURL}
	login, broker := connectTo(t, loginURL), connectTo(t, brokerURL)
	at := time.Now().Add(-time.Hour)
	for _, pod := range []string{"1-refused-by-the-broker", "2-of-the-login"} {
		storeEndIn(t, login, loginEnds, serviceends.End{Kind: "pod", Record: pod, At: at, Reason: "a test ends it", By: pathOperator})
	}
	for _, pod := range []string{"1-refused-by-the-login", "2-of-the-broker"} {
		storeEndIn(t, broker, brokerEnds, serviceends.End{Kind: "pod", Record: pod, At: at, Reason: "a test ends it", By: pathOperator})
	}
	change := func(db *pgx.Conn, sql string) {
		t.Helper()
		if _, err := db.Exec(testwait.Context(t), sql); err != nil {
			t.Fatal(err)
		}
	}
	change(login, `alter table nats_ended add constraint refused check (record <> '1-refused-by-the-login')`)
	change(broker, `alter table service_ends add constraint refused check (record <> '1-refused-by-the-broker')`)

	ran := runReconcile(t, binary, settings)
	if ran.exit != 1 || ran.stdout != endsChanged(1, 1, 0, 0) {
		t.Errorf("with one end refused on each side the command exited %d and printed %q, want 1 and %q", ran.exit, ran.stdout, endsChanged(1, 1, 0, 0))
	}
	for _, names := range []string{"the login's database: the end of the pod 1-refused-by-the-login", "the broker's database: the end of the pod 1-refused-by-the-broker", "not finished"} {
		if !strings.Contains(ran.stderr, names) {
			t.Errorf("the command said %q, want %q in it", ran.stderr, names)
		}
	}

	change(login, `alter table nats_ended drop constraint refused`)
	change(broker, `alter table service_ends drop constraint refused`)
	if ran := runReconcile(t, binary, settings); ran.exit != 0 || ran.stdout != endsChanged(1, 1, 0, 0) {
		t.Errorf("the run after it exited %d and printed %q (%s), want 0 and %q", ran.exit, ran.stdout, ran.stderr, endsChanged(1, 1, 0, 0))
	}
	if there, here := endsIn(t, login, loginEnds), endsIn(t, broker, brokerEnds); len(there) != 4 || !maps.Equal(there, here) {
		t.Errorf("the login's database has the ends %v and the broker's %v, want the same four", there, here)
	}
}

func TestReconcileServiceEndsNamesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	const away = "postgres://broker@127.0.0.1:9/broker?sslmode=disable"
	binary := buildBroker(t)
	for _, row := range []struct {
		name          string
		broker, login string
		args          []string
		exit          int
		names         string
	}{
		{"an argument", away, away, []string{"extra"}, 2, reconcileServiceEndsCommand},
		{"no database of the broker", "", "", nil, 2, "BROKER_DATABASE_URL"},
		{"a login database with two schemas", storetest.URL(t), away + "&search_path=one,two", nil, 2, config.NATSLoginDatabaseVariable},
		{"the broker database is away", away, "", nil, exitUnknown, "the broker's database"},
		{"the login database is away", storetest.URL(t), away, nil, exitUnknown, "the login's database"},
		{"the broker database has no table", storetest.DatabaseURL(t), loginDatabaseWithTables(t), nil, exitUnknown, brokerEnds},
		{"the login database has no table", storetest.URL(t), storetest.DatabaseURL(t), nil, exitUnknown, loginEnds},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ran := runReconcile(t, binary, []string{"BROKER_DATABASE_URL=" + row.broker, config.NATSLoginDatabaseVariable + "=" + row.login}, row.args...)
			if ran.exit != row.exit || ran.stdout != "" || !strings.Contains(ran.stderr, row.names) {
				t.Errorf("exit %d, %q, %q; want %d, nothing printed as done and %q named", ran.exit, ran.stdout, ran.stderr, row.exit, row.names)
			}
		})
	}
}

// backToBeforeTheEnds takes from a broker's database what the migrations from the ends on have added.
func backToBeforeTheEnds(t *testing.T, db *pgx.Conn) {
	t.Helper()
	for _, statement := range []string{
		`drop table service_ends`, `drop index launcher_credentials_pod`, `drop index enrollments_pod_runtime`,
		`delete from broker_schema_migrations where version in (77, 78, 79)`,
	} {
		if _, err := db.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// backToBeforeTheBeats takes from a broker's database the table that migration 0019 made, with the record of that
// migration and of each later one.
func backToBeforeTheBeats(t *testing.T, db *pgx.Conn) {
	t.Helper()
	for _, statement := range []string{`drop table broker_serving cascade`, `delete from broker_schema_migrations where version >= 19`} {
		if _, err := db.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// loginBackToBeforeTheEnds takes from a login's database what the migrations from the ends on have added.
func loginBackToBeforeTheEnds(t *testing.T, db *pgx.Conn) {
	t.Helper()
	for _, statement := range []string{
		`drop table session_list_looks, nats_ended, nats_cut_looks, nats_cuts`, `drop trigger session_lists_stamp on session_lists`,
		`drop function session_lists_stamp`, `alter table session_lists drop column stamp`, `alter table session_path_changes drop column cut_number`,
		`delete from nats_login_schema_migrations where version in (4, 5)`,
	} {
		if _, err := db.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func tablesIn(t *testing.T, db *pgx.Conn) []string {
	t.Helper()
	rows, err := db.Query(testwait.Context(t), `select table_name::text from information_schema.tables where table_schema = current_schema() order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

func TestReconcileServiceEndsStopsWhereATableIsMissing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, table string
		done        string
	}{{"login", loginEnds, endsChanged(1, 0, 0, 0)}, {"broker", brokerEnds, endsChanged(0, 1, 0, 0)}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, brokerURL, loginURL := newEndsStand(t), storetest.URL(t), loginDatabaseWithTables(t)
			login, broker := connectTo(t, loginURL), connectTo(t, brokerURL)
			other, others := broker, brokerEnds
			if row.name == "login" {
				loginBackToBeforeTheEnds(t, login)
			} else {
				backToBeforeTheEnds(t, broker)
				other, others = login, loginEnds
			}
			storeEndIn(t, other, others, serviceends.End{Kind: "pod", Record: endedPod, At: time.Now().Add(-time.Hour), Reason: "a test ends it", By: pathOperator})
			stored := func() []any {
				return []any{tablesIn(t, login), tablesIn(t, broker), endsIn(t, other, others)}
			}
			before := stored()
			databases := []string{"BROKER_DATABASE_URL=" + brokerURL, config.NATSLoginDatabaseVariable + "=" + loginURL}
			ran := runReconcile(t, s.binary, databases)
			for _, want := range []string{"changed nothing: the " + row.name + "'s database has no table of the ends: start a copy of this release", row.table + `" does not exist`} {
				if ran.exit != exitUnknown || ran.stdout != "" || !strings.Contains(ran.stderr, want) {
					t.Errorf("without the table the command exited %d and printed %q, %q; want %d and %q", ran.exit, ran.stdout, ran.stderr, exitUnknown, want)
				}
			}
			if after := stored(); !reflect.DeepEqual(after, before) {
				t.Errorf("the command that stopped left the databases with %v, want %v", after, before)
			}
			stopBroker(t, startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, databases, s.cuts(t), []string{"BROKER_NATS_URLS=nats://127.0.0.1:1"})}))
			if ran := runReconcile(t, s.binary, databases); ran.exit != 0 || ran.stdout != row.done {
				t.Errorf("after one start of a copy without its hub the command exited %d and printed %q, %q; want 0 and %q", ran.exit, ran.stdout, ran.stderr, row.done)
			}
		})
	}
}

func TestReconcileServiceEndsAllowsTheClocksTheMostThatAStackCan(t *testing.T) {
	t.Parallel()
	brokerURL, loginURL := storetest.URL(t), loginDatabaseWithTables(t)
	broker := connectTo(t, brokerURL)
	ended := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
	storeEndIn(t, connectTo(t, loginURL), loginEnds, serviceends.End{Kind: "service", Record: poolFleetAccount, At: ended, Reason: "a test ends it", By: pathOperator})
	left := map[string]string{}
	for name, since := range map[string]time.Duration{"a stack that allows 60 seconds leaves it": 200 * time.Second, "no stack takes it": 400 * time.Second} {
		id := uuid.NewString()
		left[id] = name
		if _, err := broker.Exec(testwait.Context(t), `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, subject, expires_at)
			values ($1, 'example-fleet', 'example-host', $2, '{}', $3, $4)`, id, uuid.NewString(), google.MachineSubject(google.Identity{Account: poolFleetAccount}, id), ended.Add(since+time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	addresses := []string{"BROKER_DATABASE_URL=" + brokerURL, config.NATSLoginDatabaseVariable + "=" + loginURL}
	if ran := runReconcile(t, buildBroker(t), addresses); ran.exit != 0 || ran.stdout != endsChanged(0, 1, 1, 0) {
		t.Errorf("the command exited %d and printed %q (%s), want 0 and one machine login ended", ran.exit, ran.stdout, ran.stderr)
	}
	rows, err := broker.Query(testwait.Context(t), `select id::text from launcher_credentials where revoked_at is null and expires_at > now()`)
	if err != nil {
		t.Fatal(err)
	}
	live, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(live) != 1 || left[live[0]] != "no stack takes it" {
		t.Errorf("the machine logins %v go on (%v), want the one alone whose token is older than the end for no stack: %v", live, err, left)
	}
}
