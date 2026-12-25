package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"

	"i8446controls/tools/internal/w3"
)

func run() error {
	data := flag.String("data", w3.DefaultDataDir(), "tables directory")
	manifestPath := flag.String("manifest", "../manifest.tsv", "controls manifest TSV")
	out := flag.String("out", filepath.Join(w3.DefaultDataDir(), "ledger.md"), "generated ledger path")
	body := flag.String("body", "", "body whose Ledger section is replaced")
	bodyOut := flag.String("body-out", "", "new body output path; required with -body")
	evidence := flag.String("evidence", "", "link of the evidence artifact that holds what the body leaves out")
	evidenceOut := flag.String("evidence-out", "", "write each item's symbol, end and run, and each run, here, for that artifact")
	specTestsPath := flag.String("spec-tests", "", "w2tests' listing of the tests the spec names, at the head")
	cleanup := flag.String("cleanup", "", "comment cleanup commit that adapts the hunks the line-range comment ends")
	ciOwedPath := flag.String("ci-owed", "", "TSV of id and why, for each row this pull request ends whose CI clause is owed")
	controlsPath := flag.String("controls", "", "Markdown text of the Controls section, written in place of the manifest's arms")
	var runs []w3.Run
	flag.Func("runs", "runs file whose lines the items' runs name, for the evidence; repeatable", func(value string) error {
		read, err := w3.ReadRuns(value)
		runs = append(runs, read...)
		return err
	})
	flag.Parse()
	if flag.NArg() != 0 || (*body != "" && *bodyOut == "") {
		return fmt.Errorf("usage: w3ledger [-data DIR] [-out FILE] [-body FILE -body-out FILE] [-evidence LINK] [-evidence-out FILE] [-spec-tests FILE] [-cleanup SHA] [-ci-owed TSV] [-controls FILE] [-runs FILE ...]")
	}
	var specTests []w3.SpecTest
	if *specTestsPath != "" {
		var e error
		if specTests, e = w3.ReadSpecTests(*specTestsPath); e != nil {
			return e
		}
	}
	carried, e := w3.ReadTable(filepath.Join(*data, "carried-items.tsv"))
	if e != nil {
		return e
	}
	rows, e := w3.ReadTable(filepath.Join(*data, "rows.tsv"))
	if e != nil {
		return e
	}
	findings, e := w3.ReadTable(filepath.Join(*data, "findings.tsv"))
	if e != nil {
		return e
	}
	manifest, e := w3.ReadTable(*manifestPath)
	if e != nil {
		return e
	}
	extra := w3.LedgerExtra{CleanupCommit: *cleanup, CIOwed: map[string]string{}}
	if *ciOwedPath != "" {
		owed, e := w3.ReadTable(*ciOwedPath)
		if e != nil {
			return e
		}
		for _, row := range owed.Rows {
			extra.CIOwed[row["id"]] = row["why"]
		}
	}
	if *controlsPath != "" {
		text, e := os.ReadFile(*controlsPath)
		if e != nil {
			return e
		}
		extra.ControlsText = string(text)
	}
	text, e := w3.GenerateLedger(carried, rows, findings, manifest, specTests, *evidence, extra)
	if e != nil {
		return e
	}
	if e = os.WriteFile(*out, []byte(text), 0644); e != nil {
		return e
	}
	fmt.Printf("ledger %s: %d characters\n", *out, utf8.RuneCountInString(text))
	if *evidenceOut != "" {
		if e = os.WriteFile(*evidenceOut, []byte(w3.GenerateEvidence(carried, runs)), 0644); e != nil {
			return e
		}
		fmt.Printf("evidence %s written\n", *evidenceOut)
	}
	if *body != "" {
		b, e := os.ReadFile(*body)
		if e != nil {
			return e
		}
		next, e := w3.SpliceLedger(string(b), text)
		if e != nil {
			return e
		}
		if e = os.WriteFile(*bodyOut, []byte(next), 0644); e != nil {
			return e
		}
		fmt.Printf("body %s: %d characters\n", *bodyOut, utf8.RuneCountInString(next))
	}
	return nil
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, "w3ledger:", e)
		os.Exit(2)
	}
}
