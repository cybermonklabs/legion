package topology

import (
	"strings"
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

// The line for a missing store prints the word that makes it. A run takes that word, it makes this store alone, and
// it names a bucket by the bucket's own name. The break it catches is a bucket that its row declares as a stream,
// for which no word was taken by the name that the help states.
func TestEachStoreIsMadeByTheWordThatItsMissingLinePrints(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	for _, store := range stores {
		_, printed, found := strings.Cut(missingRepair(stores, store.Name()), " as "+createWordPrefix)
		require.True(t, found, store.Name())
		name, _, _ := strings.Cut(printed, ";")
		require.Equal(t, strings.TrimPrefix(strings.TrimPrefix(store.Name(), "KV_"), "OBJ_"), name)
		word, isWord := readCreateWord(createWordPrefix + name)
		require.True(t, isWord)
		require.Empty(t, word.undeclared(stores))
		run := &lostRun{word: word, stores: stores}
		for _, other := range stores {
			require.Equal(t, other.Name() == store.Name(), run.covers(other.Name(), ""), "%s%s makes %s", createWordPrefix, name, other.Name())
		}
	}
}
