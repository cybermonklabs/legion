package pgstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/consumernames/consumernamestest"
)

// A sentinel's family round-trips through the store: what the caller gives is what State reads
// back. (The KV store's and CreateSessionBucket's half is consumernames' own row of this name.)
func TestASentinelsFamilyRoundTrips(t *testing.T) {
	ctx := context.Background()
	for _, family := range []string{consumernames.DispatchFamily, daemonFamily(t, "legion-go")} {
		store := newStore(t, family, newMemPG())
		if _, err := store.WriteSentinel(ctx, consumernames.StoreState{Family: family, Cutover: consumernames.CutoverDone}, 0); err != nil {
			t.Fatal(err)
		}
		if state, err := store.State(ctx); err != nil || state.Family != family {
			t.Fatalf("the store's sentinel written with the family %s read back as %+v, %v", family, state, err)
		}
	}
}

// The store keeps the contract every store keeps (consumernamestest.StoreContract), for Dispatch's
// family and a daemon's, on the database in memory the other rows use and on a real Postgres.
// (KVStore's run, and that of the store the protocol's rows run on, are consumernames' row of this
// name.)
func TestEachStoreKeepsTheRecordContract(t *testing.T) {
	ctx := context.Background()
	for _, family := range []string{consumernames.DispatchFamily, daemonFamily(t, "legion-go")} {
		key := consumernames.PGSentinelKey(family)
		t.Run("in memory, the store of "+family, func(t *testing.T) {
			consumernamestest.StoreContract(t, func(t *testing.T) consumernamestest.Subject {
				db := newMemPG()
				return consumernamestest.Subject{
					Store:       newStore(t, family, db),
					Family:      family,
					SentinelKey: key,
					PutSentinel: func(_ *testing.T, data []byte) {
						db.rows[key] = pgRow{data: data, revision: db.rows[key].revision + 1}
					},
				}
			})
		})
		t.Run("on a real Postgres, the store of "+family, func(t *testing.T) {
			consumernamestest.StoreContract(t, func(t *testing.T) consumernamestest.Subject {
				pool := pgTestDatabase(t)
				return consumernamestest.Subject{
					Store:       newStore(t, family, pool),
					Family:      family,
					SentinelKey: key,
					PutSentinel: func(t *testing.T, data []byte) {
						if _, err := pool.Exec(ctx, `insert into `+table+` (logical, record, revision) values ($1, $2, 1)
							on conflict (logical) do update set record = excluded.record`, key, data); err != nil {
							t.Fatal(err)
						}
					},
				}
			})
		})
	}
}

