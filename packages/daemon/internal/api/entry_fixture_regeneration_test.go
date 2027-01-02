package api

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestEveryEntryRegeneratesItsCommittedFixture(t *testing.T) {
	t.Parallel()
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	entries := NumberedEntries()
	listed, err := os.ReadDir(packageEntryFixtures)
	if err != nil {
		t.Fatalf("read %s: %v", packageEntryFixtures, err)
	}
	committed := 0
	for _, file := range listed {
		if strings.HasSuffix(file.Name(), ".json") {
			committed++
		}
	}
	if len(entries) == 0 || len(entries) < committed {
		t.Fatalf("this build registers %d entries and %s commits %d fixtures: the sweep writes every committed fixture again", len(entries), packageEntryFixtures, committed)
	}
	var missing []string
	for _, entry := range entries {
		if _, err := os.Stat(entryFixturePath(packageEntryFixtures, entry)); err != nil {
			missing = append(missing, err.Error())
		}
	}
	if len(missing) > 0 {
		t.Fatalf("the sweep writes each entry's fixture from the committed fixtures, and %d are missing: %s. Write them with `go test ./internal/api -update`", len(missing), strings.Join(missing, "; "))
	}
	served, walked, base := servedShapes(t), walkedRequests(t), lastNumberedRecords(t)
	// One pass of the writer writes every entry's fixture, where one pass for each entry composed
	// every entry each time. It writes each entry from the fixtures it wrote before that entry.
	// While those equal the committed fixtures, that is what -update-entry=<id> writes from, so the
	// first entry that differs is what -update-entry writes for it. The entries after it are
	// written from it.
	into := t.TempDir()
	every := func(NumberedEntry, bool) bool { return true }
	if err := writeEntryFixtures(t, packageEntryFixtures, into, entries, registeredEntries, base, served, walked, nil, every); err != nil {
		t.Fatalf("writing every entry's fixture again fails: %v. Each entry is written from the fixtures written before it, so an earlier entry's fixture "+
			"can differ from its committed one: -update-entry=<id> for the entries before the one named shows which", err)
	}
	var ran, compared atomic.Int64
	t.Cleanup(func() {
		got, want := compared.Load(), ran.Load()
		switch {
		case want == 0 && !subtestsFiltered(t.Name()):
			t.Errorf("the sweep ran the subtest of none of the %d entries", len(entries))
		case got != want:
			t.Errorf("the sweep compared the fixtures of %d of the %d entries whose subtests ran", got, want)
		case !subtestsFiltered(t.Name()) && got != int64(committed):
			t.Errorf("the sweep compared %d fixtures with no subtest filter, and %s commits %d", got, packageEntryFixtures, committed)
		}
	})
	for _, entry := range entries {
		t.Run(fmt.Sprintf("%d_%s", entry.ID, entry.Slug), func(t *testing.T) {
			ran.Add(1)
			path := entryFixturePath(packageEntryFixtures, entry)
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			wrote := entryFixturePath(into, entry)
			got, err := os.ReadFile(wrote)
			if err != nil {
				t.Fatalf("read %s: %v", wrote, err)
			}
			compared.Add(1)
			if !bytes.Equal(got, want) {
				t.Errorf("the writer writes\n%s\nfor entry %d, and the committed %s is\n%s\nEach entry is written from the fixtures written before it: "+
					"the first entry that differs shows what -update-entry=<id> writes for it", got, entry.ID, path, want)
			}
		})
	}
	// The pass selects every entry, which no command does. So the oldest entry, whose look-ahead
	// reads every later fixture, is also written with the selection of -update-entry=<id>, which
	// must write it alone and as committed.
	oldest := entries[0]
	alone := t.TempDir()
	if err := writeEntryFixtures(t, packageEntryFixtures, alone, entries, registeredEntries, base, served, walked, nil, entryFixtureWrites(false, strconv.Itoa(oldest.ID))); err != nil {
		t.Fatalf("-update-entry=%d fails: %v", oldest.ID, err)
	}
	wrote := entryFixturePath(alone, oldest)
	if written, err := os.ReadDir(alone); err != nil || len(written) != 1 || written[0].Name() != filepath.Base(wrote) {
		t.Fatalf("-update-entry=%d wrote %v (%v), want %s alone", oldest.ID, written, err, filepath.Base(wrote))
	}
	got, err := os.ReadFile(wrote)
	if err != nil {
		t.Fatalf("read %s: %v", wrote, err)
	}
	if want, err := os.ReadFile(entryFixturePath(packageEntryFixtures, oldest)); err != nil || !bytes.Equal(got, want) {
		t.Errorf("-update-entry=%d writes\n%s\nand the committed fixture is\n%s (%v)", oldest.ID, got, want, err)
	}
}

