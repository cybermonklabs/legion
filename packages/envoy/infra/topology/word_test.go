package topology

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

// A create word names a store or a reader by one name, so no two of the table share one.
func TestEachNameACreateWordTakesIsOneStoreOrReader(t *testing.T) {
	t.Parallel()
	holder := map[string]string{createWordAll: "the word for every store"}
	take := func(name, by string) {
		require.NotContains(t, holder, name, "%s goes by the name of %s", by, holder[name])
		holder[name] = by
	}
	for _, store := range topology.Declared() {
		take(storeName(store), "stream "+store.Name())
		for _, consumer := range store.Consumers {
			take(consumer.Config.Durable, "a consumer of "+store.Name())
		}
	}
}
