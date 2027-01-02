package advisorystore_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestMain(m *testing.M) {
	advisorystore.OpenMigrated = func(t *testing.T) string {
		return storetest.Open(t).Pool.Config().ConnString()
	}
	os.Exit(storetest.Main(m))
}

func TestTheStoresIndexBuildKeysHaveTheirRows(t *testing.T) {
	t.Parallel()
	for _, key := range []struct {
		name            string
		store, registry int64
	}{
		{"the owed index build", store.OwedIndexLockKey, advisorystore.OwedIndexLockKey},
		{"the search index build", store.SearchIndexLockKey, advisorystore.SearchIndexLockKey},
		{"the index retirement", store.IndexRetirementLockKey, advisorystore.IndexRetirementKey},
	} {
		if key.store != key.registry {
			t.Errorf("%s takes %#x, and its row states %#x", key.name, key.store, key.registry)
		}
	}
}
