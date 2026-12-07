//go:build multiprocess

package main

//ci:builds packages/envoy ./cmd/architecture-check CGO_ENABLED=0 runAuditScenario's build builds the unchanged checker, which TestAuditRuntimeArchitecture runs over the head's notes and their seeded copies
//ci:reads packages/envoy/cmd/architecture-check/*_test.go runAuditScenario's build compiles cmd/architecture-check's test binary, whose TestNotesCoverPackagesChild TestAuditRuntimeArchitecture runs
//ci:reads .dispatch/architecture/** TestAuditRuntimeArchitecture runs the checker and TestNotesCoverPackagesChild over the head's note set and seeded copies of it
//ci:reads packages/envoy/internal/cipher/**/*.go runAuditScenario's build lists these packages with go list for TestAuditRuntimeArchitecture's package inventory
//ci:reads packages/envoy/cmd/cipher*/**/*.go runAuditScenario's build lists these packages with go list for TestAuditRuntimeArchitecture's package inventory
//ci:reads packages/envoy/internal/gcstest/**/*.go runAuditScenario's build lists this added package with go list for TestAuditRuntimeArchitecture's package inventory
//ci:reads packages/envoy/internal/metrics/*.go runAuditScenario's build inventories this changed package with go list for TestAuditRuntimeArchitecture
//ci:reads packages/envoy/internal/dispatch/files/**/*.go runAuditScenario's build inventories these changed packages with go list for TestAuditRuntimeArchitecture
//ci:reads packages/envoy/internal/pgmigrate/**/*.go runAuditScenario's build inventories these changed packages with go list for TestAuditRuntimeArchitecture
//ci:reads packages/envoy/internal/cmdtest/*.go runAuditScenario's build inventories this changed package with go list for TestAuditRuntimeArchitecture
//ci:reads packages/envoy/internal/testpg/**/*.go runAuditScenario's build inventories these changed packages with go list for TestAuditRuntimeArchitecture
//ci:reads packages/envoy/migrationid/*.go runAuditScenario's build inventories this changed package with go list for TestAuditRuntimeArchitecture

// The architecture scenario of check c-component-file. Two surfaces stay apart. The unchanged
// cmd/architecture-check command proves that the note set is valid. The helper test
// TestNotesCoverPackagesChild, in that command's own test binary, judges whether the notes'
// front-matter paths cover each package of the inventory. The build mode builds both binaries
// once from the head and lists the inventory with go list (GOWORK=off). This driver runs both
// prebuilt binaries as processes, so no broker package imports the notes parser. It reads and
// edits note files only as text.
//
// A seeded control (AUDIT_SEED) runs the same driver on a scratch copy of the head's notes:
//   - architecture-uncovered-notes removes every front-matter path that covers the two required
//     packages, packages/envoy in envoy.md among them, and keeps every note, parent and
//     depends_on. The checker must still pass, and the helper must fail and name both packages.
//   - architecture-invalid-front-matter adds an unknown key to the front matter of a note that
//     covers them. The checker and the helper's parse phase must both refuse the set, naming
//     that note, before any coverage claim.
//
// Every seeded run also judges the control-only property seed-fault-observed: the scratch notes
// on disk hold the seed's change, and the checker's and the helper's own output shows that the
// changed notes reached them. The AUDIT_SEED value alone is no such evidence.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	// architectureManifestEnv names the build's head manifest, whose "architecture" object holds
	// the checker's and the helper's binary records, the go list patterns and the inventory.
	architectureManifestEnv = "AUDIT_ARCHITECTURE_MANIFEST"
	// architectureSeedEnv is the harness's seeded-control selector: empty for the head.
	architectureSeedEnv       = "AUDIT_SEED"
	architectureUncoveredSeed = "architecture-uncovered-notes"
	architectureInvalidSeed   = "architecture-invalid-front-matter"
	// architectureUnknownKey is the front-matter key the invalid seed adds, which no note may hold.
	architectureUnknownKey = "audit_harness_unknown_key"

	architectureHelperPackage = "github.com/sjawhar/envoy/cmd/architecture-check"
	architectureHelperTest    = "TestNotesCoverPackagesChild"
	// architectureMark starts each line the helper writes for this driver (coverageMark in
	// cmd/architecture-check/coverage_harness_test.go).
	architectureMark = "architecture-coverage: "
	// architectureSeedFault is the control-only property each seeded run judges, and the head
	// run never selects.
	architectureSeedFault = "seed-fault-observed"
	// architectureRunLimit bounds one run of the checker or the helper, each of which reads a
	// directory of notes and answers in a second.
	architectureRunLimit = 2 * time.Minute
)

