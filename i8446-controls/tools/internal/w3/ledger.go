package w3

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// mainDeletedRE is a row line's clause about a test main deleted under it: a row whose own test main
// deleted, or a row whose sites include the cover of such a test. The ledger keeps it, since the
// row's end and evidence alone read as if the head still had that test.
var mainDeletedRE = regexp.MustCompile("`main` deleted the test itself in `[0-9a-f]{12}` \\(#[0-9]+\\)(?:, its cover `[A-Za-z0-9_]+` kept here)?|stops include those of `[A-Za-z0-9_]+`, the cover of the test `main` deleted in `[0-9a-f]{12}`")

// revertedBaseRE is a row line's clause about a control whose base reverts the fix through its
// overlay and whose head-base is a tag, with the tag's commit where the line names it: the row's
// end and control alone do not name either.
var revertedBaseRE = regexp.MustCompile("base reverts [^;.]+; head-base tag `[^`]+`(?: \\(`[0-9a-f]{12}`[^)]*\\))?")

// controlTreesRE is a row line's clause naming its control's base and head-base commits where
// neither is the merge base or the head itself, so the control's name alone does not give them.
var controlTreesRE = regexp.MustCompile("base `[0-9a-f]{12}` \\([^)]*\\); head-base `[0-9a-f]{12}` \\([^)]*\\)")

// citedRecordRE is a row line's citation of a control recorded earlier for a fix on main, which
// spec v36 lets a row's line cite though no control is owed for it.
var citedRecordRE = regexp.MustCompile("earlier control record cited, none owed: dispatch://[^\\s;,)]+")

// acceptedEndRE is a row line's citation of INFRA-7852's acceptance of a row's end on main, which
// flake-rules-md section 7 has INFRA-7852 record beside the end comment the line's evidence links.
var acceptedEndRE = regexp.MustCompile("ended on `main`, accepted by INFRA-7852 in dispatch://[^\\s;,)]+")

// subjectClauseRE is a row line's statement that a real-clock span is the row's subject, which the
// spec's Design wants said where the test's comment no longer says it.
var subjectClauseRE = regexp.MustCompile("[^;]*real-clock deadline is the row's subject[^;]*")

// mergedSeparateRE is found-rows-2-md 24's clause once its separate pull request merged: the row is
// carried, not ended, until a run on main executes its label (INFRA-8446's architect, Envoy
// 549f5773, after Verification v41's "carried, not ended, whether its separate pull request is open
// or merged"), and ended once INFRA-7852 accepts that run (41fb0cbd).
var mergedSeparateRE = regexp.MustCompile("merged as `[0-9a-f]{12}` \\([^)]*\\); (?:not )?ended: [^.]*")

