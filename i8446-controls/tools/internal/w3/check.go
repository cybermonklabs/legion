package w3

import (
	"crypto/sha256"
	"fmt"
	"go/ast"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

type CheckOptions struct {
	Head, Main, PlannerMerge, Body, ReferenceBody, Spec, Verification, Mutations, ArtifactDir string
	Carried, Rows, Findings, Manifest                                                         Table
	Runs                                                                                      []Run
}

type Failure struct{ Code, Input, Detail string }

type CheckResult struct {
	Failures          []Failure
	Items, Characters int
}

func (r *CheckResult) Fail(code, input, format string, args ...any) {
	r.Failures = append(r.Failures, Failure{code, input, fmt.Sprintf(format, args...)})
}

func (r CheckResult) String() string {
	var b strings.Builder
	for _, f := range r.Failures {
		fmt.Fprintf(&b, "FAIL\t%s\t%s\t%s\n", f.Code, f.Input, strings.ReplaceAll(f.Detail, "\n", " "))
	}
	counts := map[string]int{}
	var codes []string
	for _, f := range r.Failures {
		if counts[f.Code] == 0 {
			codes = append(codes, f.Code)
		}
		counts[f.Code]++
	}
	sort.Strings(codes)
	for _, code := range codes {
		fmt.Fprintf(&b, "COUNT\t%s\t%d\n", code, counts[code])
	}
	fmt.Fprintf(&b, "SUMMARY items=%d body_characters=%d failures=%d\n", r.Items, r.Characters, len(r.Failures))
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
				checkAdaptation(repo, &result, it, row, head, o.Main, o.PlannerMerge, prByNumber[it.PR])
			default:
				result.Fail("first-mode", it.ID, "first end needs exact or adapted, got %q", row["mode"])
			}
			if it.Check {
				caught := false
				for _, control := range Fields(row["control"]) {
					for _, arm := range manifest[control] {
						if arm["arm"] == "head" && arm["test"] == row["test"] && SameSHA(arm["tree"], head) {
							caught = true
						}
					}
				}
				for _, plant := range Fields(row["plant"]) {
					if mutationCaught(repo, head, mutations[plant], row["test"]) {
						caught = true
					}
				}
				if !caught {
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
		switch {
		case !hasLine:
			result.Fail("row-line", id, "the body's ledger has no line for this row")
		case row["evidence"] != "" && !strings.Contains(line, row["evidence"]):
			result.Fail("row-evidence", id, "the body's line lacks the evidence link %s", row["evidence"])
		case row["owed"] == "true" && !strings.Contains(line, "owed"):
			result.Fail("row-owed-line", id, "owed evidence is not marked owed on the body's line")
		}
		if row["end"] == "1" || row["end"] == "1-separate" {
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
		}
		if row["base_role"] == "merge-base" && !SameSHA(row["base_commit"], base) {
			result.Fail("merge-base", id, "control %s: named merge base %s, computed git merge-base %s %s = %s", row["control"], row["base_commit"], o.Main, head, base)
		}
		if row["end"] == "1" || row["removed_assertions"] != "" {
			file, removed, err := repo.RemovedAssertions(base, head, row["test"])
			if err != nil {
				return result, fmt.Errorf("row %s: %w", id, err)
			}
			declared := ParseCitations(row["removed_assertions"])
			for _, a := range removed {
				listed := false
				for _, c := range declared {
					if path.Base(c.Name) == path.Base(file) && c.Start <= a.End && a.Start <= c.End {
						listed = true
					}
				}
				if !listed {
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

// checkAdaptation checks each adapting commit an adapted item names, then blames the item's lines
// at the head: a commit that changed them since the carried head must be a named adapting commit,
// a commit of main (brought in by a merge), or a commit of the carried pull request's own history.
func checkAdaptation(repo *Repository, result *CheckResult, it Item, row Record, head, main, planner string, pr PullRequest) {
	commits := Fields(row["adapt_commit"])
	if len(commits) == 0 {
		result.Fail("adapt-commit", it.ID, "no adapting commit")
		return
	}
	target := strings.SplitN(row["symbol"], "#", 2)[0]
	var named []string
	for _, commit := range commits {
		full, err := repo.SHA(commit)
		if err != nil {
			result.Fail("adapt-commit", it.ID, "%v", err)
			continue
		}
		named = append(named, full)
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
	if it.Deleted || main == "" {
		return
	}
	file, start, end, how, ok := itemLines(repo, head, row["symbol"], it)
	if !ok {
		return // the symbol's own check reports a missing declaration
	}
	blame, err := repo.Blame(head, file)
	if err != nil {
		result.Fail("adapt-blame", it.ID, "blame %s at %s: %v", file, short(head), err)
		return
	}
	carriedHead, _ := repo.SHA(pr.Head)
	reported := map[string]bool{}
	for n := start; n <= end && n <= len(blame); n++ {
		c := blame[n-1]
		if c == "" || reported[c] {
			continue
		}
		if slices.ContainsFunc(named, func(s string) bool { return SameSHA(s, c) }) || repo.Ancestor(c, main) || (carriedHead != "" && repo.Ancestor(c, carriedHead)) {
			continue
		}
		reported[c] = true
		result.Fail("adapt-unnamed", it.ID, "%s changed %s:%d at %s, the item's lines (found by %s), and the row does not name it as an adapting commit (it names %s)", short(c), file, n, short(head), how, strings.Join(commits, ", "))
	}
}

// itemLines finds an item's lines at commit, in the declaration its symbol names or a function of
// the same file that declaration calls, and says how (locateItem).
func itemLines(repo *Repository, commit, ref string, it Item) (string, int, int, string, bool) {
	pair := strings.SplitN(ref, "#", 2)
	if len(pair) != 2 {
		return "", 0, 0, "", false
	}
	s, err := repo.Source(commit, pair[0])
	if err != nil {
		return "", 0, 0, "", false
	}
	start, end, how, ok := locateItem(s, pair[1], it)
	return pair[0], start, end, how, ok
}

// locateItem finds an item's lines in s, among the units of declaration name first and then of
// the functions of s that it calls, since a test body that moved into a helper keeps its symbol on
// the wrapper. It says how: "text", the unit that holds its text; "neighbours", the unit between
// the same neighbours; "neighbour", a unit of its kind after its neighbour before or before its
// neighbour after; "likeness", the unit of its kind whose words are most like its own, at least
// half of them shared; "comment", for a comment item, the comment most like it, since a comment
// item's lines are a comment; else "declaration", the whole declaration (its header alone for a
// declaration item). A unit found in a called function names that function.
func locateItem(s *Source, name string, it Item) (int, int, string, bool) {
	d, ok := s.Decls[name]
	if !ok {
		return 0, 0, "", false
	}
	if strings.HasPrefix(it.Kind, "declaration") {
		return d.Start, d.Start, "header", true
	}
	scopes := [][]Unit{unitsOf(s, d.Name)}
	for _, callee := range calledFunctions(s, d) {
		scopes = append(scopes, unitsOf(s, callee))
	}
	found := func(u Unit, how string) (int, int, string, bool) {
		if u.Decl != d.Name {
			how += " in " + u.Decl
		}
		return u.Start, u.End, how, true
	}
	text, before, after := Norm(it.Text), Norm(it.Before), Norm(it.After)
	for _, m := range []struct {
		how   string
		match func(Unit) bool
	}{
		{"text", func(u Unit) bool { return Norm(u.Text) == text }},
		{"neighbours", func(u Unit) bool {
			return before != "" && after != "" && Norm(u.Before) == before && Norm(u.After) == after
		}},
		{"neighbour", func(u Unit) bool { return u.Kind == it.Kind && before != "" && Norm(u.Before) == before }},
		{"neighbour", func(u Unit) bool { return u.Kind == it.Kind && after != "" && Norm(u.After) == after }},
	} {
		for _, units := range scopes {
			for _, u := range units {
				if m.match(u) {
					return found(u, m.how)
				}
			}
		}
	}
	for _, units := range scopes {
		if u, ok := likest(units, it, 0.5); ok {
			return found(u, "likeness")
		}
	}
	if it.Kind == "comment" {
		for _, units := range scopes {
			if u, ok := likest(units, it, 0); ok {
				return found(u, "comment")
			}
		}
	}
	return d.Start, d.End, "declaration", true
}

// unitsOf is the units of declaration name, in file order.
func unitsOf(s *Source, name string) []Unit {
	var units []Unit
	for _, u := range s.Units {
		if u.Decl == name {
			units = append(units, u)
		}
	}
	return units
}

// calledFunctions names the functions of s, other than d, that d calls by name, in the order of
// their first call.
func calledFunctions(s *Source, d Decl) []string {
	var names []string
	seen := map[string]bool{d.Name: true}
	ast.Inspect(d.Node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || seen[id.Name] {
			return true
		}
		if callee, ok := s.Decls[id.Name]; ok {
			if fn, ok := callee.Node.(*ast.FuncDecl); ok && fn.Recv == nil {
				seen[id.Name] = true
				names = append(names, id.Name)
			}
		}
		return true
	})
	return names
}

// likest is the unit of it's kind whose words are most like it's, with a likeness of at least min
// and above none. Of units whose own words are as like it, the one whose words with its neighbours'
// are most like the item's with its own wins, since copies of one statement differ in the names
// around them.
func likest(units []Unit, it Item, min float64) (Unit, bool) {
	best, score, around := -1, min, -1.0
	context := it.Before + "\n" + it.Text + "\n" + it.After
	for i, u := range units {
		if u.Kind != it.Kind {
			continue
		}
		l := likeness(it.Text, u.Text)
		if l < score || l == 0 {
			continue
		}
		c := likeness(context, u.Before+"\n"+u.Text+"\n"+u.After)
		if l > score || c >= around {
			best, score, around = i, l, c
		}
	}
	if best < 0 {
		return Unit{}, false
	}
	return units[best], true
}

// likeness is the share of the two texts' distinct words that both hold.
func likeness(a, b string) float64 {
	words := func(s string) map[string]bool {
		set := map[string]bool{}
		for _, w := range strings.FieldsFunc(s, func(r rune) bool {
			return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
		}) {
			set[w] = true
		}
		return set
	}
	x, y := words(a), words(b)
	if len(x) == 0 || len(y) == 0 {
		return 0
	}
	shared := 0
	for w := range x {
		if y[w] {
			shared++
		}
	}
	return float64(shared) / float64(len(x)+len(y)-shared)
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

func mutationCaught(repo *Repository, head string, row Record, test string) bool {
	if row == nil || !SameSHA(row["head"], head) || row["test"] != test || !strings.HasPrefix(row["outcome"], "caught") {
		return false
	}
	file, err := repo.File(head, row["file"])
	if err != nil {
		return false
	}
	testFile, err := repo.File(head, row["test_file"])
	if err != nil {
		return false
	}
	return fmt.Sprintf("%x", sha256.Sum256(file)) == row["file_sha256"] && fmt.Sprintf("%x", sha256.Sum256(testFile)) == row["test_file_sha256"]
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
