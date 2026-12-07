package capacity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// censusFixture is the path of a hand-written census reading under testdata/census.
func censusFixture(name string) string { return filepath.Join("testdata", "census", name) }

// readCensusFixture reads a hand-written census reading through ReadCensus.
func readCensusFixture(t *testing.T, name string) (Census, string) {
	t.Helper()
	census, digest, err := ReadCensus(censusFixture(name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return census, digest
}

// fileDigest is the SHA-256 of the file's bytes, computed here apart from the package's reader.
func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// readyCensus is the hand-written ready.json with its rows replaced by n ready rows of the
// repository it declares, numbered 1 to n, each with the evidence of its ready row 6101 (whose
// head entered no queue), a head of its own and a ready second in the first ten hours of the
// cohort, a minute apart, so that rows i and i+600 share a second.
func readyCensus(t *testing.T, n int) Census {
	t.Helper()
	census, _ := readCensusFixture(t, "ready.json")
	i := slices.IndexFunc(census.Rows, func(row CensusRow) bool { return row.Number == 6101 })
	if i < 0 || len(census.Rows[i].Evidence.QueueEntries) != 0 {
		t.Fatal("ready.json lost its ready row 6101 with no queue entry")
	}
	template := census.Rows[i]
	rows := make([]CensusRow, n)
	for i := range rows {
		row := template
		head := fmt.Sprintf("%040x", i+1)
		at := census.CohortFrom.Add(time.Duration(i%600) * time.Minute)
		row.Number, row.Head, row.ReadyAt = i+1, &head, &at
		rows[i] = row
	}
	census.Rows = rows
	return census
}

// writtenCensus writes census and reads it back, answering the reading and its digest.
func writtenCensus(t *testing.T, census Census) (Census, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "census.json")
	digest, _, err := WriteCensus(path, census)
	if err != nil {
		t.Fatal(err)
	}
	read, readDigest, err := ReadCensus(path)
	if err != nil || readDigest != digest || readDigest != fileDigest(t, path) {
		t.Fatalf("census read back: digest %s, written %s, file %s: %v", readDigest, digest, fileDigest(t, path), err)
	}
	return read, digest
}

// edited writes the JSON document at path, as edit leaves it, to a file of the test's own and
// answers that file's path. Numbers stay as written.
func edited(t *testing.T, path string, edit func(doc map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	edit(doc)
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "edited.json")
	if err := os.WriteFile(file, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// object is the JSON object at the path of member names and list indices under doc.
func object(t *testing.T, doc map[string]any, path ...any) map[string]any {
	t.Helper()
	var at any = doc
	for _, step := range path {
		switch step := step.(type) {
		case string:
			at = at.(map[string]any)[step]
		case int:
			at = at.([]any)[step]
		}
	}
	found, ok := at.(map[string]any)
	if !ok {
		t.Fatalf("no object at %v", path)
	}
	return found
}

// membersOf is the member names of the object at path in the JSON document at file.
func membersOf(t *testing.T, file string, path ...any) []string {
	t.Helper()
	var names []string
	edited(t, file, func(doc map[string]any) { names = slices.Sorted(maps.Keys(object(t, doc, path...))) })
	return names
}

// sourceID is <repository>#<number>, written here apart from the package's own.
func sourceID(repository string, number int) string { return fmt.Sprintf("%s#%d", repository, number) }

// requireCanonical fails the test unless data is the JSON it holds as a sorted-key encoding
// writes it: each object's members in canonical key order, two-space indented, one newline.
func requireCanonical(t *testing.T, name string, data []byte) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	sorted, err := json.MarshalIndent(doc, "", "  ")
	if err != nil || !bytes.Equal(append(sorted, '\n'), data) {
		t.Fatalf("%s is not in canonical key order: %v", name, err)
	}
}

// N = 944 gives 10 copies each and no remainder, and N = 915 gives 10 each and 290 drawn
// sources with one more (9440 − 915·10 = 290): 9,440 copies in all, every copy at its source's
// ready second, in the order of second, repository, number and k, each named
// <repository>#<number>/<k>. N = 9,441 is refused, and so is the empty cohort of a complete
// discovery, which has no arrival to copy and no N to divide by.
func TestTheManifestHoldsTheTargetAtTheRecordedSeconds(t *testing.T) {
	t.Parallel()
	for _, want := range []struct{ n, each, drawn int }{{944, 10, 0}, {915, 10, 290}} {
		census, digest := writtenCensus(t, readyCensus(t, want.n))
		m, err := BuildManifest(census, digest, 7, 9440, "test")
		if err != nil {
			t.Fatalf("N = %d: %v", want.n, err)
		}
		if m.N != want.n || m.Target != 9440 || len(m.Sources) != want.n || len(m.Remainder) != want.drawn {
			t.Fatalf("N = %d: manifest has n %d, target %d, %d sources and %d drawn; want %d drawn", want.n, m.N, m.Target, len(m.Sources), len(m.Remainder), want.drawn)
		}
		counts := map[int]int{}
		for _, source := range m.Sources {
			counts[source.Copies]++
		}
		wantCounts := map[int]int{want.each: want.n - want.drawn}
		if want.drawn > 0 {
			wantCounts[want.each+1] = want.drawn
		}
		if !maps.Equal(counts, wantCounts) {
			t.Fatalf("N = %d: sources by copy count %v, want %v", want.n, counts, wantCounts)
		}
		second := map[string]time.Time{}
		for _, row := range census.Rows {
			second[sourceID(row.Repository, row.Number)] = *row.ReadyAt
		}
		copies := m.Copies()
		if len(copies) != 9440 {
			t.Fatalf("N = %d: %d copies, want 9440", want.n, len(copies))
		}
		for i, c := range copies {
			id := sourceID(c.Source.Repository, c.Source.Number)
			at, held := second[id]
			if !held || !c.Source.ReadyAt.Equal(at) || c.ID != fmt.Sprintf("%s/%d", id, c.Ordinal) || c.Ordinal < 1 || c.Ordinal > c.Source.Copies {
				t.Fatalf("N = %d: copy %d is %s of %s at %s, and the census has %s ready at %s", want.n, i, c.ID, id, c.Source.ReadyAt, id, at)
			}
			if i == 0 {
				continue
			}
			p := copies[i-1]
			if earlier := p.Source.ReadyAt.Before(c.Source.ReadyAt) || p.Source.ReadyAt.Equal(c.Source.ReadyAt) && (p.Source.Repository < c.Source.Repository ||
				p.Source.Repository == c.Source.Repository && (p.Source.Number < c.Source.Number || p.Source.Number == c.Source.Number && p.Ordinal < c.Ordinal)); !earlier {
				t.Fatalf("N = %d: copy %s comes after %s", want.n, c.ID, p.ID)
			}
		}
	}

	// 9,441 rows are refused by the count alone, so they need no file of nineteen megabytes.
	if m, err := BuildManifest(readyCensus(t, 9441), strings.Repeat("e", 64), 7, 9440, "test"); err == nil || !strings.Contains(err.Error(), "9441") || !reflect.DeepEqual(m, Manifest{}) {
		t.Fatalf("N = 9441 over a target of 9440 gave %d sources and error %v; want a refusal naming N", len(m.Sources), err)
	}

	empty, digest := readCensusFixture(t, "discovery-complete-empty.json")
	if m, err := BuildManifest(empty, digest, 7, 9440, "test"); err == nil || !strings.Contains(err.Error(), "no ready row") || !reflect.DeepEqual(m, Manifest{}) {
		t.Fatalf("an empty complete cohort gave %d sources and error %v; want a refusal of N = 0", len(m.Sources), err)
	}
}

// Two builds of one census and seed give one manifest, byte for byte; another seed gives another
// draw and digest with the same N and the same copy counts. Seed 0 is a seed like any other.
func TestTheSameInputsGiveTheSameManifest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	censusPath := filepath.Join(dir, "census.json")
	if _, _, err := WriteCensus(censusPath, readyCensus(t, 915)); err != nil {
		t.Fatal(err)
	}
	build := func(seed uint64, name string) (Manifest, string, []byte) {
		t.Helper()
		census, digest, err := ReadCensus(censusPath)
		if err != nil {
			t.Fatal(err)
		}
		m, err := BuildManifest(census, digest, seed, 9440, "test")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		sum, size, err := WriteManifest(path, m)
		if err != nil {
			t.Fatal(err)
		}
		read, readSum, err := ReadManifest(path)
		if err != nil || readSum != sum || sum != fileDigest(t, path) || !reflect.DeepEqual(read, m) {
			t.Fatalf("seed %d: manifest read back: digest %s, written %s, equal %t: %v", seed, readSum, sum, reflect.DeepEqual(read, m), err)
		}
		data, err := os.ReadFile(path)
		if err != nil || int64(len(data)) != size {
			t.Fatalf("seed %d: %d bytes, written %d: %v", seed, len(data), size, err)
		}
		requireCanonical(t, name, data)
		return m, sum, data
	}
	one, first, firstBytes := build(7, "one.json")
	_, second, secondBytes := build(7, "two.json")
	if first != second || !bytes.Equal(firstBytes, secondBytes) {
		t.Fatalf("one census and seed gave digests %s and %s", first, second)
	}
	other, third, _ := build(8, "other.json")
	if third == first || slices.Equal(other.Remainder, one.Remainder) {
		t.Fatalf("seed 8 gave digest %s and the remainder of seed 7", third)
	}
	copyCounts := func(m Manifest) map[int]int {
		counts := map[int]int{}
		for _, source := range m.Sources {
			counts[source.Copies]++
		}
		return counts
	}
	if other.N != one.N || len(other.Remainder) != len(one.Remainder) || !maps.Equal(copyCounts(other), copyCounts(one)) {
		t.Fatalf("seed 8 gave N %d and copy counts %v; seed 7 gave N %d and %v", other.N, copyCounts(other), one.N, copyCounts(one))
	}
	zero, _, zeroBytes := build(0, "zero.json")
	if zero.Seed != 0 || len(zero.Remainder) != 290 || !bytes.Contains(zeroBytes, []byte(`"seed": "0"`)) {
		t.Fatalf("seed 0 gave seed %d and %d drawn sources", zero.Seed, len(zero.Remainder))
	}
}

// The draw of seed 7 over five sources and a target of 12, worked by hand: ⌊12/5⌋ = 2 copies
// each and 12 − 5·2 = 2 drawn. An independent probe of math/rand/v2 (rand.New(rand.NewPCG(7, 0)),
// IntN(5) then IntN(4)) gives 1, then 0. The forward partial Fisher–Yates shuffle swaps index 0
// with 0 + 1 and index 1 with 1 + 0, so the draw takes canonical indices 1, then 0, and the copy
// counts in canonical order are 3, 3, 2, 2, 2. five-ready.json's canonical order, by ready
// second, repository and number, is 6203 (10:00:01), 6201 (10:00:05), 6205 (10:00:07), then
// 6202 and 6204, which share 10:00:09: the draw takes 6201, then 6203.
func TestTheRemainderDrawIsFixed(t *testing.T) {
	t.Parallel()
	source := rand.NewPCG(7, 0)
	if first, second := uniformBelow(source, 5), uniformBelow(source, 4); first != 1 || second != 0 {
		t.Fatalf("PCG(7, 0) draws %d below 5 and %d below 4; math/rand/v2's IntN draws 1 and 0", first, second)
	}
	census, digest := readCensusFixture(t, "five-ready.json")
	m, err := BuildManifest(census, digest, 7, 12, "test")
	if err != nil {
		t.Fatal(err)
	}
	const repo = "cybermonklabs/legion"
	want := []struct {
		number, copies int
		at             string
	}{{6203, 3, "10:00:01"}, {6201, 3, "10:00:05"}, {6205, 2, "10:00:07"}, {6202, 2, "10:00:09"}, {6204, 2, "10:00:09"}}
	if m.N != 5 || len(m.Sources) != len(want) {
		t.Fatalf("N = %d with %d sources, want 5", m.N, len(m.Sources))
	}
	var wantCopies []string
	for i, w := range want {
		at, err := time.Parse(time.RFC3339, "2026-11-25T"+w.at+"Z")
		if err != nil {
			t.Fatal(err)
		}
		s := m.Sources[i]
		if s.Repository != repo || s.Number != w.number || s.Copies != w.copies || !s.ReadyAt.Equal(at) || s.Head != strings.Repeat(fmt.Sprint(w.number), 10) {
			t.Fatalf("source %d is %s#%d with %d copies at %s, want #%d with %d at %s", i, s.Repository, s.Number, s.Copies, s.ReadyAt, w.number, w.copies, at)
		}
		for k := 1; k <= w.copies; k++ {
			wantCopies = append(wantCopies, fmt.Sprintf("%s#%d/%d", repo, w.number, k))
		}
	}
	if wantRemainder := []string{repo + "#6201", repo + "#6203"}; !slices.Equal(m.Remainder, wantRemainder) {
		t.Fatalf("remainder %v, want %v", m.Remainder, wantRemainder)
	}
	var gotCopies []string
	for _, c := range m.Copies() {
		gotCopies = append(gotCopies, c.ID)
		if c.Drawn != (c.Ordinal == 3) {
			t.Fatalf("copy %s drawn %t", c.ID, c.Drawn)
		}
	}
	if !slices.Equal(gotCopies, wantCopies) {
		t.Fatalf("copies %v, want %v", gotCopies, wantCopies)
	}
}

// The manifest holds the window's digest and the cohort span, the census reading's digest, N,
// the seed and each drawn source, and ReadManifest refuses it without any one of them, with
// sources of two repositories, or with a remainder that is not the seed's draw. The census
// declares its repository, and a ready row of another is refused before N is counted.
func TestTheManifestNamesItsInputs(t *testing.T) {
	t.Parallel()
	census, digest := readCensusFixture(t, "ready.json")
	if digest != fileDigest(t, censusFixture("ready.json")) {
		t.Fatalf("ReadCensus answered digest %s for ready.json", digest)
	}
	m, err := BuildManifest(census, digest, 7, 9440, "test")
	if err != nil {
		t.Fatal(err)
	}
	if m.WindowDigest != strings.Repeat("b", 64) || !m.CohortFrom.Equal(time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)) ||
		!m.CohortEnd.Equal(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)) || m.SourceDigest != digest || m.N != 3 || m.Seed != 7 ||
		m.Target != 9440 || m.ProducerRevision != "test" {
		t.Fatalf("manifest names window %s, cohort [%s, %s), census %s, N %d, seed %d, target %d", m.WindowDigest, m.CohortFrom, m.CohortEnd, m.SourceDigest, m.N, m.Seed, m.Target)
	}
	// 9440 = 3·3146 + 2: two of the three sources drawn, each once, each with 3147 copies.
	byID := map[string]ManifestSource{}
	for _, s := range m.Sources {
		byID[sourceID(s.Repository, s.Number)] = s
	}
	if len(m.Remainder) != 2 || m.Remainder[0] == m.Remainder[1] {
		t.Fatalf("remainder %v, want two different sources", m.Remainder)
	}
	for _, id := range m.Remainder {
		if byID[id].Copies != 3147 {
			t.Fatalf("drawn source %s has %d copies, want 3147", id, byID[id].Copies)
		}
	}
	for _, row := range census.Rows {
		s, held := byID[sourceID(row.Repository, row.Number)]
		if held != (row.Status == CensusReady) || held && (s.Head != *row.Head || !s.ReadyAt.Equal(*row.ReadyAt)) {
			t.Fatalf("row %s (%s) is source %+v", row.ID(), row.Status, s)
		}
	}

	path := filepath.Join(t.TempDir(), "manifest.json")
	if _, _, err := WriteManifest(path, m); err != nil {
		t.Fatal(err)
	}
	refused := func(name, file, want string) {
		t.Helper()
		if read, _, err := ReadManifest(file); err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(read, Manifest{}) {
			t.Errorf("%s: ReadManifest answered %v; want a refusal naming %q", name, err, want)
		}
	}
	for _, member := range membersOf(t, path) {
		refused("without "+member, edited(t, path, func(doc map[string]any) { delete(doc, member) }), member)
	}
	for _, member := range membersOf(t, path, "sources", 0) {
		refused("source without "+member, edited(t, path, func(doc map[string]any) { delete(object(t, doc, "sources", 0), member) }), member)
	}
	for name, mutation := range map[string]struct {
		edit func(doc map[string]any)
		want string
	}{
		"an unknown member":         {func(doc map[string]any) { doc["census_repository"] = "cybermonklabs/legion" }, "census_repository"},
		"another schema_version":    {func(doc map[string]any) { doc["schema_version"] = 2 }, "schema_version"},
		"a seed as a number":        {func(doc map[string]any) { doc["seed"] = 7 }, "seed"},
		"a seed with a leading 0":   {func(doc map[string]any) { doc["seed"] = "07" }, "seed"},
		"a null seed":               {func(doc map[string]any) { doc["seed"] = nil }, "seed"},
		"an N the sources lack":     {func(doc map[string]any) { doc["n"] = 4 }, "n 4"},
		"a remainder short a draw":  {func(doc map[string]any) { doc["remainder"] = doc["remainder"].([]any)[:1] }, "remainder"},
		"a null remainder":          {func(doc map[string]any) { doc["remainder"] = nil }, "remainder"},
		"a remainder out of order":  {func(doc map[string]any) { r := doc["remainder"].([]any); r[0], r[1] = r[1], r[0] }, "remainder"},
		"a copy count off the rule": {func(doc map[string]any) { object(t, doc, "sources", 0)["copies"] = 9440 }, "copies"},
		"one source at two ready seconds": {func(doc map[string]any) {
			first := object(t, doc, "sources", 0)
			later := object(t, doc, "sources", 2)
			oldID := later["repository"].(string) + "#" + later["number"].(json.Number).String()
			newID := first["repository"].(string) + "#" + first["number"].(json.Number).String()
			later["number"], later["head"] = first["number"], first["head"]
			for i, id := range doc["remainder"].([]any) {
				if id == oldID {
					doc["remainder"].([]any)[i] = newID
				}
			}
		}, "source"},
		"sources of two repositories": {func(doc map[string]any) {
			object(t, doc, "sources", 1)["repository"] = "cybermonklabs/oh-my-pi"
		}, "cybermonklabs/oh-my-pi#"},
		"a source off its second": {func(doc map[string]any) { object(t, doc, "sources", 0)["ready_at"] = "2026-11-23T10:00:00.5Z" }, "second"},
	} {
		refused(name, edited(t, path, mutation.edit), mutation.want)
	}

	// A ready row of another repository is refused, naming it, rather than counted or dropped.
	foreign := census
	foreign.Rows = slices.Clone(census.Rows)
	i := slices.IndexFunc(foreign.Rows, func(row CensusRow) bool { return row.Number == 6102 })
	foreign.Rows[i].Repository = "cybermonklabs/oh-my-pi"
	if m, err := BuildManifest(foreign, digest, 7, 9440, "test"); err == nil || !strings.Contains(err.Error(), "cybermonklabs/oh-my-pi#6102") || !reflect.DeepEqual(m, Manifest{}) {
		t.Fatalf("a ready row of another repository gave N %d and error %v", m.N, err)
	}
	file := edited(t, censusFixture("ready.json"), func(doc map[string]any) { object(t, doc, "rows", 3)["repository"] = "cybermonklabs/oh-my-pi" })
	if _, _, err := ReadCensus(file); err == nil || !strings.Contains(err.Error(), "cybermonklabs/oh-my-pi#6102") {
		t.Fatalf("ReadCensus took a ready row of another repository: %v", err)
	}
}