// architectureRequiredPackages are the two required new audit packages. The inventory must list
// both, so an empty or stale list is unknown, never judged as covered.
var architectureRequiredPackages = []string{"packages/envoy/internal/cipher/audit", "packages/envoy/internal/cipher/auditexport"}

func TestAuditRuntimeArchitecture(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "architecture")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, "validity", "parse", "coverage", architectureSeedFault)
	seed := os.Getenv(architectureSeedEnv)
	if seed != "" && seed != architectureUncoveredSeed && seed != architectureInvalidSeed {
		t.Fatalf("%s=%q is no seed of the architecture scenario (%s, %s)", architectureSeedEnv, seed, architectureUncoveredSeed, architectureInvalidSeed)
	}
	if (seed != "") != selected[architectureSeedFault] {
		t.Fatalf("%s is selected exactly in a seeded run: %s=%q, selected=%t", architectureSeedFault, architectureSeedEnv, seed, selected[architectureSeedFault])
	}
	inputs, why := readArchitectureInputs(in)
	if why != "" {
		for _, property := range []auditProperty{"validity", "parse", "coverage", architectureSeedFault} {
			if selected[string(property)] {
				e.unknown(property, "inputs", "the checker and helper the build made from the head, and its go list inventory", why)
			}
		}
		return
	}
	scratch := t.TempDir()
	headDir := filepath.Join(in.source, ".dispatch", "architecture")
	dir := headDir
	seeded := architectureSeeded{}
	if seed != "" {
		dir = filepath.Join(scratch, "notes")
		seeded = seedArchitectureNotes(t, headDir, dir, seed)
		e.record("", "seeded-input", auditPass, "a scratch copy of the head's notes with the seed applied; the head's notes are unchanged", seeded)
	}
	notesHeld, notesDigest := architectureNotesDigest(t, dir)
	e.record("", "tested-target", auditPass, "the unchanged checker and its coverage helper, built once from the head, and the head's go list inventory", map[string]any{
		"head":            inputs.head,
		"checker_sha256":  inputs.checker.SHA256,
		"helper_sha256":   inputs.helper.SHA256,
		"patterns":        inputs.patterns,
		"packages":        len(inputs.packages),
		"packages_sha256": architectureListDigest(inputs.packages),
		"seed":            seed,
		"notes":           notesHeld,
		"notes_sha256":    notesDigest,
	})

	var checker architectureCheckerRun
	if selected["validity"] || selected[architectureSeedFault] {
		checker = runArchitectureChecker(t, inputs.checker.Path, dir, notesHeld, seeded.note)
		if selected["validity"] {
			judgeArchitectureValidity(e, checker, seed)
		}
	}
	var helper architectureHelperRun
	if selected["parse"] || selected["coverage"] || selected[architectureSeedFault] {
		packagesFile := filepath.Join(scratch, "packages.txt")
		if err := os.WriteFile(packagesFile, []byte(strings.Join(inputs.packages, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		helper = runArchitectureHelper(t, in, inputs.helper.Path, dir, packagesFile, seeded.note)
		parsed := judgeArchitectureParse(e, helper, seed, selected["parse"])
		if selected["coverage"] {
			judgeArchitectureCoverage(e, helper, parsed, inputs.packages, seed)
		}
	}
	if selected[architectureSeedFault] {
		judgeArchitectureSeedFault(e, seeded, observeArchitectureSeed(t, headDir, dir, seeded), checker, helper, notesHeld)
	}
	e.record("", "scenario-complete", auditPass, "every requested scenario finished", "complete")
}

// judgeArchitectureValidity records the checker's verdict on the set. Under the invalid seed a
// refusal must name the seeded note and key, or it has another cause and is unknown.
func judgeArchitectureValidity(e *auditEvidence, run architectureCheckerRun, seed string) {
	e.t.Helper()
	switch {
	case run.Why != "":
		e.unknown("validity", "real-checker", "the checker judges the set", run.Why)
	case run.Exit == 0 && run.ValidLine:
		e.judge("validity", "real-checker", true, "exit 0 and the line that the set is valid", run)
	case run.Exit == 1 && run.RefusedLine && run.Problems > 0 && (seed != architectureInvalidSeed || run.NamesSeededNote):
		e.judge("validity", "real-checker", false, "exit 0 and the line that the set is valid", run)
	default:
		e.unknown("validity", "real-checker", "exit 0 for a valid set, or exit 1 with its problems for a refused one", fieldsOf(architectureFields(run)))
	}
}

// architectureBinary is the part of audit-check.sh's binary record this driver reads.
type architectureBinary struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type architectureInputs struct {
	head            string
	checker, helper architectureBinary
	patterns        []string
	packages        []string
}

// readArchitectureInputs reads the build's head manifest that architectureManifestEnv names. It
// answers the reason the inputs cannot be judged when the manifest, a binary or the inventory is
// missing, when a binary's digest is not the one the build recorded, or when the inventory holds a
// path outside the source root, holds one twice or lacks a required package.
func readArchitectureInputs(in auditInputs) (architectureInputs, string) {
	path := os.Getenv(architectureManifestEnv)
	if !filepath.IsAbs(path) {
		return architectureInputs{}, fmt.Sprintf("%s must name the head manifest by an absolute path", architectureManifestEnv)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return architectureInputs{}, "the head manifest cannot be read"
	}
	var manifest struct {
		Head         string `json:"head"`
		Architecture *struct {
			Checker  architectureBinary `json:"checker"`
			Helper   architectureBinary `json:"helper"`
			Patterns []string           `json:"patterns"`
			Packages []string           `json:"packages"`
		} `json:"architecture"`
	}
	if err := json.Unmarshal(content, &manifest); err != nil {
		return architectureInputs{}, "the head manifest is not JSON"
	}
	if manifest.Architecture == nil {
		return architectureInputs{}, "the head manifest holds no architecture object: the build made no checker, helper or inventory"
	}
	got := architectureInputs{head: manifest.Head, checker: manifest.Architecture.Checker, helper: manifest.Architecture.Helper, patterns: manifest.Architecture.Patterns, packages: manifest.Architecture.Packages}
	for name, binary := range map[string]architectureBinary{"checker": got.checker, "helper": got.helper} {
		if !filepath.IsAbs(binary.Path) || binary.SHA256 == "" {
			return architectureInputs{}, "the manifest records no absolute path and digest for the " + name
		}
		if digest, err := architectureFileDigest(binary.Path); err != nil || digest != binary.SHA256 {
			return architectureInputs{}, "the " + name + " is missing or is not the binary the build recorded"
		}
	}
	if len(got.patterns) == 0 || len(got.packages) == 0 {
		return architectureInputs{}, "the manifest records no go list pattern or no package"
	}
	seen := map[string]bool{}
	for _, dir := range got.packages {
		if !filepath.IsLocal(dir) || strings.ContainsAny(dir, "\\ \t\r\n") || filepath.ToSlash(filepath.Clean(dir)) != dir || seen[dir] {
			return architectureInputs{}, fmt.Sprintf("the inventory entry %q is not a package directory relative to the source root, or is listed twice", dir)
		}
		seen[dir] = true
		if info, err := os.Stat(filepath.Join(in.source, dir)); err != nil || !info.IsDir() {
			return architectureInputs{}, fmt.Sprintf("the inventory entry %s is no directory of the tested source", dir)
		}
	}
	for _, dir := range architectureRequiredPackages {
		if !seen[dir] {
			return architectureInputs{}, "the inventory lacks the required package " + dir
		}
	}
	return got, ""
}

// architectureSeeded is what a seed did to the scratch copy: the note it edited (the one that holds
// a covering path, for the invalid seed), and each "<note>:<path>" it removed.
type architectureSeeded struct {
	Seed    string   `json:"seed"`
	Targets []string `json:"targets"`
	Removed []string `json:"removed_paths,omitempty"`
	Edited  []string `json:"edited_notes"`
	note    string
}

// seedArchitectureNotes copies each regular file of the head's note directory from into to, then
// applies seed. The uncovered seed removes, in every note, each paths entry that equals a required
// package or is its ancestor at a slash. The invalid seed adds architectureUnknownKey to the front
// matter of the first note, in name order, that holds such an entry. A seed it cannot apply ends
// the scenario incomplete.
func seedArchitectureNotes(t *testing.T, from, to, seed string) architectureSeeded {
	t.Helper()
	if err := os.Mkdir(to, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatalf("read the head's notes: %v", err)
	}
	seeded := architectureSeeded{Seed: seed, Targets: architectureRequiredPackages, Edited: []string{}}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(from, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		edited, removed, err := removeCoveringPaths(content, architectureCoveringPaths)
		if err != nil {
			t.Fatalf("seed %s: %s: %v", seed, entry.Name(), err)
		}
		switch {
		case len(removed) == 0:
		case seed == architectureUncoveredSeed:
			content = edited
			seeded.Edited = append(seeded.Edited, entry.Name())
			for _, path := range removed {
				seeded.Removed = append(seeded.Removed, entry.Name()+":"+path)
			}
		case seed == architectureInvalidSeed && seeded.note == "":
			opener, rest, _ := bytes.Cut(content, []byte("\n"))
			content = slices.Concat(opener, []byte("\n"+architectureUnknownKey+": seeded\n"), rest)
			seeded.note = entry.Name()
			seeded.Edited = append(seeded.Edited, entry.Name())
		}
		if err := os.WriteFile(filepath.Join(to, entry.Name()), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(seeded.Edited) == 0 {
		t.Fatalf("seed %s: no note of the head holds a path that covers %v", seed, architectureRequiredPackages)
	}
	return seeded
}

// architectureCoveringPaths is each path that covers a required package: the package directory
// and each of its ancestors at a slash. Nothing writes it after it is built.
var architectureCoveringPaths = func() map[string]bool {
	covering := map[string]bool{}
	for _, dir := range architectureRequiredPackages {
		segments := strings.Split(dir, "/")
		for i := range segments {
			covering[strings.Join(segments[:i+1], "/")] = true
		}
	}
	return covering
}()

// architectureSeedObservation is what the scratch notes on disk hold after the runs, beside the
// head's notes: no text of a note, only counts, booleans and digests.
type architectureSeedObservation struct {
	ScratchNotes       int      `json:"scratch_notes"`
	EditedChanged      bool     `json:"edited_notes_differ_from_head"`
	EditedDigests      []string `json:"edited_note_sha256"`
	CoveringPathsLeft  int      `json:"covering_paths_left"`
	UnknownKeyInserted bool     `json:"unknown_key_inserted"`
	UnknownKeyInHead   bool     `json:"unknown_key_in_head"`
	Why                string   `json:"why,omitempty"`
}

// observeArchitectureSeed reads the scratch notes after the checker and the helper read them. Each
// edited note must differ from the head's. The uncovered seed's notes must hold no covering path,
// read with the same front-matter reader the seed edited with. The invalid seed's note must hold
// architectureUnknownKey as the first line of its front matter, which the head's note does not
// hold.
func observeArchitectureSeed(t *testing.T, headDir, dir string, seeded architectureSeeded) architectureSeedObservation {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return architectureSeedObservation{Why: "the scratch notes cannot be read"}
	}
	observed := architectureSeedObservation{EditedChanged: len(seeded.Edited) > 0, EditedDigests: []string{}}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		observed.ScratchNotes++
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return architectureSeedObservation{Why: "a scratch note cannot be read"}
		}
		_, left, err := removeCoveringPaths(content, architectureCoveringPaths)
		if err != nil {
			return architectureSeedObservation{Why: "a scratch note's front matter is in no form the seed reads"}
		}
		observed.CoveringPathsLeft += len(left)
		if !slices.Contains(seeded.Edited, entry.Name()) {
			continue
		}
		head, err := os.ReadFile(filepath.Join(headDir, entry.Name()))
		if err != nil {
			return architectureSeedObservation{Why: "the head's copy of an edited note cannot be read"}
		}
		sum := sha256.Sum256(content)
		observed.EditedDigests = append(observed.EditedDigests, entry.Name()+":"+hex.EncodeToString(sum[:]))
		observed.EditedChanged = observed.EditedChanged && !bytes.Equal(content, head)
		if entry.Name() == seeded.note {
			lines := strings.SplitN(string(content), "\n", 3)
			observed.UnknownKeyInserted = len(lines) == 3 && strings.TrimRight(lines[0], "\r") == "---" && lines[1] == architectureUnknownKey+": seeded"
			observed.UnknownKeyInHead = bytes.Contains(head, []byte(architectureUnknownKey))
		}
	}
	return observed
}

// judgeArchitectureSeedFault records seed-fault-observed, the evidence that the seed was injected
// and reached the code under test. The scratch notes must hold the seed's change. Both the checker
// and the helper must have read the scratch set: the checker's count line names the scratch
// directory and its note count, and the helper parsed that many notes or refused them. Then the
// tools' own output must show the changed notes:
//   - uncovered: the helper judged both required packages and no covered line cites a removed
//     path;
//   - invalid: the checker's or the helper's refusal names the seeded note's front matter and
//     key.
//
// Evidence that contradicts the seed (an unchanged note, a covering path left, a covered line that
// cites a removed path, a helper that parsed another count) fails it. A missing run or a missing
// observation is unknown.
func judgeArchitectureSeedFault(e *auditEvidence, seeded architectureSeeded, disk architectureSeedObservation, checker architectureCheckerRun, helper architectureHelperRun, held int) {
	e.t.Helper()
	const expected = "the scratch notes hold the seed's change, and the checker's and the helper's output shows that the changed notes reached them"
	observed := architectureFields(disk)
	observed["seed"] = seeded.Seed
	observed["edited_notes"] = seeded.Edited
	observed["removed_paths"] = seeded.Removed
	observed["checker_read_scratch"] = checker.ValidLine || checker.RefusedLine
	observed["checker_names_seeded_note"] = checker.NamesSeededNote
	observed["helper_parsed_notes"] = helper.ParsedNotes
	observed["helper_parse_refused"] = helper.ParseRefused
	observed["helper_names_seeded_note"] = helper.NamesSeededNote
	observed["helper_covering_path_claims"] = helper.CoveringClaims
	targetsJudged := true
	for _, dir := range architectureRequiredPackages {
		targetsJudged = targetsJudged && (helper.Covered[dir] || helper.Uncovered[dir])
	}
	observed["required_judged"] = targetsJudged
	helperRead := helper.ParseRefused || (helper.Parsed && helper.ParsedNotes == held)
	if disk.Why != "" || checker.Why != "" || helper.Why != "" || !(checker.ValidLine || checker.RefusedLine) || !(helper.Parsed || helper.ParseRefused) {
		e.unknown(architectureSeedFault, "scratch-notes", expected, "a run or an observation is missing: "+fieldsOf(observed))
		return
	}
	injected := disk.EditedChanged && disk.ScratchNotes == held
	switch seeded.Seed {
	case architectureUncoveredSeed:
		injected = injected && len(seeded.Removed) > 0 && disk.CoveringPathsLeft == 0
		switch {
		case !injected || !helperRead || helper.CoveringClaims > 0:
			e.judge(architectureSeedFault, "scratch-notes", false, expected, observed)
		case !targetsJudged:
			e.unknown(architectureSeedFault, "scratch-notes", expected, "the helper judged no required package: "+fieldsOf(observed))
		default:
			e.judge(architectureSeedFault, "scratch-notes", true, expected, observed)
		}
	case architectureInvalidSeed:
		injected = injected && disk.UnknownKeyInserted && !disk.UnknownKeyInHead
		switch {
		case !injected || !helperRead:
			e.judge(architectureSeedFault, "scratch-notes", false, expected, observed)
		case !(checker.RefusedLine && checker.NamesSeededNote) && !(helper.ParseRefused && helper.NamesSeededNote):
			e.unknown(architectureSeedFault, "scratch-notes", expected, "no refusal names the seeded note and key: "+fieldsOf(observed))
		default:
			e.judge(architectureSeedFault, "scratch-notes", true, expected, observed)
		}
	default:
		e.unknown(architectureSeedFault, "scratch-notes", expected, "no seed was applied")
	}
}

// removeCoveringPaths removes from the front matter of one note each paths entry that covering
// holds, and answers the edited note and the entries it removed. It finds the front matter as
// notes.Parse does: a first line "---", closed by the first later line "---". It edits the two
// forms of a paths list, a flow list on the key's own line and a block list of "- " items below
// the key. It refuses any other form, so no covering path stays because the seed could not read
// it. The rest of the note is unchanged. A note with no front matter has no paths.
func removeCoveringPaths(content []byte, covering map[string]bool) ([]byte, []string, error) {
	lines := strings.SplitAfter(string(content), "\n")
	if strings.TrimRight(lines[0], "\r\n") != "---" {
		return content, nil, nil
	}
	closer := slices.IndexFunc(lines[1:], func(line string) bool { return strings.TrimRight(line, "\r\n") == "---" })
	if closer < 0 {
		return nil, nil, errors.New("unclosed front matter")
	}
	closer++
	var removed []string
	out := []string{lines[0]}
	for i := 1; i < closer; i++ {
		body := strings.TrimRight(lines[i], "\r\n")
		ending := lines[i][len(body):]
		rest, ok := strings.CutPrefix(body, "paths:")
		if !ok {
			out = append(out, lines[i])
			continue
		}
		value := strings.TrimSpace(rest)
		switch {
		case strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") && !strings.ContainsAny(value[1:len(value)-1], "[]{}#&*!|>"):
			var kept []string
			for _, item := range strings.Split(value[1:len(value)-1], ",") {
				item = strings.TrimSpace(item)
				switch {
				case item == "":
				case covering[unquoteArchitecturePath(item)]:
					removed = append(removed, unquoteArchitecturePath(item))
				default:
					kept = append(kept, item)
				}
			}
			out = append(out, "paths: ["+strings.Join(kept, ", ")+"]"+ending)
		case value == "":
			out = append(out, lines[i])
			for i+1 < closer {
				item, ok := strings.CutPrefix(strings.TrimLeft(strings.TrimRight(lines[i+1], "\r\n"), " \t"), "- ")
				if !ok {
					break
				}
				i++
				if path := unquoteArchitecturePath(strings.TrimSpace(item)); covering[path] {
					removed = append(removed, path)
					continue
				}
				out = append(out, lines[i])
			}
		default:
			return nil, nil, fmt.Errorf("its paths value %q is in no form the seed edits", value)
		}
	}
	return []byte(strings.Join(append(out, lines[closer:]...), "")), removed, nil
}

// unquoteArchitecturePath answers a YAML scalar without its single or double quotes.
func unquoteArchitecturePath(item string) string {
	if len(item) >= 2 && (item[0] == '"' || item[0] == '\'') && item[len(item)-1] == item[0] {
		return item[1 : len(item)-1]
	}
	return item
}

// architectureNotesDigest answers how many *.md regular files dir holds and a SHA-256 over their
// names and contents in name order: the identity of the note set a run judged.
func architectureNotesDigest(t *testing.T, dir string) (int, string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the notes: %v", err)
	}
	hash := sha256.New()
	held := 0
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		digest, err := architectureFileDigest(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(hash, "%s\x00%s\n", entry.Name(), digest)
		held++
	}
	return held, hex.EncodeToString(hash.Sum(nil))
}