func subtestsFiltered(test string) bool {
	for _, name := range []string{"test.run", "test.skip"} {
		if pattern := flag.Lookup(name); pattern != nil && filtersSubtestsOf(pattern.Value.String(), test) {
			return true
		}
	}
	return false
}

func filtersSubtestsOf(pattern, test string) bool {
	filters := func(levels []string) bool {
		if len(levels) < 2 {
			return false
		}
		matched, err := regexp.MatchString(levels[0], test)
		return err != nil || matched
	}
	var levels []string
	brackets, parens := 0, 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '[':
			brackets++
		case ']':
			brackets = max(brackets-1, 0)
		case '(':
			if brackets == 0 {
				parens++
			}
		case ')':
			if brackets == 0 {
				parens--
			}
		case '\\':
			i++
		case '/', '|':
			if brackets != 0 || parens != 0 {
				continue
			}
			levels = append(levels, pattern[:i])
			if pattern[i] == '|' {
				if filters(levels) {
					return true
				}
				levels = nil
			}
			pattern, i = pattern[i+1:], -1
		}
	}
	return filters(append(levels, pattern))
}

func TestTheSweepCountsEveryFixtureUnlessAPatternFiltersItsSubtests(t *testing.T) {
	t.Parallel()
	const sweep = "TestEveryEntryRegeneratesItsCommittedFixture"
	tests := []struct {
		pattern string
		filters bool
	}{
		{pattern: "", filters: false},
		{pattern: "^(TestA|" + sweep + ")$", filters: false},
		{pattern: "TestOther/case", filters: false},
		{pattern: "^(TestOther|TestAlsoOther)$/case", filters: false},
		{pattern: "[/|]x/case", filters: false},
		{pattern: `Test\/Other/case`, filters: false},
		{pattern: "TestOther/case|" + sweep, filters: false},
		{pattern: sweep + "/20261220155657", filters: true},
		{pattern: "^(TestOther|" + sweep + ")$/20261220155657", filters: true},
		{pattern: "TestOther|" + sweep + "/20261220155657", filters: true},
	}
	for _, tt := range tests {
		if got := filtersSubtestsOf(tt.pattern, sweep); got != tt.filters {
			t.Errorf("filtersSubtestsOf(%q) = %v, want %v", tt.pattern, got, tt.filters)
		}
	}
}