// A census with an incomplete row gives no manifest and names the row, whether its gates were
// misread or its base at readiness is unknown, and so does a census whose discovery was not
// collected or is incomplete, with its reasons, though it holds no row at all. carry_in and
// never_ready rows are no arrivals and count for nothing in N.
func TestAManifestOfAnIncompleteCensusIsRefused(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]string{
		"incomplete-row.json":          {"cybermonklabs/legion#6104", "queue_entry_before_ready"},
		"unknown-base.json":            {"cybermonklabs/legion#6107", ReasonUnknownBaseAtReadiness},
		"discovery-not-collected.json": {DiscoveryNotCollected, ReasonDiscoveryNotCollected},
		"discovery-incomplete.json": {DiscoveryIncomplete, ReasonDiscoveryIncomplete, "inventory_page_chain_unfinished",
			"capacity/cybermonklabs__legion/inventory.jsonl#page=3"},
	} {
		census, digest := readCensusFixture(t, name)
		if strings.HasPrefix(name, "discovery-") && len(census.Rows) != 0 {
			t.Fatalf("%s holds %d rows; it is the census of no candidate", name, len(census.Rows))
		}
		m, err := BuildManifest(census, digest, 7, 9440, "test")
		if err == nil || !reflect.DeepEqual(m, Manifest{}) {
			t.Fatalf("%s gave a manifest of N %d: %v", name, m.N, err)
		}
		for _, word := range want {
			if !strings.Contains(err.Error(), word) {
				t.Errorf("%s: refusal %q does not name %q", name, err, word)
			}
		}
	}

	census, digest := readCensusFixture(t, "ready.json")
	m, err := BuildManifest(census, digest, 7, 9440, "test")
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]int{}
	for _, row := range census.Rows {
		statuses[row.Status]++
	}
	if !maps.Equal(statuses, map[string]int{CensusReady: 3, CensusCarryIn: 1, CensusNeverReady: 1}) || m.N != 3 {
		t.Fatalf("ready.json rows by status %v gave N = %d, want the three ready rows alone", statuses, m.N)
	}
	for _, s := range m.Sources {
		if s.Number == 6090 || s.Number == 6095 {
			t.Fatalf("the %d row became a source", s.Number)
		}
	}
}