// architectureListDigest is a SHA-256 over the inventory, one directory on each line.
func architectureListDigest(dirs []string) string {
	sum := sha256.Sum256([]byte(strings.Join(dirs, "\n") + "\n"))
	return hex.EncodeToString(sum[:])
}

func architectureFileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// architectureCheckerRun is one run of the checker, as counts and booleans: no text of the notes.
type architectureCheckerRun struct {
	Exit            int    `json:"exit"`
	ValidLine       bool   `json:"valid_line"`
	RefusedLine     bool   `json:"refused_line"`
	Problems        int    `json:"problem_lines"`
	NamesSeededNote bool   `json:"names_seeded_note"`
	Why             string `json:"why,omitempty"`
}

// runArchitectureChecker runs the checker on dir, which holds held notes. A valid set is exit 0 and
// one line, "architecture-check: <dir>: <n> notes, the set is valid". A refused one is exit 1, the
// line "..., the set is refused" and one standard-error line for each problem, each naming dir.
// note, when not empty, is the note the invalid seed edited, and NamesSeededNote reports whether a
// problem names that note's front matter and the seeded key.
func runArchitectureChecker(t *testing.T, checker, dir string, held int, note string) architectureCheckerRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), architectureRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, checker, dir)
	cmd.Env = append(os.Environ(), "GOMAXPROCS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return architectureCheckerRun{Exit: -1, Why: fmt.Sprintf("the checker did not finish within %s", architectureRunLimit)}
	case err != nil && !errors.As(err, &exitErr):
		return architectureCheckerRun{Exit: -1, Why: "the checker did not start"}
	}
	count := fmt.Sprintf("%d notes", held)
	if held == 1 {
		count = "1 note"
	}
	at := "architecture-check: " + dir + ": "
	run := architectureCheckerRun{
		Exit:        cmd.ProcessState.ExitCode(),
		ValidLine:   stdout.String() == at+count+", the set is valid\n",
		RefusedLine: stdout.String() == at+count+", the set is refused\n",
	}
	for _, line := range strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n") {
		if !strings.HasPrefix(line, at) {
			continue
		}
		run.Problems++
		if note != "" && strings.HasPrefix(line, at+note+": front matter: ") && strings.Contains(line, architectureUnknownKey) {
			run.NamesSeededNote = true
		}
	}
	return run
}