func TestHistoricalFixtureKeepsChangesBeforeAnAnswerIsRetired(t *testing.T) {
	t.Parallel()
	const number = 277
	const answer = AnswerState
	noBody := false
	hasNoBody := true
	add := func(paths ...string) entryFixture {
		return entryFixture{Answers: []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody, AddKeyPaths: paths}}}
	}
	remove := entryFixture{Answers: []answerChange{{Answer: answer, Change: changeRemove}}}
	removePath := func(path string) entryFixture {
		return entryFixture{Answers: []answerChange{{Answer: answer, RemoveKeyPaths: []string{path}}}}
	}
	old := []contractShape{{Contract: number - 1, Answer: answer, KeyPaths: []string{"old"}}}
	tests := []struct {
		name   string
		before []contractShape
		served []contractShape
		own    entryFixture
		ahead  []entryFixture
		want   []answerChange
	}{
		{
			name:   "A later answer's removed key does not appear in the old answer",
			before: old,
			own:    entryFixture{Answers: []answerChange{{Answer: answer, AddKeyPaths: []string{"first-added"}}}},
			ahead:  []entryFixture{removePath("first-added"), remove, add("new"), removePath("new")},
			want:   []answerChange{{Answer: answer, AddKeyPaths: []string{"first-added"}}},
		},
		{
			name:   "A served replacement does not supply the old answer's shape",
			before: old,
			served: []contractShape{{Contract: number, Answer: answer, KeyPaths: []string{"new"}}},
			ahead:  []entryFixture{remove, add("new")},
			want:   []answerChange{},
		},
		{
			name:   "The removal stays with the entry that retired the old answer",
			before: old,
			served: []contractShape{{Contract: number, Answer: answer, KeyPaths: []string{"new"}}},
			own:    remove,
			ahead:  []entryFixture{add("new"), remove},
			want:   []answerChange{{Answer: answer, Change: changeRemove}},
		},
		{
			name:   "The old answer includes the entry's edits before retirement",
			before: old,
			own: entryFixture{Answers: []answerChange{{
				Answer: answer, AddKeyPaths: []string{"new"}, RemoveKeyPaths: []string{"old"},
				AddValues: map[string][]string{"new": {"ready"}},
			}}},
			ahead: []entryFixture{remove},
			want: []answerChange{{
				Answer: answer, AddKeyPaths: []string{"new"}, RemoveKeyPaths: []string{"old"},
				AddValues: map[string][]string{"new": {"ready"}},
			}},
		},
		{
			name:   "Retirement preserves an earlier change to no body and its value removal",
			before: []contractShape{{Contract: number - 1, Answer: answer, KeyPaths: []string{"old"}, Domains: map[string][]string{"old": {"waiting"}}}},
			own: entryFixture{Answers: []answerChange{{
				Answer: answer, NoBody: &hasNoBody, RemoveKeyPaths: []string{"old"},
				RemoveValues: map[string][]string{"old": {"waiting"}},
			}}},
			ahead: []entryFixture{remove},
			want: []answerChange{{
				Answer: answer, NoBody: &hasNoBody, RemoveKeyPaths: []string{"old"},
				RemoveValues: map[string][]string{"old": {"waiting"}},
			}},
		},
		{
			name:   "An added answer keeps its original keys before retirement and re-addition",
			served: []contractShape{{Contract: number, Answer: answer, KeyPaths: []string{"replacement"}}},
			own:    add("first", "removed-key"),
			ahead:  []entryFixture{removePath("removed-key"), remove, add("replacement")},
			want:   []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody, AddKeyPaths: []string{"first", "removed-key"}}},
		},
		{
			name:   "A key removed from a new answer remains in its addition",
			served: []contractShape{{Contract: number, Answer: answer}},
			ahead:  []entryFixture{removePath("removed-key")},
			want:   []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody, AddKeyPaths: []string{"removed-key"}}},
		},
		{
			name:   "A later change to no body does not change an earlier addition",
			served: []contractShape{{Contract: number, Answer: answer, NoBody: true}},
			ahead:  []entryFixture{{Answers: []answerChange{{Answer: answer, NoBody: &hasNoBody}}}},
			want:   []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody}},
		},
		{
			name:   "A removed value remains in its addition",
			served: []contractShape{{Contract: number, Answer: answer, KeyPaths: []string{"status"}, Domains: map[string][]string{"status": {"ready"}}}},
			ahead: []entryFixture{
				{Answers: []answerChange{{Answer: answer, AddValues: map[string][]string{"status": {"future"}}}}},
				{Answers: []answerChange{{Answer: answer, RemoveValues: map[string][]string{"status": {"retired", "future"}}}}},
			},
			want: []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody,
				AddKeyPaths: []string{"status"}, AddValues: map[string][]string{"status": {"ready", "retired"}}}},
		},
		{
			name:   "A replacement answer's removed value does not appear in the old answer",
			before: old,
			ahead: []entryFixture{
				remove,
				{Answers: []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody,
					AddKeyPaths: []string{"new"}, AddValues: map[string][]string{"new": {"replacement"}}}}},
				{Answers: []answerChange{{Answer: answer, RemoveValues: map[string][]string{"new": {"replacement"}}}}},
			},
			want: []answerChange{},
		},
		{
			name:   "A key that later entries add and then remove does not appear in the earlier entry",
			before: old,
			served: []contractShape{{Contract: number, Answer: answer, KeyPaths: []string{"old"}}},
			ahead: []entryFixture{
				{Answers: []answerChange{{Answer: answer, AddKeyPaths: []string{"future"}}}},
				removePath("future"),
			},
			want: []answerChange{},
		},
		{
			name:   "A key removed twice is held until its first removal",
			before: old,
			served: []contractShape{{Contract: number, Answer: answer}},
			ahead: []entryFixture{
				removePath("old"),
				{Answers: []answerChange{{Answer: answer, AddKeyPaths: []string{"old"}}}},
				removePath("old"),
			},
			want: []answerChange{},
		},
		{
			name:   "The newest fixture comes from the served shape",
			before: old,
			served: []contractShape{{Contract: number, Answer: answer, KeyPaths: []string{"new"}}},
			want:   []answerChange{{Answer: answer, AddKeyPaths: []string{"new"}, RemoveKeyPaths: []string{"old"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			records, err := heldUntilRemovedAhead(tt.before, tt.served,
				numberedFixture{name: tt.name, number: number, fixture: tt.own}, true, tt.ahead)
			if err != nil {
				t.Fatal(err)
			}
			fixture, err := entryFixtureOf(contractRecords{Records: tt.before}, contractRecords{Contract: number, Records: records})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := jsonOf(t, fixture.Answers), jsonOf(t, tt.want); got != want {
				t.Errorf("regenerated answer changes = %s\nwant %s", got, want)
			}
		})
	}
	t.Run("New entries record a later-retired answer only in the shape this build serves", func(t *testing.T) {
		t.Parallel()
		const first, later = 20990101000001, 20990101000002
		const retired AnswerID = "example-retired"
		const route = "GET /example-retired"
		entries := []NumberedEntry{
			{ID: first, Number: LastNumberedContract + 1, Slug: "example-earlier"},
			{ID: later, Number: LastNumberedContract + 2, Slug: "example-retirement"},
		}
		registered := []contractEntry{
			{id: first, slug: "example-earlier", answers: []Answer{{ID: retired, Routes: []string{route}, Since: first}}},
			{id: later, slug: "example-retirement", removedRoutes: map[string]int{route: later}},
		}
		base, served := frozenBuildOf(entries)
		into := t.TempDir()
		requests := map[int][]routeChange{first: nil, later: nil}
		writes := entryFixtureWrites(true, "")
		if err := writeEntryFixtures(t, t.TempDir(), into, entries, registered, base, served, nil, requests, writes); err != nil {
			t.Fatalf("writing both fixtures with no shape served: %v", err)
		}
		for _, entry := range entries {
			fixture, _, present := readEntryFixture(t, entryFixturePath(into, entry))
			for _, change := range fixture.Answers {
				if change.Answer == retired {
					t.Errorf("entry %d records %s for %s, which this build serves at no contract", entry.ID, jsonOf(t, change), retired)
				}
			}
			if !present {
				t.Errorf("entry %d has no fixture written", entry.ID)
			}
		}

		served[shapeKey{contract: entries[0].Number, answer: retired}] = answerShape{paths: []string{"original"}}
		if err := writeEntryFixtures(t, t.TempDir(), into, entries, registered, base, served, nil, requests, writes); err != nil {
			t.Fatalf("writing both fixtures with the earlier shape available: %v", err)
		}
		wants := [][]answerChange{
			{{Answer: retired, Change: changeAdd, NoBody: &noBody, AddKeyPaths: []string{"original"}}},
			{{Answer: retired, Change: changeRemove}},
		}
		for i, entry := range entries {
			fixture, _, present := readEntryFixture(t, entryFixturePath(into, entry))
			var changes []answerChange
			for _, change := range fixture.Answers {
				if change.Answer == retired {
					changes = append(changes, change)
				}
			}
			if got, want := jsonOf(t, changes), jsonOf(t, wants[i]); !present || got != want {
				t.Errorf("entry %d records %s for %s, want %s", entry.ID, got, retired, want)
			}
		}

		from := t.TempDir()
		retirement, err := os.ReadFile(entryFixturePath(into, entries[1]))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(entryFixturePath(from, entries[1]), retirement, 0o644); err != nil {
			t.Fatal(err)
		}
		delete(served, shapeKey{contract: entries[0].Number, answer: retired})
		err = writeEntryFixtures(t, from, t.TempDir(), entries, registered, base, served, nil, requests, writes)
		earlier := fmt.Sprintf("%d_%s", entries[0].ID, entries[0].Slug)
		if err == nil || !strings.Contains(err.Error(), earlier+" has no committed fixture") || !strings.Contains(err.Error(), string(retired)) {
			t.Fatalf("writing the earlier fixture with the retirement committed and no shape served = %v, want an error that %s has no committed fixture, naming %s", err, earlier, retired)
		}
	})
	t.Run("An entry without its committed fixture does not guess a retired answer's shape", func(t *testing.T) {
		t.Parallel()
		_, err := heldUntilRemovedAhead(old, nil, numberedFixture{name: "20990101000003_example-uncommitted", number: number}, false, []entryFixture{remove})
		if err == nil || !strings.Contains(err.Error(), "no committed fixture") {
			t.Fatalf("restoring for an entry with no committed fixture = %v, want an error that it has no committed fixture", err)
		}
	})
}

