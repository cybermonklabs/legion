package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// mainMeaningStatementsDir holds the goldens of the meaning statements of search and of the
// related-item check (mainMeaningStatements): the manifest of every statement's sha256
// (mainMeaningStatementsManifest), and the whole text of each statement kept as text, in the file
// its form names. It holds nothing else: TestMainMeaningStatementsGolden fails for any other file,
// and a capture (-update-main-meaning-statements) removes it.
const mainMeaningStatementsDir = "testdata/main_meaning_statements"

// mainMeaningStatementsManifest is the file of mainMeaningStatementsDir that holds the sha256 of
// every statement of mainMeaningStatements: one line `<sha256 hex>  <form>` for each, sorted by
// form, as sha256sum writes it, so `sha256sum --ignore-missing -c SHA256SUMS` in the directory
// checks the full-text goldens beside it (a form kept as a hash alone has no file).
const mainMeaningStatementsManifest = "SHA256SUMS"

// mainMeaningStatementsCut is the cut the as-of meaning statements are captured at. A search at
// a cut writes its cut into the text as a literal (store.TextVersions.SQL, searchAsOfLiteral), so
// a running server builds each as-of form once for every cut; this fixed time is the one the
// goldens name, and every other byte of a form is the same at any cut.
var mainMeaningStatementsCut = time.Date(2026, time.November, 24, 13, 41, 25, 812227000, time.UTC)

// mainMeaningStatement is one statement of mainMeaningStatements: the set it is a statement of
// (`set 07`, or `the related-item check`), its form within that set (`meaningScoped`,
// `asOf ranksFirst`, `relatedMeaningQuery`), its text, and whether its golden keeps that text
// whole (asText), beside its line of the manifest.
type mainMeaningStatement struct {
	set, form, text string
	asText          bool
}

// meaningStatementsOf is every statement that reads a vector set for search or for the
// related-item check, each rendered for the vector set set, by its form, the name of its
// full-text golden. Rendered for the embeddings store's set (mainMeaningStatements) each is main's
// text, which TestMainMeaningStatementsGolden holds to its golden;
// TestEveryMeaningReaderReadsTheSetItNames renders them for a set of the new store too.
//
//   - kinds-NN-<field>.sql: each meaning field of searchKinds(NN).statementsOf(set, 0), for each of
//     the 32 indexes of searchStatementsByKinds (NN is the searchKinds value: bit i set leaves out
//     searchIndexedKinds[i]). runMeaningSearch picks one of the seven through meaningStatementFor,
//     meaningStatementForSeveral and the Until branch.
//   - asof-kinds-NN-ranksFirst.sql and asof-kinds-NN-readsWhole.sql: searchAsOfMeaningQuery for
//     the same 32 sets, with ranksFirst true and false, the two answers of
//     SearchParameters.ranksFirstAtACut that runMeaningSearch passes it, at
//     mainMeaningStatementsCut.
//   - asof-kinds-NN-scoped-ranksFirst.sql and asof-kinds-NN-scoped-readsWhole.sql:
//     searchAsOfMeaningScopedQuery, the statement of a search at a cut that names one project once
//     its set's rows carry their project (meaningStatementAtACut), for the same 32 sets, the same
//     two answers of ranksFirst and the same cut.
//   - relatedMeaning*Query.sql: the six meaning statements of the related-item check
//     (related_statements.go), the plain and the excluding text of each of the three scopes of
//     relatedMeaningStatementsOf(set).
//   - relatedOtherProjectsSQL.sql: the check's cross-project leg (relatedOtherProjectsStatement).
//
// Set 00's forms and the related-item check's are kept as text (TestMainMeaningStatementsGolden
// says why). The keyword statements (searchStatements' keyword fields, relatedKeywordQuery and
// relatedKeywordExcludingQuery, searchAsOfQuery) read no vector set and are not here.
func meaningStatementsOf(set vectorsets.Set) map[string]mainMeaningStatement {
	statements := map[string]mainMeaningStatement{}
	versions := store.TextVersions{Cut: mainMeaningStatementsCut}
	for kinds := range searchKinds(len(searchStatementsByKinds)) {
		own, asText, named := kinds.statementsOf(set, 0), kinds == 0, fmt.Sprintf("set %02d", kinds)
		for _, form := range []struct{ field, text string }{
			{"meaningEvery", own.meaningEvery},
			{"meaningScoped", own.meaningScoped},
			{"meaningJoined", own.meaningJoined},
			{"meaningSeveral", own.meaningSeveral},
			{"meaningSeveralJoined", own.meaningSeveralJoined},
			{"meaningJoinedUntil", own.meaningJoinedUntil},
			{"meaningSeveralJoinedUntil", own.meaningSeveralJoinedUntil},
		} {
			statements[fmt.Sprintf("kinds-%02d-%s.sql", kinds, form.field)] = mainMeaningStatement{named, form.field, form.text, asText}
		}
		statements[fmt.Sprintf("asof-kinds-%02d-ranksFirst.sql", kinds)] =
			mainMeaningStatement{named, "asOf ranksFirst", searchAsOfMeaningQuery(set, versions, true, kinds), asText}
		statements[fmt.Sprintf("asof-kinds-%02d-readsWhole.sql", kinds)] =
			mainMeaningStatement{named, "asOf readsWhole", searchAsOfMeaningQuery(set, versions, false, kinds), asText}
		statements[fmt.Sprintf("asof-kinds-%02d-scoped-ranksFirst.sql", kinds)] =
			mainMeaningStatement{named, "asOf scoped ranksFirst", searchAsOfMeaningScopedQuery(set, versions, true, kinds), asText}
		statements[fmt.Sprintf("asof-kinds-%02d-scoped-readsWhole.sql", kinds)] =
			mainMeaningStatement{named, "asOf scoped readsWhole", searchAsOfMeaningScopedQuery(set, versions, false, kinds), asText}
	}
	related := relatedMeaningStatementsOf(set)
	for name, text := range map[string]string{
		"relatedMeaningQuery":                related.every.plain,
		"relatedMeaningScopedQuery":          related.scoped.plain,
		"relatedMeaningJoinedQuery":          related.joined.plain,
		"relatedMeaningExcludingQuery":       related.every.excluding,
		"relatedMeaningScopedExcludingQuery": related.scoped.excluding,
		"relatedMeaningJoinedExcludingQuery": related.joined.excluding,
		"relatedOtherProjectsSQL":            related.otherProjects,
	} {
		statements[name+".sql"] = mainMeaningStatement{"the related-item check", name, text, true}
	}
	return statements
}

