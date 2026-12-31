//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The rename-readers case group reads what a merger pane loads of the window's check, which is
// Legion merge order (spec R40): where the base requires the check, the merger reads the newest
// Legion merge order run and waits while the read fails or the check has not passed. The check is
// first decidable at the final head: main's role texts read merge-window, so the case fails there.
const statesRenameReadersGroup = "rename-readers"

var statesRenameReadersRows = []string{"window-read", "every-reader"}

// statesRenameReadersIssues files one issue, which no row drives, so the rig starts as it does for
// the other case groups.
var statesRenameReadersIssues = []statesIssueSpec{
	{row: "window-read", title: "The merger's texts read the window's check as Legion merge order"},
}

func init() {
	registerStatesCase(statesCase{
		Name: statesRenameReadersGroup, Order: 30, Bound: 5 * time.Minute, Repo: liveRepo,
		Issues: statesRenameReadersIssues, Run: (*statesProof).renameReaders,
	})
}

const (
	statesOrderName  = "`Legion merge order`"
	statesWindowName = "`merge-window`"
)

// statesMergerWindowRead is the window read of roles/merger.md, each clause in the order the one line
// that holds the read gives it. The fourth clause is the rule for a head with no passing run: a head
// with no run of either name has not passed, so its merger waits. Between the clauses the line may
// read a fallback to merge-window, which v-rename-fallback-gate judges and this case does not.
var statesMergerWindowRead = []string{
	"If the base requires " + statesOrderName + ",",
	"read the newest",
	"from the required App, or any App if the rule names none.",
	"Wait to merge if the read fails or the check has not passed.",
	"An advisory check adds no gate.",
}

// statesMergeChecksLine is the start of pod.md's line that names the merge checks, and
// statesMergeChecks the names it holds.
const statesMergeChecksLine = "- **Merge checks.**"

var statesMergeChecks = []string{statesOrderName, "`merge-bot`", "`Dispatch verification`"}

const (
	statesConceptsPath   = "docs/site/src/content/docs/legion/concepts.md"
	statesCheckNamesPath = "packages/envoy/checknames/checknames.go"
	statesRequiredSet    = "packages/envoy/cmd/merge-bot-check/required_set.go"
)

func (r *statesProof) renameReaders() {
	started := time.Now()
	fmt.Printf("== %s\n", statesRenameReadersGroup)
	failed := len(r.failed)
	rows := map[string]func(){"window-read": r.windowRead, "every-reader": r.everyReader}
	for _, name := range statesRenameReadersRows {
		r.row(name, rows[name])
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesRenameReadersGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesRenameReadersGroup, int(time.Since(started).Seconds()))
}

func (r *statesProof) statesRolesDir() string {
	return filepath.Join(r.cfg.StateDir, "prompts", "roles")
}

const statesMergerComposed = "composed/merger+pod+common.md"

// statesMergerTexts are the files the rig's daemon wrote at its boot that a merger pane is launched
// with: the composed role prompt of a merger's claim, and the role parts that a merge step of a task
// plan names one by one.
func (r *statesProof) statesMergerTexts(assertion string) map[string]string {
	r.t.Helper()
	dir := r.statesRolesDir()
	texts := map[string]string{}
	for _, name := range []string{statesMergerComposed, "merger.md", "pod.md"} {
		body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			listed, _ := filepath.Glob(filepath.Join(dir, "composed", "*"))
			r.fail(assertion, "the daemon wrote no merger text %s at its boot (%v); its composed texts are %s", name, err, strings.Join(listed, ", "))
		}
		texts[name] = string(body)
	}
	r.note("read the merger texts the daemon wrote at its boot under %s: %s (%d bytes), merger.md (%d bytes), pod.md (%d bytes)",
		dir, statesMergerComposed, len(texts[statesMergerComposed]), len(texts["merger.md"]), len(texts["pod.md"]))
	return texts
}

// statesLineWith answers the one line of text that holds start, or why there is not exactly one.
func statesLineWith(text, start string) (string, error) {
	var found []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, start) {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%d lines hold %q, want exactly one: %q", len(found), start, found)
	}
	return found[0], nil
}

// statesInOrder answers the first clause that text does not hold after the clauses before it.
func statesInOrder(text string, clauses []string) (string, bool) {
	rest := text
	for _, clause := range clauses {
		at := strings.Index(rest, clause)
		if at < 0 {
			return clause, false
		}
		rest = rest[at+len(clause):]
	}
	return "", true
}

// statesOldNameFirst reports whether text names merge-window before it names Legion merge order, or
// names merge-window and not Legion merge order.
func statesOldNameFirst(text, window, order string) bool {
	old := strings.Index(text, window)
	if old < 0 {
		return false
	}
	renamed := strings.Index(text, order)
	return renamed < 0 || old < renamed
}