func frozenBuildOf(entries []NumberedEntry) (contractRecords, map[shapeKey]answerShape) {
	served := map[shapeKey]answerShape{}
	for _, entry := range entries {
		for _, row := range frozenAnswers {
			served[shapeKey{contract: entry.Number, answer: row.ID}] = answerShape{noBody: row.NoBody}
		}
	}
	return contractRecords{Contract: LastNumberedContract, Answers: cloneAnswers(frozenAnswers), EnumeratedFields: enumeratedFields()}, served
}

func TestUpdateWritesTheFixturesOfNewEntriesWhoseAnswersAreServed(t *testing.T) {
	t.Parallel()
	const first, later = 20990101000101, 20990101000102
	const answer AnswerID = "example-answer"
	const route = "GET /example-answer"
	noBody := false
	for _, tt := range []struct {
		name   string
		count  int
		second answerChange
	}{
		{name: "Update writes the fixture of one new entry", count: 1},
		{name: "Update writes the fixtures of two new entries", count: 2, second: answerChange{Answer: answer, AddKeyPaths: []string{"second"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			entries := []NumberedEntry{
				{ID: first, Number: LastNumberedContract + 1, Slug: "example-first"},
				{ID: later, Number: LastNumberedContract + 2, Slug: "example-later"},
			}[:tt.count]
			registered := []contractEntry{
				{id: first, slug: "example-first", answers: []Answer{{ID: answer, Routes: []string{route}, Since: first}}},
				{id: later, slug: "example-later"},
			}[:tt.count]
			base, served := frozenBuildOf(entries)
			for _, entry := range entries {
				paths := []string{"first"}
				if entry.ID == later {
					paths = append(paths, "second")
				}
				served[shapeKey{contract: entry.Number, answer: answer}] = answerShape{paths: paths}
			}
			requests := map[int][]routeChange{}
			for _, entry := range entries[:len(entries)-1] {
				requests[entry.ID] = nil
			}
			into := t.TempDir()
			writes := entryFixtureWrites(true, "")
			if err := writeEntryFixtures(t, t.TempDir(), into, entries, registered, base, served, nil, requests, writes); err != nil {
				t.Fatalf("writing the fixtures of %d new entries: %v", tt.count, err)
			}
			wants := []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody, AddKeyPaths: []string{"first"}}, tt.second}
			for i, entry := range entries {
				fixture, _, present := readEntryFixture(t, entryFixturePath(into, entry))
				var changes []answerChange
				for _, change := range fixture.Answers {
					if change.Answer == answer {
						changes = append(changes, change)
					}
				}
				if got, want := jsonOf(t, changes), jsonOf(t, []answerChange{wants[i]}); !present || got != want {
					t.Errorf("entry %d records %s for %s, want %s", entry.ID, got, answer, want)
				}
			}
		})
	}
}

