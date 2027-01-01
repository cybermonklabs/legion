package migrations_test

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrationtest"
)

func TestNewMigrationsFollowChangeBase(t *testing.T) {
	t.Parallel()
	base := migrationtest.LoadBase(t)
	head, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	added, err := migrationtest.AddedVersions(base, head)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("change base holds %d migrations; checked %d new versions: %v", len(base), len(added), added)
}

func TestChangeBaseMigrationsKeepTheirStatements(t *testing.T) {
	t.Parallel()
	base := migrationtest.LoadBase(t)
	head, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if edits := migrationtest.EditedMigrations(base, head); len(edits) > 0 {
		t.Fatalf("%d migrations of the change base are changed in this tree. A database that has run a migration does not run it again, so leave its name and statements as the base has them and write the change as a new migration:\n%s", len(edits), strings.Join(edits, "\n"))
	}
	t.Logf("each of the change base's %d migrations has the base's name and statements in this tree", len(base))
}

func TestEditedMigrationsNamesEachChange(t *testing.T) {
	t.Parallel()
	numbered := migrations.Migration{Version: 67, Name: "0067_phase_assignment.up.sql", SQL: "-- The way back:\n-- drop table phases;\ncreate table phases (id int);\n"}
	stamped := migrations.Migration{Version: 20261226022227, Name: "20261226022227_start_plugin_contract_floor.up.sql", SQL: "alter table phases add column floor text default 'a -- b';\n"}
	added := migrations.Migration{Version: 20261226171138, Name: "20261226171138_claims_start_fence.up.sql", SQL: "alter table phases add column fence int;\n"}
	base := []migrations.Migration{numbered, stamped}
	edit := func(migration migrations.Migration, sql string) migrations.Migration {
		migration.SQL = sql
		return migration
	}
	for _, tc := range []struct {
		name string
		head []migrations.Migration
		want []string
	}{
		{
			name: "the base as it is, and a new migration",
			head: []migrations.Migration{numbered, stamped, added},
		},
		{
			name: "comments changed: the way back, a new comment line, a comment after a statement, and a blank line",
			head: []migrations.Migration{edit(numbered, "-- The way back:\n-- drop table if exists phases;\n-- One row a phase.\n\ncreate table phases (id int);   -- the phase table\n"), stamped},
		},
		{
			name: "a statement changed",
			head: []migrations.Migration{edit(numbered, strings.Replace(numbered.SQL, "id int", "id bigint", 1)), stamped},
			want: []string{"0067_phase_assignment.up.sql changes the change base's statements from its line 3"},
		},
		{
			name: "text after two dashes inside a quoted string changed",
			head: []migrations.Migration{numbered, edit(stamped, strings.Replace(stamped.SQL, "'a -- b'", "'a -- c'", 1))},
			want: []string{"20261226022227_start_plugin_contract_floor.up.sql changes the change base's statements from its line 1"},
		},
		{
			name: "the indentation of a statement changed",
			head: []migrations.Migration{edit(numbered, strings.Replace(numbered.SQL, "create", "  create", 1)), stamped},
			want: []string{"0067_phase_assignment.up.sql changes the change base's statements from its line 3"},
		},
		{
			name: "a statement added at the end",
			head: []migrations.Migration{numbered, edit(stamped, stamped.SQL+"alter table phases add column late int;\n")},
			want: []string{"20261226022227_start_plugin_contract_floor.up.sql changes the change base's statements from its line 2"},
		},
		{
			name: "the last statement removed",
			head: []migrations.Migration{edit(numbered, "-- The way back:\n-- drop table phases;\n"), stamped},
			want: []string{"0067_phase_assignment.up.sql lacks the change base's statement on the base's line 3"},
		},
		{
			name: "a migration removed",
			head: []migrations.Migration{stamped, added},
			want: []string{"0067_phase_assignment.up.sql is in the change base but not in this tree"},
		},
		{
			name: "a migration renamed",
			head: []migrations.Migration{numbered, {Version: stamped.Version, Name: "20261226022227_plugin_contract_floor.up.sql", SQL: stamped.SQL}},
			want: []string{"20261226022227_start_plugin_contract_floor.up.sql is named 20261226022227_plugin_contract_floor.up.sql in this tree"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := migrationtest.EditedMigrations(base, tc.head); !slices.Equal(got, tc.want) {
				t.Fatalf("edits = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAddedMigrationVersionsFollowChangeBase(t *testing.T) {
	t.Parallel()
	history := migrations.Migration{Version: 67, Name: "0067_phase_assignment.up.sql"}
	originalBase := migrations.Migration{Version: 20261226022227, Name: "20261226022227_start_plugin_contract_floor.up.sql"}
	newBase := migrations.Migration{Version: 20261226171138, Name: "20261226171138_claims_start_fence.up.sql"}
	above := migrations.Migration{Version: 20261226171121, Name: "20261226171121_claims_launch_from.up.sql"}
	for _, tc := range []struct {
		name    string
		base    []migrations.Migration
		added   migrations.Migration
		refused int
	}{
		{
			name:    "launch migration below base",
			base:    []migrations.Migration{history, originalBase},
			added:   migrations.Migration{Version: 20261225083748, Name: "20261225083748_claims_launch_from.up.sql"},
			refused: 20261226022227,
		},
		{
			name:    "start fence below base",
			base:    []migrations.Migration{history, originalBase},
			added:   migrations.Migration{Version: 20261225083749, Name: "20261225083749_claims_start_fence.up.sql"},
			refused: 20261226022227,
		},
		{
			name:  "above original base",
			base:  []migrations.Migration{history, originalBase},
			added: above,
		},
		{
			name:    "rebase overtook branch stamp",
			base:    []migrations.Migration{history, originalBase, newBase},
			added:   above,
			refused: 20261226171138,
		},
		{
			name:  "renamed after rebase",
			base:  []migrations.Migration{history, originalBase, newBase},
			added: migrations.Migration{Version: 20261226171139, Name: "20261226171139_claims_launch_from.up.sql"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := append(slices.Clone(tc.base), tc.added)
			slices.SortFunc(head, func(a, b migrations.Migration) int { return cmp.Compare(a.Version, b.Version) })
			got, err := migrationtest.AddedVersions(tc.base, head)
			if tc.refused == 0 {
				want := []int{tc.added.Version}
				if err != nil || !slices.Equal(got, want) {
					t.Fatalf("added versions = %v, error = %v, want %v", got, err, want)
				}
				t.Logf("accepted added versions %v", got)
				return
			}
			if err == nil {
				t.Fatalf("accepted %s as an added migration, want refusal", tc.added.Name)
			}
			for _, text := range []string{tc.added.Name, strconv.Itoa(tc.refused), "date -u"} {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("refusal %q is missing %q", err, text)
				}
			}
			t.Log(err)
		})
	}
}
