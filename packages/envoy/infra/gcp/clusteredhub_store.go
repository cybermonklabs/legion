package gcp

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/topology"
)

// The held raise (spec R7) may lift ENVOY_NOTIFICATIONS' or ENVOY_MAILBOXES' byte limit by a
// hold's W + P_src, and what it admitted stays stored above the declared limit until it ages out,
// so each server keeps room for the n_r raising holds in 72 hours (R1) and for the barriers of
// every other hold in that time, nats-server's reservation check counting one replica on each
// server.
const (
	clusteredHubRaisingHolds    = 3
	clusteredHubBarriersPerHold = 2
)

// While the table declares no KV_envoy_context_records row and no context source, P_src_max (the
// bucket's limit plus the Nats-Stream-Source header of each message it holds) counts at R7's lower
// bound: one head for each of the 8 contexts of each of ten times 2,169 live sessions, each sourced
// copy at the largest stored source head, 91,815 B, of which the header takes its 4,608-byte bound.
// The largest W of a raising hold counts at P_src_max again.
const (
	clusteredHubContextHeads      = 8 * 10 * 2_169
	clusteredHubSourceHeadBytes   = 91_815
	clusteredHubSourceHeaderBytes = 4_608
)

var clusteredHubPSrcMax = func() *big.Rat {
	heads := big.NewRat(clusteredHubContextHeads, 1)
	bucket := new(big.Rat).Mul(heads, big.NewRat(clusteredHubSourceHeadBytes-clusteredHubSourceHeaderBytes, 1))
	headers := new(big.Rat).Mul(heads, big.NewRat(clusteredHubSourceHeaderBytes, 1))
	return bucket.Add(bucket, headers)
}()

// clusteredHubTable is what the sizing reads from the topology table once: every declared byte
// limit but ENVOY_NOTIFICATIONS', which depends on streamMaxBytes, and the last limit of each
// retired stream, the barriers of the holds other than the raising ones, the owed terms of each, and
// what the declared stores take of a server's memory.
type clusteredHubTable struct {
	others, otherHolds *big.Rat
	notifications      int64
	notificationsOwed  []string
	owed               []string
	memory             clusteredHubTableMemory
}

// clusteredHubTableMemory is what every declared store holds in each server's heap at ten times: the
// subjects of the subject index, and the bytes of the message ids in the duplicate windows of the
// streams whose rows state them, which windows names. ENVOY_NOTIFICATIONS' ids are not among them,
// since their count follows streamMaxBytes. subjectsOwed names each subject count still owed, so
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

var readClusteredHubTable = sync.OnceValues(func() (clusteredHubTable, error) {
	table := clusteredHubTable{others: new(big.Rat), otherHolds: new(big.Rat)}
	for _, store := range append(topology.Declared(), topology.SessionConsumersInput()) {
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
		if name != topology.Stream && name != topology.MailboxStream {
			continue
		}
		barriers, err := otherHoldsBarriers(store)
		if err != nil {
			return clusteredHubTable{}, err
		}
		table.otherHolds.Add(table.otherHolds, barriers)
	}
	for _, stream := range topology.Retired() {
		table.others.Add(table.others, big.NewRat(stream.MaxBytes, 1))
	}
	var err error
	if table.memory, err = readClusteredHubTableMemory(topology.Declared()); err != nil {
		return clusteredHubTable{}, err
	}
	return table, nil
})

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

// otherHoldsBarriers is the W of every hold the stream's row counts in 72 hours but the lossy
// recoveries, whose W the need takes at P_src_max: the barriers of each, at the row's barrier size.
func otherHoldsBarriers(store topology.Store) (*big.Rat, error) {
	var terms []topology.Term
	if store.Sizing != nil {
		terms = store.Sizing.Terms
	}
	for _, term := range terms {
		if !strings.HasPrefix(term.What, "the hold barriers ") || term.Count == nil {
			continue
		}
		size, err := strconv.ParseInt(term.Size.Value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the topology table's hold barrier size of %s, %q: %w", store.Name(), term.Size.Value, err)
		}
		count, err := strconv.ParseInt(term.Count.Value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the topology table's hold barrier count of %s, %q: %w", store.Name(), term.Count.Value, err)
		}
		return big.NewRat(size*(count-clusteredHubBarriersPerHold*clusteredHubRaisingHolds), 1), nil
	}
	return nil, fmt.Errorf("the topology table states no hold barriers for %s, whose held raise the hub's file store keeps room for", store.Name())
}

func owedLimit(name string, counted int64, owners []string) string {
	return fmt.Sprintf("%s at %d B, the larger of its declared byte limit and the one its stated terms give, while its input is owed to %s", name, counted, strings.Join(owners, ", "))
}

// clusteredHubStoreNeed is the file store each server needs for the topology table: every declared
// byte limit, ENVOY_NOTIFICATIONS' at the larger of streamMaxBytes and its own, since a stream the
// listener made at streamMaxBytes keeps it until the held update applies the row; the last limit of
// each retired stream (topology.Retired), which a hub can still hold; a tenth of their sum for the
// Raft log; and the held raise's headroom, n_r × (the largest W + P_src_max) plus the W
// of every other hold in 72 hours. Each owed term counts at the least the spec or the table states
// and is named in owed, so the need is a lower bound while owed is not empty.
func clusteredHubStoreNeed(streamMaxBytes *int) (need *big.Rat, owed []string, err error) {
	table, err := readClusteredHubTable()
	if err != nil {
		return nil, nil, err
	}
	notifications := table.notifications
	if streamMaxBytes != nil {
		notifications = max(notifications, int64(*streamMaxBytes))
	}
	limits := new(big.Rat).Add(table.others, big.NewRat(notifications, 1))
	need = new(big.Rat).Mul(limits, clusteredHubRaftHeadroom)
	need.Add(need, limits)
	raise := new(big.Rat).Add(clusteredHubPSrcMax, clusteredHubPSrcMax)
	need.Add(need, raise.Mul(raise, big.NewRat(clusteredHubRaisingHolds, 1)))
	need.Add(need, table.otherHolds)
	if len(table.notificationsOwed) > 0 {
		owed = append(owed, owedLimit(topology.Stream, notifications, table.notificationsOwed))
	}
	pSrcMax := clusteredHubPSrcMax.FloatString(0)
	owed = append(append(owed, table.owed...),
		"P_src_max at "+pSrcMax+" B, R7's lower bound: the table declares no KV_envoy_context_records row and no context source",
		"the largest W of a raising hold at P_src_max, "+pSrcMax+" B (R7)")
	return need, owed, nil
}
