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