// Each hand-written census reading reads and is written again byte for byte, in canonical key
// order: discovery complete (an empty one included, which stays complete), not_collected and
// incomplete with their reasons, an incomplete row with a null base. So does an incomplete row
// holding a required context that no rule binds to an App and no run reported, its app_id an
// explicit null and never 0, empty or another App, and that row still gives no manifest. An
// unknown member, a missing member at any level (that null app_id's included), a ready row with
// no ready second, another schema_version, a discovery header its reasons do not support, a
// missing census repository and a row against it, a known App id that is no decimal id, a check
// of no known App with a run, as code scanning or required of a ready or carry_in row, and two
// checks of one context out of their order, an unknown App first, are each refused.
func TestTheCensusReadingIsReadStrictly(t *testing.T) {
	t.Parallel()
	names := []string{"discovery-complete-empty.json", "discovery-incomplete.json", "discovery-not-collected.json",
		"five-ready.json", "incomplete-row.json", "oh-my-pi-ready.json", "ready.json", "unknown-base.json"}
	entries, err := os.ReadDir(filepath.Join("testdata", "census"))
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	for _, entry := range entries {
		held = append(held, entry.Name())
	}
	if !slices.Equal(held, names) {
		t.Fatalf("testdata/census holds %v, want %v", held, names)
	}
	for _, name := range names {
		path := censusFixture(name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		census, digest := readCensusFixture(t, name)
		if digest != fileDigest(t, path) {
			t.Fatalf("%s: digest %s is not the file's", name, digest)
		}
		out := filepath.Join(t.TempDir(), name)
		written, _, err := WriteCensus(out, census)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		again, err := os.ReadFile(out)
		if err != nil || written != digest || !bytes.Equal(again, data) {
			t.Fatalf("%s did not round-trip byte for byte: digest %s, read %s: %v", name, written, digest, err)
		}
		requireCanonical(t, name, data)
	}
	empty, _ := readCensusFixture(t, "discovery-complete-empty.json")
	notCollected, _ := readCensusFixture(t, "discovery-not-collected.json")
	partial, _ := readCensusFixture(t, "discovery-incomplete.json")
	unknown, _ := readCensusFixture(t, "unknown-base.json")
	switch {
	case empty.DiscoveryStatus != DiscoveryComplete || len(empty.DiscoveryReasons) != 0 || len(empty.Rows) != 0:
		t.Fatalf("complete empty discovery read as %s with %v", empty.DiscoveryStatus, empty.DiscoveryReasons)
	case notCollected.DiscoveryStatus != DiscoveryNotCollected || !slices.Equal(notCollected.DiscoveryReasons,
		[]DiscoveryReason{{ReasonDiscoveryNotCollected, "cybermonklabs/legion", "pull_request_discovery"}}):
		t.Fatalf("not_collected discovery read as %s with %v", notCollected.DiscoveryStatus, notCollected.DiscoveryReasons)
	case partial.DiscoveryStatus != DiscoveryIncomplete || !slices.Equal(partial.DiscoveryReasons, []DiscoveryReason{
		{"inventory_page_chain_unfinished", "cybermonklabs/legion", "capacity/cybermonklabs__legion/inventory.jsonl#page=3"},
		{ReasonDiscoveryIncomplete, "cybermonklabs/legion", "pull_request_discovery"}}):
		t.Fatalf("incomplete discovery read as %s with %v", partial.DiscoveryStatus, partial.DiscoveryReasons)
	case len(unknown.Rows) != 2 || unknown.Rows[1].Status != CensusIncomplete || unknown.Rows[1].BaseAtReadiness != nil ||
		unknown.Rows[1].Reason == nil || *unknown.Rows[1].Reason != ReasonUnknownBaseAtReadiness:
		t.Fatalf("the unknown-base reading's rows read as %+v", unknown.Rows)
	}

	refused := func(name, file, want string) {
		t.Helper()
		if read, _, err := ReadCensus(file); err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(read, Census{}) {
			t.Errorf("%s: ReadCensus answered %v; want a refusal naming %q", name, err, want)
		}
	}
	ready := censusFixture("ready.json")
	for _, at := range [][]any{nil, {"required_check_course"}, {"rows", 3}, {"rows", 3, "evidence"}, {"rows", 3, "evidence", "approvals", 0},
		{"rows", 3, "evidence", "approvals", 1, "permission"}, {"rows", 3, "evidence", "code_owners", 0}, {"rows", 3, "evidence", "code_scanning"},
		{"rows", 3, "evidence", "queue_entries", 0}, {"rows", 3, "evidence", "required_checks", 0}} {
		for _, member := range membersOf(t, ready, at...) {
			refused(fmt.Sprintf("without %s of %v", member, at), edited(t, ready, func(doc map[string]any) { delete(object(t, doc, at...), member) }), member)
		}
	}
	reason := func(code string) map[string]any {
		return map[string]any{"code": code, "repository": "cybermonklabs/legion", "source": "pull_request_discovery"}
	}
	unreported := func(check map[string]any) {
		for _, member := range []string{"app_id", "check_run_id", "completed_at", "conclusion"} {
			check[member] = nil
		}
	}
	for name, mutation := range map[string]struct {
		fixture string
		edit    func(doc map[string]any)
		want    string
	}{
		"an unknown member":          {"ready.json", func(doc map[string]any) { doc["census_repositories"] = []any{} }, "census_repositories"},
		"an unknown row member":      {"ready.json", func(doc map[string]any) { object(t, doc, "rows", 2)["ready_second"] = nil }, "ready_second"},
		"an unknown evidence member": {"ready.json", func(doc map[string]any) { object(t, doc, "rows", 2, "evidence")["codeql"] = nil }, "codeql"},
		"a member named in another case": {"ready.json", func(doc map[string]any) {
			doc["Schema_Version"] = doc["schema_version"]
			delete(doc, "schema_version")
		}, "Schema_Version"},
		"a ready row with no ready second": {"ready.json", func(doc map[string]any) { object(t, doc, "rows", 2)["ready_at"] = nil }, "ready_at"},
		"a ready row into another base": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2)["base_at_readiness"] = "release"
		}, "main"},
		"another schema_version":     {"ready.json", func(doc map[string]any) { doc["schema_version"] = 2 }, "schema_version 2"},
		"an empty census_repository": {"discovery-not-collected.json", func(doc map[string]any) { doc["census_repository"] = "" }, "census_repository"},
		"a null census_repository":   {"discovery-incomplete.json", func(doc map[string]any) { doc["census_repository"] = nil }, "census_repository"},
		"a row of another repository": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 1)["repository"] = "cybermonklabs/oh-my-pi"
		}, "cybermonklabs/oh-my-pi#6095"},
		"a discovery reason of another repository": {"discovery-incomplete.json", func(doc map[string]any) {
			object(t, doc, "discovery_reasons", 0)["repository"] = "cybermonklabs/oh-my-pi"
		}, "discovery reason"},
		"an unsupported discovery_status": {"ready.json", func(doc map[string]any) { doc["discovery_status"] = "partial" }, "partial"},
		"complete discovery with a reason": {"ready.json", func(doc map[string]any) {
			doc["discovery_reasons"] = []any{reason(ReasonDiscoveryIncomplete)}
		}, "complete discovery"},
		"not_collected discovery without its reason": {"discovery-not-collected.json", func(doc map[string]any) {
			doc["discovery_reasons"] = []any{}
		}, ReasonDiscoveryNotCollected},
		"incomplete discovery without its reason": {"discovery-incomplete.json", func(doc map[string]any) {
			doc["discovery_reasons"] = doc["discovery_reasons"].([]any)[:1]
		}, ReasonDiscoveryIncomplete},
		"not_collected discovery relabelled complete": {"discovery-not-collected.json", func(doc map[string]any) {
			doc["discovery_status"] = DiscoveryComplete
		}, "complete discovery"},
		"null discovery_reasons": {"discovery-complete-empty.json", func(doc map[string]any) { doc["discovery_reasons"] = nil }, "discovery_reasons"},
		"null rows":              {"discovery-complete-empty.json", func(doc map[string]any) { doc["rows"] = nil }, "rows"},
		"discovery reasons out of order": {"discovery-incomplete.json", func(doc map[string]any) {
			r := doc["discovery_reasons"].([]any)
			r[0], r[1] = r[1], r[0]
		}, "ordered"},
		"an unknown base with a branch": {"unknown-base.json", func(doc map[string]any) {
			object(t, doc, "rows", 1)["base_at_readiness"] = "main"
		}, ReasonUnknownBaseAtReadiness},
		"a known non-member with no base": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 1)["base_at_readiness"] = nil
		}, ReasonNotTargetBase},
		"a ready row at cohort_end": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2)["ready_at"] = "2026-11-29T00:00:00Z"
		}, "outside the cohort"},
		"a ready row off a whole second": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2)["ready_at"] = "2026-11-23T10:00:00.5Z"
		}, "whole second"},
		"a ready row in another zone": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2)["ready_at"] = "2026-11-23T11:00:00+01:00"
		}, "UTC"},
		"a ready row admitted before its ready second": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 3, "evidence", "queue_entries", 0)["at"] = "2026-11-24T08:15:29Z"
		}, "queue_entry_before_ready"},
		"a ready row with no required-check course": {"ready.json", func(doc map[string]any) {
			doc["required_check_course"] = map[string]any{"digest": nil, "source": nil, "status": CourseNotCollected}
		}, "not collected"},
		"a ready row with a reason": {"ready.json", func(doc map[string]any) { object(t, doc, "rows", 2)["reason"] = "ready_before_cohort" }, "reason"},
		"an unsupported status":     {"ready.json", func(doc map[string]any) { object(t, doc, "rows", 2)["status"] = "arrived" }, "arrived"},
		"rows out of order": {"ready.json", func(doc map[string]any) {
			rows := doc["rows"].([]any)
			rows[2], rows[3] = rows[3], rows[2]
		}, "follows"},
		"a short head": {"ready.json", func(doc map[string]any) { object(t, doc, "rows", 2)["head"] = "6101" }, "commit id"},
		"a User approval with no permission": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2, "evidence", "approvals", 0)["permission"] = nil
		}, BasisWritePermission},
		"a Bot approval with no admission": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 3, "evidence", "approvals", 0)["admission"] = nil
		}, BasisQueueAdmission},
		"a permission of the past": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2, "evidence", "approvals", 0, "permission")["timing"] = "historical"
		}, TimingCurrentOnly},
		"a conclusion without its completion": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2, "evidence", "required_checks", 0)["completed_at"] = nil
		}, "ci-ok"},
		"a ready row with a required check of no known App": {"ready.json", func(doc map[string]any) {
			unreported(object(t, doc, "rows", 2, "evidence", "required_checks", 0))
		}, "ci-ok"},
		"a carry_in row with a required check of no known App": {"ready.json", func(doc map[string]any) {
			unreported(object(t, doc, "rows", 0, "evidence", "required_checks", 0))
		}, "ci-ok"},
		"a known App id with a leading zero": {"ready.json", func(doc map[string]any) {
			object(t, doc, "rows", 2, "evidence", "required_checks", 0)["app_id"] = "015368"
		}, `app_id "015368"`},
		"a code_scanning of no known App": {"ready.json", func(doc map[string]any) {
			unreported(object(t, doc, "rows", 2, "evidence", "code_scanning"))
		}, "code_scanning"},
	} {
		refused(name, edited(t, censusFixture(mutation.fixture), mutation.edit), mutation.want)
	}

	// A required context that no rule in force binds to an App and that no run reported, in the
	// incomplete row 6104: its app_id, run, conclusion and completion are each null. It reads, is
	// written again byte for byte with app_id an explicit null, and the row still refuses a
	// manifest. An unknown App comes before the known Apps of its context.
	unbound := map[string]any{"app_id": nil, "check_run_id": nil, "completed_at": nil, "conclusion": nil, "context": "architect"}
	known := map[string]any{"app_id": "15368", "check_run_id": nil, "completed_at": nil, "conclusion": nil, "context": "architect"}
	checksOf := func(doc map[string]any) []any {
		return object(t, doc, "rows", 1, "evidence")["required_checks"].([]any)
	}
	setChecks := func(doc map[string]any, checks ...any) {
		object(t, doc, "rows", 1, "evidence")["required_checks"] = checks
	}
	unboundFile := edited(t, censusFixture("incomplete-row.json"), func(doc map[string]any) {
		setChecks(doc, append([]any{unbound}, checksOf(doc)...)...)
	})
	data, err := os.ReadFile(unboundFile)
	if err != nil {
		t.Fatal(err)
	}
	census, digest, err := ReadCensus(unboundFile)
	if err != nil || digest != fileDigest(t, unboundFile) {
		t.Fatalf("an incomplete row with an unbound, unreported required context: digest %s: %v", digest, err)
	}
	if len(census.Rows) != 2 || census.Rows[1].Status != CensusIncomplete || len(census.Rows[1].Evidence.RequiredChecks) != 3 {
		t.Fatalf("the unbound reading's rows read as %+v", census.Rows)
	}
	if c := census.Rows[1].Evidence.RequiredChecks[0]; c.Context != "architect" || c.AppID != nil || c.CheckRunID != nil || c.Conclusion != nil || c.CompletedAt != nil {
		t.Fatalf("the unbound required context read as %+v", c)
	}
	out := filepath.Join(t.TempDir(), "unbound.json")
	written, _, err := WriteCensus(out, census)
	if err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(again, append(data, '\n')) {
		t.Fatalf("the unbound required context did not round-trip byte for byte: %v\n%s", err, again)
	}
	requireCanonical(t, "unbound.json", again)
	edited(t, out, func(doc map[string]any) {
		if value, held := object(t, doc, "rows", 1, "evidence", "required_checks", 0)["app_id"]; !held || value != nil {
			t.Fatalf("the written reading holds app_id %v (held %t), want an explicit null", value, held)
		}
	})
	reread, rereadDigest, err := ReadCensus(out)
	if err != nil || rereadDigest != written || written != fileDigest(t, out) || !reflect.DeepEqual(reread, census) {
		t.Fatalf("the written unbound reading read back with digest %s, written %s, equal %t: %v", rereadDigest, written, reflect.DeepEqual(reread, census), err)
	}
	if m, err := BuildManifest(reread, written, 7, 9440, "test"); err == nil || !strings.Contains(err.Error(), "cybermonklabs/legion#6104 is incomplete") || !reflect.DeepEqual(m, Manifest{}) {
		t.Fatalf("an incomplete row with an unbound required context gave a manifest of N %d: %v", m.N, err)
	}
	if _, _, err := ReadCensus(edited(t, unboundFile, func(doc map[string]any) {
		checks := checksOf(doc)
		setChecks(doc, append([]any{checks[0], known}, checks[1:]...)...)
	})); err != nil {
		t.Fatalf("an unknown App before a known App of its context was refused: %v", err)
	}
	for name, mutation := range map[string]struct {
		edit func(doc map[string]any)
		want string
	}{
		"an unknown App written as 0": {func(doc map[string]any) {
			object(t, doc, "rows", 1, "evidence", "required_checks", 0)["app_id"] = "0"
		}, `app_id "0"`},
		"an unknown App written empty": {func(doc map[string]any) {
			object(t, doc, "rows", 1, "evidence", "required_checks", 0)["app_id"] = ""
		}, `app_id ""`},
		"a check of no known App with a run": {func(doc map[string]any) {
			object(t, doc, "rows", 1, "evidence", "required_checks", 0)["check_run_id"] = "9404"
		}, "architect"},
		"a check of no known App without its app_id": {func(doc map[string]any) {
			delete(object(t, doc, "rows", 1, "evidence", "required_checks", 0), "app_id")
		}, "rows[1].evidence.required_checks[0].app_id"},
		"two checks of one context of no known App": {func(doc map[string]any) {
			checks := checksOf(doc)
			setChecks(doc, append([]any{checks[0], unbound}, checks[1:]...)...)
		}, "ordered"},
		"a known App before the unknown App of its context": {func(doc map[string]any) {
			setChecks(doc, append([]any{known}, checksOf(doc)...)...)
		}, "ordered"},
	} {
		refused(name, edited(t, unboundFile, mutation.edit), mutation.want)
	}
}

