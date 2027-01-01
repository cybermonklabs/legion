package gcp

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/topology"
)

// clusteredHubTable is what the sizing reads from the topology table once: every declared byte
// limit, ENVOY_NOTIFICATIONS' by itself since streamMaxBytes can raise it, and the last limit of each
// retired stream, the owed terms of each, and what clusteredHubMemoryStores take of a server's memory.
type clusteredHubTable struct {
	others            *big.Rat
	notifications     int64
	notificationsOwed []string
	owed              []string
	memory            clusteredHubTableMemory
}

// clusteredHubTableMemory is what the stores it is read for hold in each server's heap at ten times: the
// subjects of the subject index, and the bytes of the message ids in the duplicate windows of the
// streams whose rows state them, which windows names. ENVOY_NOTIFICATIONS' ids are not among them,
// since their count follows notificationsLimit. subjectsOwed names each subject count still owed, so
// the floor is a lower bound while it is not empty, and placeholder is the largest such count.
type clusteredHubTableMemory struct {
	subjects, messageIDs *big.Rat
	windows              []string
	subjectsOwed         []string
	placeholder          struct {
		store    string
		subjects *big.Rat
	}
}

// notificationsLimit is the byte limit that ENVOY_NOTIFICATIONS counts at: the larger of its declared
// one and streamMaxBytes, since a stream the listener made at streamMaxBytes keeps it until the held
// update applies the row.
func (t clusteredHubTable) notificationsLimit(streamMaxBytes *int) int64 {
	if streamMaxBytes == nil {
		return t.notifications
	}
	return max(t.notifications, int64(*streamMaxBytes))
}

var readClusteredHubTable = sync.OnceValues(func() (clusteredHubTable, error) {
	table := clusteredHubTable{others: new(big.Rat)}
	for _, store := range topology.Declared() {
		name, limit, owners := store.Name(), max(store.Config().MaxBytes, 0), store.OwedBy()
		if len(owners) > 0 {
			limit = max(limit, store.StatedLimit())
		}
		switch name {
		case topology.Stream:
			table.notifications, table.notificationsOwed = limit, owners
		default:
			table.others.Add(table.others, big.NewRat(limit, 1))
			if len(owners) > 0 {
				table.owed = append(table.owed, owedLimit(name, limit, owners))
			}
		}
	}
	for _, stream := range topology.Retired() {
		table.others.Add(table.others, big.NewRat(stream.MaxBytes, 1))
	}
	var err error
	if table.memory, err = readClusteredHubTableMemory(clusteredHubMemoryStores()); err != nil {
		return clusteredHubTable{}, err
	}
	return table, nil
})

// clusteredHubMemoryStores is every declared store that `topology apply` makes without
// --webhook-intake. envoy_webhook_handled is the one it leaves out: a hub that does not take webhooks
// has no such store, and its subjects at its byte limit would take 27.23 GiB of natsMemory.
func clusteredHubMemoryStores() []topology.Store {
	return slices.DeleteFunc(topology.Declared(), func(store topology.Store) bool {
		return store.Name() == "KV_"+topology.WebhookHandledBucket
	})
}

func readClusteredHubTableMemory(stores []topology.Store) (clusteredHubTableMemory, error) {
	memory := clusteredHubTableMemory{subjects: new(big.Rat), messageIDs: new(big.Rat)}
	for _, store := range stores {
		if ids := store.MessageIDs; ids != nil {
			count, ok := new(big.Int).SetString(ids.InWindow().Value, 10)
			if !ok {
				return clusteredHubTableMemory{}, fmt.Errorf("the topology table's count of %s's message ids, %q times %q, is no number", store.Name(), ids.Messages.Value, ids.Share.Value)
			}
			cost := clusteredHubMessageIDBytes
			if ids.Characters <= clusteredHubShortMessageID {
				cost = clusteredHubShortMessageIDBytes
			}
			memory.messageIDs.Add(memory.messageIDs, new(big.Rat).Mul(new(big.Rat).SetInt(count), cost))
			memory.windows = append(memory.windows, fmt.Sprintf("%s (%s ids at %s B each)", store.Name(), count, cost.FloatString(2)))
		}
		count := store.SubjectCount()
		value, ok := new(big.Rat).SetString(count.Value)
		if !ok || !value.IsInt() {
			return clusteredHubTableMemory{}, fmt.Errorf("the topology table's subject count of %s, %q, is no whole number", store.Name(), count.Value)
		}
		memory.subjects.Add(memory.subjects, value)
		if count.Owed == "" {
			continue
		}
		if largest := &memory.placeholder; largest.subjects == nil || value.Cmp(largest.subjects) > 0 {
			largest.store, largest.subjects = store.Name(), value
		}
		owners, detail := store.OwedBy(), count.Source
		if store.Sizing == nil && store.Bound != nil {
			owners, detail = []string{store.Bound.Owner}, count.Owed
		}
		memory.subjectsOwed = append(memory.subjectsOwed, fmt.Sprintf("%s at %s subjects while its count is owed to %s: %s", store.Name(), count.Value, strings.Join(owners, ", "), detail))
	}
	return memory, nil
}

func owedLimit(name string, counted int64, owners []string) string {
	return fmt.Sprintf("%s at %d B, the larger of its declared byte limit and the one its stated terms give, while its input is owed to %s", name, counted, strings.Join(owners, ", "))
}

// clusteredHubStoreNeed is the file store each server needs for the topology table: every declared
// byte limit, ENVOY_NOTIFICATIONS' at notificationsLimit; the last limit of each retired stream
// (topology.Retired), which a hub can still hold; and a tenth of their sum for the Raft log.
// Each owed term counts at the least the spec or the table states and is named in owed, so the need
// is a lower bound while owed is not empty.
func clusteredHubStoreNeed(streamMaxBytes *int) (need *big.Rat, owed []string, err error) {
	table, err := readClusteredHubTable()
	if err != nil {
		return nil, nil, err
	}
	notifications := table.notificationsLimit(streamMaxBytes)
	limits := new(big.Rat).Add(table.others, big.NewRat(notifications, 1))
	need = new(big.Rat).Mul(limits, clusteredHubRaftHeadroom)
	need.Add(need, limits)
	if len(table.notificationsOwed) > 0 {
		owed = append(owed, owedLimit(topology.Stream, notifications, table.notificationsOwed))
	}
	return need, append(owed, table.owed...), nil
}