// The store reads and writes the same self-keyed records: a write stamps the record and the
// sentinel with their own keys, the family's (PGKey, PGSentinelKey), and a read refuses a row whose
// record is another key's or no record at all, as the KV store does.
func TestThePGStoreWritesAndReadsOnlySelfKeyedRecords(t *testing.T) {
	ctx := context.Background()
	db := newMemPG()
	family := daemonFamily(t, "legion-go")
	store := newStore(t, family, db)
	if _, err := store.Write(ctx, "legion-go-CAPTURE-wake", consumernames.Record{Current: "legion-go-CAPTURE-wake~A"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WriteSentinel(ctx, consumernames.StoreState{Family: family, Cutover: consumernames.CutoverDone}, 0); err != nil {
		t.Fatal(err)
	}
	own := "daemon/legion-go/legion-go-CAPTURE-wake"
	if got := string(db.rows[own].data); !strings.Contains(got, `"key":"`+own+`"`) {
		t.Fatalf("the written record %s carries not its own key %s", got, own)
	}
	if got := string(db.rows["envoy.sentinel/daemon/legion-go"].data); !strings.Contains(got, `"key":"envoy.sentinel/daemon/legion-go"`) {
		t.Fatalf("the written sentinel %s carries not its own key", got)
	}
	db.rows[consumernames.PGKey(family, "legion-go-other")] = pgRow{data: db.rows[own].data, revision: 4}
	if record, _, err := store.Read(ctx, "legion-go-CAPTURE-wake"); err != nil || record.Current != "legion-go-CAPTURE-wake~A" {
		t.Fatalf("control: Read of the record's own key = %+v, %v", record, err)
	}
	if state, err := store.State(ctx); err != nil || state.Cutover != consumernames.CutoverDone {
		t.Fatalf("control: State = %+v, %v", state, err)
	}
	if _, _, err := store.Read(ctx, "legion-go-other"); !errors.Is(err, consumernames.ErrMalformedRecord) || !strings.Contains(err.Error(), "legion-go-other") {
		t.Fatalf("Read of a row holding another key's record = %v, want ErrMalformedRecord naming legion-go-other", err)
	}
	db.rows[consumernames.PGSentinelKey(family)] = pgRow{data: []byte(`{"cutover":"done"}`), revision: 2}
	if _, err := store.State(ctx); !errors.Is(err, consumernames.ErrMalformedSentinel) {
		t.Fatalf("State of a sentinel row carrying no key = %v, want ErrMalformedSentinel", err)
	}
}

// Several families' stores can share one database: several projects' daemons do. Each reads and
// writes only its own family's sentinel, under its own key, and lists only its own family's records
// and never a sentinel, so one project's cutover (its convert writing done to its sentinel) leaves
// another project's fixed-mode daemon reading "not done", and each reads only its own records. A
// record copied into one family's place from another's carries the other family's key, and is
// malformed there. The control is the single sentinel row every store shared before: the second
// project's sentinel could not be written beside the first's, and once the first's was written, the
// second's daemon read it as another family's, malformed, and could never boot.
func TestStoresOfSeveralFamiliesShareOneDatabase(t *testing.T) {
	ctx := context.Background()
	db := newMemPG()
	p, q, d := newStore(t, daemonFamily(t, "p"), db), newStore(t, daemonFamily(t, "q"), db), newStore(t, consumernames.DispatchFamily, db)
	for name, store := range map[string]*Store{"p": p, "q": q, "dispatch": d} {
		if _, err := store.WriteSentinel(ctx, consumernames.StoreState{Family: store.family}, 0); err != nil {
			t.Fatalf("the %s store's first sentinel beside the others' = %v", name, err)
		}
	}
	writes := map[*Store]string{p: "legion-go-p-github", q: "legion-go-q-github", d: "delivery-events"}
	for store, logical := range writes {
		if _, err := store.Write(ctx, logical, consumernames.Record{Start: 7}, 0); err != nil {
			t.Fatalf("write %s in the %s store = %v", logical, store.family, err)
		}
	}
	// p's convert marks p's store converted.
	if _, err := p.WriteSentinel(ctx, consumernames.StoreState{Family: daemonFamily(t, "p"), Cutover: consumernames.CutoverDone}, 1); err != nil {
		t.Fatalf("p's convert writing done to p's sentinel = %v", err)
	}
	if state, err := p.State(ctx); err != nil || state.Family != daemonFamily(t, "p") || state.Cutover != consumernames.CutoverDone {
		t.Fatalf("p's sentinel after p's convert = %+v, %v; want p's, done", state, err)
	}
	for _, store := range []*Store{q, d} {
		if state, err := store.State(ctx); err != nil || state.Family != store.family || state.Cutover != "" {
			t.Fatalf("the %s store's sentinel after p's convert = %+v, %v; want its own, not done", store.family, state, err)
		}
	}
	for store, logical := range writes {
		records, err := store.List(ctx)
		if err != nil || len(records) != 1 || records[logical].Start != 7 {
			t.Fatalf("List of the %s store = %v, %v; want %s alone, and no sentinel", store.family, records, err, logical)
		}
		for other, otherLogical := range writes {
			if other != store {
				if _, _, err := store.Read(ctx, otherLogical); !errors.Is(err, consumernames.ErrNoRecord) {
					t.Fatalf("the %s store reading %s, the %s store's = %v; want ErrNoRecord", store.family, otherLogical, other.family, err)
				}
			}
		}
	}
	// q's record copied whole into p's place for the same name.
	db.rows[daemonFamily(t, "p")+"/legion-go-q-github"] = db.rows[daemonFamily(t, "q")+"/legion-go-q-github"]
	if _, _, err := p.Read(ctx, "legion-go-q-github"); !errors.Is(err, consumernames.ErrMalformedRecord) {
		t.Fatalf("p reading q's record copied into p's place = %v; want ErrMalformedRecord", err)
	}
}

// A store is made only for a family it can keep, so no store reads, writes or lists the rows of a
// family it does not keep: New refuses any other, as ErrInvalidFamily naming it. Before, a store
// of "daemon", with no project, listed every project's records, each well formed under its own
// key, and a store of daemon/p/b wrote rows that daemon/p's store then listed as its own. The
// control is New's acceptance of every family a store keeps. (DaemonFamily's half is
// consumernames' own row of this name.)
// If this test fails because it is brittle, delete it.
func TestAStoreIsMadeOnlyForAFamilyItCanKeep(t *testing.T) {
	db := newMemPG()
	for _, family := range []string{"daemon", "daemon/", "daemon/p/b", "daemon/p q", "", "sessions", "dispatch/x"} {
		if store, err := New(family, db); !errors.Is(err, consumernames.ErrInvalidFamily) || !strings.Contains(err.Error(), fmt.Sprintf("%q", family)) || store != nil {
			t.Fatalf("New(%q) = %v, %v; want ErrInvalidFamily naming it", family, store, err)
		}
	}
	for _, family := range []string{consumernames.SessionFamily, consumernames.DispatchFamily, "daemon/p", "daemon/legion-go_a.b"} {
		if store, err := New(family, db); err != nil || store.family != family {
			t.Fatalf("control: New(%q) = %v, %v; want the store of that family", family, store, err)
		}
	}
}