// A capacity manifest holds 9,440 copies of its census's ready sources, and a performance
// manifest one copy of each ready source of its own census's repository and cohort at its ready
// second, with nothing drawn, under a digest of its own. What each purpose's builder writes, its
// reader takes once ReadManifest has read it (ValidatePopulation), and nothing else stands in: no
// manifest of another purpose's population, another repository or another cohort, and no manifest
// of a capacity shape but another target. A context that names no purpose, no repository or one
// end of a cohort is refused. Every purpose refuses a census that does not decide N, with its
// reasons, and an empty cohort, rather than draw a population of none.
func TestPurposeSpecificArrivalPopulationsStaySeparate(t *testing.T) {
	t.Parallel()
	const legion, ohMyPi = "cybermonklabs/legion", "cybermonklabs/oh-my-pi"
	performances := []RunPurpose{PurposeHeldoutValidation, PurposeSettingsReading}
	dir := t.TempDir()
	// built is the manifest purpose expects of a census fixture, written and read back by
	// ReadManifest, with its digest and the census's.
	built := func(purpose RunPurpose, fixture string) (Manifest, string, string) {
		t.Helper()
		census, censusDigest := readCensusFixture(t, fixture)
		m, err := BuildPurposeManifest(purpose, census, censusDigest, 7, "test")
		if err != nil {
			t.Fatalf("%s of %s: %v", purpose, fixture, err)
		}
		path := filepath.Join(dir, string(purpose)+"-"+fixture)
		written, _, err := WriteManifest(path, m)
		if err != nil {
			t.Fatalf("%s of %s: %v", purpose, fixture, err)
		}
		read, digest, err := ReadManifest(path)
		if err != nil || digest != written || digest != fileDigest(t, path) || !reflect.DeepEqual(read, m) || read.SourceDigest != censusDigest {
			t.Fatalf("%s of %s read back with digest %s, written %s, census %s: %v", purpose, fixture, digest, written, read.SourceDigest, err)
		}
		return read, digest, censusDigest
	}
	cohortOf := func(fixture string) (time.Time, time.Time) {
		t.Helper()
		census, _ := readCensusFixture(t, fixture)
		return census.CohortFrom, census.CohortEnd
	}
	legionFrom, legionEnd := cohortOf("ready.json")
	ohMyPiFrom, ohMyPiEnd := cohortOf("oh-my-pi-ready.json")
	takes := func(name string, m Manifest, ctx PopulationContext) {
		t.Helper()
		if err := m.ValidatePopulation(ctx); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	refuses := func(name string, m Manifest, ctx PopulationContext, want string) {
		t.Helper()
		if err := m.ValidatePopulation(ctx); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v; want a refusal naming %q", name, err, want)
		}
	}

	// The root capacity manifest of ready.json's three ready sources: 9440 = 3·3146 + 2.
	capacityM, capacityDigest, capacityCensus := built(PurposeCapacity, "ready.json")
	if capacityM.Target != CapacityTarget || capacityM.N != 3 || len(capacityM.Copies()) != 9440 || len(capacityM.Remainder) != 2 {
		t.Fatalf("the capacity manifest has target %d, N %d, %d copies and %d drawn; want 9440, 3, 9440 and 2",
			capacityM.Target, capacityM.N, len(capacityM.Copies()), len(capacityM.Remainder))
	}
	takes("capacity of its repository and cohort", capacityM, PopulationContext{PurposeCapacity, legion, legionFrom, legionEnd})
	takes("capacity of its repository, no cohort declared", capacityM, PopulationContext{Purpose: PurposeCapacity, Repository: legion})
	refuses("capacity of another repository", capacityM, PopulationContext{Purpose: PurposeCapacity, Repository: ohMyPi}, "of "+legion)
	refuses("capacity of another cohort", capacityM, PopulationContext{PurposeCapacity, legion, ohMyPiFrom, ohMyPiEnd}, "cohort")
	for _, purpose := range performances {
		refuses("the capacity manifest for "+string(purpose), capacityM, PopulationContext{purpose, legion, legionFrom, legionEnd}, "expects 3, one copy of each source")
	}

	// The performance manifests of oh-my-pi-ready.json: its three ready rows once each, in the
	// order of their ready seconds, and not its carry_in row 410.
	wantCopies := []struct {
		id string
		at time.Time
	}{
		{ohMyPi + "#423/1", time.Date(2026, 12, 1, 10, 0, 1, 0, time.UTC)},
		{ohMyPi + "#421/1", time.Date(2026, 12, 2, 10, 0, 5, 0, time.UTC)},
		{ohMyPi + "#422/1", time.Date(2026, 12, 3, 10, 0, 9, 0, time.UTC)},
	}
	for _, purpose := range performances {
		m, digest, census := built(purpose, "oh-my-pi-ready.json")
		copies := m.Copies()
		if m.N != 3 || m.Target != 3 || len(m.Remainder) != 0 || len(copies) != len(wantCopies) {
			t.Fatalf("%s: N %d, target %d, %d drawn and %d copies; want 3, 3, none and 3", purpose, m.N, m.Target, len(m.Remainder), len(copies))
		}
		for i, c := range copies {
			if c.ID != wantCopies[i].id || !c.Source.ReadyAt.Equal(wantCopies[i].at) || c.Source.Copies != 1 || c.Drawn {
				t.Errorf("%s: copy %d is %s at %s of %d copies, drawn %t; want %s at %s, the one copy", purpose, i, c.ID, c.Source.ReadyAt,
					c.Source.Copies, c.Drawn, wantCopies[i].id, wantCopies[i].at)
			}
		}
		if digest == capacityDigest || census == capacityCensus {
			t.Errorf("%s: the manifest's digest %s and census %s are the capacity manifest's", purpose, digest, census)
		}
		for _, other := range performances {
			takes(string(purpose)+" for "+string(other), m, PopulationContext{other, ohMyPi, ohMyPiFrom, ohMyPiEnd})
		}
		refuses(string(purpose)+" for capacity", m, PopulationContext{PurposeCapacity, ohMyPi, ohMyPiFrom, ohMyPiEnd}, "expects 9440 copies")
		refuses(string(purpose)+" of another repository", m, PopulationContext{purpose, legion, ohMyPiFrom, ohMyPiEnd}, "of "+ohMyPi)
		refuses(string(purpose)+" of another cohort", m, PopulationContext{purpose, ohMyPi, legionFrom, legionEnd}, "cohort")
	}

	// A performance manifest of the capacity census's own repository and cohort is no capacity
	// manifest, and a 9440-copy manifest of another repository stands in for no capacity run of
	// this one.
	ownPerformance, ownDigest, _ := built(PurposeHeldoutValidation, "ready.json")
	if ownPerformance.Target != 3 || ownDigest == capacityDigest {
		t.Fatalf("heldout_validation of ready.json has target %d and digest %s, the capacity manifest's %s", ownPerformance.Target, ownDigest, capacityDigest)
	}
	takes("heldout_validation of the capacity census", ownPerformance, PopulationContext{PurposeHeldoutValidation, legion, legionFrom, legionEnd})
	refuses("heldout_validation of the capacity census for capacity", ownPerformance, PopulationContext{PurposeCapacity, legion, legionFrom, legionEnd}, "expects 9440 copies")
	foreignCapacity, _, _ := built(PurposeCapacity, "oh-my-pi-ready.json")
	takes("capacity of oh-my-pi", foreignCapacity, PopulationContext{Purpose: PurposeCapacity, Repository: ohMyPi})
	refuses("capacity of oh-my-pi for legion", foreignCapacity, PopulationContext{Purpose: PurposeCapacity, Repository: legion}, "of "+ohMyPi)

	// A manifest of the capacity shape but another target stands in for no purpose.
	census, censusDigest := readCensusFixture(t, "ready.json")
	small, err := BuildManifest(census, censusDigest, 7, 12, "test")
	if err != nil {
		t.Fatal(err)
	}
	refuses("a 12-copy manifest for capacity", small, PopulationContext{PurposeCapacity, legion, legionFrom, legionEnd}, "expects 9440 copies")
	refuses("a 12-copy manifest for heldout_validation", small, PopulationContext{PurposeHeldoutValidation, legion, legionFrom, legionEnd}, "expects 3")

	// A context names one of the three purposes, a repository, and both ends of a cohort or
	// neither; a manifest ReadManifest would refuse is refused here too.
	for _, purpose := range []RunPurpose{"", "performance", "Capacity"} {
		refuses(fmt.Sprintf("purpose %q", purpose), capacityM, PopulationContext{Purpose: purpose, Repository: legion}, "run purpose")
		if _, err := ParseRunPurpose(string(purpose)); err == nil {
			t.Errorf("ParseRunPurpose read %q", purpose)
		}
		if m, err := BuildPurposeManifest(purpose, census, censusDigest, 7, "test"); err == nil || !reflect.DeepEqual(m, Manifest{}) {
			t.Errorf("BuildPurposeManifest drew a manifest of N %d for purpose %q: %v", m.N, purpose, err)
		}
	}
	for _, purpose := range append([]RunPurpose{PurposeCapacity}, performances...) {
		if read, err := ParseRunPurpose(string(purpose)); err != nil || read != purpose {
			t.Errorf("ParseRunPurpose(%q) answered %q: %v", purpose, read, err)
		}
	}
	refuses("no repository", capacityM, PopulationContext{Purpose: PurposeCapacity}, "owner/name")
	refuses("one end of a cohort", capacityM, PopulationContext{Purpose: PurposeCapacity, Repository: legion, CohortFrom: legionFrom}, "one end")
	refuses("a manifest of nothing", Manifest{}, PopulationContext{Purpose: PurposeCapacity, Repository: legion}, "schema_version")

	// Every purpose refuses a census that does not decide N, with its reasons, and an empty one.
	for _, purpose := range append([]RunPurpose{PurposeCapacity}, performances...) {
		for fixture, want := range map[string]string{
			"incomplete-row.json":           legion + "#6104",
			"unknown-base.json":             legion + "#6107",
			"discovery-not-collected.json":  ReasonDiscoveryNotCollected,
			"discovery-incomplete.json":     ReasonDiscoveryIncomplete,
			"discovery-complete-empty.json": "no ready row",
		} {
			census, digest := readCensusFixture(t, fixture)
			if m, err := BuildPurposeManifest(purpose, census, digest, 7, "test"); err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(m, Manifest{}) {
				t.Errorf("%s of %s gave a manifest of N %d: %v; want a refusal naming %q", purpose, fixture, m.N, err, want)
			}
		}
	}
}
