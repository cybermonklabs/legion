package hubcompare

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWhatIsKeptNeedsTheNextReading(t *testing.T) {
	t.Parallel()
	const reader = "consumer/$G/MAIN/reader"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store := Store{Account: "$G", Name: "MAIN"}
	replicas := func(current bool) []Replica {
		return []Replica{{Name: "n0"}, {Name: "n1", Current: current}, {Name: "n2", Offline: true}}
	}
	peers := func(figures [4]uint64, current bool) *[2]Snapshot {
		var both [2]Snapshot
		for i, name := range []string{"n0", "n1"} {
			both[i] = Snapshot{
				Reading: Reading{Server: name, Start: start, Stores: map[Store]State{store: {First: 1, Last: figures[2*i], Messages: figures[2*i+1], MaxAge: 2 * time.Hour, Group: "S-1"}}},
				Healthy: true,
				Groups:  map[string]Group{"metadata": {Leader: "n0", Replicas: replicas(true)}, reader: {RaftGroup: "C-1", Leader: "n0", Replicas: replicas(current)}},
			}
		}
		return &both
	}

	type change func(*[2]Snapshot)
	none := func(*[2]Snapshot) {}
	metadataUnled := func(both *[2]Snapshot) {
		for i := range both {
			both[i].Groups["metadata"] = Group{Replicas: replicas(false)}
		}
	}
	stores := func(edit func(server int, state *State)) change {
		return func(both *[2]Snapshot) {
			for i := range both {
				state := both[i].Reading.Stores[store]
				edit(i, &state)
				both[i].Reading.Stores[store] = state
			}
		}
	}
	readers := func(groups ...*Group) change {
		return func(both *[2]Snapshot) {
			for i, group := range groups {
				delete(both[i].Groups, reader)
				if group != nil {
					both[i].Groups[reader] = *group
				}
			}
		}
	}
	led, led2 := &Group{RaftGroup: "C-1", Leader: "n0", Replicas: replicas(false)}, &Group{RaftGroup: "C-2", Leader: "n0", Replicas: replicas(false)}
	ledByOther := &Group{RaftGroup: "C-1", Leader: "n1", Replicas: []Replica{{Name: "n0"}, {Name: "n2", Offline: true}}}
	unled, unread := &Group{RaftGroup: "C-1", Replicas: replicas(false)}, &Group{}
	unmarked := &Group{Leader: "n0", Replicas: replicas(true)}
	restarted := func(both *[2]Snapshot) { both[1].Reading.Start = start.Add(time.Second) }
	readerMadeAgain := func(both *[2]Snapshot) {
		for i := range both {
			group := both[i].Groups[reader]
			group.RaftGroup = "C-2"
			both[i].Groups[reader] = group
		}
	}
	madeAgain := stores(func(_ int, state *State) { state.Group = "S-2" })
	withoutGroup := func(servers ...int) change {
		return stores(func(server int, state *State) {
			if slices.Contains(servers, server) {
				state.Group, state.Unreadable = "", "stream_raft_group is missing"
			}
		})
	}

	type result struct {
		store, group, named, wrong bool
		unmet                      []string
	}
	type kept struct{ pass, hole, equal, seen, group, name bool }
	onlyGroupEnds := kept{true, true, false, true, false, true}
	for _, next := range []struct {
		name   string
		second int
		change change
		stays  change
		kept   kept
	}{
		{"complete", 5, none, none, kept{true, true, false, true, true, true}},
		{"a minute later", 60, none, none, kept{true, true, false, true, true, true}},
		{"more than a minute later", 61, none, none, kept{false, true, false, true, false, false}},
		{"the clock was set back", -5, none, none, kept{false, true, true, true, false, false}},
		{"a server started again", 5, restarted, restarted, kept{false, false, false, true, false, false}},
		{"a server cannot be read", 5, func(both *[2]Snapshot) { both[1] = Snapshot{} }, none, kept{false, true, true, false, false, false}},

		{"the settings differ", 5, stores(func(server int, state *State) { state.MaxAge = time.Duration(server+1) * time.Hour }), none, kept{false, true, true, true, true, false}},
		{"a server gives no figures", 5, stores(func(server int, state *State) {
			if server == 1 {
				*state = State{Group: "S-1", Unreadable: "local stream state is missing"}
			}
		}), none, kept{false, true, true, false, true, false}},
		{"a server gives no group for the store", 5, withoutGroup(1), none, kept{false, true, true, true, true, false}},
		{"one server does not list the store", 5, func(both *[2]Snapshot) { delete(both[1].Reading.Stores, store) }, none, kept{false, true, true, false, true, false}},
		{"neither server lists the store", 5, func(both *[2]Snapshot) {
			delete(both[0].Reading.Stores, store)
			delete(both[1].Reading.Stores, store)
		}, none, kept{false, true, true, false, true, false}},
		{"the store was made again", 5, madeAgain, madeAgain, kept{false, false, false, true, true, false}},
		{"the store was made again and one server gives no group", 5, func(both *[2]Snapshot) {
			madeAgain(both)
			withoutGroup(1)(both)
		}, madeAgain, kept{false, false, false, true, true, false}},
		{"one server gives no group before the store was made again", 5, withoutGroup(1), madeAgain, kept{false, false, false, false, true, false}},
		{"neither server gives a group before the store was made again", 5, withoutGroup(0, 1), madeAgain, kept{false, false, false, true, true, false}},
		{"the store was made again on one server", 5, stores(func(server int, state *State) { state.Group = []string{"S-1", "S-2"}[server] }), none, kept{false, true, true, false, true, false}},

		{"both name another leader", 5, readers(ledByOther, ledByOther), none, kept{true, true, false, true, true, true}},
		{"neither names a leader", 5, readers(unled, unled), none, onlyGroupEnds},
		{"neither gives the reader's status", 5, readers(unread, unread), none, onlyGroupEnds},
		{"neither gives the reader's group", 5, readers(unmarked, unmarked), none, onlyGroupEnds},
		{"the leader gives no status", 5, readers(unread, led), none, onlyGroupEnds},
		{"the follower gives no status", 5, readers(led, unread), none, onlyGroupEnds},
		{"the leader does not list the reader", 5, readers(nil, led), none, onlyGroupEnds},
		{"the follower does not list the reader", 5, readers(led, nil), none, onlyGroupEnds},
		{"neither lists the reader", 5, readers(nil, nil), none, onlyGroupEnds},
		{"only the leader names itself", 5, readers(led, unled), none, onlyGroupEnds},
		{"each names itself", 5, readers(led, ledByOther), none, onlyGroupEnds},
		{"the reader was made again", 5, readerMadeAgain, readerMadeAgain, onlyGroupEnds},
		{"the reader was made again on one server", 5, readers(led, led2), none, onlyGroupEnds},
	} {
		for _, value := range []struct {
			name                string
			before, next, after [4]uint64
			change              change
			shown               []int
			speaks              func(result) bool
			kept                bool
		}{
			{"the store's pass", [4]uint64{10, 10, 10, 10}, [4]uint64{12, 12, 11, 11}, [4]uint64{13, 13, 12, 12}, none, []int{0, 1}, func(r result) bool { return r.store }, next.kept.pass},
			{"a hole", [4]uint64{10, 10, 10, 9}, [4]uint64{11, 11, 12, 11}, [4]uint64{11, 11, 12, 11}, none, []int{2}, func(r result) bool { return !r.store }, next.kept.hole},
			{"a hole before equal figures", [4]uint64{10, 10, 10, 9}, [4]uint64{11, 11, 11, 11}, [4]uint64{11, 11, 12, 11}, none, []int{2}, func(r result) bool { return !r.store }, next.kept.equal},
			{"a hole in the next reading", [4]uint64{9, 9, 10, 9}, [4]uint64{10, 10, 10, 9}, [4]uint64{11, 11, 12, 11}, none, []int{2}, func(r result) bool { return !r.store }, next.kept.seen},
			{"the group's pass", [4]uint64{10, 10, 10, 10}, [4]uint64{10, 10, 10, 10}, [4]uint64{10, 10, 10, 10}, none, []int{0, 1}, func(r result) bool { return r.group }, next.kept.group},
			{"the server that still fills", [4]uint64{1, 1, 2, 2}, [4]uint64{1, 1, 2, 2}, [4]uint64{1, 1, 2, 2}, metadataUnled, []int{0}, func(r result) bool { return r.named }, next.kept.name},
		} {
			t.Run(next.name+"/"+value.name, func(t *testing.T) {
				var comparison Comparison
				var current Current
				read := func(second int, figures [4]uint64, follows bool, changes ...change) result {
					both := peers(figures, follows)
					for _, change := range changes {
						change(both)
					}
					at := start.Add(time.Duration(second) * time.Second)
					unmet := slices.Concat(UnmetText(comparison.Observe(at, both[0].Reading, both[1].Reading)), current.Observe(at, both[:], []string{"n0", "n1"}))
					reason := func(start string) bool {
						return slices.ContainsFunc(unmet, func(reason string) bool { return strings.HasPrefix(reason, start) })
					}
					_, store0 := both[0].Reading.Stores[store]
					_, store1 := both[1].Reading.Stores[store]
					_, reader0 := both[0].Groups[reader]
					_, reader1 := both[1].Groups[reader]
					return result{
						store: (store0 || store1) && !reason("$G/MAIN: ") && !reason(": two distinct server identities"),
						group: (reader0 || reader1) && !reason(reader+": "),
						named: reason("metadata: no leader although n0 and n1 run; n0 still fills"),
						wrong: reason("metadata: no leader although n0 and n1 run; n1 still fills"),
						unmet: unmet,
					}
				}
				read(0, value.before, true, value.change)
				results := []result{
					read(next.second, value.next, false, value.change, next.change),
					read(next.second+5, value.after, false, value.change, next.stays),
					read(next.second+65, [4]uint64{13, 12, 14, 12}, false, value.change, next.stays),
				}
				for _, i := range value.shown {
					if got := value.speaks(results[i]); got != value.kept || results[i].wrong {
						t.Errorf("in reading %d from the next one on, kept=%v, want %v, and n1 is never the one that fills: %q", i, got, value.kept, results[i].unmet)
					}
				}
				if whole := read(next.second+70, [4]uint64{20, 20, 20, 20}, true, next.stays); len(whole.unmet) != 0 {
					t.Errorf("two whole servers are held: %q", whole.unmet)
				}
			})
		}
	}
}
