package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"i8446controls/tools/internal/w3"
)

func run() (int, error) {
	repoDir := flag.String("repo", "", "repository containing the checked head")
	head := flag.String("head", w3.DefaultHead, "checked head commit")
	main := flag.String("main", "origin/main", "main history")
	planner := flag.String("planner-merge", w3.DefaultPlannerMerge, "merge that discarded prior adaptations")
	data := flag.String("data", w3.DefaultDataDir(), "tables directory")
	body := flag.String("body", "", "pull request body file")
	reference := flag.String("reference-body", "", "original ledger for complete row and review inventory")
	spec := flag.String("spec", "", "approved spec file")
	verification := flag.String("verification", "", "Verification file")
	manifestPath := flag.String("manifest", "../manifest.tsv", "control manifest TSV")
	mutations := flag.String("mutations", filepath.Join(w3.DefaultDataDir(), "mutations.tsv"), "mutation outcomes TSV")
	artifacts := flag.String("artifacts", "", "artifact directory; empty downloads named versions through Dispatch read APIs")
	carriedFrom := flag.String("carried-from", "", "earlier head whose results carry to -head (see the README's carry rules); each carry prints an ACCEPTED line")
	filesDir := flag.String("files", "", "controls tree files directory holding each arm's overlay files; empty reads files/ beside -manifest")
	var runs []w3.Run
	flag.Func("runs", "runs file whose lines the argument ends' runs name; repeatable", func(value string) error {
		read, err := w3.ReadRuns(value)
		runs = append(runs, read...)
		return err
	})
	flag.Parse()
	if *repoDir == "" || *body == "" || flag.NArg() != 0 {
		return 2, fmt.Errorf("usage: w3check -repo DIR -body FILE [-head SHA] [-data DIR] [-reference-body FILE]")
	}
	carried, e := w3.ReadTable(filepath.Join(*data, "carried-items.tsv"))
	if e != nil {
		return 2, e
	}
	rows, e := w3.ReadTable(filepath.Join(*data, "rows.tsv"))
	if e != nil {
		return 2, e
	}
	findings, e := w3.ReadTable(filepath.Join(*data, "findings.tsv"))
	if e != nil {
		return 2, e
	}
	noCarried, e := w3.ReadTable(filepath.Join(*data, "no-carried-item.tsv"))
	if e != nil && !os.IsNotExist(e) {
		return 2, e
	}
	manifest, e := w3.ReadTable(*manifestPath)
	if e != nil {
		return 2, e
	}
	repo, e := w3.Open(*repoDir)
	if e != nil {
		return 2, e
	}
	defer repo.Close()
	// main is read many times over a check of minutes; a ref a fetch moves between two of those
	// reads would list a file at one commit and read it at another.
	mainSHA, e := repo.SHA(*main)
	if e != nil {
		return 2, e
	}
	items, prs, e := repo.Inventory(mainSHA)
	if e != nil {
		return 2, e
	}
	if *filesDir == "" {
		*filesDir = filepath.Join(filepath.Dir(*manifestPath), "files")
	}
	result, e := w3.Check(repo, items, prs, w3.CheckOptions{Head: *head, Main: mainSHA, PlannerMerge: *planner, Body: *body, ReferenceBody: *reference, Spec: *spec, Verification: *verification, Mutations: *mutations, ArtifactDir: *artifacts, Carried: carried, Rows: rows, Findings: findings, NoCarried: noCarried, Manifest: manifest, Runs: runs, CarriedFrom: *carriedFrom, FilesDir: *filesDir})
	if e != nil {
		return 2, e
	}
	fmt.Print(result.String())
	if len(result.Failures) > 0 {
		return 1, nil
	}
	return 0, nil
}
func main() {
	status, e := run()
	if e != nil {
		fmt.Fprintln(os.Stderr, "w3check:", e)
	}
	os.Exit(status)
}
