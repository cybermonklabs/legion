package apitest

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	scalarKindTime     = "time"
	scalarKindSequence = "sequence"
)

type referencesAccessScalar struct {
	kind               string
	at                 time.Time
	number             int64
	null               bool
	correspondenceOnly bool
}

type scalarIdentityKey struct {
	kind     string
	identity string
}

func (s referencesAccessScalar) compare(other referencesAccessScalar) int {
	if s.kind == scalarKindTime {
		return s.at.Compare(other.at)
	}
	return cmp.Compare(s.number, other.number)
}

func (s referencesAccessScalar) describe() string {
	if s.null {
		return "null"
	}
	if s.kind == scalarKindTime {
		return s.at.UTC().Format(time.RFC3339Nano)
	}
	return strconv.FormatInt(s.number, 10)
}

func scalarsFromInventory(times map[string]*time.Time, sequences map[string]int64) map[string]referencesAccessScalar {
	scalars := make(map[string]referencesAccessScalar, len(times)+len(sequences))
	for identity, at := range times {
		if at == nil {
			scalars[identity] = referencesAccessScalar{kind: scalarKindTime, null: true}
			continue
		}
		scalars[identity] = referencesAccessScalar{kind: scalarKindTime, at: at.UTC()}
	}
	for identity, number := range sequences {
		if number == math.MinInt64 {
			scalars[identity] = referencesAccessScalar{kind: scalarKindSequence, null: true}
			continue
		}
		scalars[identity] = referencesAccessScalar{
			kind: scalarKindSequence, number: number,
			correspondenceOnly: strings.HasPrefix(identity, "events/") && strings.HasSuffix(identity, "/id"),
		}
	}
	return scalars
}

func (w *ReferencesAccessWorld) scalarIdentity(raw string) string {
	labelOf := func(value string) (string, bool) {
		if label, ok := w.values[value]; ok {
			return label, true
		}
		label, ok := w.full.values[value]
		return label, ok
	}
	replaced := referencesAccessUUID.ReplaceAllStringFunc(raw, func(id string) string {
		if label, ok := labelOf(id); ok {
			return label
		}
		return "{UNLABELLED id " + id + "}"
	})
	return referencesAccessIssueKey.ReplaceAllStringFunc(replaced, func(key string) string {
		if label, ok := labelOf(key); ok {
			return label
		}
		return "{UNLABELLED key " + key + "}"
	})
}

// PrepareReferencesAccessScalars verifies that every semantic scalar identity shared by worlds
// preserves its nullability, equality partition and relative order across worlds, then freezes
// each world's exact local time and source_seq lookup maps using one canonical alias per
// equality class before concurrent reads run. Publication IDs constrain correspondence, but
// enter a response lookup only when a local stored source_seq or legacy_source_seq holds them.
func PrepareReferencesAccessScalars(t testing.TB, worlds ...*ReferencesAccessWorld) {
	t.Helper()
	if err := prepareReferencesAccessScalars(worlds...); err != nil {
		t.Fatalf("prepare references access scalars: %v", err)
	}
}

func prepareReferencesAccessScalars(worlds ...*ReferencesAccessWorld) error {
	if len(worlds) == 0 {
		return nil
	}
	for i := range worlds {
		for j := i + 1; j < len(worlds); j++ {
			if err := checkScalarCorrespondence(worlds[i], worlds[j]); err != nil {
				return err
			}
		}
	}
	presence := map[scalarIdentityKey]int{}
	for _, world := range worlds {
		for identity, scalar := range world.scalars {
			if scalar.null {
				continue
			}
			presence[scalarIdentityKey{kind: scalar.kind, identity: identity}]++
		}
	}
	for _, world := range worlds {
		timeGroups := map[time.Time][]string{}
		seqGroups := map[int64][]string{}
		for identity, scalar := range world.scalars {
			if scalar.null {
				continue
			}
			switch scalar.kind {
			case scalarKindTime:
				key := scalar.at.UTC()
				timeGroups[key] = append(timeGroups[key], identity)
			case scalarKindSequence:
				key := scalar.number
				seqGroups[key] = append(seqGroups[key], identity)
			default:
				return fmt.Errorf("unknown scalar kind %q for %s", scalar.kind, identity)
			}
		}
		world.scalarTimes = make(map[time.Time]string, len(timeGroups))
		for key, ids := range timeGroups {
			world.scalarTimes[key] = "{time of " + canonicalScalarIdentity(scalarKindTime, ids, presence) + "}"
		}
		world.scalarSequences = make(map[int64]string, len(seqGroups))
		for key, ids := range seqGroups {
			for _, identity := range ids {
				if !world.scalars[identity].correspondenceOnly {
					world.scalarSequences[key] = "{source_seq of " + canonicalScalarIdentity(scalarKindSequence, ids, presence) + "}"
					break
				}
			}
		}
	}
	return nil
}

