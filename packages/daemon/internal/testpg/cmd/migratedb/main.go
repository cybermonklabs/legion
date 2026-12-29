package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: migratedb SOCKET_DIRECTORY DATABASE\nCreate DATABASE on the server that listens in SOCKET_DIRECTORY and apply the daemon's migrations to it.")
		os.Exit(2)
	}
	if err := run(context.Background(), os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "migratedb:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, socket, database string) error {
	server := func(name string) string {
		return (&url.URL{Scheme: "postgres", User: url.User("postgres"), Path: "/" + name, RawQuery: url.Values{"host": {socket}}.Encode()}).String()
	}
	admin, err := pgx.Connect(ctx, server("postgres"))
	if err != nil {
		return err
	}
	_, err = admin.Exec(ctx, "create database "+pgx.Identifier{database}.Sanitize()+" strategy file_copy")
	if closed := admin.Close(ctx); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	migrated, err := store.Open(ctx, server(database))
	if err != nil {
		return err
	}
	defer migrated.Close()
	if _, err := migrated.Migrate(ctx); err != nil {
		return err
	}
	config, err := pgx.ParseConfig("")
	if err != nil {
		return err
	}
	config.Host, config.User, config.Database = socket, "postgres", database
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := holdsEveryMigration(ctx, conn, database); err != nil {
		return err
	}
	return fixAppliedTimes(ctx, conn)
}

func fixAppliedTimes(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, `update schema_version as applied set applied_at = timestamptz 'epoch' + ordered.place * interval '1 second'
from (select version, row_number() over (order by version) as place from schema_version) as ordered where ordered.version = applied.version`)
	return err
}

func holdsEveryMigration(ctx context.Context, conn *pgx.Conn, database string) error {
	rows, err := conn.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return fmt.Errorf("read the migrations of database %s: %w", database, err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return fmt.Errorf("read the migrations of database %s: %w", database, err)
	}
	all, err := migrations.All()
	if err != nil {
		return err
	}
	var missing []string
	for _, migration := range all {
		if !slices.Contains(versions, migration.Version) {
			missing = append(missing, migration.Name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("database %s lacks %d migrations: %s", database, len(missing), strings.Join(missing, ", "))
	}
	return nil
}
