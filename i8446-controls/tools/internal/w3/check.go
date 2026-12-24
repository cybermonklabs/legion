package w3

import (
	"crypto/sha256"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type CheckOptions struct {
	Head, Main, PlannerMerge, Body, ReferenceBody, Spec, Verification, Mutations, ArtifactDir string
	Carried, Rows, Findings, Manifest                                                         Table
	// NoCarried lists, by file, the commits that change no carried item there: file, commit, the
	// line ranges the commit holds at the head, and the reason (checkCarriedFiles).
	NoCarried Table
	Runs      []Run
	// CarriedFrom is the earlier head whose results carry to the checked head: a control arm whose
	// package the diff between the two leaves untouched (carriedArm), a plant caught there whose
	// mutated and test files hold the same Go tokens at both heads (Verification v41's comment-only
	// carry), and a row control whose base is that head's merge base with main.
	CarriedFrom string
	// FilesDir is the controls tree's files directory, which holds each arm's overlay files at
	// <control>/<arm>/<repository path>. A head arm whose overlay files hold the same Go tokens at
	// the arm's tree and at the checked head carries there (Verification v41; INFRA-8086's carry
	// rule, 8c5b7993).
	FilesDir string
}

type Failure struct{ Code, Input, Detail string }

type CheckResult struct {
	Failures []Failure
	// Accepted holds each condition that passed only by a carry or a mapping, with its reason, so
	// that no failure the plain rule would make is dropped silently.
	Accepted          []Failure
	Items, Characters int
}

func (r *CheckResult) Fail(code, input, format string, args ...any) {
	r.Failures = append(r.Failures, Failure{code, input, fmt.Sprintf(format, args...)})
}

func (r *CheckResult) Accept(code, input, format string, args ...any) {
	r.Accepted = append(r.Accepted, Failure{code, input, fmt.Sprintf(format, args...)})
}

func (r CheckResult) String() string {
	var b strings.Builder
	for _, f := range r.Failures {
		fmt.Fprintf(&b, "FAIL\t%s\t%s\t%s\n", f.Code, f.Input, strings.ReplaceAll(f.Detail, "\n", " "))
	}
	for _, f := range r.Accepted {
		fmt.Fprintf(&b, "ACCEPTED\t%s\t%s\t%s\n", f.Code, f.Input, strings.ReplaceAll(f.Detail, "\n", " "))
	}
	tally := func(kind string, list []Failure) {
		counts := map[string]int{}
		var codes []string
		for _, f := range list {
			if counts[f.Code] == 0 {
				codes = append(codes, f.Code)
			}
			counts[f.Code]++
		}
		sort.Strings(codes)
		for _, code := range codes {
			fmt.Fprintf(&b, "%s\t%s\t%d\n", kind, code, counts[code])
		}
	}
	tally("COUNT", r.Failures)
	tally("COUNT-ACCEPTED", r.Accepted)
	fmt.Fprintf(&b, "SUMMARY items=%d body_characters=%d failures=%d accepted=%d\n", r.Items, r.Characters, len(r.Failures), len(r.Accepted))
	return b.String()
}

func SameSHA(a, b string) bool {
	return a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

func Check(repo *Repository, items []Item, prs []PullRequest, o CheckOptions) (CheckResult, error) {
	result := CheckResult{Items: len(items)}
	bodyBytes, err := os.ReadFile(o.Body)
	if err != nil {
		return result, err
	}
	body := string(bodyBytes)
	result.Characters = utf8.RuneCount(bodyBytes)
	if result.Characters > 65536 {
		result.Fail("body-limit", o.Body, "%d characters exceeds GitHub's 65536", result.Characters)
	}
	if o.Spec != "" {
		b, err := os.ReadFile(o.Spec)
		if err != nil {
			return result, err
		}
		if !strings.Contains(string(b), "r-prs-carried") {
			return result, fmt.Errorf("%s lacks requirement r-prs-carried", o.Spec)
		}
	}
	if o.Verification != "" {
		b, err := os.ReadFile(o.Verification)
		if err != nil {
			return result, err
		}
		for _, check := range []string{"c-prs-carried", "c-rows-done"} {
			if !strings.Contains(string(b), check) {
				return result, fmt.Errorf("%s lacks check %s", o.Verification, check)
			}
		}
	}
	head, err := repo.SHA(o.Head)
	if err != nil {
		return result, err
	}
	base, err := repo.MergeBase(o.Main, head)
	if err != nil {
		return result, err
	}
	carriedBase := ""
	if o.CarriedFrom != "" {
		if carriedBase, err = repo.MergeBase(o.Main, o.CarriedFrom); err != nil {
			return result, err
		}
	}
	manifest := map[string][]Record{}
	for _, row := range o.Manifest.Rows {
		manifest[row["id"]] = append(manifest[row["id"]], row)
	}
	mutations := map[string]Record{}
	if o.Mutations != "" {
		t, err := ReadTable(o.Mutations)
		if err != nil && !os.IsNotExist(err) {
			return result, err
		}
		for _, row := range t.Rows {
			mutations[row["id"]] = row
		}
	}
	generated := map[string]Item{}
	for _, it := range items {
		generated[it.ID] = it
	}
	rows := map[string]Record{}
	for _, row := range o.Carried.Rows {
		id := row["id"]
		if _, exists := rows[id]; exists {
			result.Fail("duplicate-item", id, "duplicate carried-items row")
		}
		rows[id] = row
		if _, ok := generated[id]; !ok {
			result.Fail("unknown-item", id, "not produced by w3items")
		}
	}
	prByNumber := map[string]PullRequest{}
	for _, pr := range prs {
		prByNumber[pr.Number] = pr
	}
	runs := map[string]Run{}
	for _, r := range o.Runs {
		runs[r.ID] = r
	}
	covered := map[string]int{}
	var changed []string
	if o.CarriedFrom != "" {
		if changed, err = repo.ChangedPaths(o.CarriedFrom, head); err != nil {
			return result, err
		}
	}
	carried := func(arm Record) bool {
		return o.CarriedFrom != "" && SameSHA(arm["tree"], o.CarriedFrom) && carriedArm(changed, arm["package"])
	}
	for _, it := range items {
		row, ok := rows[it.ID]
		if !ok {
			result.Fail("missing-item", it.ID, "no carried-items.tsv row")
			continue
		}
		end := row["end"]
		if end == "" {
			result.Fail("no-end", it.ID, "no end; hunk %d (global %d), %s %q row %q table %q", it.Hunk, it.GlobalHunk, it.Kind, it.Label, it.Row, it.Table)
			continue
		}
		switch end {
		case "1":
			exact, err := itemExact(repo, head, row["symbol"], it)
			if err != nil {
				result.Fail("head-symbol", it.ID, "%v%s", err, renameHint(repo, head, row["symbol"]))
			}
			switch row["mode"] {
			case "exact":
				if !exact {
					result.Fail("not-exact", it.ID, "text absent or out of neighbouring-statement order in %s%s", row["symbol"], textHomes(repo, head, row["symbol"], it))
				}
			case "adapted":
				if strings.TrimSpace(row["reason"]) == "" {
					result.Fail("adapt-reason", it.ID, "adaptation in %s has no reason for this item%s", row["adapt_commit"], textHomes(repo, head, row["symbol"], it))
				}
				checkAdaptation(repo, &result, it, row, head, o.PlannerMerge, prByNumber[it.PR])
			default:
				result.Fail("first-mode", it.ID, "first end needs exact or adapted, got %q", row["mode"])
			}
			if it.Check {
				caught, why := false, ""
				for _, control := range Fields(row["control"]) {
					for _, arm := range manifest[control] {
						if arm["arm"] != "head" || arm["test"] != row["test"] {
							continue
						}
						if SameSHA(arm["tree"], head) {
							caught = true
						} else if carried(arm) && why == "" {
							why = fmt.Sprintf("control %s's head arm ran at %s, and the diff to %s touches no file of package %s", control, short(arm["tree"]), short(head), arm["package"])
						} else if why == "" {
							if files := overlayCarries(repo, o.FilesDir, control, arm["tree"], head); len(files) > 0 {
								why = fmt.Sprintf("control %s's head arm ran at %s, and the files its overlay replaces (%s) hold the same Go tokens there and at %s, comments left out (Verification v41; INFRA-8086's carry rule, 8c5b7993)", control, short(arm["tree"]), strings.Join(files, ", "), short(head))
							}
						}
					}
				}
				for _, plant := range Fields(row["plant"]) {
					hit, from := mutationCaught(repo, head, o.CarriedFrom, mutations[plant], row["test"])
					switch {
					case hit && from == "":
						caught = true
					case hit && why == "":
						m := mutations[plant]
						why = fmt.Sprintf("plant %s was caught at %s, and %s and %s hold the same Go tokens there and at %s, comments left out (Verification v41)", plant, short(from), m["file"], m["test_file"], short(head))
					}
				}
				switch {
				case caught:
				case why != "":
					result.Accept("check-control", it.ID, "%s", why)
				default:
					result.Fail("check-control", it.ID, "check test %q names neither a matching head control nor a caught plant with matching head/file/test hashes", row["test"])
				}
			}
		case "2", "3", "4", "5":
			if row["link"] == "" {
				result.Fail("end-link", it.ID, "end %s has no link", end)
			}
			if end == "2" || end == "3" {
				if row["main_commit"] != "" && !repo.Ancestor(row["main_commit"], o.Main) {
					result.Fail("commit-role", it.ID, "main does not hold named main commit %s", row["main_commit"])
				}
				if argumentEnd(repo, row, it) {
					run, known := runs[row["run"]]
					switch {
					case row["run"] == "":
						result.Fail("argument-run", it.ID, "end %s rests on an argument and names no run", end)
					case !known:
						result.Fail("argument-run", it.ID, "end %s names run %q, which no runs file holds", end, row["run"])
					default:
						covered[run.ID]++
					}
				}
			}
		default:
			result.Fail("invalid-end", it.ID, "unknown R3 end %q", end)
		}
	}
	if o.Main != "" {
		checkCarriedFiles(repo, &result, items, rows, prByNumber, o.NoCarried, head, o.Main)
	}
	var runIDs []string
	for id := range covered {
		runIDs = append(runIDs, id)
	}
	sort.Strings(runIDs)
	for _, id := range runIDs {
		run := runs[id]
		if run.Record != "" {
			for _, c := range ArtifactMembers(run.Record) {
				if err := ArtifactFile(o.ArtifactDir, c.Artifact, c.File); err != nil {
					result.Fail("artifact-file", "run:"+id, "%s %s: %v", c.Artifact, c.File, err)
				}
			}
			continue
		}
		what := fmt.Sprintf("%s in %s at %s, want %s", run.Test, run.Package, short(run.Commit), run.Expected)
		switch {
		case run.Result == "":
			result.Fail("run-result", "run:"+id, "shows %d argument ends and has no result yet: %s", covered[id], what)
		case !strings.HasPrefix(run.Result, run.Expected):
			result.Fail("run-result", "run:"+id, "shows %d argument ends, but its result %q is not the wanted one: %s", covered[id], run.Result, what)
		}
	}
	for line, shas := range HeadClaims(body) {
		for _, sha := range shas {
			if !SameSHA(sha, head) {
				result.Fail("head-claim", fmt.Sprintf("body:%d", line), "%s is called this head; the checked head is %s", sha, head)
			}
		}
	}
	if err := StaleClaims(repo, &result, body, head, o.Main); err != nil {
		return result, err
	}
	reference := body
	if o.ReferenceBody != "" {
		b, err := os.ReadFile(o.ReferenceBody)
		if err != nil {
			return result, err
		}
		reference = string(b)
	}
	rowIDs, _ := RowLines(reference)
	actualRows := indexRecords(o.Rows)
	for _, id := range rowIDs {
		if _, ok := actualRows[id]; !ok {
			result.Fail("missing-row", id, "row of the reference ledger absent from rows.tsv")
		}
	}
	bodyRows := LedgerRowLines(body)
	for _, row := range o.Rows.Rows {
		id := row["id"]
		if row["end"] == "" {
			result.Fail("row-end", id, "no R2 end")
		}
		if row["evidence"] == "" && !(row["owed"] == "true" && waitText[row["wait"]] != "") {
			result.Fail("row-evidence", id, "no evidence link and no owed mark with a recognised wait (wait=%q)", row["wait"])
		}
		line, hasLine := bodyRows[id]
		if !hasLine {
			result.Fail("row-line", id, "the body's ledger has no line for this row")
		} else {
			if row["evidence"] != "" && !strings.Contains(line, row["evidence"]) {
				result.Fail("row-evidence", id, "the body's line lacks the evidence link %s", row["evidence"])
			}
			if row["owed"] == "true" && !strings.Contains(line, "owed") {
				result.Fail("row-owed-line", id, "owed evidence is not marked owed on the body's line")
			}
		}
		prs, commits := Fields(row["fix_prs"]), Fields(row["fix_commits"])
		if row["end"] == CarriedSeparate {
			checkCarriedSeparate(repo, &result, row, o.Main)
		} else {
			if row["end"] == "2" && len(prs) == 0 {
				result.Fail("main-fix", id, "end 2 names no fixing pull request and merge commit on main")
			}
			for i := range prs {
				if !repo.Ancestor(commits[i], o.Main) {
					result.Fail("main-fix", id, "%s's merge commit %s is not on %s", prs[i], commits[i], o.Main)
				}
				if hasLine && (!strings.Contains(line, prs[i]) || !strings.Contains(line, short(commits[i]))) {
					result.Fail("main-fix", id, "the body's line does not name %s and its merge commit %s", prs[i], short(commits[i]))
				}
			}
		}
		if row["end"] == "1" {
			for _, key := range []string{"state_document", "state_key", "cell_text"} {
				if row[key] == "" {
					result.Fail("state-cell", id, "missing %s", key)
				}
			}
			if row["state_document"] != "" && row["state_document"] != row["document"] {
				result.Fail("state-document", id, "State-cell document %s differs from row document %s", row["state_document"], row["document"])
			}
			if row["state_key"] != "" && row["state_key"] != row["pinned_key"] {
				result.Fail("state-key", id, "State-cell key differs from pinned row key")
			}
			if row["state_document"] != "" && row["state_key"] != "" && row["cell_text"] != "" {
				state := fmt.Sprintf("- %s, `%s`: %s", row["state_document"], row["state_key"], row["cell_text"])
				if !strings.Contains(body, state+"\n") {
					result.Fail("state-cell-body", id, "the body lacks this row's document, key and complete State cell")
				}
			}
		}
		if row["base_role"] == "merge-base" && !SameSHA(row["base_commit"], base) {
			if SameSHA(row["base_commit"], carriedBase) {
				result.Accept("merge-base", id, "control %s: named base %s is the merge base of %s, the head its runs carry from (INFRA-8086's carry rule, 8c5b7993); the merge base of %s is now %s", row["control"], row["base_commit"], short(o.CarriedFrom), short(head), short(base))
			} else {
				result.Fail("merge-base", id, "control %s: named merge base %s, computed git merge-base %s %s = %s", row["control"], row["base_commit"], o.Main, head, base)
			}
		}
		if row["end"] == "1" || row["removed_assertions"] != "" {
			file, removed, err := repo.RemovedAssertions(base, head, row["test"])
			if err != nil {
				return result, fmt.Errorf("row %s: %w", id, err)
			}
			declared := ParseCitations(row["removed_assertions"])
			for _, a := range removed {
				listed, mapped := false, ""
				for _, c := range declared {
					if path.Base(c.Name) != path.Base(file) {
						continue
					}
					// A citation pinned to another commit than the base names its lines in that
					// commit's numbering, so the assertion's base lines are read there.
					start, end := a.Start, a.End
					if c.Pin == "named" && c.Commit != "" {
						s, okStart := repo.MapLine(base, c.Commit, a.File, a.Start)
						e, okEnd := repo.MapLine(base, c.Commit, a.File, a.End)
						if !okStart || !okEnd {
							continue
						}
						start, end = s, e
					}
					if c.Start <= end && start <= c.End {
						if start == a.Start && end == a.End {
							listed = true
						} else if mapped == "" {
							mapped = fmt.Sprintf("%s:%d-%d at %s is %s:%d-%d at %s, which the row's removed-assertion list cites; the diff between them changes neither line", a.File, a.Start, a.End, short(base), path.Base(a.File), start, end, short(c.Commit))
						}
					}
				}
				switch {
				case listed:
				case mapped != "":
					result.Accept("removed-assertion", "row:"+id, "%s", mapped)
				default:
					result.Fail("removed-assertion", "row:"+id, "%s:%d-%d at %s %q is gone at %s and not in the row's removed-assertion list", a.File, a.Start, a.End, base, a.Text, head)
				}
			}
		}
		checkCitations(repo, &result, head, base, "row:"+id, row, o.ArtifactDir)
	}
	findingIDs, _, err := FindingLines(reference)
	if err != nil {
		return result, err
	}
	findings := indexRecords(o.Findings)
	for _, id := range findingIDs {
		if _, ok := findings[id]; !ok {
			result.Fail("missing-finding", id, "review item or unresolved thread has no findings.tsv row")
		}
	}
	for _, row := range o.Findings.Rows {
		id := row["id"]
		disposed := row
		if row["repeats"] != "" {
			target, ok := findings[row["repeats"]]
			if !ok {
				result.Fail("finding-reference", id, "repeats %s, which findings.tsv lacks", row["repeats"])
				continue
			}
			disposed = target
		}
		if disposed["fix_commit"] == "" && strings.TrimSpace(disposed["reason"]) == "" {
			result.Fail("finding-end", id, "neither fixing commit nor reason")
		}
		if row["commit_role"] == "main" && row["fix_commit"] != "" && !repo.Ancestor(row["fix_commit"], o.Main) {
			result.Fail("commit-role", id, "main does not hold fixing commit %s", row["fix_commit"])
		}
		if row["commit_role"] == "fix" && row["fix_commit"] != "" && (!repo.Ancestor(row["fix_commit"], head) || repo.Ancestor(row["fix_commit"], base)) {
			result.Fail("commit-role", id, "fixing commit %s is not a commit of this pull request (%s..%s)", row["fix_commit"], base, head)
		}
		checkCitations(repo, &result, head, base, "finding:"+id, row, o.ArtifactDir)
	}
	sort.SliceStable(result.Failures, func(i, j int) bool {
		a, b := result.Failures[i], result.Failures[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Input != b.Input {
			return a.Input < b.Input
		}
		return a.Detail < b.Detail
	})
	return result, nil
}

// checkCarriedSeparate checks found-rows-2-md 24's carry by its separate pull request as far as
// the repository shows it: the head the ledger names is a commit here, and its diff from its merge
// base with main changes the row's test file or code in the row's package. That the pull request
// is linked on INFRA-8446, and open or merged at that head, is Dispatch's and GitHub's to show.
func checkCarriedSeparate(repo *Repository, result *CheckResult, row Record, main string) {
	id, heads := row["id"], Fields(row["fix_commits"])
	if len(heads) != 1 {
		result.Fail("carried-separate", id, "names %d heads, want its separate pull request's one head", len(heads))
		return
	}
	head := heads[0]
	if _, err := repo.SHA(head); err != nil {
		result.Fail("carried-separate", id, "head %s is not a commit of this repository; fetch its branch", head)
		return
	}
	base, err := repo.MergeBase(main, head)
	if err != nil {
		result.Fail("carried-separate", id, "no merge base of %s and %s: %v", main, head, err)
		return
	}
	file, err := repo.TestFile(head, row["test"])
	if err != nil || file == "" {
		result.Fail("carried-separate", id, "%s is not declared at %s", row["test"], head)
		return
	}
	changed, err := repo.Git.Git("diff", "--name-only", base, head)
	if err != nil {
		result.Fail("carried-separate", id, "diff %s %s: %v", base, head, err)
		return
	}
	for _, name := range strings.Fields(changed) {
		if name == file || path.Dir(name) == path.Dir(file) {
			return
		}
	}
	result.Fail("carried-separate", id, "the diff of %s from its merge base %s changes neither %s nor code in %s", short(head), short(base), file, path.Dir(file))
}

// checkAdaptation checks each adapting commit an adapted item names. Which commits changed the
// lines that hold carried items is checkCarriedFiles', by file.
func checkAdaptation(repo *Repository, result *CheckResult, it Item, row Record, head, planner string, pr PullRequest) {
	commits := Fields(row["adapt_commit"])
	if len(commits) == 0 {
		result.Fail("adapt-commit", it.ID, "no adapting commit")
		return
	}
	target := strings.SplitN(row["symbol"], "#", 2)[0]
	for _, commit := range commits {
		full, err := repo.SHA(commit)
		if err != nil {
			result.Fail("adapt-commit", it.ID, "%v", err)
			continue
		}
		if !repo.Ancestor(full, head) {
			result.Fail("adapt-ancestry", it.ID, "%s is not an ancestor of %s", commit, head)
		}
		if !repo.Touches(full, target) && !repo.Touches(full, it.File) {
			result.Fail("adapt-file", it.ID, "%s touches neither %s nor %s", commit, it.File, target)
		}
		if repo.Ancestor(full, pr.Head) || repo.Ancestor(full, pr.Base) {
			result.Fail("adapt-old-history", it.ID, "%s is reachable from the carried PR head or its merge base", commit)
		}
		if planner != "" && repo.Ancestor(full, planner) {
			result.Fail("adapt-discarded", it.ID, "%s is an ancestor of planner merge %s", commit, planner)
		}
	}
}

// carriedFile is what the items a file holds at the head allow of the commits blame reports in it:
// the commits their groups' ledger lines name, and the heads of their carried pull requests.
type carriedFile struct {
	groups, named map[string]bool
	heads         []string
}

// checkCarriedFiles blames every line of each file that holds a carried item at the head, rather
// than trying to place each item on its own lines. Every commit blame reports that is neither in
// main's history nor in a carried pull request's must be named on the ledger line of a group with an
// item in the file, or be listed in noCarried as changing no carried item there, with exactly the
// lines it holds at the head.
func checkCarriedFiles(repo *Repository, result *CheckResult, items []Item, rows map[string]Record, prs map[string]PullRequest, noCarried Table, head, main string) {
	groupCommits := map[string][]string{}
	for _, row := range rows {
		groupCommits[row["group"]] = append(groupCommits[row["group"]], Fields(row["adapt_commit"])...)
	}
	files := map[string]*carriedFile{}
	for _, it := range items {
		row, ok := rows[it.ID]
		if !ok || row["end"] != "1" || it.Deleted {
			continue
		}
		file := strings.SplitN(row["symbol"], "#", 2)[0]
		f := files[file]
		if f == nil {
			f = &carriedFile{groups: map[string]bool{}, named: map[string]bool{}}
			files[file] = f
		}
		if !f.groups[row["group"]] {
			f.groups[row["group"]] = true
			for _, commit := range groupCommits[row["group"]] {
				if full, err := repo.SHA(commit); err == nil {
					f.named[full] = true
				}
			}
		}
		if h, err := repo.SHA(prs[it.PR].Head); err == nil && !slices.Contains(f.heads, h) {
			f.heads = append(f.heads, h)
		}
	}
	listed := map[string]map[string]Record{}
	for _, entry := range noCarried.Rows {
		full, err := repo.SHA(entry["commit"])
		if err != nil {
			result.Fail("no-carried-commit", entry["file"], "%v", err)
			continue
		}
		if listed[entry["file"]] == nil {
			listed[entry["file"]] = map[string]Record{}
		}
		listed[entry["file"]][full] = entry
	}
	names := make([]string, 0, len(files))
	for file := range files {
		names = append(names, file)
	}
	sort.Strings(names)
	for _, file := range names {
		checkCarriedFile(repo, result, file, files[file], listed[file], head, main)
		delete(listed, file)
	}
	for file, entries := range listed {
		for full := range entries {
			result.Fail("no-carried-file", file, "the list of commits that change no carried item names %s in a file that holds no carried item at the head", short(full))
		}
	}
}

// checkCarriedFile is checkCarriedFiles for one file. An entry of its list must name a commit blame
// reports there and give exactly that commit's lines.
func checkCarriedFile(repo *Repository, result *CheckResult, file string, f *carriedFile, listed map[string]Record, head, main string) {
	blame, err := repo.Blame(head, file)
	if err != nil {
		result.Fail("carried-blame", file, "blame %s at %s: %v", file, short(head), err)
		return
	}
	lines := map[string][]int{}
	var order []string
	for n, c := range blame {
		if c == "" {
			continue
		}
		if lines[c] == nil {
			order = append(order, c)
		}
		lines[c] = append(lines[c], n+1)
	}
	groups := make([]string, 0, len(f.groups))
	for g := range f.groups {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	for _, c := range order {
		entry, isListed := listed[c]
		delete(listed, c)
		if repo.Ancestor(c, main) || slices.ContainsFunc(f.heads, func(h string) bool { return repo.Ancestor(c, h) }) {
			if isListed {
				result.Fail("no-carried-stale", file, "the list names %s, which main or a carried pull request holds", short(c))
			}
			continue
		}
		held := LineRanges(lines[c])
		switch {
		case f.named[c] && isListed:
			result.Fail("no-carried-stale", file, "the list names %s, which a ledger line of %s names already", short(c), strings.Join(groups, ", "))
		case f.named[c]:
		case !isListed:
			result.Fail("carried-unnamed", file, "%s changed lines %s of %s at %s; neither a ledger line of %s names it nor the file's list of commits that change no carried item holds it", short(c), held, file, short(head), strings.Join(groups, ", "))
		case NormalRanges(entry["ranges"]) != held:
			result.Fail("no-carried-ranges", file, "the list gives %s lines %s, but at %s it holds lines %s", short(c), entry["ranges"], short(head), held)
		}
	}
	for c := range listed {
		result.Fail("no-carried-stale", file, "the list names %s, which holds no line of %s at %s", short(c), file, short(head))
	}
}

// LineRanges writes ascending line numbers as ranges: 3-5,9.
func LineRanges(lines []int) string {
	var parts []string
	for i := 0; i < len(lines); {
		j := i
		for j+1 < len(lines) && lines[j+1] == lines[j]+1 {
			j++
		}
		if j == i {
			parts = append(parts, fmt.Sprint(lines[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", lines[i], lines[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

// NormalRanges is ranges as LineRanges writes them, or ranges itself where it does not parse.
func NormalRanges(ranges string) string {
	var lines []int
	for _, part := range strings.Split(strings.ReplaceAll(ranges, " ", ""), ",") {
		lo, hi, found := strings.Cut(part, "-")
		if !found {
			hi = lo
		}
		a, err1 := strconv.Atoi(lo)
		b, err2 := strconv.Atoi(hi)
		if err1 != nil || err2 != nil || b < a {
			return ranges
		}
		for n := a; n <= b; n++ {
			lines = append(lines, n)
		}
	}
	sort.Ints(lines)
	return LineRanges(slices.Compact(lines))
}

// renameHint names head declarations of the symbol's file that extend its name, as main's renames
// of a helper (trailingListeners to trailingListenersOn) do.
func renameHint(repo *Repository, head, ref string) string {
	pair := strings.SplitN(ref, "#", 2)
	if len(pair) != 2 {
		return ""
	}
	s, err := repo.Source(head, pair[0])
	if err != nil {
		return ""
	}
	var found []string
	for name := range s.Decls {
		if strings.HasPrefix(name, pair[1]) && name != pair[1] {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		return ""
	}
	return "; the head declares " + strings.Join(found, ", ") + ", which the row's reason does not name"
}

// itemExact reports whether the head holds the item as its carried pull request wrote it, in ref's
// declaration: a statement in the same order against its neighbours, a declaration with the same
// header, other text verbatim, and for a deletion, the deleted text absent.
func itemExact(repo *Repository, commit, ref string, it Item) (bool, error) {
	file := strings.SplitN(ref, "#", 2)[0]
	d, err := repo.Symbol(commit, ref)
	if it.Deleted {
		if err != nil {
			b, ferr := repo.File(commit, file)
			return ferr != nil || !strings.Contains(Norm(string(b)), Norm(it.Text)), nil
		}
		if strings.Contains(Norm(d.Text), Norm(it.Text)) {
			return false, nil
		}
		if s, serr := repo.Source(commit, file); serr == nil && unitTexts(s)[d.Name][Norm(it.Text)] {
			return false, nil
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if strings.HasPrefix(it.Kind, "declaration") {
		return Norm(d.Header) == Norm(it.Text), nil
	}
	if statementKind(it.Kind) && strings.HasSuffix(file, ".go") {
		s, err := repo.Source(commit, file)
		if err != nil {
			return false, err
		}
		var list []string
		for _, u := range s.Units {
			if u.Decl == d.Name && statementKind(u.Kind) {
				list = append(list, u.Text)
			}
		}
		return OrderedIn(list, it.Text, it.Before, it.After), nil
	}
	return strings.Contains(Norm(d.Text), Norm(it.Text)), nil
}

// textHomes names the declarations of ref's file at commit that hold the item's text, so a failure
// shows where main moved it.
func textHomes(repo *Repository, commit, ref string, it Item) string {
	homes := TextHomes(repo, commit, strings.SplitN(ref, "#", 2)[0], it)
	if len(homes) == 0 {
		return ""
	}
	return "; at " + short(commit) + " its text is in " + strings.Join(homes, ", ")
}

func TextHomes(repo *Repository, commit, file string, it Item) []string {
	if it.Deleted || !strings.HasSuffix(file, ".go") {
		return nil
	}
	s, err := repo.Source(commit, file)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	if statementKind(it.Kind) {
		for _, u := range s.Units {
			if statementKind(u.Kind) && Norm(u.Text) == Norm(it.Text) {
				seen[u.Decl] = true
			}
		}
	} else {
		for name, d := range s.Decls {
			if strings.Contains(Norm(d.Text), Norm(it.Text)) {
				seen[name] = true
			}
		}
	}
	var out []string
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// carriedArm reports whether none of changed, the files the checked head changes since the arm's
// tree, lies in the arm's package (a directory under packages/envoy/), so the arm's run there
// stands for the head.
func carriedArm(changed []string, pkg string) bool {
	if pkg == "" {
		return false
	}
	dir := "packages/envoy/" + strings.TrimSuffix(pkg, "/") + "/"
	for _, f := range changed {
		if strings.HasPrefix(f, dir) {
			return false
		}
	}
	return true
}

// mutationCaught reports whether the plant row was caught by test at head, or at carriedFrom where
// the mutated file and the test file hold the same Go tokens there and at head, comments left out;
// from is carriedFrom when the catch carries, else "".
func mutationCaught(repo *Repository, head, carriedFrom string, row Record, test string) (caught bool, from string) {
	if row == nil || row["test"] != test || !strings.HasPrefix(row["outcome"], "caught") {
		return false, ""
	}
	at := head
	switch {
	case SameSHA(row["head"], head):
	case carriedFrom != "" && SameSHA(row["head"], carriedFrom):
		at = carriedFrom
	default:
		return false, ""
	}
	file, err := repo.File(at, row["file"])
	if err != nil {
		return false, ""
	}
	testFile, err := repo.File(at, row["test_file"])
	if err != nil {
		return false, ""
	}
	if fmt.Sprintf("%x", sha256.Sum256(file)) != row["file_sha256"] || fmt.Sprintf("%x", sha256.Sum256(testFile)) != row["test_file_sha256"] {
		return false, ""
	}
	if at == head {
		return true, ""
	}
	for _, name := range []string{row["file"], row["test_file"]} {
		then, err := repo.File(carriedFrom, name)
		if err != nil {
			return false, ""
		}
		now, err := repo.File(head, name)
		if err != nil || !SameTokens(then, now) {
			return false, ""
		}
	}
	return true, carriedFrom
}

// SameTokens reports whether two Go files hold the same tokens, comments left out.
func SameTokens(a, b []byte) bool {
	scan := func(src []byte) []string {
		var s scanner.Scanner
		fset := token.NewFileSet()
		s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
		var out []string
		for {
			_, tok, lit := s.Scan()
			if tok == token.EOF {
				return out
			}
			if tok == token.SEMICOLON && lit == "\n" {
				lit = ";"
			}
			out = append(out, tok.String()+" "+lit)
		}
	}
	return slices.Equal(scan(a), scan(b))
}

// overlayCarries is the repository paths of control's head-arm overlay files when each holds the
// same Go tokens at tree and at head, comments left out (a file that is not Go, the same bytes), or
// nil when the arm has no overlay or one of them differs.
func overlayCarries(repo *Repository, filesDir, control, tree, head string) []string {
	if filesDir == "" || tree == "" {
		return nil
	}
	root := filepath.Join(filesDir, control, "head")
	var paths []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		paths = append(paths, filepath.ToSlash(rel))
		return err
	})
	if err != nil || len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)
	for _, name := range paths {
		then, err := repo.File(tree, name)
		if err != nil {
			return nil
		}
		now, err := repo.File(head, name)
		if err != nil {
			return nil
		}
		if strings.HasSuffix(name, ".go") && !SameTokens(then, now) || !strings.HasSuffix(name, ".go") && string(then) != string(now) {
			return nil
		}
	}
	return paths
}

func checkCitations(repo *Repository, result *CheckResult, head, base, id string, row Record, artifactDir string) {
	cites, err := Citations(row)
	if err != nil {
		result.Fail("citation-data", id, "%v", err)
		return
	}
	for _, c := range cites {
		if c.Artifact != "" {
			if err := ArtifactFile(artifactDir, c.Artifact, c.File); err != nil {
				result.Fail("artifact-file", id, "%s %s: %v", c.Artifact, c.File, err)
			}
			continue
		}
		label := fmt.Sprintf("%s:%d", c.File, c.Start)
		if c.End > c.Start {
			label += fmt.Sprintf("-%d", c.End)
		}
		content := ""
		switch c.Pin {
		case "named":
			content = c.Commit
			if c.AtHead && !SameSHA(c.Commit, head) {
				result.Fail("head-claim", id, "%s is claimed at this head but names %s; the head is %s", label, c.Commit, head)
			}
		case "head":
			content = head
			result.Fail("citation-pin", id, "%s is claimed at this head without naming a commit", label)
		case "base":
			content = base
			result.Fail("citation-pin", id, "%s is pinned only to the merge base, which moves when main is merged", label)
		case "main":
			result.Fail("citation-pin", id, "%s is claimed at main without naming a commit", label)
		default:
			result.Fail("citation-pin", id, "%s names no commit", label)
			if c.Text != "" {
				content = head
			}
		}
		if content == "" {
			continue
		}
		if c.Text == "" && c.Symbol == "" {
			if c.Pin == "named" {
				result.Fail("citation-text", id, "%s at %s records no cited text to check", label, content)
			}
			continue
		}
		end := c.End
		if end == 0 {
			end = c.Start
		}
		cited := repo.Lines(content, c.File, c.Start, end)
		holds := true
		want := c.Text
		if c.Text != "" && Norm(cited) != Norm(c.Text) {
			holds = false
		}
		if c.Symbol != "" {
			d, err := repo.Symbol(content, c.File+"#"+c.Symbol)
			want = c.Symbol
			if err != nil || d.Start != c.Start || (c.End > c.Start && c.EndSymbol == "" && d.End != c.End) {
				holds = false
			}
			if c.EndSymbol != "" {
				other, err := repo.Symbol(content, c.File+"#"+c.EndSymbol)
				if err != nil || other.Start > end {
					holds = false
				}
				want += " and " + c.EndSymbol
			}
		}
		if holds {
			continue
		}
		detail := fmt.Sprintf("%s at %s does not hold %q, cited as of %s; it holds %q", label, short(content), Norm(want), short(c.CarriedFrom), Norm(cited))
		// A brace or a blank line occurs everywhere, so where it now stands says nothing.
		if s, e, ok := repo.FindBlock(content, c.File, c.Text); ok && len(Norm(c.Text)) >= 12 {
			detail += fmt.Sprintf("; the cited text is at %s:%d-%d", c.File, s, e)
		}
		if moved := repo.FirstChange(c.File, c.Start, end, c.CarriedFrom, content, 400); moved != "" {
			detail += "; the lines first changed in " + short(moved)
		}
		result.Fail("stale-citation", id, "%s", detail)
	}
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func DefaultDataDir() string { return filepath.Clean("../data") }

// MarkExactRows records as exact each first-end item with no reason of its own whose text the head
// holds in its symbol, so a ledger's group-level adaptation does not demand a reason for it.
func MarkExactRows(repo *Repository, head string, items []Item, table *Table) {
	byID := map[string]Item{}
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, row := range table.Rows {
		if row["end"] != "1" || row["reason"] != "" {
			continue
		}
		item, ok := byID[row["id"]]
		if !ok {
			continue
		}
		if exact, err := itemExact(repo, head, row["symbol"], item); err == nil && exact {
			row["mode"], row["adapt_commit"] = "exact", ""
		}
	}
}