// mainMeaningStatements is meaningStatementsOf the embeddings store's set: main's statements.
func mainMeaningStatements() map[string]mainMeaningStatement {
	return meaningStatementsOf(searchEmbeddingsStore)
}

// updateMainMeaningStatements is the -update flag of testdata/main_meaning_statements alone: the
// goldens are captured from main (TestMainMeaningStatementsGolden says how), so the package-wide
// -update, which rewrites the four fixtures of this package that are this tree's own
// (updateFixtures), neither writes these from this tree nor truncates the manifest under the
// tests that read it beside it (mainMeaningForms, and the full-text goldens
// TestSearchReadsNoMoreBuffersThanMain reads).
var updateMainMeaningStatements = flag.Bool("update-main-meaning-statements", false,
	"rewrite testdata/main_meaning_statements, the goldens of main's meaning statements, from the tree this runs in")

// mainMeaningStatementsManifestOf is the manifest of statements as a capture writes it: one line
// `<sha256 hex>  <form>` for each, sorted by form.
func mainMeaningStatementsManifestOf(statements map[string]mainMeaningStatement) []byte {
	var manifest bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(statements)) {
		fmt.Fprintf(&manifest, "%s  %s\n", sha256Hex(statements[name].text), name)
	}
	return manifest.Bytes()
}