// architectureHelperRun is one run of the helper: its exact test's terminal event and what its
// marked lines claimed. CoveringClaims counts the covered lines that cite a path covering a
// required package (architectureCoveringPaths), which the uncovered seed removed from every note.
type architectureHelperRun struct {
	Terminal        string          `json:"terminal"`
	Exit            int             `json:"exit"`
	Parsed          bool            `json:"parsed"`
	ParsedNotes     int             `json:"parsed_notes"`
	ParseRefused    bool            `json:"parse_refused"`
	ParseProblems   int             `json:"parse_problems"`
	NamesSeededNote bool            `json:"names_seeded_note"`
	Covered         map[string]bool `json:"-"`
	Uncovered       map[string]bool `json:"-"`
	CoveringClaims  int             `json:"covering_path_claims"`
	Repeated        []string        `json:"repeated,omitempty"`
	Judged          int             `json:"judged"`
	JudgedUncovered int             `json:"judged_uncovered"`
	Why             string          `json:"why,omitempty"`
}

// runArchitectureHelper runs the prebuilt helper binary through go tool test2json for its one
// named test, with the note directory and the package file as its inputs. It keeps the run's
// events, without their output, beside the evidence file (architecture-helper-events.jsonl), so the
// script reads the helper's own terminal event as well. note is as runArchitectureChecker's.
func runArchitectureHelper(t *testing.T, in auditInputs, helper, dir, packagesFile, note string) architectureHelperRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), architectureRunLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "tool", "test2json", "-t", "-p", architectureHelperPackage, helper, "-test.v=test2json", "-test.run=^"+architectureHelperTest+"$", "-test.timeout="+architectureRunLimit.String())
	cmd.Dir = filepath.Join(in.source, "packages", "envoy")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOMAXPROCS=1", "ARCHITECTURE_COVERAGE_NOTES="+dir, "ARCHITECTURE_COVERAGE_PACKAGES="+packagesFile)
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return architectureHelperRun{Exit: -1, Why: fmt.Sprintf("the helper did not finish within %s", architectureRunLimit)}
	case err != nil && !errors.As(err, &exitErr):
		return architectureHelperRun{Exit: -1, Why: "the helper did not start"}
	}
	run := architectureHelperRun{Exit: cmd.ProcessState.ExitCode(), Covered: map[string]bool{}, Uncovered: map[string]bool{}}
	var events bytes.Buffer
	terminals := 0
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		var event struct{ Action, Package, Test, Output string }
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return architectureHelperRun{Exit: run.Exit, Why: "the helper's test2json output could not be decoded"}
		}
		if event.Action != "output" {
			events.Write(scanner.Bytes())
			events.WriteByte('\n')
		}
		if event.Package != architectureHelperPackage || event.Test != architectureHelperTest {
			continue
		}
		switch event.Action {
		case "pass", "fail", "skip":
			terminals++
			run.Terminal = event.Action
		case "output":
			readArchitectureHelperLine(&run, event.Output, note)
		}
	}
	if err := scanner.Err(); err != nil {
		return architectureHelperRun{Exit: run.Exit, Why: "the helper's test2json output could not be read"}
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(in.evidence), "architecture-helper-events.jsonl"), events.Bytes(), 0o600); err != nil {
		t.Fatalf("keep the helper's events: %v", err)
	}
	if terminals != 1 {
		run.Why = fmt.Sprintf("the helper's test %s has %d terminal events, want 1", architectureHelperTest, terminals)
	}
	return run
}

