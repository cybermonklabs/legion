package natslogin

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALoginWithoutADatabaseNamesTheSetting(t *testing.T) {
	t.Parallel()
	_, login := Open(t.Context(), Options{})
	_, database := OpenDatabase(t.Context(), config.NATSCallout{}, nil, nil)
	for name, err := range map[string]error{"a login": login, "its database alone": database} {
		if err == nil || !strings.Contains(err.Error(), config.NATSLoginDatabaseVariable) {
			t.Errorf("%s with no address and no other database: %v, want an error that names %s", name, err, config.NATSLoginDatabaseVariable)
		}
	}
}

func TestALoginLogsWhereItsProgramSays(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	login, err := Open(t.Context(), Options{Registry: metrics.New(), Log: slog.New(slog.NewTextHandler(logs, nil)), NATS: config.NATSCallout{
		URLs: []string{"nats://hub.example"}, LoginDatabaseURL: storetest.DatabaseURL(t), PathPoolSize: 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	login.Paths.Log()
	for _, line := range []string{"the NATS login's database", "session mail paths"} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("the program's log has no line %q: %s", line, logs)
		}
	}
}

type opener func(context.Context, Options) (*Login, error)

func outsideTheBroker() map[string]opener {
	return map[string]opener{"to answer": OpenToAnswer, "to judge": OpenToJudge}
}

func openOutside(t *testing.T, open opener, databaseURL string) *Login {
	t.Helper()
	login, err := open(t.Context(), Options{Registry: metrics.New(), Log: slog.Default(), NATS: config.NATSCallout{
		URLs: []string{"nats://hub.example"}, ServerNames: []string{"hub-0"}, LoginDatabaseURL: databaseURL, PathPoolSize: 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	return login
}

func brokersDatabase(t *testing.T, databaseURL string) *logindb.Database {
	t.Helper()
	database, err := logindb.Open(t.Context(), config.NATSLoginDatabaseVariable, databaseURL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	return database
}

func record(t *testing.T, pool *pgxpool.Pool, statement string) {
	t.Helper()
	if tag, err := pool.Exec(t.Context(), statement); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s: %v, %v", statement, tag, err)
	}
}

func TestAJudgesPoolsOnlyRead(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	if err := brokersDatabase(t, address).Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	login := openOutside(t, OpenToJudge, address)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the judge's database to be ready", login.Database.Ready())
	for name, pool := range map[string]*pgxpool.Pool{"database": login.Database.Pool, "paths": login.Paths.Store.Pool, "ends": login.Ends} {
		var only string
		if err := pool.QueryRow(t.Context(), `show default_transaction_read_only`).Scan(&only); err != nil || only != "on" {
			t.Errorf("the pool of the %s: default_transaction_read_only is %q, %v, want on", name, only, err)
		}
		var refused *pgconn.PgError
		if _, err := pool.Exec(t.Context(), `create table written (id int)`); !errors.As(err, &refused) || refused.Code != "25006" {
			t.Errorf("a write over the pool of the %s: %v, want the refusal of a transaction that only reads", name, err)
		}
	}
}

func TestAnOlderReleaseStartsOnANewerDatabase(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	broker := brokersDatabase(t, address)
	if err := broker.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	record(t, broker.Pool, `insert into nats_login_schema_migrations (version, name, checksum) values (9999, '9999_a_later_release.up.sql', repeat('ab', 32))`)
	for name, open := range outsideTheBroker() {
		login := openOutside(t, open, address)
		if err := login.Database.Start(t.Context()); err != nil {
			t.Fatalf("opened %s: %v", name, err)
		}
		testwait.Receive(t, "the database to be ready, opened "+name, login.Database.Ready())
	}
}

func TestAProgramOutsideTheBrokerWaitsForTheTables(t *testing.T) {
	t.Parallel()
	for name, open := range outsideTheBroker() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			address := storetest.DatabaseURL(t)
			broker, login := brokersDatabase(t, address), openOutside(t, open, address)
			if err := login.Database.prepare(t.Context()); !errors.Is(err, errTablesMissing) {
				t.Fatalf("a look at a database without tables: %v, want %v", err, errTablesMissing)
			}
			if due, err := broker.MigrationDue(t.Context()); err != nil || !due {
				t.Fatalf("the tables after that look: due %v, %v, want still to be made", due, err)
			}
			started := make(chan error, 1)
			go func() { started <- login.Database.Start(t.Context()) }()
			if err := broker.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the database to be ready once the broker has made the tables", login.Database.Ready())
			if err := testwait.Receive(t, "the start", started); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAnotherBuildsTablesEndNoProgramOutsideTheBroker(t *testing.T) {
	t.Parallel()
	address := storetest.DatabaseURL(t)
	broker := brokersDatabase(t, address)
	if err := broker.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	record(t, broker.Pool, `update nats_login_schema_migrations set name = '0001_another_build.up.sql' where version = 1`)
	login := openOutside(t, OpenToJudge, address)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatalf("the start over a file of another build: %v, want none", err)
	}
	select {
	case <-login.Database.Ready():
		t.Fatal("the database is ready over a file of another build")
	default:
	}
}