// requireMainMeaningStatementsManifest fails t for each fault of the committed manifest against
// statements: a line not of the form `<sha256 hex>  <form>`, a form named twice, a form with no
// line, a form whose sha256 is not its line's (naming its set and its form, with the text this
// tree builds), and a line naming no form; and, when it holds no such fault, for a manifest that
// is not want, the bytes a capture writes (an order or a spacing of its own).
func requireMainMeaningStatementsManifest(t *testing.T, statements map[string]mainMeaningStatement, want []byte, rewrite string) {
	t.Helper()
	path := filepath.Join(mainMeaningStatementsDir, mainMeaningStatementsManifest)
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("read %s (%s writes it): %v", path, rewrite, err)
		return
	}
	faulted := false
	fault := func(format string, args ...any) {
		t.Helper()
		faulted = true
		t.Errorf(format, args...)
	}
	listed := map[string]string{}
	for index, line := range strings.Split(strings.TrimSuffix(string(committed), "\n"), "\n") {
		sum, name, ok := strings.Cut(line, "  ")
		if _, err := hex.DecodeString(sum); !ok || err != nil || len(sum) != 2*sha256.Size || name == "" {
			fault("%s:%d is %q, not `<sha256 hex>  <form>`; write the manifest again with %s", path, index+1, line, rewrite)
			continue
		}
		if _, twice := listed[name]; twice {
			fault("%s:%d names the form %s a second time; write the manifest again with %s", path, index+1, name, rewrite)
			continue
		}
		listed[name] = sum
	}
	for _, name := range slices.Sorted(maps.Keys(statements)) {
		statement := statements[name]
		got := sha256Hex(statement.text)
		sum, ok := listed[name]
		switch {
		case !ok:
			fault("%s has no line for the form %s, whose sha256 is %s; capture the goldens again with %s", path, name, got, rewrite)
		case sum != got:
			fault("%s, form %s (%s): the statement this tree builds has sha256 %s, and %s gives %s; "+
				"when main's statement changed, capture it again with %s. The statement this tree builds is:\n%s",
				statement.set, statement.form, name, got, path, sum, rewrite, statement.text)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if _, ok := statements[name]; !ok {
			fault("%s has a line for %s, which is the form of no meaning statement; capture the goldens again with %s", path, name, rewrite)
		}
	}
	if !faulted && !bytes.Equal(committed, want) {
		t.Errorf("%s holds every form's sha256 but not as a capture writes it (one `<sha256 hex>  <form>` line each, sorted by form); write it again with %s",
			path, rewrite)
	}
}

// meaningGoldenDifference names where a statement first differs from its golden: the line,
// counted from 1, and that line of each, or which of the two ends first.
func meaningGoldenDifference(got, want []byte) string {
	gotLines, wantLines := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for index := range max(len(gotLines), len(wantLines)) {
		switch {
		case index >= len(gotLines):
			return fmt.Sprintf("the statement ends at line %d, the golden goes on with %q", index, wantLines[index])
		case index >= len(wantLines):
			return fmt.Sprintf("the golden ends at line %d, the statement goes on with %q", index, gotLines[index])
		case gotLines[index] != wantLines[index]:
			return fmt.Sprintf("line %d is %q, the golden's is %q", index+1, gotLines[index], wantLines[index])
		}
	}
	return "the texts differ"
}

