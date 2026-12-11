package pg

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestEveryAdvisoryLockKeyIsDistinct(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testdb.PlainDatabase(t, "legion_lock_distinct"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	fixed := []struct{ name, sql string }{
		{"apply_fact", "select " + strings.TrimSuffix(strings.TrimPrefix(takeApplyFact, "select pg_advisory_xact_lock("), ")") + "::bigint"},
		{"merge_read", "select " + strings.TrimSuffix(strings.TrimPrefix(tryMergeRead, "select pg_try_advisory_lock("), ")") + "::bigint"},
		{"migrate", "select " + strings.TrimSuffix(strings.TrimPrefix(takeMigrate, "select pg_advisory_xact_lock("), ")") + "::bigint"},
	}
	seen := map[int64]string{}
	for _, row := range fixed {
		var value int64
		if err := conn.QueryRow(ctx, row.sql).Scan(&value); err != nil {
			t.Fatal(err)
		}
		if other, exists := seen[value]; exists {
			t.Errorf("%s and %s share %d", other, row.name, value)
		}
		seen[value] = row.name
	}
	var pauseNamespace int32
	pauseText := regexp.MustCompile(`hashtext\('([^']+)'\)`).FindStringSubmatch(takePause)
	if len(pauseText) != 2 {
		t.Fatal("pause lock has no namespace text")
	}
	if err := conn.QueryRow(ctx, `select hashtext($1::text)`, pauseText[1]).Scan(&pauseNamespace); err != nil {
		t.Fatal(err)
	}
	leaderText := regexp.MustCompile(`pg_advisory_xact_lock\(([0-9]+),`).FindStringSubmatch(takeLeader)
	if len(leaderText) != 2 {
		t.Fatal("leader lock has no namespace number")
	}
	leader, err := strconv.ParseInt(leaderText[1], 10, 32)
	if err != nil || int32(leader) != NamespaceLeader {
		t.Fatalf("leader lock namespace %q does not match %d: %v", leaderText[1], NamespaceLeader, err)
	}
	if pauseNamespace == int32(leader) {
		t.Fatal("pause and leader share a namespace")
	}
	if len(Keys()) != 10 {
		t.Fatalf("got %d registry keys, want 10", len(Keys()))
	}
	literal := regexp.MustCompile(`'([^']*)'`)
	statements := []string{takeApplyFact, takeGiveUp, takeLifecycle, takeCatchUp, takeHookPrompts, tryMergeRead, tryDaemon}
	prefixes := make([]string, 0, len(statements))
	for _, statement := range statements {
		match := literal.FindStringSubmatch(statement)
		if len(match) != 2 || match[1] == "" {
			t.Fatalf("no key text in %q", statement)
		}
		prefixes = append(prefixes, match[1])
	}
	for i, a := range prefixes {
		for _, b := range prefixes[i+1:] {
			if strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
				t.Errorf("key texts %q and %q overlap", a, b)
			}
		}
	}
}
