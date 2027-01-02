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
	KindOutput       = "output"
	KindJSON         = "json"
	KindFields       = "fields"
	KindRefusedField = "refused-field"
	KindWhole        = "whole"
	KindStderr       = "stderr"
	KindOldForms     = "old-forms"
)

// LeafKinds are the kinds each leaf needs; KindOldForms is needed by the leaves that rows of the
// program's migration table name.
var LeafKinds = []string{KindOutput, KindJSON, KindFields, KindRefusedField, KindWhole, KindStderr}

// The kinds of scenario that a scenario file may also hold for a leaf, beside the scenarios that
// Leaves runs itself: help with no request, completion through __complete, and an unknown flag
// refused with exit 2. No leaf needs them, and a block that claims one is held to what it says.
const (
	KindHelp        = "help"
	KindCompletion  = "completion"
	KindUnknownFlag = "unknown-flag"
)

var localKinds = []string{KindHelp, KindCompletion, KindUnknownFlag}

const emptyStdout = `! stdout '(?s).'`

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
	var kinds map[string]string
	t.Run("inventory", func(t *testing.T) { kinds = h.inventory(t, m) })
	t.Run("help", func(t *testing.T) { h.localHelp(t, m) })
	t.Run("scenarios", func(t *testing.T) { checkScenarios(t, m, s, kinds) })
}

func (h *harness) inventory(t *testing.T, m Manifest) map[string]string {
	r := h.run("help", "--json")
	if !r.wantExit(t, 0) {
		return nil
	}
	kinds, problems := inspectInventory([]byte(r.stdout), m)
	for _, problem := range problems {
		t.Errorf("%s: %s", r.argv, problem)
	}
	return kinds
}

func inspectInventory(helpJSON []byte, m Manifest) (map[string]string, []string) {
	var doc struct {
		Commands []struct {
			Path []string `json:"path"`
			Kind string   `json:"kind"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(helpJSON, &doc); err != nil || len(doc.Commands) == 0 {
		return nil, []string{fmt.Sprintf("no catalogue commands (%v): UNKNOWN", err)}
	}
	listed := map[string]string{}
	for _, row := range doc.Commands {
		listed[strings.Join(row.Path, " ")] = row.Kind
	}
	var problems []string
	for _, path := range slices.Concat(m.Leaves, m.Frame) {
		if _, ok := listed[path]; !ok {
			problems = append(problems, fmt.Sprintf("the head lacks %q, a path of the inventory that branch %s builds, and no row retires it", path, m.Branch))
		}
	}
	return listed, problems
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
	runLine  = regexp.MustCompile(`^(?:!\s*)?(?:(?:envoy|dispatch)-exit\s+(\d+)|exits\s+(\d+)\s+\$CLI_BINARY|exec\s+\$CLI_BINARY|envoy-timed\s+\S+\s+\S+\s+(\d+))\s+(.*)$`)
	knownKey = func() map[string]bool {
		keys := map[string]bool{KindOldForms: true}
		for _, kind := range slices.Concat(LeafKinds, localKinds) {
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

func checkScenarios(t *testing.T, m Manifest, s LeafScenarios, kinds map[string]string) {
	for _, problem := range scenarioProblems(m, s, kinds) {
		t.Error(problem)
	}
}

func scenarioProblems(m Manifest, s LeafScenarios, kinds map[string]string) []string {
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
			problems = append(problems, fmt.Sprintf("%s: %q is no kind of scenario; the kinds are %q, %q and %q", b.where, b.kind, LeafKinds, KindOldForms, localKinds))
		case !leaves[b.leaf]:
			problems = append(problems, fmt.Sprintf("%s: %q is no leaf of the manifest of branch %s", b.where, b.leaf, m.Branch))
		default:
			dispatchCheck := m.Program == "dispatch" && kinds[b.leaf] == "check"
			if err := checkBlock(b, m.Program, dispatchCheck); err != nil {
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

type scenarioRun struct {
	args string
	code string
}

func checkBlock(b scenarioBlock, program string, dispatchCheck bool) error {
	var runs []scenarioRun
	for _, line := range b.lines {
		if match := runLine.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			runs = append(runs, scenarioRun{args: " " + match[4] + " ", code: firstNonEmpty(match[1], match[2], match[3], "0")})
		}
	}
	if len(runs) == 0 {
		return errors.New("runs no command")
	}
	args, code := runs[0].args, runs[0].code
	has := func(prefix string) bool {
		return slices.ContainsFunc(b.lines, func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), prefix) })
	}
	if slices.Contains(localKinds, b.kind) {
		return checkLocalBlock(b, runs, has)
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
		if code == "0" || !has(emptyStdout) {
			return fmt.Errorf("exits %s or holds no %q; want a failure with nothing on stdout", code, emptyStdout)
		}
	case KindOutput, KindJSON:
		if !has("fake-fed ") && !has("fake-idle ") && !(dispatchCheck && has("fake-expect ")) {
			return errors.New("holds neither fake-fed nor fake-idle, so no recorded request is held to the output")
		}
	case KindWhole:
		if !has("cmp ") && !has("cmpenv ") && !has("fake-field") && !has("fake-expect") {
			return errors.New("compares no bytes whole (cmp, cmpenv, fake-field or fake-expect)")
		}
	case KindOldForms:
		newForm := program + " " + b.leaf
		names := slices.ContainsFunc(b.lines, func(line string) bool {
			line = strings.TrimSpace(line)
			return strings.HasPrefix(line, "stderr ") && strings.Contains(line, newForm)
		})
		if code != "2" || !has(emptyStdout) || !names {
			return fmt.Errorf("exits %s, or writes stdout, or names no %q on stderr; want exit 2 that names the new form", code, newForm)
		}
	}
	return nil
}

func checkLocalBlock(b scenarioBlock, runs []scenarioRun, has func(string) bool) error {
	leaf := " " + b.leaf + " "
	switch b.kind {
	case KindHelp:
		help := func(r scenarioRun) bool {
			flag := strings.HasPrefix(r.args, leaf) && (strings.Contains(r.args, " --help ") || strings.Contains(r.args, " -h "))
			return r.code == "0" && (flag || strings.HasPrefix(r.args, " help"+leaf))
		}
		if !slices.ContainsFunc(runs, help) || !has("fake-idle ") {
			return errors.New("runs no help of the leaf (-h, --help or help PATH) that exits 0, or holds no fake-idle; want local help with no request")
		}
	case KindCompletion:
		complete := func(r scenarioRun) bool {
			return r.code == "0" && (strings.HasPrefix(r.args, " __complete"+leaf) || strings.HasPrefix(r.args, " __completeNoDesc"+leaf))
		}
		if !slices.ContainsFunc(runs, complete) {
			return errors.New("runs no __complete of the leaf that exits 0")
		}
	case KindUnknownFlag:
		refused := func(r scenarioRun) bool { return r.code == "2" && strings.HasPrefix(r.args, leaf) }
		said := slices.ContainsFunc(b.lines, func(line string) bool {
			line = strings.TrimSpace(line)
			return strings.HasPrefix(line, "stderr ") && strings.Contains(strings.ToLower(line), "unknown flag")
		})
		if !slices.ContainsFunc(runs, refused) || !said {
			return errors.New("runs no call of the leaf that exits 2, or matches no \"unknown flag\" on stderr; want an unknown flag refused")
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
