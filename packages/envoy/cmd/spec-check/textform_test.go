package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// oneOfEach is the counts of a fixture of testdata/specform that holds one statement and the one
// check that serves it.
const oneOfEach = "1 statement, 1 check, 0 components, 0 interfaces, 0 terms"

// textForms is each fixture tree of testdata/specform, the texts of the controls of v-form and
// v-terms (R49 and R50) in the form of the spec files. A row runs tree over one tree with the
// inputs that it gives and wants exactly the lines that it names, each "<file>:<line>: <node>:
// <rule>: <detail>" after the directory, and the counts, which come from the documents of the
// fixture; a row with no line wants the tree taken. The rows with the inputs left out are the
// controls of the rows that give them: without the input, the rule that reads it finds nothing.
var textForms = []struct {
	name, dir string
	// people and projects are the content of the --people and --projects files, and serverURL is
	// --server-url; the row gives each input only when its value is not empty.
	people, projects, serverURL string
	lines                       []string
	counts                      string
}{
	{name: "a statement of three sentences", dir: "form-three-sentences", counts: oneOfEach,
		lines: []string{"spec.yaml:1: a-claim-survives-a-restart: sentences: it has 3 sentences, and a statement has one or two"}},
	// A sentence of 26 words breaks two rules of R49: sentence-words, Dispatch's count of the words of
	// a sentence, and ASD-STE100's long-sentence, as the port of ste-lint counts them.
	{name: "a sentence of 26 words", dir: "form-sentence-of-26-words", counts: oneOfEach,
		lines: []string{
			`spec.yaml:1: a-claim-survives-a-restart: sentence-words: a sentence has 26 words, and a sentence has at most 25: "Legion keeps the claim of each issue in"`,
			`spec.yaml:1: a-claim-survives-a-restart: ste100-long-sentence: ASD-STE100 does not permit a sentence of more than 25 words: "26 words"`,
		}},
	{name: "two sentences of 25 words each pass, and with none of the three inputs tree says what it did not check", dir: "form-two-sentences-of-25-words", counts: oneOfEach},
	{name: "one hard finding of ASD-STE100", dir: "form-ste100-finding", counts: oneOfEach,
		lines: []string{`spec.yaml:1: a-claim-survives-a-restart: ste100-semicolon: ASD-STE100 does not permit a semicolon: ";"`}},
	{name: "a link to an issue of Dispatch by its dispatch form", dir: "form-dispatch-link", counts: oneOfEach,
		lines: []string{`spec.yaml:1: a-claim-survives-a-restart: dispatch-link: it links to a record of Dispatch: "dispatch://ACME-12"`}},
	// specgraph's code-in-text names each address with a path, so the full address of an issue is
	// refused with --server-url and without it, and only --server-url makes it a link.
	{name: "a link to an issue of Dispatch by its full address with --server-url", dir: "form-full-address-link", serverURL: "https://dispatch.example.com", counts: oneOfEach,
		lines: []string{
			"spec.yaml:1: a-claim-survives-a-restart: code-in-text: text names code: https://dispatch.example.com/issues/ACME-12",
			`spec.yaml:1: a-claim-survives-a-restart: dispatch-link: it links to a record of Dispatch: "https://dispatch.example.com/issues/ACME-12"`,
		}},
	{name: "a full address of an issue without --server-url is no link", dir: "form-full-address-link", counts: oneOfEach,
		lines: []string{"spec.yaml:1: a-claim-survives-a-restart: code-in-text: text names code: https://dispatch.example.com/issues/ACME-12"}},
	{name: "a bare issue key of a listed project with --projects", dir: "form-project-key", projects: "# The keys of the projects.\nACME\n", counts: oneOfEach,
		lines: []string{`spec.yaml:1: a-claim-survives-a-restart: dispatch-link: it names a record of Dispatch by its key: "ACME-12"`}},
	{name: "a bare issue key without --projects is no link", dir: "form-project-key", counts: oneOfEach},
	{name: "an incident id", dir: "form-incident", counts: oneOfEach,
		lines: []string{`spec.yaml:1: a-claim-survives-a-restart: incident: it names an incident: "INC-42". Dispatch reads these forms as the name of an incident: #<n>, number <n>, a key such as INC-<n> and a date`}},
	{name: "a pull request number", dir: "form-pull-request", counts: oneOfEach,
		lines: []string{`spec.yaml:1: a-claim-survives-a-restart: pull-request: it names a pull request: "pull request number 42". Dispatch reads these forms as the name of a pull request: #<n>, number <n>, <owner>/<repo>#<n> and its address`}},
	{name: "a person's name in a claim with --people", dir: "form-person-in-a-claim", people: "# Each person who signed in.\nada.lovelace@example.com\n", counts: oneOfEach,
		lines: []string{`spec.yaml:7: a-lost-claim-is-reported: person: it names a person: "Ada Lovelace"`}},
	{name: "a person's name in a claim without --people is no name", dir: "form-person-in-a-claim", counts: oneOfEach},
	// The two definitions of "work unit" are two nodes, work-unit and unit-of-work, in two files, so
	// no rule of specgraph refuses them. Check names the second of the two in the order of the tree,
	// by id.
	{name: "a second definition of a term", dir: "terms-second-definition", counts: "0 statements, 0 checks, 0 components, 0 interfaces, 2 terms",
		lines: []string{"a.yaml:1: work-unit: term-second-definition: this document defines this term 2 times. Keep one definition"}},
	{name: "a definition of two sentences", dir: "terms-two-sentence-definition", counts: "0 statements, 0 checks, 0 components, 0 interfaces, 1 term",
		lines: []string{"spec.yaml:1: work-unit: definition-sentences: the definition has 2 sentences, and a definition has one"}},
	// Each text of the tree goes to Check as its kind: the statement is the one text whose count of
	// sentences Check judges, the procedure the one whose instructions it judges, and a semicolon
	// breaks the form of each other prose text (the claim, the purpose and the definition) and of no
	// failing example and no name, which only the reference rules read.
	{name: "each text goes to the form as its kind", dir: "form-kinds", counts: "1 statement, 1 check, 1 component, 0 interfaces, 1 term",
		lines: []string{
			"spec.yaml:1: a-claim-survives-a-restart: sentences: it has 3 sentences, and a statement has one or two",
			`spec.yaml:7: a-lost-claim-is-reported: instructions: a sentence gives two instructions, and a sentence of a procedure gives one: "count each report of a lost claim"`,
			`spec.yaml:7: a-lost-claim-is-reported: ste100-semicolon: ASD-STE100 does not permit a semicolon: ";"`,
			`spec.yaml:18: claim-store: ste100-semicolon: ASD-STE100 does not permit a semicolon: ";"`,
			`spec.yaml:25: work-unit: ste100-semicolon: ASD-STE100 does not permit a semicolon: ";"`,
		}},
}

