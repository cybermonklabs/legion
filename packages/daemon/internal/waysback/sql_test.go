package waysback

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestOfTheReleasesMigrationsOnlyTheTwoOneWayMigrationsAskForARestore(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var none, asking []string
	for _, migration := range all {
		if _, err := migrations.WayBackOf(migration); !errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		none = append(none, migration.Name)
		if _, asks := asksForRestore(migration.SQL); asks {
			asking = append(asking, migration.Name)
		}
	}
	if len(none) == 0 {
		t.Fatal("UNKNOWN: no embedded migration carries no way back, so the test read no header")
	}
	// 0033's header has the database restored from the dump taken before the upgrade, and
	// 20261105231916's says going back needs the database restored from a backup. Each other header
	// that names a restore names one of a pod's bundle, of an ask or of a claim, or says that going
	// back needs no restore.
	if want := []string{"0033_tree_lifecycle.up.sql", "20261105231916_production_check_role_and_wake.up.sql"}; !slices.Equal(asking, want) {
		t.Fatalf("of %d migrations that carry no way back, %q ask for a restore by the runner's reading; want %q", len(none), asking, want)
	}
}

func TestTheRunnerTakesTheBeginAndCommitOffAWayBackAndKeepsWhatItRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, block, want string
	}{
		{
			"a block of its own transaction, with a PL/pgSQL begin and end inside",
			"begin;\ndo $way_back$\ndeclare\n  refused text;\nbegin\n  if refused is not null then\n    raise exception 'refused: %', refused;\n  end if;\nend $way_back$;\ndelete from schema_version where version = 20261229143831;\ncommit;",
			"do $way_back$\ndeclare\n  refused text;\nbegin\n  if refused is not null then\n    raise exception 'refused: %', refused;\n  end if;\nend $way_back$;\ndelete from schema_version where version = 20261229143831;",
		},
		{
			"a block that names no transaction",
			"drop table if exists ways_back_runner;\ndelete from schema_version where version = 7;",
			"drop table if exists ways_back_runner;\ndelete from schema_version where version = 7;",
		},
		{
			"a quoted commit and a quoted concurrently are text",
			"BEGIN;\nupdate notes set body = 'commit; and create index concurrently';\nCOMMIT;",
			"update notes set body = 'commit; and create index concurrently';",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, refusal := checkBlock(tc.block)
			if refusal != "" || got != tc.want {
				t.Fatalf("checkBlock = %q, refusal %q; want %q and no refusal", got, refusal, tc.want)
			}
		})
	}
}

func TestTheRunnerRefusesAWayBackItCannotRunInsideOneTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, block, says string
	}{
		{"a project placeholder", "begin;\nupdate outbox set payload = '{}' where project = '<PROJECT>';\ncommit;", "<PROJECT>"},
		{"an optional block", "begin;\n-- Block A: once, only where no dump was taken.\ndelete from issues;\ncommit;", "optional"},
		{"an index built concurrently", "create index concurrently if not exists notes_body on notes (body);", "CONCURRENTLY"},
		{"a second transaction", "begin;\ndelete from notes;\ncommit;\nbegin;\ndelete from schema_version where version = 7;\ncommit;", "transaction"},
		{"a savepoint", "savepoint before_notes;\ndelete from notes;", "transaction"},
		{"a vacuum", "delete from notes;\nvacuum notes;", "VACUUM"},
		{"a commit inside a DO block", "do $$\nbegin\n  delete from notes;\n  commit;\nend $$;", "transaction"},
		{"a psql command", "\\set ON_ERROR_STOP 1\ndelete from notes;", "psql"},
		{"no statement", "begin;\ncommit;", "no statement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, refusal := checkBlock(tc.block)
			if !strings.Contains(refusal, tc.says) {
				t.Fatalf("checkBlock = %q, refusal %q; want a refusal that says %q", got, refusal, tc.says)
			}
		})
	}
}

func TestTheRunnerReadsWhetherAHeaderAsksForARestore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, header string
		asks         bool
	}{
		{"a dump to restore",
			"-- Rolling back below this migration restores the dump taken before the upgrade and re-pins the\n-- earlier release; work done under this release since the upgrade is not in the dump.\n--\n-- It carries no way back.",
			true},
		{"a backup across two lines",
			"-- It carries no way back: a rollback past it needs the database restored from a\n-- backup taken before it applied.",
			true},
		{"a point-in-time clone",
			"-- It carries no way back. A rollback past it restores the project's database from a point-in-time clone.",
			true},
		{"no restore needed",
			"-- It carries no way back: it changes no column, and the database needs no restore to roll its release back.",
			false},
		{"a restore of something other than the database",
			"-- A close names no turn, so an ask Dispatch's settlement restores reopens on it.\n--\n-- It carries no way back.",
			false},
		{"a restore attempt of a pod's work",
			"-- A saved bundle's one restore attempt is bound to the first other pod that asks for it.\n--\n-- It carries no way back.",
			false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sentence, asks := asksForRestore(tc.header + "\ncreate table notes ();\n")
			if asks != tc.asks {
				t.Fatalf("asksForRestore = %t (%q), want %t", asks, sentence, tc.asks)
			}
			if asks && !strings.Contains(strings.ToLower(sentence), "restor") {
				t.Fatalf("asksForRestore quotes %q, which names no restore", sentence)
			}
		})
	}
}