// readArchitectureHelperLine reads one output line of the helper's test into run.
func readArchitectureHelperLine(run *architectureHelperRun, output, note string) {
	at := strings.Index(output, architectureMark)
	if at < 0 {
		return
	}
	line := strings.TrimRight(output[at+len(architectureMark):], "\r\n")
	claim := func(into map[string]bool, dir string) {
		if run.Covered[dir] || run.Uncovered[dir] {
			run.Repeated = append(run.Repeated, dir)
		}
		into[dir] = true
	}
	switch {
	case strings.HasPrefix(line, "parsed "):
		run.Parsed = true
		var components int
		if _, err := fmt.Sscanf(line, "parsed %d notes, %d components", &run.ParsedNotes, &components); err != nil {
			run.ParsedNotes = -1
		}
	case strings.HasPrefix(line, "parse problem "):
		run.ParseProblems++
		if note != "" && strings.HasPrefix(line, `parse problem "`+note+": front matter: ") && strings.Contains(line, architectureUnknownKey) {
			run.NamesSeededNote = true
		}
	case strings.HasPrefix(line, "parse refused "):
		run.ParseRefused = true
	case strings.HasPrefix(line, "covered "):
		dir, by, _ := strings.Cut(strings.TrimPrefix(line, "covered "), " by ")
		claim(run.Covered, dir)
		for _, pair := range strings.Split(by, ",") {
			if _, path, ok := strings.Cut(pair, ":"); ok && architectureCoveringPaths[path] {
				run.CoveringClaims++
			}
		}
	case strings.HasPrefix(line, "uncovered "):
		claim(run.Uncovered, strings.TrimPrefix(line, "uncovered "))
	case strings.HasPrefix(line, "judged "):
		if _, err := fmt.Sscanf(line, "judged %d packages, %d uncovered", &run.Judged, &run.JudgedUncovered); err != nil {
			run.Judged, run.JudgedUncovered = -1, -1
		}
	}
}

