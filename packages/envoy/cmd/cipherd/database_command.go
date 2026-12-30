package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/redact"
)

// commandStore opens the database that BROKER_DATABASE_URL names for the subcommand command. database names it in the
// command's own messages, without a password. Where st is nil the refusal is on stderr and code is the exit code.
func commandStore(ctx context.Context, command string, stderr io.Writer) (st *store.Store, database string, code int) {
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", command, err)
		return nil, "", 2
	}
	database = "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	st, err = openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", command, database, err)
		return nil, "", exitUnknown
	}
	return st, database, 0
}

// tablesDue says whether the start of a copy of this release would change the tables in the database of pool, whose
// versions check reads, and changes nothing itself. A command runs on a restored backup before any copy starts, so it
// makes these changes in the copy's place. Without any of the tables the address is most likely wrong, so tablesDue
// refuses that unless none is fine. It refuses a database that a newer release has changed, which a copy's start does not:
// that database can hold what this release does not know. And it refuses one where the user lacks a right that the
// change needs.
func tablesDue(ctx context.Context, pool *pgxpool.Pool, versions func(context.Context) (*pgmigrate.VersionCheck, error), none bool) (bool, error) {
	check, err := versions(ctx)
	switch {
	case err != nil:
		return false, err
	case check.Recorded == 0 && !none:
		return false, fmt.Errorf("%s records no version, so no copy has ever used this database: check its address", check.Table)
	case len(check.NoFile) != 0:
		return false, fmt.Errorf("%s records the versions %v, which a newer release has made and this one does not know: use the command of that release", check.Table, check.NoFile)
	case len(check.Refusals) != 0:
		return false, errors.Join(check.Refusals...)
	case len(check.Pending)+len(check.Backfills) == 0:
		return false, nil
	}
	var user, schema string
	var creates, owns bool
	if err := pool.QueryRow(ctx, `select current_user::text, current_schema()::text, has_schema_privilege(current_schema()::text, 'CREATE'),
		coalesce((select pg_has_role(relowner, 'USAGE') from pg_class where oid = to_regclass($1)), true)`, check.Table).Scan(&user, &schema, &creates, &owns); err != nil {
		return false, fmt.Errorf("read whether the database's user may make tables: %w", err)
	}
	switch {
	case !creates:
		return false, fmt.Errorf("it lacks tables of this release, and its user %s lacks the right to make them: CREATE on the schema %s", user, schema)
	case !owns:
		return false, fmt.Errorf("it lacks tables of this release, and its user %s lacks the right to change those that are there: it does not own %s", user, check.Table)
	}
	return true, nil
}

func noArgument(args []string, stderr io.Writer) bool {
	if len(args) == 1 {
		return true
	}
	fmt.Fprintf(stderr, "broker: usage: broker %s, with no argument\n", args[0])
	return false
}
