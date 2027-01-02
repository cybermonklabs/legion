package api

import (
	"fmt"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
)

type recordFloors struct {
	mu   sync.Mutex
	gens map[recordFloorKey]recordFloor
}

type recordFloorKey struct{ holdID, kind, key string }

type recordFloor struct {
	gen     uint64
	deleted bool
}

func newRecordFloors() *recordFloors { return &recordFloors{gens: map[recordFloorKey]recordFloor{}} }

func (f *recordFloors) above(k recordFloorKey, gen uint64) (uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gens[k].gen, gen > f.gens[k].gen
}

func (f *recordFloors) raise(k recordFloorKey, gen uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gens[k] = recordFloor{gen: max(f.gens[k].gen, gen)}
}

func (f *recordFloors) deleted(k recordFloorKey, gen uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gens[k] = recordFloor{gen: max(f.gens[k].gen, gen), deleted: true}
}

func (f *recordFloors) gone(k recordFloorKey) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	floor, seen := f.gens[k]
	return seen && !floor.deleted
}

func (f *recordFloors) below(k recordFloorKey, gen uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return gen < f.gens[k].gen
}

func (f *recordFloors) serve(holdID, kind string, records []natshold.Record, deletions []natshold.Deletion,
	verified func(natshold.Record) bool, deletedByRoutes func(natshold.Deletion) bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range deletions {
		k := recordFloorKey{holdID, kind, d.Key}
		if floor := f.gens[k]; d.Gen >= floor.gen && deletedByRoutes(d) {
			f.gens[k] = recordFloor{gen: d.Gen, deleted: true}
		}
	}
	present := map[string]bool{}
	for _, rec := range records {
		present[rec.Key] = true
		floor, seen := f.gens[recordFloorKey{holdID, kind, rec.Key}]
		switch {
		case seen && floor.deleted:
			return fmt.Sprintf("the %s record %s of hold %s, which the routes deleted at gen %d, is back at gen %d: a deleted record put back, which reads as unknown",
				kind, rec.Key, holdID, floor.gen, rec.Gen)
		case seen && rec.Gen < floor.gen:
			return fmt.Sprintf("the %s record %s of hold %s is at gen %d, below gen %d, which this broker has written or served: an older record put back, which reads as unknown",
				kind, rec.Key, holdID, rec.Gen, floor.gen)
		}
	}
	for k, floor := range f.gens {
		if k.holdID == holdID && k.kind == kind && !floor.deleted && !present[k.key] {
			return fmt.Sprintf("the %s record %s of hold %s, which this broker has written or served at gen %d, is absent: a record deleted outside the routes, which reads as unknown",
				kind, k.key, holdID, floor.gen)
		}
	}
	for _, rec := range records {
		if verified(rec) {
			f.gens[recordFloorKey{holdID, kind, rec.Key}] = recordFloor{gen: rec.Gen}
		}
	}
	return ""
}
