//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const statesRenameReadersGroup = "rename-readers"

var statesRenameReadersIssues = []statesIssueSpec{
	{row: "window-read", title: "The merger's texts read the window's check as Legion merge order"},
}

func init() {
	registerStatesCase(statesCase{
		Name: statesRenameReadersGroup, Order: 30, Bound: 5 * time.Minute, Repo: liveRepo,
		Issues: statesRenameReadersIssues, Run: (*statesProof).renameReaders,
	})
}

const statesOrderName = "`" + statesMergeOrderCheck + "`"

var statesMergerWindowRead = []string{
	"If the base requires the merge window's check, " + statesOrderName + " or `" + statesMergeWindowCheck + "`,",
	"read the latest " + statesOrderName + " run for the head",
	"from the required App, or any App if the rule names none.",
	"Wait to merge if the read fails or the check has not passed.",
	"An advisory check adds no gate.",
}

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
	r.rows(statesRenameReadersGroup, started, statesRow{"window-read", r.windowRead}, statesRow{"every-reader", r.everyReader})
}

func (r *statesProof) statesRolesDir() string {
	return filepath.Join(r.cfg.StateDir, "prompts", "roles")
}

const statesMergerComposed = "composed/merger+pod+common.md"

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

var (
	statesOldName     = regexp.MustCompile(`(?:^|[^\w-])` + regexp.QuoteMeta(statesMergeWindowCheck) + `(?:$|[^\w:-])`)
	statesSentenceEnd = regexp.MustCompile(`[.!?] `)
)

func statesOldNameFirst(text, order string) bool {
	old := statesOldName.FindStringIndex(text)
	if old == nil {
		return false
	}
	renamed := strings.Index(text, order)
	return renamed < 0 || old[0] < renamed
}

func statesSentences(text string) []string {
	var sentences []string
	start := 0
	for _, end := range statesSentenceEnd.FindAllStringIndex(text, -1) {
		sentences = append(sentences, text[start:end[1]])
		start = end[1]
	}
	return append(sentences, text[start:])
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
		if statesOldNameFirst(line, statesOrderName) {
			r.fail("window-read-name", "the window read of the merger text %s names %s before %s: %q", name, statesMergeWindowCheck, statesOrderName, strings.TrimSpace(line))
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
		if statesOldNameFirst(line, statesOrderName) {
			r.fail("merge-checks-names", "the merge-checks line of %s names %s before %s: %q", name, statesMergeWindowCheck, statesOrderName, strings.TrimSpace(line))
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
			if statesOldNameFirst(line, statesOrderName) {
				r.fail("role-texts-name", "line %d of the role text %s names %s without %s before it: %q",
					number+1, strings.TrimPrefix(path, dir+"/"), statesMergeWindowCheck, statesOrderName, strings.TrimSpace(line))
			}
		}
	}
	r.note("read %d role texts the daemon wrote under %s, architect.md among them: no line names %s without %s before it",
		len(written), dir, statesMergeWindowCheck, statesOrderName)

	root := proofCheckoutRoot(r.t)
	body, err := os.ReadFile(filepath.Join(root, statesConceptsPath))
	if err != nil {
		r.fail("concepts-read", "read %s at the build: %v", statesConceptsPath, err)
	}
	concepts := strings.Join(strings.Fields(string(body)), " ")
	if !strings.Contains(concepts, statesOrderName) {
		r.fail("concepts-name", "%s at the build does not name %s", statesConceptsPath, statesOrderName)
	}
	for _, sentence := range statesSentences(concepts) {
		if statesOldNameFirst(sentence, statesOrderName) {
			r.fail("concepts-name", "%s at the build names %s in a sentence that does not name %s before it: %q",
				statesConceptsPath, statesMergeWindowCheck, statesOrderName, strings.TrimSpace(sentence))
		}
	}
	r.note("%s at the build names %s as the window's check and names %s in no sentence without it", statesConceptsPath, statesOrderName, statesMergeWindowCheck)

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
