package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEveryInventoryRefusalHasARow holds the api tests' refusal tables to the inventory: every
// refusal of rows 3 to 21 by its entry, and every branch and shared entry function of rows 1 and 2.
// Each declared entry, function and branch must be one the inventory holds, and none is declared
// twice. A refusal no credential of its branch reaches (unreachable) needs no row, and a table
// that claims one reaches it fails. A failure names what is missing with the route, field and
// branch an entry gives it.
func TestEveryInventoryRefusalHasARow(t *testing.T) {
	t.Parallel()
	inventory := readIdentifierInventory(t)
	coverage := declaredLoneCRFieldCoverage()

	refusals := map[string]identifierEntry{}
	unreachable := map[string]identifierEntry{}
	for _, entry := range inventory.Entries {
		switch entry.Class {
		case classRefuses:
			if entry.Unreachable {
				unreachable[entry.ID] = entry
			} else {
				refusals[entry.ID] = entry
			}
		case classCompat, classReads, classUnreadAtBase:
			// None of these is a refusal the head build makes, so no table declares a row for it.
		default:
			t.Errorf("%s: class %q is one this test does not read", entry.named(), entry.Class)
		}
	}
	declared := map[string]bool{}
	for _, id := range coverage.EntryIDs {
		if declared[id] {
			t.Errorf("the refusal tables name entry %s twice", id)
		}
		declared[id] = true
		if entry, held := unreachable[id]; held {
			t.Errorf("the refusal tables reach %s, which %s says no credential of its branch reaches: %s", entry.named(), identifierInventoryPath, entry.NoControl)
			continue
		}
		if _, refuses := refusals[id]; !refuses {
			t.Errorf("the refusal tables name entry %s, which is no refuses entry of %s", id, identifierInventoryPath)
		}
	}
	for _, id := range slices.Sorted(mapsKeys(refusals)) {
		if entry := refusals[id]; entry.Row >= 3 && !declared[id] {
			t.Errorf("row %d's refusal of %s has no row in the refusal tables", entry.Row, entry.named())
		}
	}

	symbols, known := loneCRRowSymbols(t, inventory, refusals)

	branches := map[[2]string]identifierEntry{}
	for _, id := range slices.Sorted(mapsKeys(refusals)) {
		entry := refusals[id]
		if entry.Row > 2 {
			continue
		}
		pair := [2]string{strconv.Itoa(entry.Row), entry.Branch}
		if _, seen := branches[pair]; !seen {
			branches[pair] = entry
		}
	}
	coveredBranches := map[[2]string]bool{}
	coveredSymbols := map[[2]string]bool{}
	seenTriples := map[[3]string]bool{}
	for _, triple := range coverage.Row12Branches {
		if seenTriples[triple] {
			t.Errorf("the refusal tables declare %v twice", triple)
		}
		seenTriples[triple] = true
		row, err := strconv.Atoi(triple[0])
		if err != nil || (row != 1 && row != 2) {
			t.Errorf("the refusal tables declare %v, whose row is neither 1 nor 2", triple)
			continue
		}
		if !known[triple[1]] {
			t.Errorf("the refusal tables declare %v, whose entry function is no shared boundary %s names", triple, identifierInventoryPath)
		}
		if _, refuses := branches[[2]string{triple[0], triple[2]}]; !refuses {
			t.Errorf("the refusal tables declare %v, whose branch is no branch of a row %d refusal any credential reaches", triple, row)
		}
		coveredBranches[[2]string{triple[0], triple[2]}] = true
		coveredSymbols[[2]string{triple[0], triple[1]}] = true
	}
	for _, pair := range slices.SortedFunc(mapsKeys(branches), comparePairs) {
		if !coveredBranches[pair] {
			t.Errorf("row %s's branch %q has no row in the refusal tables; one of its entries is %s", pair[0], pair[1], branches[pair].named())
		}
	}
	for _, row := range []int{1, 2} {
		for _, name := range slices.Sorted(mapsKeys(symbols[row])) {
			if !coveredSymbols[[2]string{strconv.Itoa(row), name}] {
				t.Errorf("row %d's entry function %s has no row in the refusal tables; one of the row's entries is %s",
					row, name, exampleEntryOf(refusals, row, name).named())
			}
		}
	}
}

// TestNoCompatFormStoresItsLoneCR holds each compatibility form of the inventory, a lone-CR form a
// route still answers with the refusal it gave before, to storing nothing that can hold the lone CR
// (compatFormsThatStoreTheirLoneCR). A form it names is refused before it stores anything instead,
// by an entry of its own that answers the form for its old entry (answeredBy).
func TestNoCompatFormStoresItsLoneCR(t *testing.T) {
	t.Parallel()
	if stored := compatFormsThatStoreTheirLoneCR(readIdentifierInventory(t).Entries); len(stored) > 0 {
		t.Errorf("compat forms whose stored effects can hold their lone CR (%d):\n\t%s", len(stored), strings.Join(stored, "\n\t"))
	}

	t.Run("only what can hold the value fails", func(t *testing.T) {
		kept := []identifierCompat{{Form: "only", KeyStoresAnswer: true}}
		for _, row := range []struct {
			entry identifierEntry
			fails bool
		}{
			{identifierEntry{ID: "a path value its key keeps", Field: "path:session_id", Compat: kept}, true},
			{identifierEntry{ID: "a path value its key effect keeps", Field: "path:session_id", Compat: []identifierCompat{{Form: "only", Effects: []string{"request_keys"}}}}, true},
			{identifierEntry{ID: "a query value its key keeps", Field: "?session", Compat: kept}, false},
			{identifierEntry{ID: "a body value its key keeps", Field: "actor.id", Compat: kept}, false},
			{identifierEntry{ID: "a path value no key keeps", Field: "path:session_id", Compat: []identifierCompat{{Form: "only"}}}, false},
			{identifierEntry{ID: "a body value whose form appends an event", Field: "actor.id", Compat: []identifierCompat{{Form: "only", Effects: []string{"events:ask.follower_added"}}}}, true},
		} {
			if got := compatFormsThatStoreTheirLoneCR([]identifierEntry{row.entry}); (len(got) > 0) != row.fails {
				t.Errorf("%s: named %q, want it named %t", row.entry.ID, got, row.fails)
			}
		}
	})
}

