package compat

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Report is the diff of the head against one baseline.
type Report struct {
	Program string
	// Baseline is "the migration table", or the release or catalogue the head was compared with.
	Baseline string
	Base     string
	Head     string
	Rows     int
	// Checked lists each form that CheckTable read, with its verdict.
	Checked  []string
	Breaking []Change
	Additive []Change
	// Problems are faults of the table or of the inputs, and the parts of the diff that could not
	// run. Each one fails the report.
	Problems []string
}

// Unnamed lists the breaking changes that no row of the migration table names.
func (r Report) Unnamed() []Change {
	var unnamed []Change
	for _, change := range r.Breaking {
		if change.Row < 0 {
			unnamed = append(unnamed, change)
		}
	}
	return unnamed
}

// Failed reports a breaking change that no row names, or a problem.
func (r Report) Failed() bool { return len(r.Unnamed()) > 0 || len(r.Problems) > 0 }

// Text renders the report for the record and the pull request body.
func (r Report) Text(table []Row) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Compatibility diff of %s against %s\n", r.Program, r.Baseline)
	fmt.Fprintf(&b, "Head catalogue: contract_digest %s\n", orNone(r.Head))
	if r.Base != "" {
		fmt.Fprintf(&b, "Baseline catalogue: contract_digest %s\n", r.Base)
	}
	fmt.Fprintf(&b, "Migration rows read: %d\n", r.Rows)
	if r.Checked != nil {
		fmt.Fprintf(&b, "\nForms checked against the head (%d):\n", len(r.Checked))
		for _, line := range r.Checked {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	fmt.Fprintf(&b, "\nBreaking changes (%d):\n", len(r.Breaking))
	for _, change := range r.Breaking {
		fmt.Fprintf(&b, "  %s: %s", change.Key, change.Detail)
		switch {
		case change.Source != "":
			fmt.Fprintf(&b, "; %s", change.Source)
		case change.Row >= 0 && change.Row < len(table):
			fmt.Fprintf(&b, "; named by row %d (%q)", change.Row+1, table[change.Row].Old)
		default:
			fmt.Fprint(&b, "; NOT NAMED by any row of the migration table")
		}
		fmt.Fprintln(&b)
	}
	if r.Checked == nil {
		fmt.Fprintf(&b, "\nAdditive changes (%d):\n", len(r.Additive))
		for _, change := range r.Additive {
			fmt.Fprintf(&b, "  %s: %s\n", change.Key, change.Detail)
		}
	}
	fmt.Fprintf(&b, "\nProblems (%d):\n", len(r.Problems))
	for _, problem := range r.Problems {
		fmt.Fprintf(&b, "  %s\n", problem)
	}
	verdict := "PASS"
	if r.Failed() {
		verdict = fmt.Sprintf("FAIL (%d breaking changes not named by a row, %d problems)", len(r.Unnamed()), len(r.Problems))
	}
	fmt.Fprintf(&b, "\nResult: %s\n", verdict)
	return b.String()
}

// Results holds one report for each baseline.
type Results struct {
	Reports []Report
	Table   []Row
}

// Failed reports whether any report failed.
func (r Results) Failed() bool {
	for _, report := range r.Reports {
		if report.Failed() {
			return true
		}
	}
	return false
}

// Text renders every report.
func (r Results) Text() string {
	texts := make([]string, 0, len(r.Reports))
	for _, report := range r.Reports {
		texts = append(texts, report.Text(r.Table))
	}
	return strings.Join(texts, "\n")
}

// Compare runs the diff of spec check c-review-gate part (1). With no released catalogue, the
// program has had no Go release, and the head is checked against its migration table. Otherwise
// the head is compared with the catalogue of each supported release. This package does not compare
// OpenAPI documents (parent R6 gives the HTTP operations to oasdiff), so a release diff in which a
// command names an operation of the OpenAPI document reports that part as UNKNOWN and fails.
func Compare(head *Catalogue, table []Row, releases []Release) Results {
	results := Results{Table: table}
	if len(releases) == 0 {
		results.Reports = []Report{CheckTable(head, table)}
		return results
	}
	for _, release := range releases {
		report := Diff(release.Catalogue, head, table)
		report.Baseline = "release " + release.Name
		if operations := operationsOf(release.Catalogue, head); len(operations) > 0 {
			report.Problems = append(report.Problems, fmt.Sprintf("UNKNOWN: commands name the OpenAPI operations %s, whose schemas this diff does not compare; run oasdiff on the release's and the head's OpenAPI documents for them", strings.Join(operations, ", ")))
		}
		results.Reports = append(results.Reports, report)
	}
	return results
}

func operationsOf(catalogues ...*Catalogue) []string {
	var operations []string
	for _, catalogue := range catalogues {
		for _, command := range catalogue.Commands {
			if command.Operation != "" && !slices.Contains(operations, command.Operation) {
				operations = append(operations, command.Operation)
			}
		}
	}
	return operations
}

// T is the part of testing.TB that Verify uses.
type T interface {
	Helper()
	Log(args ...any)
	Errorf(format string, args ...any)
}

// Input is what a program's test gives Verify.
type Input struct {
	// Head is the program's live catalogue, from FromProgram or from `help --json` of the built
	// program.
	Head *Catalogue
	// Table is the program's migration table. Leave it empty to check the table that the head's
	// catalogue lists.
	Table []Row
	// Releases are the catalogues of the supported releases. Leave it empty before the first
	// Go release of the program.
	Releases []Release
	// RecordDir, when set, receives the diff as compat-diff-PROGRAM.txt. Under Bazel, pass
	// TEST_UNDECLARED_OUTPUTS_DIR.
	RecordDir string
}

// Verify runs Compare from a program's test. It logs the diff, writes it to RecordDir, and fails
// the test when the diff fails, when the head lists no command, or when there is neither a
// released catalogue nor a migration row, in the input or in the head's catalogue, so nothing
// would be compared.
func Verify(t T, in Input) Results {
	t.Helper()
	if in.Head == nil || len(in.Head.Commands) == 0 {
		t.Errorf("UNKNOWN: the head's catalogue lists no command, so the compatibility diff compares nothing")
		return Results{}
	}
	if len(in.Table) == 0 {
		in.Table = TableOf(in.Head)
	}
	if len(in.Releases) == 0 && len(in.Table) == 0 {
		t.Errorf("UNKNOWN: %s has no released catalogue and no migration row, so the compatibility diff compares nothing", in.Head.Program)
		return Results{}
	}
	results := Compare(in.Head, in.Table, in.Releases)
	text := results.Text()
	t.Log("\n" + text)
	if in.RecordDir != "" {
		path := filepath.Join(in.RecordDir, "compat-diff-"+in.Head.Program+".txt")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Errorf("write the compatibility diff: %v", err)
		}
	}
	if results.Failed() {
		t.Errorf("the compatibility diff of %s failed; the diff is logged above", in.Head.Program)
	}
	return results
}