func canonicalScalarIdentity(kind string, ids []string, presence map[scalarIdentityKey]int) string {
	best := ids[0]
	bestCount := presence[scalarIdentityKey{kind: kind, identity: best}]
	for _, id := range ids[1:] {
		count := presence[scalarIdentityKey{kind: kind, identity: id}]
		if count > bestCount || (count == bestCount && id < best) {
			best = id
			bestCount = count
		}
	}
	return best
}

func checkScalarCorrespondence(first, second *ReferencesAccessWorld) error {
	sharedByKind := map[string][]string{}
	for identity, a := range first.scalars {
		b, ok := second.scalars[identity]
		if !ok {
			continue
		}
		if a.kind != b.kind {
			return fmt.Errorf("scalar identity %s has kind %q in %s and %q in %s",
				identity, a.kind, first.seed, b.kind, second.seed)
		}
		if a.null != b.null {
			return fmt.Errorf("scalar identity %s is %s in %s and %s in %s",
				identity, a.describe(), first.seed, b.describe(), second.seed)
		}
		if !a.null {
			sharedByKind[a.kind] = append(sharedByKind[a.kind], identity)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(sharedByKind)) {
		ids := sharedByKind[kind]
		if len(ids) < 2 {
			continue
		}
		rankA := scalarRanks(ids, first.scalars)
		rankB := scalarRanks(ids, second.scalars)
		var mismatch string
		for _, id := range ids {
			if rankA[id] != rankB[id] {
				if mismatch == "" || id < mismatch {
					mismatch = id
				}
			}
		}
		if mismatch == "" {
			continue
		}
		slices.Sort(ids)
		for _, other := range ids {
			if other == mismatch {
				continue
			}
			cmpA := first.scalars[mismatch].compare(first.scalars[other])
			cmpB := second.scalars[mismatch].compare(second.scalars[other])
			if cmpA != cmpB {
				return fmt.Errorf("%s correspondence differs for %s and %s: %s has (%s %s %s), %s has (%s %s %s)",
					kind, mismatch, other,
					first.seed, first.scalars[mismatch].describe(), relationSymbol(cmpA), first.scalars[other].describe(),
					second.seed, second.scalars[mismatch].describe(), relationSymbol(cmpB), second.scalars[other].describe())
			}
		}
		return fmt.Errorf("%s correspondence rank mismatch at %s between %s and %s", kind, mismatch, first.seed, second.seed)
	}
	return nil
}

func scalarRanks(ids []string, scalars map[string]referencesAccessScalar) map[string]int {
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b string) int {
		if diff := scalars[a].compare(scalars[b]); diff != 0 {
			return diff
		}
		return strings.Compare(a, b)
	})
	ranks := make(map[string]int, len(ordered))
	rank := 0
	for i, id := range ordered {
		if i > 0 && scalars[id].compare(scalars[ordered[i-1]]) != 0 {
			rank++
		}
		ranks[id] = rank
	}
	return ranks
}

func relationSymbol(order int) string {
	switch {
	case order < 0:
		return "<"
	case order > 0:
		return ">"
	default:
		return "="
	}
}