func (r *statesProof) windowRead() {
	texts := r.statesMergerTexts("merger-texts")
	for _, name := range []string{statesMergerComposed, "merger.md"} {
		line, err := statesLineWith(texts[name], statesMergerWindowRead[0])
		if err != nil {
			r.fail("window-read-line", "the merger text %s has no one window read of %s: %v", name, statesOrderName, err)
		}
		if missing, ok := statesInOrder(line, statesMergerWindowRead); !ok {
			r.fail("window-read-rule", "the window read of the merger text %s lacks %q after the clauses before it, so it does not read %s or does not wait on a head whose check has not passed or has no run of either name: %q",
				name, missing, statesOrderName, strings.TrimSpace(line))
		}
		if statesOldNameFirst(line, statesWindowName, statesOrderName) {
			r.fail("window-read-name", "the window read of the merger text %s names %s before %s: %q", name, statesWindowName, statesOrderName, strings.TrimSpace(line))
		}
		r.note("%s reads the window's check as %s and waits while the read fails or the check has not passed: %q", name, statesOrderName, strings.TrimSpace(line))
	}
}

func (r *statesProof) everyReader() {
	texts := r.statesMergerTexts("merger-texts")
	for _, name := range []string{statesMergerComposed, "pod.md"} {
		line, err := statesLineWith(texts[name], statesMergeChecksLine)
		if err != nil {
			r.fail("merge-checks-line", "the merger text %s has no one merge-checks line: %v", name, err)
		}
		for _, check := range statesMergeChecks {
			if !strings.Contains(line, check) {
				r.fail("merge-checks-names", "the merge-checks line of %s does not name %s: %q", name, check, strings.TrimSpace(line))
			}
		}
		if statesOldNameFirst(line, statesWindowName, statesOrderName) {
			r.fail("merge-checks-names", "the merge-checks line of %s names %s before %s: %q", name, statesWindowName, statesOrderName, strings.TrimSpace(line))
		}
		r.note("%s names the merge checks %s: %q", name, strings.Join(statesMergeChecks, ", "), strings.TrimSpace(line))
	}

	dir := r.statesRolesDir()
	parts, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	composed, _ := filepath.Glob(filepath.Join(dir, "composed", "*.md"))
	written := append(parts, composed...)
	if !slices.Contains(written, filepath.Join(dir, "architect.md")) {
		r.fail("role-texts", "UNKNOWN: the daemon wrote no architect.md under %s, so the row cannot read every role text; it wrote %d texts", dir, len(written))
	}
	for _, path := range written {
		body, err := os.ReadFile(path)
		if err != nil {
			r.fail("role-texts", "read the role text %s the daemon wrote: %v", path, err)
		}
		for number, line := range strings.Split(string(body), "\n") {
			if statesOldNameFirst(line, statesWindowName, statesOrderName) {
				r.fail("role-texts-name", "line %d of the role text %s names %s without %s before it: %q",
					number+1, strings.TrimPrefix(path, dir+"/"), statesWindowName, statesOrderName, strings.TrimSpace(line))
			}
		}
	}
	r.note("read %d role texts the daemon wrote under %s, architect.md among them: no line names %s without %s before it",
		len(written), dir, statesWindowName, statesOrderName)

	root := proofCheckoutRoot(r.t)
	body, err := os.ReadFile(filepath.Join(root, statesConceptsPath))
	if err != nil {
		r.fail("concepts-read", "read %s at the build: %v", statesConceptsPath, err)
	}
	concepts := strings.Join(strings.Fields(string(body)), " ")
	if !strings.Contains(concepts, statesOrderName) {
		r.fail("concepts-name", "%s at the build does not name %s", statesConceptsPath, statesOrderName)
	}
	for _, sentence := range strings.SplitAfter(concepts, ". ") {
		if statesOldNameFirst(sentence, statesWindowName, statesOrderName) {
			r.fail("concepts-name", "%s at the build names %s in a sentence that does not name %s before it: %q",
				statesConceptsPath, statesWindowName, statesOrderName, strings.TrimSpace(sentence))
		}
	}
	r.note("%s at the build names %s as the window's check and names %s in no sentence without it", statesConceptsPath, statesOrderName, statesWindowName)

	names, err := os.ReadFile(filepath.Join(root, statesCheckNamesPath))
	if err != nil {
		r.fail("cutover-gate", "read %s at the build: %v", statesCheckNamesPath, err)
	}
	if !strings.Contains(strings.Join(strings.Fields(string(names)), " "), `DispatchVerificationCheck = "Dispatch verification"`) {
		r.fail("cutover-gate", "%s at the build does not name DispatchVerificationCheck \"Dispatch verification\"", statesCheckNamesPath)
	}
	gate, err := os.ReadFile(filepath.Join(root, statesRequiredSet))
	if err != nil {
		r.fail("cutover-gate", "read %s at the build: %v", statesRequiredSet, err)
	}
	if !strings.Contains(string(gate), "checknames.DispatchVerificationCheck") {
		r.fail("cutover-gate", "the cutover gate %s at the build does not name checknames.DispatchVerificationCheck", statesRequiredSet)
	}
	r.note("the cutover gate %s names checknames.DispatchVerificationCheck, which %s names \"Dispatch verification\"", statesRequiredSet, statesCheckNamesPath)
}