// compatFormsThatStoreTheirLoneCR names each compat form of entries whose answer stores something
// that can hold the lone CR it was sent. A key that keeps the answer (keyStoresAnswer, or a
// request_keys effect) stores its row, whose path is the request's decoded path (claimRequestKey):
// it holds a path value's lone CR, while the body and the query reach only request_digest, a hash,
// and the answer, a refusal, shows a lone-CR identifier only in lonecr.Diagnostic's words. Any other
// effect is a write of the refused request that the inventory does not show leaves the value out.
func compatFormsThatStoreTheirLoneCR(entries []identifierEntry) []string {
	var stored []string
	for _, entry := range entries {
		for _, compat := range entry.Compat {
			keyRow := compat.KeyStoresAnswer || slices.Contains(compat.Effects, "request_keys")
			if keyRow && strings.HasPrefix(entry.Field, "path:") {
				stored = append(stored, fmt.Sprintf("%s: compat form %q is kept under its key, whose row's path holds the lone CR", entry.named(), compat.Form))
			}
			for _, effect := range compat.Effects {
				if effect != "request_keys" {
					stored = append(stored, fmt.Sprintf("%s: compat form %q stores %s", entry.named(), compat.Form, effect))
				}
			}
		}
	}
	return stored
}

// loneCRRowSymbols is, by row, each shared entry function of rows 1 and 2 that a reachable refusal
// passes through, which the refusal tables must cover: the union of the via lists of the row's
// reachable refuses entries, each a function the inventory's boundaries name or, on row 1, a direct
// caller of bearerSessionActor. A function only compat or unreachable entries pass through is
// proven by their own cases, so it is not required. An entry with no via fails, and its own
// boundary stands in for it, so the rest of the check still runs. known is every function and
// direct caller the boundaries name, which a via or a declared triple may name.
func loneCRRowSymbols(t *testing.T, inventory identifierInventory, refusals map[string]identifierEntry) (map[int]map[string]bool, map[string]bool) {
	t.Helper()
	var direct []string
	if raw, listed := inventory.Boundaries["directBearerSessionActorCallers"]; !listed || json.Unmarshal(raw, &direct) != nil || len(direct) == 0 {
		t.Errorf("%s lists no directBearerSessionActorCallers", identifierInventoryPath)
	}
	known := map[string]bool{}
	for name := range inventory.Boundaries {
		known[name] = name != "directBearerSessionActorCallers"
	}
	for _, caller := range direct {
		known[caller] = true
	}
	required := map[int]map[string]bool{1: {}, 2: {}}
	for _, id := range slices.Sorted(mapsKeys(refusals)) {
		entry := refusals[id]
		if entry.Row > 2 {
			continue
		}
		if entry.Via != nil {
			for _, name := range entry.Via {
				if !known[name] {
					t.Errorf("%s passes through %s, which is no shared boundary %s names", entry.named(), name, identifierInventoryPath)
					continue
				}
				required[entry.Row][name] = true
			}
			continue
		}
		t.Errorf("%s names no via, the shared functions its request passes through", entry.named())
		file, function, _ := strings.Cut(entry.Boundary, " ")
		if known[function] {
			required[entry.Row][function] = true
		}
		if entry.Row != 1 {
			continue
		}
		for _, caller := range direct {
			if callerFile, _, _ := strings.Cut(caller, ":"); callerFile == file {
				required[1][caller] = true
			}
		}
	}
	for _, row := range []int{1, 2} {
		if len(required[row]) == 0 {
			t.Errorf("no reachable refuses entry of row %d passes through a shared boundary of %s", row, identifierInventoryPath)
		}
	}
	return required, known
}

// exampleEntryOf is a refusal of row reached through name: one whose via names it, or whose
// boundary names it or its file for a direct caller written file:line, and else the row's first
// refusal.
func exampleEntryOf(refusals map[string]identifierEntry, row int, name string) identifierEntry {
	file, _, _ := strings.Cut(name, ":")
	var first identifierEntry
	for _, id := range slices.Sorted(mapsKeys(refusals)) {
		entry := refusals[id]
		if entry.Row != row {
			continue
		}
		if first.ID == "" {
			first = entry
		}
		if slices.Contains(entry.Via, name) || strings.Contains(entry.Boundary, name) || strings.HasPrefix(entry.Boundary, file+" ") {
			return entry
		}
	}
	return first
}

func comparePairs(left, right [2]string) int {
	if compared := strings.Compare(left[0], right[0]); compared != 0 {
		return compared
	}
	return strings.Compare(left[1], right[1])
}

func mapsKeys[K comparable, V any](values map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for key := range values {
			if !yield(key) {
				return
			}
		}
	}
}
