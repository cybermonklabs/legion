package clitest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Manifest is the set of leaves one branch of a program builds: the program's independent
// inventory, read apart from the candidate's command tree, less the leaves the branch leaves out.
// Leaves and Frame hold command paths, the words of each joined by one space.
type Manifest struct {
	Program string
	Branch  string
	Leaves  []string
	Frame   []string
}

// The kinds of scenario that each leaf of a manifest needs in its scenario files, beside the
// scenarios that Leaves runs itself (help with no request, unknown flags, typos and completion).
const (
	KindOutput       = "output"        // the leaf's declared output kind, with the requests its output needs
	KindJSON         = "json"          // --json, with the requests its output needs
	KindFields       = "fields"        // --fields
	KindRefusedField = "refused-field" // a --fields name the output lacks: exit 2 before any request
	KindWhole        = "whole"         // a body or a stream kept whole, byte for byte
	KindStderr       = "stderr"        // a failure: nothing on stdout, the error on stderr
	KindOldForms     = "old-forms"     // an old form of the leaf, refused as its row says
)

// LeafKinds are the kinds each leaf needs; KindOldForms is needed by the leaves that rows of the
// program's migration table name.
var LeafKinds = []string{KindOutput, KindJSON, KindFields, KindRefusedField, KindWhole, KindStderr}

type inventoryFile struct {
	Program string `json:"program"`
	Leaves  []struct {
		Path    string   `json:"path"`
		Sources []string `json:"sources"`
	} `json:"leaves"`
	Frame []struct {
		Path    string   `json:"path"`
		Sources []string `json:"sources"`
	} `json:"frame"`
}

type branchFile struct {
	Branch    string   `json:"branch"`
	LeavesOut []string `json:"leaves_out"`
}

