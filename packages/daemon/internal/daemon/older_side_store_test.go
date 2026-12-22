package daemon

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// seedMigrations are the head's migrations a driver applies by name over an older side's own,
// before it seeds that side's store with the head's store code and boots the older daemon. The
// head's seed takes the project's tree lock (treelock.Exclusive, in OpenTreeLifecycle and
// AdmitClaim), whose function only 20261212082621_tree_locks makes. A migration belongs here only
// when it adds functions or other objects the older daemon never reads and changes no table or
// column, so the older daemon still reads the schema its own release made.
var seedMigrations = []string{"20261212082621_tree_locks.up.sql"}

// olderSideStore is the set a driver applies before an older daemon boots: older, the older
// commit's own migrations, then, in the order names lists them, each of head's migrations named
// there whose version older does not hold. It answers that set and the names of the head's
// migrations it added. A name the head does not embed is refused, since no run could apply it.
func olderSideStore(older, head []migrations.Migration, names []string) ([]migrations.Migration, []string, error) {
	held := map[int]bool{}
	for _, migration := range older {
		held[migration.Version] = true
	}
	set := slices.Clone(older)
	var added []string
	for _, name := range names {
		at := slices.IndexFunc(head, func(migration migrations.Migration) bool { return migration.Name == name })
		if at < 0 {
			return nil, nil, fmt.Errorf("the head embeds no migration %s", name)
		}
		if held[head[at].Version] {
			continue
		}
		set = append(set, head[at])
		added = append(added, name)
		held[head[at].Version] = true
	}
	return set, added, nil
}

func TestAnOlderSideStoreTakesEachSeedMigrationOnce(t *testing.T) {
	t.Parallel()
	initial := migrations.Migration{Version: 1, Name: "0001_init.up.sql", SQL: "older"}
	treeLocks := migrations.Migration{Version: 20261212082621, Name: "20261212082621_tree_locks.up.sql", SQL: "head"}
	stepPullRequest := migrations.Migration{Version: 20261221215139, Name: "20261221215139_step_pull_request.up.sql", SQL: "older"}
	dropped := migrations.Migration{Version: 20261222013829, Name: "20261222013829_branch_start_mark_removed.up.sql", SQL: "head"}
	head := []migrations.Migration{initial, treeLocks, stepPullRequest, dropped}
	for _, tc := range []struct {
		name      string
		older     []migrations.Migration
		names     []string
		wantSet   []migrations.Migration
		wantAdded []string
	}{
		{
			name:      "an older side without the seed's migration takes it, and no other head migration",
			older:     []migrations.Migration{initial, stepPullRequest},
			names:     []string{treeLocks.Name},
			wantSet:   []migrations.Migration{initial, stepPullRequest, treeLocks},
			wantAdded: []string{treeLocks.Name},
		},
		{
			name:    "an older side that holds the seed's migration does not take it again",
			older:   []migrations.Migration{initial, treeLocks, stepPullRequest},
			names:   []string{treeLocks.Name},
			wantSet: []migrations.Migration{initial, treeLocks, stepPullRequest},
		},
		{
			name:      "a seed migration listed twice is taken once",
			older:     []migrations.Migration{initial, stepPullRequest},
			names:     []string{treeLocks.Name, treeLocks.Name},
			wantSet:   []migrations.Migration{initial, stepPullRequest, treeLocks},
			wantAdded: []string{treeLocks.Name},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			set, added, err := olderSideStore(tc.older, head, tc.names)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(set, tc.wantSet) || !slices.Equal(added, tc.wantAdded) {
				t.Fatalf("the older side's store is %v with %v added, want %v with %v added", set, added, tc.wantSet, tc.wantAdded)
			}
		})
	}
	t.Run("a name the head does not embed is refused", func(t *testing.T) {
		t.Parallel()
		if _, _, err := olderSideStore([]migrations.Migration{initial}, head, []string{"20261212082621_renamed.up.sql"}); err == nil {
			t.Fatal("a seed migration the head does not embed was taken")
		}
	})
	t.Run("the head embeds every seed migration", func(t *testing.T) {
		t.Parallel()
		embedded, err := migrations.All()
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := olderSideStore(nil, embedded, seedMigrations); err != nil {
			t.Fatal(err)
		}
	})
}