// judgeArchitectureParse records the helper's parse phase, when selected, and reports whether it
// passed. It passed when the helper read and parsed the notes. It failed when the helper's test
// failed with its parse problems and claimed no package's coverage; under the invalid seed a
// problem must name the seeded note and key, or the refusal has another cause and is unknown.
func judgeArchitectureParse(e *auditEvidence, run architectureHelperRun, seed string, selected bool) bool {
	e.t.Helper()
	claims := len(run.Covered) + len(run.Uncovered)
	passed := run.Why == "" && run.Parsed && !run.ParseRefused
	if !selected {
		return passed
	}
	const expected = "the helper reads and parses the notes as the checker does"
	switch {
	case passed:
		e.judge("parse", "coverage-helper", true, expected, architectureFields(run))
	case run.Why == "" && run.Terminal == "fail" && run.ParseRefused && run.ParseProblems > 0 && !run.Parsed && claims == 0 && (seed != architectureInvalidSeed || run.NamesSeededNote):
		e.judge("parse", "coverage-helper", false, expected, architectureFields(run))
	default:
		e.unknown("parse", "coverage-helper", expected, fieldsOf(architectureFields(run)))
	}
	return passed
}

// judgeArchitectureCoverage records the coverage property. The helper must have judged every
// package of the inventory exactly once. It passed when its test passed with no package
// uncovered. It failed when its test failed naming uncovered packages; under the uncovered seed
// they must include both required packages, or the failure has another cause and is unknown.
func judgeArchitectureCoverage(e *auditEvidence, run architectureHelperRun, parsed bool, packages []string, seed string) {
	e.t.Helper()
	const expected = "the helper's exact test passes, and a front-matter path covers every package of the inventory"
	observed := architectureFields(run)
	observed["packages"] = len(packages)
	observed["covered"] = len(run.Covered)
	uncovered := make([]string, 0, len(run.Uncovered))
	for dir := range run.Uncovered {
		uncovered = append(uncovered, dir)
	}
	sort.Strings(uncovered)
	observed["uncovered"] = uncovered
	if !parsed {
		e.unknown("coverage", "coverage-helper", expected, "the helper's parse phase did not pass, so it claimed no coverage: "+fieldsOf(observed))
		return
	}
	judgedEach := len(run.Repeated) == 0 && run.Judged == len(packages) && run.JudgedUncovered == len(run.Uncovered) && len(run.Covered)+len(run.Uncovered) == len(packages)
	for _, dir := range packages {
		judgedEach = judgedEach && (run.Covered[dir] || run.Uncovered[dir])
	}
	targetsNamed := true
	for _, dir := range architectureRequiredPackages {
		targetsNamed = targetsNamed && run.Uncovered[dir]
	}
	observed["required_named_uncovered"] = targetsNamed
	switch {
	case !judgedEach:
		e.unknown("coverage", "coverage-helper", expected, "the helper did not judge each package of the inventory exactly once: "+fieldsOf(observed))
	case run.Terminal == "pass" && run.Exit == 0 && len(run.Uncovered) == 0:
		e.judge("coverage", "coverage-helper", true, expected, observed)
	case run.Terminal == "fail" && len(run.Uncovered) > 0 && (seed != architectureUncoveredSeed || targetsNamed):
		e.judge("coverage", "coverage-helper", false, expected, observed)
	default:
		e.unknown("coverage", "coverage-helper", expected, fieldsOf(observed))
	}
}

// architectureFields is a run's evidence fields: its exported JSON fields as a map.
func architectureFields(run any) map[string]any {
	encoded, err := json.Marshal(run)
	if err != nil {
		return map[string]any{"error": "the run's fields cannot be encoded"}
	}
	fields := map[string]any{}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return map[string]any{"error": "the run's fields cannot be decoded"}
	}
	return fields
}