// ReadManifest reads a program's inventory ({"program", "leaves": [{"path", "sources"}], "frame":
// [...]}) and a branch's file ({"branch", "leaves_out"}), and gives the branch's manifest. An
// inventory with no leaf or no frame path, a path with no source or listed twice, and a left-out
// leaf the inventory does not hold are errors; the first two say UNKNOWN, since a check over them
// would enumerate nothing.
func ReadManifest(inventory, branch string) (Manifest, error) {
	var inv inventoryFile
	var br branchFile
	for path, into := range map[string]any{inventory: &inv, branch: &br} {
		data, err := os.ReadFile(path)
		if err != nil {
			return Manifest{}, err
		}
		if err := json.Unmarshal(data, into); err != nil {
			return Manifest{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	if inv.Program == "" || len(inv.Leaves) == 0 || len(inv.Frame) == 0 {
		return Manifest{}, fmt.Errorf("the inventory %s names program %q with %d leaves and %d frame paths: UNKNOWN", inventory, inv.Program, len(inv.Leaves), len(inv.Frame))
	}
	m := Manifest{Program: inv.Program, Branch: br.Branch}
	seen := map[string]bool{}
	out := map[string]bool{}
	for _, leaf := range br.LeavesOut {
		out[leaf] = true
	}
	for _, entry := range inv.Leaves {
		if len(entry.Sources) == 0 || seen[entry.Path] || len(strings.Fields(entry.Path)) == 0 {
			return Manifest{}, fmt.Errorf("inventory leaf %q has no source, no words, or is listed twice", entry.Path)
		}
		seen[entry.Path] = true
		if !out[entry.Path] {
			m.Leaves = append(m.Leaves, entry.Path)
		}
	}
	for _, entry := range inv.Frame {
		if len(entry.Sources) == 0 || seen[entry.Path] {
			return Manifest{}, fmt.Errorf("inventory frame path %q has no source or is listed twice", entry.Path)
		}
		seen[entry.Path] = true
		m.Frame = append(m.Frame, entry.Path)
	}
	for leaf := range out {
		if !seen[leaf] {
			return Manifest{}, fmt.Errorf("branch %s leaves out %q, which the inventory does not hold", br.Branch, leaf)
		}
	}
	if len(m.Leaves) == 0 {
		return Manifest{}, fmt.Errorf("branch %s leaves out every leaf of the inventory: UNKNOWN", br.Branch)
	}
	return m, nil
}

// Commands are the manifest's leaves and frame paths with each group above them, as Case.Commands
// lists them.
func (m Manifest) Commands() [][]string {
	set := map[string]bool{}
	for _, path := range slices.Concat(m.Leaves, m.Frame) {
		words := strings.Fields(path)
		for end := 1; end <= len(words); end++ {
			set[strings.Join(words[:end], " ")] = true
		}
	}
	var commands [][]string
	for _, path := range slices.Sorted(func(yield func(string) bool) {
		for path := range set {
			if !yield(path) {
				return
			}
		}
	}) {
		commands = append(commands, strings.Fields(path))
	}
	return commands
}

// LeafScenarios says where a program's scenarios are: Dirs are the scenario directories that the
// program's script drivers run (a tag in any other file counts for nothing), and OldForms are the
// leaves that rows of the program's migration table name, read apart from the command tree.
type LeafScenarios struct {
	Dirs     []string
	OldForms []string
}

// Leaves checks each leaf of m on bin (c-scenarios of INFRA-3469):
//
//   - inventory: bin help --json lists each leaf and frame path of m; each one it lacks fails,
//     named. No row retires a leaf of the inventory, so a missing leaf is never excused.
//   - help: -h, --help and help PATH of each leaf exit 0 and make no request and no connection
//     to c.Server.
//   - scenarios: each leaf has a scenario of each kind of LeafKinds, and of KindOldForms when
//     s.OldForms names it, in the files of s.Dirs. A scenario is a block of a txtar's script that
//     starts with the line "# leaf: PATH KIND[,KIND...]" and ends at the next blank line; its first command
//     line runs PATH (apart from KindOldForms), and the block holds what its kind asserts (see
//     checkBlock). A missing scenario fails and names the leaf and the kind.
//
// A manifest with no leaf, and scenario files with no tag, print UNKNOWN and fail.
func Leaves(t *testing.T, bin string, c Case, m Manifest, s LeafScenarios) {
	t.Helper()
	if len(m.Leaves) == 0 {
		t.Fatalf("clitest: the manifest of %s holds no leaf: UNKNOWN", m.Program)
	}
	if err := c.validate(); err != nil {
		t.Fatalf("clitest: %v", err)
	}
	h := newHarness(t, bin, c)
	t.Run("inventory", func(t *testing.T) { h.inventory(t, m) })
	t.Run("help", func(t *testing.T) { h.localHelp(t, m) })
	t.Run("scenarios", func(t *testing.T) { checkScenarios(t, m, s) })
}

func (h *harness) inventory(t *testing.T, m Manifest) {
	r := h.run("help", "--json")
	if !r.wantExit(t, 0) {
		return
	}
	for _, problem := range inventoryProblems([]byte(r.stdout), m) {
		t.Errorf("%s: %s", r.argv, problem)
	}
}

// inventoryProblems names each leaf and frame path of m that a help --json document lacks; a
// document with no command row is UNKNOWN.
func inventoryProblems(helpJSON []byte, m Manifest) []string {
	var doc struct {
		Commands []struct {
			Path []string `json:"path"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(helpJSON, &doc); err != nil || len(doc.Commands) == 0 {
		return []string{fmt.Sprintf("no catalogue commands (%v): UNKNOWN", err)}
	}
	listed := map[string]bool{}
	for _, row := range doc.Commands {
		listed[strings.Join(row.Path, " ")] = true
	}
	var problems []string
	for _, path := range slices.Concat(m.Leaves, m.Frame) {
		if !listed[path] {
			problems = append(problems, fmt.Sprintf("the head lacks %q, a path of the inventory that branch %s builds, and no row retires it", path, m.Branch))
		}
	}
	return problems
}

func (h *harness) localHelp(t *testing.T, m Manifest) {
	for _, leaf := range m.Leaves {
		command := strings.Fields(leaf)
		for _, args := range [][]string{with(command, "-h"), with(command, "--help"), slices.Concat([]string{"help"}, command)} {
			r := h.run(args...)
			r.wantExit(t, 0)
			switch {
			case len(r.requests) > 0:
				t.Errorf("%s: the help of %q made %d request(s), want none: %s", r.argv, leaf, len(r.requests), strings.Join(r.requests, ", "))
			case r.connections > 0:
				t.Errorf("%s: the help of %q opened %d connection(s), want none", r.argv, leaf, r.connections)
			}
		}
	}
}

var (
	leafTag  = regexp.MustCompile(`^#\s*leaf:\s*(.+?)\s+(\S+)\s*$`)
	runLine  = regexp.MustCompile(`^(?:!\s*)?(?:envoy-exit\s+(\d+)|exits\s+(\d+)\s+\$CLI_BINARY|exec\s+\$CLI_BINARY|envoy-timed\s+\S+\s+\S+\s+(\d+))\s+(.*)$`)
	knownKey = func() map[string]bool {
		keys := map[string]bool{KindOldForms: true}
		for _, kind := range LeafKinds {
			keys[kind] = true
		}
		return keys
	}()
)

type scenarioBlock struct {
	where string
	leaf  string
	kind  string
	lines []string
}

func checkScenarios(t *testing.T, m Manifest, s LeafScenarios) {
	for _, problem := range scenarioProblems(m, s) {
		t.Error(problem)
	}
}

// scenarioProblems names each leaf and kind of m with no scenario in the files of s.Dirs, and each
// tagged block that does not hold what its kind asserts. Directories with no txtar file, or files
// with no tag, are UNKNOWN.
func scenarioProblems(m Manifest, s LeafScenarios) []string {
	var problems []string
	var blocks []scenarioBlock
	for _, dir := range s.Dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.txtar"))
		if err != nil || len(files) == 0 {
			problems = append(problems, fmt.Sprintf("the scenario directory %s holds no txtar file (%v): UNKNOWN", dir, err))
		}
		for _, file := range files {
			found, err := readBlocks(file)
			if err != nil {
				problems = append(problems, err.Error())
			}
			blocks = append(blocks, found...)
		}
	}
	if len(blocks) == 0 {
		return append(problems, fmt.Sprintf("the scenario files of %v hold no \"# leaf: PATH KIND\" line: UNKNOWN", s.Dirs))
	}
	leaves := map[string]bool{}
	for _, leaf := range m.Leaves {
		leaves[leaf] = true
	}
	have := map[string]bool{}
	for _, b := range blocks {
		switch {
		case !knownKey[b.kind]:
			problems = append(problems, fmt.Sprintf("%s: %q is no kind of scenario; the kinds are %q and %q", b.where, b.kind, LeafKinds, KindOldForms))
		case !leaves[b.leaf]:
			problems = append(problems, fmt.Sprintf("%s: %q is no leaf of the manifest of branch %s", b.where, b.leaf, m.Branch))
		default:
			if err := checkBlock(b); err != nil {
				problems = append(problems, fmt.Sprintf("%s: the %s scenario of %q %v", b.where, b.kind, b.leaf, err))
				continue
			}
			have[b.leaf+"\x00"+b.kind] = true
		}
	}
	old := map[string]bool{}
	for _, leaf := range s.OldForms {
		old[leaf] = true
	}
	for _, leaf := range m.Leaves {
		kinds := LeafKinds
		if old[leaf] {
			kinds = append(slices.Clone(LeafKinds), KindOldForms)
		}
		for _, kind := range kinds {
			if !have[leaf+"\x00"+kind] {
				problems = append(problems, fmt.Sprintf("leaf %q has no %s scenario: no block \"# leaf: %s %s\" in the files of %v", leaf, kind, leaf, kind, s.Dirs))
			}
		}
	}
	return problems
}

// readBlocks reads the tagged blocks of the script part of a txtar file; a tag line that names
// several kinds, joined by commas, gives one block of the same lines for each kind.
func readBlocks(file string) ([]scenarioBlock, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var blocks []scenarioBlock
	var where, leaf string
	var kinds, lines []string
	closeBlock := func() {
		for _, kind := range kinds {
			blocks = append(blocks, scenarioBlock{where: where, leaf: leaf, kind: kind, lines: lines})
		}
		kinds, lines = nil, nil
	}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "-- ") && strings.HasSuffix(line, " --") {
			break
		}
		if match := leafTag.FindStringSubmatch(line); match != nil {
			closeBlock()
			where, leaf, kinds = file+":"+strconv.Itoa(i+1), strings.Join(strings.Fields(match[1]), " "), strings.Split(match[2], ",")
			continue
		}
		switch {
		case kinds == nil:
		case strings.TrimSpace(line) == "":
			closeBlock()
		default:
			lines = append(lines, line)
		}
	}
	closeBlock()
	return blocks, nil
}

// checkBlock says what a block of its kind lacks: its first command line must run its leaf
// (any command for KindOldForms), with --json for KindJSON, with --fields for KindFields and
// KindRefusedField; KindRefusedField exits 2 and the block holds fake-idle (no request);
// KindStderr exits other than 0 and the block holds "! stdout ."; KindOutput and KindJSON hold
// fake-fed (each request fed the output) or fake-idle (none made); KindWhole holds cmp, cmpenv,
// fake-field or fake-expect (bytes compared whole); KindOldForms exits 2, holds "! stdout ." and a stderr line that
// names "envoy PATH" (the refusal names the new form).
func checkBlock(b scenarioBlock) error {
	var args string
	code := "0"
	found := false
	for _, line := range b.lines {
		if match := runLine.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			found, args = true, " "+match[4]+" "
			code = firstNonEmpty(match[1], match[2], match[3], "0")
			break
		}
	}
	if !found {
		return errors.New("runs no command")
	}
	has := func(prefix string) bool {
		return slices.ContainsFunc(b.lines, func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), prefix) })
	}
	if b.kind != KindOldForms && !strings.HasPrefix(args, " "+b.leaf+" ") {
		return fmt.Errorf("runs %q, not the leaf", strings.TrimSpace(args))
	}
	switch b.kind {
	case KindJSON:
		if !strings.Contains(args, " --json ") {
			return errors.New("runs no --json")
		}
	case KindFields, KindRefusedField:
		if !strings.Contains(args, " --fields ") && !strings.Contains(args, " --fields=") {
			return errors.New("runs no --fields")
		}
	}
	switch b.kind {
	case KindRefusedField:
		if code != "2" || !has("fake-idle") {
			return fmt.Errorf("exits %s and holds no fake-idle; want exit 2 and no request", code)
		}
	case KindStderr:
		if code == "0" || !has("! stdout .") {
			return fmt.Errorf("exits %s or holds no \"! stdout .\"; want a failure with nothing on stdout", code)
		}
	case KindOutput, KindJSON:
		if !has("fake-fed") && !has("fake-idle") {
			return errors.New("holds neither fake-fed nor fake-idle, so no recorded request is held to the output")
		}
	case KindWhole:
		if !has("cmp ") && !has("cmpenv ") && !has("fake-field") && !has("fake-expect") {
			return errors.New("compares no bytes whole (cmp, cmpenv, fake-field or fake-expect)")
		}
	case KindOldForms:
		names := slices.ContainsFunc(b.lines, func(line string) bool {
			line = strings.TrimSpace(line)
			return strings.HasPrefix(line, "stderr ") && strings.Contains(line, "envoy "+b.leaf)
		})
		if code != "2" || !has("! stdout .") || !names {
			return fmt.Errorf("exits %s, or writes stdout, or names no %q on stderr; want exit 2 that names the new form", code, "envoy "+b.leaf)
		}
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