// testTextForm runs the built command over the fixtures of textForms, then over a list file that
// it cannot read, and over a text whose finding quotes a long value of the input.
func testTextForm(t *testing.T, binary string) {
	entries, err := os.ReadDir(filepath.Join("testdata", "specform"))
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, row := range textForms {
		covered[row.dir] = true
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir, err := filepath.Abs(filepath.Join("testdata", "specform", row.dir))
			if err != nil {
				t.Fatal(err)
			}
			args, given := []string{"tree", "--dir", dir}, []string(nil)
			for _, list := range []struct{ flag, content string }{{"people", row.people}, {"projects", row.projects}} {
				if list.content != "" {
					path := filepath.Join(t.TempDir(), list.flag+".txt")
					writeFile(t, path, []byte(list.content))
					args, given = append(args, "--"+list.flag, path), append(given, list.flag)
				}
			}
			if row.serverURL != "" {
				args, given = append(args, "--server-url", row.serverURL), append(given, "server-url")
			}
			want := result{stdout: "spec-check: " + dir + ": " + row.counts + "; the tree is valid\n", stderr: notChecked(dir, given...)}
			if len(row.lines) > 0 {
				want.code, want.stdout = 1, "spec-check: "+dir+": "+row.counts+"; the tree is refused\n"
				for _, line := range row.lines {
					// Not filepath.Join, which would clean the "//" of an address in the line.
					want.stderr += "spec-check: " + dir + string(filepath.Separator) + line + "\n"
				}
			}
			expect(t, runBinary(t, binary, "", args...), want)
		})
	}
	for _, entry := range entries {
		if entry.IsDir() && !covered[entry.Name()] {
			t.Errorf("testdata/specform/%s is in no row", entry.Name())
		}
	}

	t.Run("a --people or --projects file that tree cannot read exits 2", func(t *testing.T) {
		t.Parallel()
		valid := fixture(t, "trees", "valid")
		for _, flag := range []string{"people", "projects"} {
			missing := filepath.Join(t.TempDir(), flag+".txt")
			got := runBinary(t, binary, "", "tree", "--dir", valid, "--"+flag, missing)
			expect(t, got, result{code: 2, stderr: "spec-check: " + missing + ": cannot be read: open " + missing + ": no such file or directory\n"})
		}
	})

	// A finding of the form quotes words of the text, here the first eight words of a sentence of 26
	// words, the first of them 262,144 bytes long. The line cuts the quoted value as each line of tree
	// cuts a value of the input (specgraph.Cut), so it stays under lineBound and shows the start and
	// the end of the value. The finding of long-sentence quotes a count, which stays whole.
	t.Run("a finding of the form cuts a long value of the input", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		word := longValue(1<<18, "value-start-", "-value-end")
		sentence := word + " keeps the claim of each issue in Dispatch, and the daemon reads that claim again after each restart of the machine that runs the daemon."
		writeFile(t, filepath.Join(dir, "spec.yaml"), []byte("---\ntype: requirement\nid: a-claim-survives-a-restart\nkind: behavior\ntext:\n  - "+sentence+"\n"+
			"---\ntype: check\nid: a-lost-claim-is-reported\nserves: a-claim-survives-a-restart\nsubject: production\nprocedure: agent\n"+
			"claim: The daemon reports a claim that it cannot read after a restart.\nprocedure_text:\n  - An agent stops the database during a restart and reads the log of the daemon.\n"+
			"  - It must find one report for the claim.\nfailing_example:\n  - A daemon that starts with no claims and writes no report.\n"))
		got := runBinary(t, binary, "", "tree", "--dir", dir)
		for _, line := range strings.Split(got.stderr, "\n") {
			if len(line) > lineBound {
				t.Errorf("a line of %d bytes, over the bound of %d: %.200q…", len(line), lineBound, line)
			}
		}
		firstEight := strings.Join(strings.Fields(sentence)[:8], " ")
		expect(t, got, result{
			code:   1,
			stdout: "spec-check: " + dir + ": " + oneOfEach + "; the tree is refused\n",
			stderr: notChecked(dir) +
				"spec-check: " + filepath.Join(dir, "spec.yaml") + ":1: a-claim-survives-a-restart: sentence-words: a sentence has 26 words, and a sentence has at most 25: " +
				strconv.Quote(specgraph.Cut(firstEight)) + "\n" +
				"spec-check: " + filepath.Join(dir, "spec.yaml") + ":1: a-claim-survives-a-restart: ste100-long-sentence: ASD-STE100 does not permit a sentence of more than 25 words: \"26 words\"\n",
		})
	})
}
