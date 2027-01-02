//go:build testhooks

package store

import (
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

var keepsRowKeys = regexp.MustCompile(`_row_security_(stamp|propagate)$|^row_security_left_to_fill$|^dispatch_`)

func functionsRunBy(t *testing.T, database *Store, work func(*Store) error) []string {
	t.Helper()
	const counted = "functions-run-by"
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["track_functions"] = "all"
	config.ConnConfig.RuntimeParams["application_name"] = counted
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	err = work(&Store{Pool: NewPool(pool)})
	pool.Close()
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the counted connections to report their calls", func() (struct{}, bool) {
		var open int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`, counted).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return struct{}{}, open == 0
	})
	calls := readNames(t, database.Pool, `select distinct funcname::text from pg_stat_user_functions where schemaname = 'public' and calls > 0`)
	ran := slices.DeleteFunc(slices.Clone(calls), keepsRowKeys.MatchString)
	if len(calls) == len(ran) {
		t.Fatalf("no function that keeps the keys of rows is among those that ran, so PostgreSQL counted none of the work: %v", calls)
	}
	slices.Sort(ran)
	return ran
}

func requireJudgedFunctions(t *testing.T, ran []string, judged map[string]string) {
	t.Helper()
	for _, name := range ran {
		if judged[name] == "" {
			t.Errorf("a change of keys alone runs %s: limit its trigger to the columns that it needs, or give the reason: what it writes, and why that is harmless here", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(judged)) {
		if !slices.Contains(ran, name) {
			t.Errorf("a change of keys alone no longer runs %s: take its reason out", name)
		}
	}
}
