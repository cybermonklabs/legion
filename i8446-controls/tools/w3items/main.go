package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"i8446controls/tools/internal/w3"
)

func run() error {
	repoDir := flag.String("repo", "", "repository with the four named PR heads")
	main := flag.String("main", "origin/main", "main history used for each merge base")
	head := flag.String("head", w3.DefaultHead, "head the imported ledger was written at")
	out := flag.String("out", filepath.Join(w3.DefaultDataDir(), "carried-items.tsv"), "item output TSV")
	seed := flag.String("seed-body", "", "import item ends, rows and findings from this body's ledger")
	rowsOut := flag.String("rows-out", filepath.Join(w3.DefaultDataDir(), "rows.tsv"), "imported row output TSV")
	findingsOut := flag.String("findings-out", filepath.Join(w3.DefaultDataDir(), "findings.tsv"), "imported finding output TSV")
	var history []w3.History
	flag.Func("history", "earlier body as FILE@COMMIT, the head it was written at; repeat oldest first", func(value string) error {
		at := strings.LastIndex(value, "@")
		if at <= 0 || at == len(value)-1 {
			return fmt.Errorf("want FILE@COMMIT, got %q", value)
		}
		body, err := os.ReadFile(value[:at])
		if err != nil {
			return err
		}
		history = append(history, w3.History{Body: string(body), Commit: value[at+1:]})
		return nil
	})
	var runs []w3.Run
	flag.Func("runs", "runs file (w3-runs-needed.tsv or w3-runs-recorded.tsv) naming the run of each argument end's hunk group; repeatable", func(value string) error {
		read, err := w3.ReadRuns(value)
		runs = append(runs, read...)
		return err
	})
	flag.Parse()
	if *repoDir == "" || flag.NArg() != 0 {
		return fmt.Errorf("usage: w3items -repo DIR [-main REV] [-head SHA] [-seed-body FILE [-history FILE@COMMIT ...] [-runs FILE ...]] [-out TSV]")
	}
	if (len(history) > 0 || len(runs) > 0) && *seed == "" {
		return fmt.Errorf("-history and -runs need -seed-body")
	}
	repo, err := w3.Open(*repoDir)
	if err != nil {
		return err
	}
	defer repo.Close()
	for i := range history {
		if history[i].Commit, err = repo.SHA(history[i].Commit); err != nil {
			return err
		}
	}
	// main is read many times; a ref a fetch moves between two reads would list a file at one commit
	// and read it at another, so the run reads one commit.
	mainSHA, err := repo.SHA(*main)
	if err != nil {
		return err
	}
	items, prs, err := repo.Inventory(mainSHA)
	if err != nil {
		return err
	}
	table := w3.Table{Header: w3.ItemHeader}
	for _, it := range items {
		table.Rows = append(table.Rows, w3.ItemRecord(it))
	}
	if *seed != "" {
		body, err := os.ReadFile(*seed)
		if err != nil {
			return err
		}
		headSHA, err := repo.SHA(*head)
		if err != nil {
			return err
		}
		base, err := repo.MergeBase(mainSHA, headSHA)
		if err != nil {
			return err
		}
		im := &w3.Importer{Repo: repo, Head: headSHA, Main: mainSHA, Base: base, History: history}
		rows, err := im.Rows(string(body))
		if err != nil {
			return err
		}
		findings, err := im.Findings(string(body))
		if err != nil {
			return err
		}
		table = w3.SeedCarried(items)
		w3.MoveHeldSince8530(repo, base, items, &table)
		w3.SettleSymbols(repo, headSHA, &table)
		w3.ApplyWatcherReasons(repo, headSHA, items, &table)
		w3.RefuseRemovedComments(repo, headSHA, items, &table)
		w3.MarkExactRows(repo, headSHA, items, &table)
		counts := w3.AssignRuns(repo, items, &table, runs)
		for _, r := range runs {
			fmt.Printf("run %s shows %d argument ends\n", r.ID, counts[r.ID])
		}
		if err := w3.WriteTable(*rowsOut, rows); err != nil {
			return err
		}
		if err := w3.WriteTable(*findingsOut, findings); err != nil {
			return err
		}
		fmt.Printf("wrote %d rows to %s and %d findings to %s\n", len(rows.Rows), *rowsOut, len(findings.Rows), *findingsOut)
	}
	if err := w3.WriteTable(*out, table); err != nil {
		return err
	}
	for _, pr := range prs {
		count := 0
		for _, it := range items {
			if it.PR == pr.Number {
				count++
			}
		}
		fmt.Printf("PR #%s head=%s merge_base=%s items=%d\n", pr.Number, pr.Head, pr.Base, count)
	}
	fmt.Printf("wrote %d items to %s\n", len(items), *out)
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "w3items:", err)
		os.Exit(2)
	}
}