// TestMainMeaningStatementsGolden holds every meaning statement of search and of the related-item
// check (mainMeaningStatements) to its goldens in testdata/main_meaning_statements, byte for
// byte: each statement's sha256 to its line of the manifest (mainMeaningStatementsManifest), and
// each statement kept as text to its full-text golden. It fails for a form with no line, a line
// with no form, and any other file in the directory.
//
// Set 00, which leaves no kind out, and the related-item check's seven statements are kept as
// text; the other 31 sets are kept as hashes alone. Set 00's forms are the statements a search
// naming no kind runs, and a change to main's statement shows in a review as a diff of them.
// Each other set's form differs from set 00's form only by the exclusion predicate
// searchKindsCTE writes where the arms meet (`not (kind in (...)) and`, searchKinds.exclusion),
// so 31 more copies of each text would add some 9 MB to every review and show a reader nothing
// that the one copy does not; its sha256 still holds it to main's text byte for byte, and a
// sha256 that differs fails naming the set and the form and printing the text this tree builds.
// The related-item check's statements have no copies by set, so they stay text.
//
// The goldens are main's texts: they were captured at the branch's first commit of
// dispatch://INFRA-5538, whose tree is main with this test alone, so the tests that change how a
// statement names its vector set compare the embeddings store's texts with what main sends.
// After each merge of main that changes a meaning statement, they are captured again from main's
// tip in a separate checkout (under $TMPDIR) holding that capture test alone, and committed with
// the merge's follow-up; they are never written from a tree that holds this branch's other
// changes. The test that compiles on main is this file as that first commit wrote it, which
// names no vector set and calls none of this branch's builders: on main, this file does not
// build. Write it into the checkout, and run the capture there, which writes the full-text
// goldens and SHA256SUMS again under main's own -update (updateFixtures) and removes every other
// file of the directory. Since main's #6358, searchAsOfMeaningQuery takes a set of kinds where
// that file passes their exclusion, so the second command makes its two as-of calls pass the set
// of kinds itself, which renders main's as-of statement of those kinds as before. Main's #6941
// added searchAsOfMeaningScopedQuery, the statement of a search at a cut of one project, which
// that file does not name, so the third command adds its two forms after the readsWhole form, by
// the names and over the sets of kinds this file gives them:
//
//	git show 2a313aace:packages/envoy/internal/dispatch/api/meaning_statements_golden_test.go >packages/envoy/internal/dispatch/api/meaning_statements_golden_test.go
//	sed -i 's/searchAsOfMeaningQuery(versions, \(true\|false\), set\.exclusion())/searchAsOfMeaningQuery(versions, \1, set)/' packages/envoy/internal/dispatch/api/meaning_statements_golden_test.go
//	sed -i 's/"asOf readsWhole", searchAsOfMeaningQuery(versions, false, set), asText}$/&\n\t\tstatements[fmt.Sprintf("asof-kinds-%02d-scoped-ranksFirst.sql", set)] =\n\t\t\tmainMeaningStatement{named, "asOf scoped ranksFirst", searchAsOfMeaningScopedQuery(versions, true, set), asText}\n\t\tstatements[fmt.Sprintf("asof-kinds-%02d-scoped-readsWhole.sql", set)] =\n\t\t\tmainMeaningStatement{named, "asOf scoped readsWhole", searchAsOfMeaningScopedQuery(versions, false, set), asText}/' packages/envoy/internal/dispatch/api/meaning_statements_golden_test.go
//	cd packages/envoy && go test -count=1 -run '^TestMainMeaningStatementsGolden$' ./internal/dispatch/api/ -update
//
// In this tree the goldens are written by -update-main-meaning-statements alone
// (updateMainMeaningStatements), so the package's -update, which the other fixtures of this
// package are rewritten with, neither blesses a changed meaning statement from this tree nor
// truncates SHA256SUMS under the parallel tests that read it.
func TestMainMeaningStatementsGolden(t *testing.T) {
	t.Parallel()
	const rewrite = "a capture from main's tip (this test's comment gives its commands)"
	statements := mainMeaningStatements()
	manifest := mainMeaningStatementsManifestOf(statements)
	goldens := map[string][]byte{mainMeaningStatementsManifest: manifest}
	for name, statement := range statements {
		if statement.asText {
			goldens[name] = []byte(statement.text)
		}
	}
	if *updateMainMeaningStatements {
		if err := os.MkdirAll(mainMeaningStatementsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, content := range goldens {
			if err := os.WriteFile(filepath.Join(mainMeaningStatementsDir, name), content, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	entries, err := os.ReadDir(mainMeaningStatementsDir)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", mainMeaningStatementsDir, rewrite, err)
	}
	for _, entry := range entries {
		if _, golden := goldens[entry.Name()]; golden {
			continue
		}
		path := filepath.Join(mainMeaningStatementsDir, entry.Name())
		if *updateMainMeaningStatements {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		t.Errorf("%s is neither the manifest nor the full-text golden of a statement kept as text; remove it, or write the directory again with %s",
			path, rewrite)
	}
	if *updateMainMeaningStatements {
		t.Logf("wrote the sha256 of the %d statements and %d of their texts to %s", len(statements), len(goldens)-1, mainMeaningStatementsDir)
		return
	}
	requireMainMeaningStatementsManifest(t, statements, manifest, rewrite)
	for _, name := range slices.Sorted(maps.Keys(goldens)) {
		if name == mainMeaningStatementsManifest {
			continue
		}
		path := filepath.Join(mainMeaningStatementsDir, name)
		want, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read %s (%s writes it): %v", path, rewrite, err)
			continue
		}
		if got := goldens[name]; !bytes.Equal(got, want) {
			t.Errorf("%s is not the statement this tree builds: %s; when main's statement changed, capture it again with %s",
				path, meaningGoldenDifference(got, want), rewrite)
		}
	}
}