func TestUpdateWritesAnEntryBeforeACommittedFixtureOnlyWhenEveryLaterFixtureIsCommitted(t *testing.T) {
	t.Parallel()
	const first, second, third = 20990101000201, 20990101000202, 20990101000203
	const answer AnswerID = "example-answer"
	const route = "GET /example-answer"
	noBody := false
	entries := []NumberedEntry{
		{ID: first, Number: LastNumberedContract + 1, Slug: "example-first"},
		{ID: second, Number: LastNumberedContract + 2, Slug: "example-second"},
		{ID: third, Number: LastNumberedContract + 3, Slug: "example-third"},
	}
	registered := []contractEntry{
		{id: first, slug: "example-first", answers: []Answer{{ID: answer, Routes: []string{route}, Since: first}}},
		{id: second, slug: "example-second"},
		{id: third, slug: "example-third"},
	}
	removal := entryFixture{Answers: []answerChange{{Answer: answer, RemoveKeyPaths: []string{"gone"}}}}
	base, served := frozenBuildOf(entries)
	for _, entry := range entries {
		served[shapeKey{contract: entry.Number, answer: answer}] = answerShape{paths: []string{"first"}}
	}
	writes := entryFixtureWrites(true, "")
	for _, tt := range []struct {
		name      string
		committed map[int]entryFixture
		refused   bool
	}{
		{name: "Removals in later committed fixtures stay in the earlier entry", committed: map[int]entryFixture{1: removal, 2: {}}},
		{name: "A missing fixture after the committed ones is refused", committed: map[int]entryFixture{1: removal}, refused: true},
		{name: "A missing fixture before a committed one is refused", committed: map[int]entryFixture{2: removal}, refused: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			from, into := t.TempDir(), t.TempDir()
			for at, fixture := range tt.committed {
				if err := os.WriteFile(entryFixturePath(from, entries[at]), encodedEntryFixture(t, fixture), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			requests := map[int][]routeChange{first: nil, second: nil}
			err := writeEntryFixtures(t, from, into, entries, registered, base, served, nil, requests, writes)
			written, readErr := os.ReadDir(into)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tt.refused {
				if err == nil || !strings.Contains(err.Error(), filepath.Base(entryFixturePath(from, entries[1]))) || !strings.Contains(err.Error(), filepath.Base(entryFixturePath(from, entries[2]))) {
					t.Fatalf("writing the missing fixtures = %v, want an error naming the missing later fixture and the committed one", err)
				}
				if len(written) != 0 {
					t.Fatalf("files written before the refusal: %v", written)
				}
				return
			}
			if err != nil {
				t.Fatalf("writing the missing fixture: %v", err)
			}
			fixture, _, present := readEntryFixture(t, entryFixturePath(into, entries[0]))
			var changes []answerChange
			for _, change := range fixture.Answers {
				if change.Answer == answer {
					changes = append(changes, change)
				}
			}
			wants := []answerChange{{Answer: answer, Change: changeAdd, NoBody: &noBody, AddKeyPaths: []string{"first", "gone"}}}
			if got, want := jsonOf(t, changes), jsonOf(t, wants); !present || len(written) != 1 || got != want {
				t.Errorf("entry %d records %s for %s in %d written files, want %s alone", first, got, answer, len(written), want)
			}
		})
	}
}

func TestUpdateEntryRefusesACommittedEntryWhileALaterFixtureIsMissing(t *testing.T) {
	t.Parallel()
	const first, second = 20990101000301, 20990101000302
	const answer AnswerID = "example-answer"
	const route = "GET /example-answer"
	entries := []NumberedEntry{
		{ID: first, Number: LastNumberedContract + 1, Slug: "example-first"},
		{ID: second, Number: LastNumberedContract + 2, Slug: "example-second"},
	}
	registered := []contractEntry{
		{id: first, slug: "example-first", answers: []Answer{{ID: answer, Routes: []string{route}, Since: first}}},
		{id: second, slug: "example-second"},
	}
	base, served := frozenBuildOf(entries)
	for _, entry := range entries {
		served[shapeKey{contract: entry.Number, answer: answer}] = answerShape{paths: []string{"first"}}
	}
	requests := map[int][]routeChange{first: nil}
	written := t.TempDir()
	if err := writeEntryFixtures(t, t.TempDir(), written, entries, registered, base, served, nil, requests, entryFixtureWrites(true, "")); err != nil {
		t.Fatalf("writing both new fixtures: %v", err)
	}
	committedFixture, err := os.ReadFile(entryFixturePath(written, entries[0]))
	if err != nil {
		t.Fatal(err)
	}
	from, into := t.TempDir(), t.TempDir()
	if err := os.WriteFile(entryFixturePath(from, entries[0]), committedFixture, 0o644); err != nil {
		t.Fatal(err)
	}
	writes := entryFixtureWrites(true, strconv.Itoa(first))
	err = writeEntryFixtures(t, from, into, entries, registered, base, served, nil, requests, writes)
	if err == nil || !strings.Contains(err.Error(), filepath.Base(entryFixturePath(from, entries[1]))) || !strings.Contains(err.Error(), fmt.Sprintf("-update-entry=%d", first)) {
		t.Fatalf("-update with -update-entry=%d while %s is missing = %v, want an error naming the missing fixture", first, filepath.Base(entryFixturePath(from, entries[1])), err)
	}
	if listed, err := os.ReadDir(into); err != nil || len(listed) != 0 {
		t.Fatalf("files written before the refusal: %v, %v", listed, err)
	}
}

func TestUpdateEntryRefusesWhileAnotherEntrysFixtureIsMissing(t *testing.T) {
	t.Parallel()
	const first, second = 20990101000401, 20990101000402
	const answer AnswerID = "example-answer"
	const route = "GET /example-answer"
	entries := []NumberedEntry{
		{ID: first, Number: LastNumberedContract + 1, Slug: "example-first"},
		{ID: second, Number: LastNumberedContract + 2, Slug: "example-second"},
	}
	registered := []contractEntry{
		{id: first, slug: "example-first", answers: []Answer{{ID: answer, Routes: []string{route}, Since: first}}},
		{id: second, slug: "example-second"},
	}
	base, served := frozenBuildOf(entries)
	for _, entry := range entries {
		served[shapeKey{contract: entry.Number, answer: answer}] = answerShape{paths: []string{"first"}}
	}
	requests := map[int][]routeChange{first: nil}
	written := t.TempDir()
	if err := writeEntryFixtures(t, t.TempDir(), written, entries, registered, base, served, nil, requests, entryFixtureWrites(true, "")); err != nil {
		t.Fatalf("writing both new fixtures: %v", err)
	}
	for _, tt := range []struct {
		name          string
		kept, missing int
	}{
		{name: "A missing fixture before the entry is refused", kept: 1, missing: 0},
		{name: "A missing fixture after the entry is refused", kept: 0, missing: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			committed, err := os.ReadFile(entryFixturePath(written, entries[tt.kept]))
			if err != nil {
				t.Fatal(err)
			}
			from, into := t.TempDir(), t.TempDir()
			if err := os.WriteFile(entryFixturePath(from, entries[tt.kept]), committed, 0o644); err != nil {
				t.Fatal(err)
			}
			id := entries[tt.kept].ID
			missing := filepath.Base(entryFixturePath(from, entries[tt.missing]))
			err = writeEntryFixtures(t, from, into, entries, registered, base, served, nil, requests, entryFixtureWrites(false, strconv.Itoa(id)))
			if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "run `go test ./internal/api -update` first") {
				t.Fatalf("-update-entry=%d while %s is missing = %v, want an error naming the missing fixture and the -update command", id, missing, err)
			}
			if listed, err := os.ReadDir(into); err != nil || len(listed) != 0 {
				t.Fatalf("files written before the refusal: %v, %v", listed, err)
			}
		})
	}
}
