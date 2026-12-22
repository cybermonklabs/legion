package w3

import (
	"fmt"
	"slices"
	"strings"
)

// Run shows the argument ends of one or more hunk groups. A recorded run names the Dispatch
// artifact and the file in it that hold it (Record); a run still to make names a test at a commit
// and the outcome that shows the end, and the parent writes what it printed into Result.
type Run struct {
	ID, Record, Commit, Package, Test, Expected, Result string
	Groups, Declarations                                []string
}

// RunsNeededHeader and RunsRecordedHeader are the columns of the two runs files. A run's group
// names each "<pr>/<group>" it shows, and its items are "all" of those groups' argument ends or
// "declaration=NAME[,NAME]" for those of the named declarations alone.
var RunsNeededHeader = []string{"id", "group", "items", "commit", "package", "test", "expected", "why", "result"}
var RunsRecordedHeader = []string{"id", "group", "items", "record", "why"}

func ReadRuns(name string) ([]Run, error) {
	t, err := ReadTable(name)
	if err != nil {
		return nil, err
	}
	var out []Run
	for _, row := range t.Rows {
		r := Run{ID: row["id"], Record: row["record"], Commit: row["commit"], Package: row["package"], Test: row["test"], Expected: row["expected"], Result: row["result"], Groups: Fields(row["group"])}
		switch items := strings.TrimSpace(row["items"]); {
		case items == "all":
		case strings.HasPrefix(items, "declaration="):
			r.Declarations = strings.Split(strings.TrimPrefix(items, "declaration="), ",")
		default:
			return nil, fmt.Errorf("%s: run %q: items must be all or declaration=NAME[,NAME], got %q", name, r.ID, items)
		}
		if r.ID == "" || len(r.Groups) == 0 {
			return nil, fmt.Errorf("%s: a run needs an id and a group", name)
		}
		if r.Record != "" && len(ArtifactMembers(r.Record)) == 0 {
			return nil, fmt.Errorf("%s: run %s: record %q names no artifact with a file in it", name, r.ID, r.Record)
		}
		if r.Record == "" && (r.Commit == "" || r.Package == "" || r.Test == "" || r.Expected == "") {
			return nil, fmt.Errorf("%s: run %s needs a record, or a commit, package, test and expected outcome", name, r.ID)
		}
		out = append(out, r)
	}
	return out, nil
}

// argumentEnd reports whether an item's end rests on an argument, and so needs a run: every third
// end, and every second end whose text is not exact at the named main commit. A main symbol
// `<file>#absent` names a file main deleted: the end rests on that file's absence at the commit.
func argumentEnd(repo *Repository, row Record, it Item) bool {
	switch row["end"] {
	case "3":
		return true
	case "2":
		if row["main_commit"] == "" || row["main_symbol"] == "" {
			return true
		}
		if file, symbol, _ := strings.Cut(row["main_symbol"], "#"); symbol == "absent" {
			_, err := repo.File(row["main_commit"], file)
			return err == nil
		}
		exact, err := itemExact(repo, row["main_commit"], row["main_symbol"], it)
		return err != nil || !exact
	}
	return false
}

// AssignRuns names, for each argument end, the run of its hunk group that names its declaration,
// or else the group's run for all its items, and clears the run of every other item. It returns how
// many items each run covers.
func AssignRuns(repo *Repository, items []Item, table *Table, runs []Run) map[string]int {
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	counts := map[string]int{}
	for _, row := range table.Rows {
		row["run"] = ""
		it, ok := byID[row["id"]]
		if !ok || !argumentEnd(repo, row, it) {
			continue
		}
		group := row["pr"] + "/" + row["group"]
		var general, specific *Run
		for i := range runs {
			r := &runs[i]
			if !slices.Contains(r.Groups, group) {
				continue
			}
			if len(r.Declarations) == 0 && general == nil {
				general = r
			} else if specific == nil && slices.Contains(r.Declarations, it.Decl) {
				specific = r
			}
		}
		if specific == nil {
			specific = general
		}
		if specific != nil {
			row["run"] = specific.ID
			counts[specific.ID]++
		}
	}
	return counts
}