func unique(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
func codeList(values []string) string {
	values = unique(values)
	for i := range values {
		values[i] = "`" + values[i] + "`"
	}
	return strings.Join(values, ", ")
}
func shortPath(p string) string { return strings.TrimPrefix(p, "packages/envoy/") }

// manySpanFiles is the most files whose hunks a group's line spells out; a group over more names
// only how many files it has, and the evidence listing gives each item's file and hunk.
const manySpanFiles = 3

// hunkSpans writes a group's hunks file by file, with runs of hunk numbers as ranges, and the
// directory once when every file of the group is in it; a group over manySpanFiles files, their
// count alone.
func hunkSpans(rows []Record) string {
	byFile := map[string]map[int]bool{}
	var files []string
	for _, row := range rows {
		f := shortPath(row["file"])
		if byFile[f] == nil {
			byFile[f] = map[int]bool{}
			files = append(files, f)
		}
		n, _ := strconv.Atoi(row["hunk"])
		byFile[f][n] = true
	}
	sort.Strings(files)
	dir := path.Dir(files[0])
	for _, f := range files {
		if path.Dir(f) != dir {
			dir = ""
		}
	}
	if len(files) == 1 || dir == "." {
		dir = ""
	}
	if len(files) > manySpanFiles {
		if dir != "" {
			return fmt.Sprintf("%d files under `%s/`", len(files), dir)
		}
		return fmt.Sprintf("%d files", len(files))
	}
	var parts []string
	for _, f := range files {
		var ns []int
		for n := range byFile[f] {
			ns = append(ns, n)
		}
		sort.Ints(ns)
		var spans []string
		for i := 0; i < len(ns); {
			j := i
			for j+1 < len(ns) && ns[j+1] == ns[j]+1 {
				j++
			}
			if j == i {
				spans = append(spans, strconv.Itoa(ns[i]))
			} else {
				spans = append(spans, fmt.Sprintf("%d-%d", ns[i], ns[j]))
			}
			i = j + 1
		}
		parts = append(parts, "`"+strings.TrimPrefix(f, dir+"/")+"` "+strings.Join(spans, ","))
	}
	if dir != "" {
		return "`" + dir + "/`: " + strings.Join(parts, "; ")
	}
	return strings.Join(parts, "; ")
}

func counted(values []string) string {
	counts := map[string]int{}
	for _, v := range values {
		counts[v]++
	}
	var parts []string
	for _, v := range unique(values) {
		parts = append(parts, fmt.Sprintf("%s (%d)", v, counts[v]))
	}
	return strings.Join(parts, ", ")
}

func groupKeys(carried Table) ([]string, map[string][]Record) {
	grouped := map[string][]Record{}
	var keys []string
	for _, row := range carried.Rows {
		key := row["pr"] + "/" + row["group"]
		if _, ok := grouped[key]; !ok {
			keys = append(keys, key)
		}
		grouped[key] = append(grouped[key], row)
	}
	sort.Strings(keys)
	return keys, grouped
}

// LedgerExtra holds what the ledger reads from outside the tables: the comment cleanup commit that
// adapts the hunks the line-range comment ends, and, for each row the pull request ends whose CI
// clause is owed, why it is owed.
type LedgerExtra struct {
	CleanupCommit string
	CIOwed        map[string]string
	// ControlsText, when set, is the Controls section's text in place of the manifest's arms: the
	// controls the head owes under flake-rules-md section 4, which the manifest of earlier heads
	// does not list.
	ControlsText string
}

// rangeHunks maps each hunk ("pr|file|hunk") that holds a comment item ended by R3's fifth end with
// the line-range comment to the ends of all its items. That comment gives each of its lines one end
// (INFRA-8446's architect, Envoy f3680493 and 2d16a4f7), so its group's line gives the hunk's ends
// once and links the comment instead.
func rangeHunks(carried Table) map[string][]string {
	out := map[string][]string{}
	if refusedCommentsEnd == "" {
		return out
	}
	split := map[string]bool{}
	for _, row := range carried.Rows {
		if row["end"] == "5" && row["link"] == refusedCommentsEnd && row["kind"] == "comment" {
			split[row["pr"]+"|"+row["file"]+"|"+row["hunk"]] = true
		}
	}
	for _, row := range carried.Rows {
		if key := row["pr"] + "|" + row["file"] + "|" + row["hunk"]; split[key] {
			out[key] = append(out[key], row["end"])
		}
	}
	return out
}

// rangeClause names the group's hunks that the line-range comment ends, each with its ends, and the
// commit that adapts their end-1 ranges; "" when the group has none.
func rangeClause(group []Record, hunks map[string][]string, cleanup string) string {
	byFile := map[string]map[int]bool{}
	var files []string
	for _, row := range group {
		if _, ok := hunks[row["pr"]+"|"+row["file"]+"|"+row["hunk"]]; !ok {
			continue
		}
		f := row["file"]
		if byFile[f] == nil {
			byFile[f] = map[int]bool{}
			files = append(files, f)
		}
		n, _ := strconv.Atoi(row["hunk"])
		byFile[f][n] = true
	}
	if len(files) == 0 {
		return ""
	}
	sort.Strings(files)
	var parts []string
	for _, f := range files {
		var ns []int
		for n := range byFile[f] {
			ns = append(ns, n)
		}
		sort.Ints(ns)
		var each []string
		for _, n := range ns {
			ends := unique(hunks[group[0]["pr"]+"|"+f+"|"+strconv.Itoa(n)])
			sort.Strings(ends)
			word := "end"
			if len(ends) > 1 {
				word = "ends"
			}
			each = append(each, fmt.Sprintf("%d (%s %s)", n, word, strings.Join(ends, ", ")))
		}
		parts = append(parts, "`"+path.Base(f)+"` "+strings.Join(each, ", "))
	}
	return fmt.Sprintf("hunks ended line by line in %s: %s; end-1 ranges adapted by the comment cleanup `%s`, which drops the comments the pull request added", refusedCommentsEnd, strings.Join(parts, "; "), short(cleanup))
}

// GenerateLedger writes the ledger's row, hunk-group, spec-test, finding, control and State-cell
// lines. A hunk group with more than one head symbol names them in the evidence instead, as it
// does each item's run, so the body stays within GitHub's limit.
func GenerateLedger(carried, rows, findings, manifest Table, specTests []SpecTest, evidenceLink string, extra LedgerExtra) (string, error) {
	if evidenceLink == "" {
		evidenceLink = "`i8446-controls/data/carried-items.tsv`"
	}
	hunks := rangeHunks(carried)
	if len(hunks) > 0 && extra.CleanupCommit == "" {
		return "", fmt.Errorf("%d hunks end line by line in %s, and no comment cleanup commit is named", len(hunks), refusedCommentsEnd)
	}
	var b strings.Builder
	b.WriteString("## Ledger\n\n### Rows\n\n")
	for _, row := range rows.Rows {
		fmt.Fprintf(&b, "- %s at `%s`: `%s`", row["id"], row["pinned_key"], row["test"])
		owed := ""
		if row["end"] == "1" {
			owed = extra.CIOwed[row["id"]]
		}
		if _, parts, ok := strings.Cut(row["ledger_text"], " Parts: "); ok {
			if owed != "" {
				fmt.Fprintf(&b, "; owed, not ended, for one part: %s; its parts, each with its end: %s\n", owed, strings.TrimSpace(parts))
			} else {
				fmt.Fprintf(&b, "; end %s for one part; its parts, each with its end: %s\n", row["end"], strings.TrimSpace(parts))
			}
			continue
		}
		if row["end"] == CarriedSeparate {
			if merged := mergedSeparateRE.FindString(row["ledger_text"]); merged != "" {
				fmt.Fprintf(&b, "; carried by this issue's separate pull request %s, linked on INFRA-8446, %s", row["evidence"], merged)
			} else {
				fmt.Fprintf(&b, "; %s, not ended: %s, linked on INFRA-8446; `c-fix-at-cause` gates it at its own final head, and the row ends by R2's first end at its merge", row["end"], row["evidence"])
			}
		} else {
			if owed != "" {
				fmt.Fprintf(&b, "; owed, not ended: %s", owed)
			} else {
				fmt.Fprintf(&b, "; end %s", row["end"])
			}
			if row["evidence"] != "" {
				fmt.Fprintf(&b, "; evidence %s", row["evidence"])
			}
			prs, commits := Fields(row["fix_prs"]), Fields(row["fix_commits"])
			for i := range prs {
				fmt.Fprintf(&b, "; fixed on `main` by %s (merge commit `%s`)", prs[i], short(commits[i]))
			}
		}
		if row["owed"] == "true" {
			fmt.Fprintf(&b, "; evidence owed (%s)", waitText[row["wait"]])
		}
		if clause := citedRecordRE.FindString(row["ledger_text"]); clause != "" {
			fmt.Fprintf(&b, "; %s", clause)
		}
		if clause := acceptedEndRE.FindString(row["ledger_text"]); clause != "" {
			fmt.Fprintf(&b, "; %s", clause)
		}
		if clause := mainDeletedRE.FindString(row["ledger_text"]); clause != "" {
			fmt.Fprintf(&b, "; %s", clause)
		}
		if row["control"] != "" {
			fmt.Fprintf(&b, "; control `%s`", row["control"])
		}
		if row["base_commit"] != "" {
			fmt.Fprintf(&b, "; base %s `%s`", row["base_role"], row["base_commit"])
		}
		if clause := revertedBaseRE.FindString(row["ledger_text"]); clause != "" {
			fmt.Fprintf(&b, "; %s", clause)
		}
		if clause := controlTreesRE.FindString(row["ledger_text"]); clause != "" {
			fmt.Fprintf(&b, "; %s", clause)
		}
		if clause := subjectClauseRE.FindString(row["ledger_text"]); clause != "" {
			fmt.Fprintf(&b, "; %s", strings.TrimSpace(clause))
		}
		if row["removed_assertions"] != "" {
			fmt.Fprintf(&b, "; removed assertions: %s", row["removed_assertions"])
		}
		endSentence(&b)
	}
	for _, row := range rows.Rows {
		if row["owed"] == "true" && row["wait"] == "evidence-after-merge" {
			fmt.Fprintf(&b, "\n`c-rows-done` reads neither the evidence comment a row owes after the merge nor that row's State cell at this head (spec v46, R2; INFRA-8086's ruling, %s).\n", RuledEvidenceAfterMerge)
			break
		}
	}
	b.WriteString("\n### Hunk groups\n\n")
	keys, grouped := groupKeys(carried)
	for _, key := range keys {
		group := grouped[key]
		if heldExactly(group) {
			continue
		}
		var ends, symbols, commits, reasons, tests, controls, plants, links, modes []string
		var runs []string
		for _, row := range group {
			end := row["end"]
			if end == "" {
				end = "none"
			}
			ends = append(ends, end)
			if end == "1" {
				symbols = append(symbols, shortPath(row["symbol"]))
				modes = append(modes, row["mode"])
			}
			if row["main_symbol"] != "" {
				symbols = append(symbols, shortPath(row["main_symbol"]))
			}
			commits = append(commits, Fields(row["adapt_commit"])...)
			if row["main_commit"] != "" {
				commits = append(commits, row["main_commit"])
			}
			if row["reason"] != "" {
				reasons = append(reasons, strings.Split(row["reason"], "; ")...)
			}
			tests = append(tests, row["test"])
			controls = append(controls, Fields(row["control"])...)
			plants = append(plants, Fields(row["plant"])...)
			links = append(links, Fields(row["link"])...)
			if row["run"] != "" {
				runs = append(runs, "`"+row["run"]+"`")
			}
		}
		fmt.Fprintf(&b, "- #%s, %d items (%s): end %s", key, len(group), hunkSpans(group), counted(ends))
		if len(modes) > 0 {
			fmt.Fprintf(&b, "; first end %s", counted(modes))
		}
		if s := unique(symbols); len(s) == 1 {
			fmt.Fprintf(&b, "; symbols %s", codeList(s))
		} else if len(s) > 1 {
			fmt.Fprintf(&b, "; %d head symbols, each item's in the evidence linked below", len(s))
		}
		if len(unique(commits)) > 0 {
			fmt.Fprintf(&b, "; commits %s", codeList(commits))
		}
		if r := unique(reasons); len(r) > 0 {
			fmt.Fprintf(&b, "; %s", strings.Join(r, "; "))
		}
		if clause := rangeClause(group, hunks, extra.CleanupCommit); clause != "" {
			fmt.Fprintf(&b, "; %s", clause)
			links = slices.DeleteFunc(links, func(l string) bool { return l == refusedCommentsEnd })
		}
		if len(unique(tests)) > 0 {
			fmt.Fprintf(&b, "; tests %s", codeList(tests))
		}
		if len(unique(controls)) > 0 {
			fmt.Fprintf(&b, "; controls %s", codeList(controls))
		}
		if len(unique(plants)) > 0 {
			fmt.Fprintf(&b, "; plants %s", codeList(plants))
		}
		if len(unique(links)) > 0 {
			fmt.Fprintf(&b, "; %s", strings.Join(unique(links), ", "))
		}
		if len(runs) > 0 {
			fmt.Fprintf(&b, "; runs %s", counted(runs))
		}
		endSentence(&b)
	}
	if len(specTests) > 0 {
		b.WriteString("\n### Tests the spec names\n\n")
		b.WriteString(specTestSection(specTests, carried, manifest))
	}
	b.WriteString("\n### Review findings\n\n")
	for _, row := range findings.Rows {
		fmt.Fprintf(&b, "- `%s`", row["id"])
		if row["fix_commit"] != "" && !strings.Contains(row["reason"], row["fix_commit"]) {
			fmt.Fprintf(&b, "; fixing commit `%s`", row["fix_commit"])
		}
		if row["reason"] != "" {
			fmt.Fprintf(&b, "; %s", row["reason"])
		}
		if row["repeats"] != "" {
			fmt.Fprintf(&b, "; repeats `%s`", row["repeats"])
		}
		if row["link"] != "" && !strings.Contains(row["reason"], row["link"]) {
			fmt.Fprintf(&b, "; %s", row["link"])
		}
		endSentence(&b)
	}
	b.WriteString("\n### Controls\n\n")
	if extra.ControlsText != "" {
		b.WriteString(strings.TrimRight(extra.ControlsText, "\n") + "\n")
	} else {
		writeManifestControls(&b, manifest)
	}
	b.WriteString("\n### State cells\n\nINFRA-7852 writes these cells under flake-rules-md section 7.\n\n")
	for _, row := range rows.Rows {
		if row["end"] == "1" && row["cell_text"] != "" {
			fmt.Fprintf(&b, "- %s, `%s`: %s\n", row["state_document"], row["state_key"], row["cell_text"])
		}
	}
	fmt.Fprintf(&b, "\nEach item's symbol, end and run: %s\n", evidenceLink)
	ledger := nameRepeatedLinks(b.String())
	if utf8.RuneCountInString(ledger) > 65536 {
		return ledger, fmt.Errorf("generated ledger has %d characters, exceeds 65536", utf8.RuneCountInString(ledger))
	}
	return ledger, nil
}

// writeManifestControls lists each control of manifest with its arms, naming the tree most arms run
// on once.
func writeManifestControls(b *strings.Builder, manifest Table) {
	arms := map[string][]Record{}
	var ids []string
	for _, row := range manifest.Rows {
		if _, ok := arms[row["id"]]; !ok {
			ids = append(ids, row["id"])
		}
		arms[row["id"]] = append(arms[row["id"]], row)
	}
	common := commonTree(manifest)
	if common != "" {
		fmt.Fprintf(b, "An arm's tree is `%s` and its package `%s` unless its line names another.\n\n", short(common), listenerPackage)
	}
	for _, id := range ids {
		first := arms[id][0]
		if first["package"] == listenerPackage {
			fmt.Fprintf(b, "- `%s` (`%s`):", id, first["test"])
		} else {
			fmt.Fprintf(b, "- `%s` (`%s`, `%s`):", id, first["test"], first["package"])
		}
		for i, arm := range arms[id] {
			sep := " "
			if i > 0 {
				sep = "; "
			}
			if arm["tree"] == common {
				fmt.Fprintf(b, "%s%s exit %s", sep, arm["arm"], arm["want"])
			} else {
				fmt.Fprintf(b, "%s%s `%s` exit %s", sep, arm["arm"], short(arm["tree"]), arm["want"])
			}
		}
		fmt.Fprintf(b, "; text `%s`.\n", first["text"])
	}
}

// endSentence ends the line being written with one period, so a last clause that already ends
// with one, such as a quoted reason, does not get a second.
func endSentence(b *strings.Builder) {
	if !strings.HasSuffix(b.String(), ".") {
		b.WriteString(".")
	}
	b.WriteString("\n")
}

// commentLinkRE is a link to a Dispatch comment; its group is the comment id's first 8 hex digits.
var commentLinkRE = regexp.MustCompile(`dispatch://[A-Z]+-[0-9]+/comment/([0-9a-f]{8})-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// nameRepeatedLinks keeps each comment link whole once in the sections between the rows and the
// State cells and names it by its id's first 8 digits after that (Ruling8530 by Ruling8530Name), so
// a ruling many groups and findings cite does not fill the body's limit. The rows and the State
// cells keep their links whole, since the check reads a row's evidence link and each cell word for
// word; a link the rows hold is named in every section after them.
func nameRepeatedLinks(ledger string) string {
	at := strings.Index(ledger, "\n### Hunk groups")
	if at < 0 {
		return ledger
	}
	end := strings.Index(ledger, "\n### State cells")
	if end < at {
		end = len(ledger)
	}
	rows, named, cells := ledger[:at], ledger[at:end], ledger[end:]
	given := map[string]bool{}
	for _, link := range commentLinkRE.FindAllString(rows, -1) {
		given[link] = true
	}
	return rows + commentLinkRE.ReplaceAllStringFunc(named, func(link string) string {
		switch {
		case !given[link]:
			given[link] = true
			return link
		case link == Ruling8530:
			return Ruling8530Name
		default:
			return "comment " + commentLinkRE.FindStringSubmatch(link)[1]
		}
	}) + cells
}

// listenerPackage is the package most control arms test, which the controls section names once.
const listenerPackage = "cmd/listener"

// commonTree is the tree most arms of manifest run on, which the controls section names once.
func commonTree(manifest Table) string {
	counts := map[string]int{}
	best := ""
	for _, row := range manifest.Rows {
		counts[row["tree"]]++
		if t := row["tree"]; counts[t] > counts[best] || (counts[t] == counts[best] && t < best) {
			best = t
		}
	}
	return best
}

// GenerateEvidence lists each item of each hunk group with its symbol, end and run, and each run
// with what shows it.
func GenerateEvidence(carried Table, runs []Run) string {
	var b strings.Builder
	b.WriteString("# Carried items\n")
	keys, grouped := groupKeys(carried)
	for _, key := range keys {
		fmt.Fprintf(&b, "\n## #%s\n\n", key)
		for _, row := range grouped[key] {
			end := row["end"]
			if end == "" {
				end = "none"
			}
			fmt.Fprintf(&b, "- `%s`: end %s", row["id"], end)
			if end == "1" {
				fmt.Fprintf(&b, ", `%s`, %s", shortPath(row["symbol"]), row["mode"])
			}
			if row["run"] != "" {
				fmt.Fprintf(&b, ", run `%s`", row["run"])
			}
			b.WriteString("\n")
		}
	}
	if len(runs) > 0 {
		b.WriteString("\n# Runs\n\n")
		for _, r := range runs {
			fmt.Fprintf(&b, "- `%s` (%s, %s): ", r.ID, strings.Join(r.Groups, ", "), runItems(r))
			if r.Record != "" {
				fmt.Fprintf(&b, "recorded, %s\n", r.Record)
				continue
			}
			fmt.Fprintf(&b, "`%s` in `%s` at `%s`, want %s", r.Test, r.Package, r.Commit, r.Expected)
			if r.Result != "" {
				fmt.Fprintf(&b, "; result %s", r.Result)
			} else {
				b.WriteString("; no result yet")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func runItems(r Run) string {
	if len(r.Declarations) == 0 {
		return "every argument end"
	}
	return "the argument ends of " + codeList(r.Declarations)
}

// SpliceLedger puts ledger in place of the body's Ledger section, and keeps after it each
// subsection of the old section that the generated ledger does not write, such as the labels the
// CI clause reads. A subsection is written when its heading and a generated one are the same or one
// extends the other, so a heading the ledger has since lengthened is not kept twice.
func SpliceLedger(body, ledger string) (string, error) {
	at := strings.Index(body, "## Ledger")
	if at < 0 {
		return "", fmt.Errorf("body lacks ## Ledger")
	}
	end := len(body)
	if rel := strings.Index(body[at+len("## Ledger"):], "\n## "); rel >= 0 {
		end = at + len("## Ledger") + rel
	}
	var written []string
	for _, line := range strings.Split(ledger, "\n") {
		if strings.HasPrefix(line, "### ") {
			written = append(written, line)
		}
	}
	var kept []string
	for _, sub := range strings.Split(body[at:end], "\n### ")[1:] {
		heading := "### " + strings.SplitN(sub, "\n", 2)[0]
		generated := false
		for _, w := range written {
			generated = generated || strings.HasPrefix(heading, w) || strings.HasPrefix(w, heading)
		}
		if !generated {
			kept = append(kept, "\n### "+strings.TrimRight(sub, "\n")+"\n")
		}
	}
	out := body[:at] + ledger + strings.Join(kept, "") + body[end:]
	if n := utf8.RuneCountInString(out); n > 65536 {
		return out, fmt.Errorf("body has %d characters, exceeds 65536", n)
	}
	return out, nil
}

// heldExactly reports whether the head holds every item of a hunk group exactly, so the ledger,
// which names only the groups the head does not hold exactly, writes no line for it.
func heldExactly(group []Record) bool {
	for _, row := range group {
		if row["end"] != "1" || row["mode"] != "exact" {
			return false
		}
	}
	return true
}
