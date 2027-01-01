package main

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// branchManifest is the manifest of this branch, read apart from the command tree (c-tree part (1),
// c-scenarios, spec R30): the inventory's leaves less the branch's leaves_out, and its frame paths.
func branchManifest(t *testing.T) clitest.Manifest {
	t.Helper()
	manifest, err := clitest.ReadManifest(filepath.Join("testdata", "tree", "inventory.json"), filepath.Join("testdata", "tree", "branch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Program != "envoy" {
		t.Fatalf("the inventory names program %q, not envoy", manifest.Program)
	}
	return manifest
}

// expectedPaths is the path set that envoy help --json must list on this branch: the manifest's
// leaves and frame paths, and each group above them.
func expectedPaths(t *testing.T) []string {
	t.Helper()
	var paths []string
	for _, command := range branchManifest(t).Commands() {
		paths = append(paths, strings.Join(command, " "))
	}
	return paths
}

// TestEnvoyLeafScenarios is c-scenarios on this branch: each leaf of the manifest is in help --json,
// its help runs with no request, and the scenario files of testdata/messaging, testdata/config and
// testdata/migration hold each kind of scenario for it. The leaves with old forms are the paths of
// the new forms of the migration table, read from its fixture.
func TestEnvoyLeafScenarios(t *testing.T) {
	manifest := branchManifest(t)
	recorder := clitest.NewRecorder(t)
	clitest.Leaves(t, cmdtest.Build(t, "envoy"), clitest.Case{
		Commands: manifest.Commands(), Env: []string{"ENVOY_URL=" + recorder.URL()}, Server: recorder,
	}, manifest, clitest.LeafScenarios{
		Dirs:     []string{filepath.Join("testdata", "messaging"), filepath.Join("testdata", "config"), filepath.Join("testdata", "migration")},
		OldForms: oldFormLeaves(t),
	})
}

// oldFormLeaves are the leaves that the new forms of the migration table name.
func oldFormLeaves(t *testing.T) []string {
	t.Helper()
	set := map[string]bool{}
	for _, row := range specMigration(t).Rows {
		for _, form := range row.New {
			path, _ := formPath(form)
			set[strings.TrimPrefix(path, "envoy ")] = true
		}
	}
	if len(set) == 0 {
		t.Fatal("the migration table names no new form: UNKNOWN")
	}
	return slices.Sorted(maps.Keys(set))
}

func TestEnvoyConformance(t *testing.T) {
	program := newProgram(migration)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
	recorder := clitest.NewRecorder(t)
	bin := cmdtest.Build(t, "envoy")
	clitest.Conformance(t, bin, clitest.Case{
		Commands: branchManifest(t).Commands(), Env: []string{"ENVOY_URL=" + recorder.URL()}, Server: recorder,
		DryRuns: broadcastDryRuns(t),
		// Spec R15: the broadcast preview reads the listener; case 8 fails every other dry run
		// that connects.
		DryRunReads: [][]string{{"session", "broadcast"}},
	})
	// Case 8 lets the broadcast preview make its complete read of the listener (spec R15); any
	// other request fails.
	var other []string
	for _, contact := range recorder.Requests() {
		if !strings.HasPrefix(contact, "GET /v1/sessions?") || strings.Contains(contact, "limit=") || strings.Contains(contact, "page_token=") {
			other = append(other, contact)
		}
	}
	if len(other) != 0 {
		t.Fatalf("conformance made listener requests other than the preview's read: %q", other)
	}
}

// broadcastDryRuns are the dry runs of session broadcast with each filter form of the spec's
// migration table (new forms of the path session broadcast that take no message), read apart
// from the command tree, so case 8 runs the preview under each filter.
func broadcastDryRuns(t *testing.T) [][]string {
	t.Helper()
	values := map[string]string{"ID": "machine-1", "SUBSTR": "example"}
	var runs [][]string
	seen := map[string]bool{}
	for _, row := range specMigration(t).Rows {
		for _, form := range row.New {
			path, rest := formPath(form)
			if path != "envoy session broadcast" || slices.ContainsFunc(rest, func(w string) bool { return strings.HasPrefix(w, "--message") }) {
				continue
			}
			args := []string{"session", "broadcast"}
			for _, word := range rest {
				if value, ok := values[word]; ok {
					word = value
				}
				args = append(args, word)
			}
			if !slices.Contains(args, "--dry-run") {
				args = append(args, "--dry-run")
			}
			if key := strings.Join(args, " "); !seen[key] {
				seen[key] = true
				runs = append(runs, args)
			}
		}
	}
	if len(runs) < 2 {
		t.Fatalf("the migration table gave %d broadcast dry runs: UNKNOWN", len(runs))
	}
	return runs
}

func TestCatalogueDigestAndInventory(t *testing.T) {
	bin := cmdtest.Build(t, "envoy")
	output, err := frameCall(t, bin, "help", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &doc); err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Path      []string `json:"path"`
		Kind      string   `json:"kind"`
		Source    string   `json:"source"`
		Arguments []struct {
			Name    string `json:"name"`
			Binding string `json:"binding"`
		} `json:"arguments"`
		Flags []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"flags"`
		OutputFields []string `json:"output_fields"`
		ExitCodes    []struct {
			Code    *int   `json:"code"`
			Meaning string `json:"meaning"`
		} `json:"exit_codes"`
		Authority string `json:"authority"`
		Examples  []struct {
			Command string `json:"command"`
			Class   string `json:"class"`
			Reason  string `json:"reason"`
		} `json:"examples"`
		Writes     *bool   `json:"writes"`
		Idempotent *bool   `json:"idempotent"`
		EntryPoint *bool   `json:"entry_point"`
		AskGate    *string `json:"askgate"`
		Going      *bool   `json:"going"`
	}
	if err := json.Unmarshal(doc["commands"], &rows); err != nil || len(rows) == 0 {
		t.Fatalf("no catalogue commands: %v", err)
	}
	kinds := []string{"resource", "list", "composite", "stream", "bytes", "execution", "protocol", "interactive", "check", "entry point", "group"}
	var got []string
	for _, row := range rows {
		name := strings.Join(row.Path, " ")
		if !slices.Contains(kinds, row.Kind) || row.Source != "local" || row.Authority == "" {
			t.Errorf("catalogue row %q: kind %q, source %q, authority %q", name, row.Kind, row.Source, row.Authority)
		}
		if row.Writes == nil || row.Idempotent == nil || row.EntryPoint == nil || row.AskGate == nil || row.Going == nil {
			t.Errorf("catalogue row %q lacks a mark", name)
		}
		var codes []int
		for _, exit := range row.ExitCodes {
			if exit.Code == nil || exit.Meaning == "" {
				t.Errorf("catalogue row %q has an exit code without a code or meaning", name)
				continue
			}
			codes = append(codes, *exit.Code)
		}
		if len(codes) < 3 || !slices.Equal(codes[:3], []int{0, 1, 2}) {
			t.Errorf("catalogue row %q exit codes %v, want 0, 1 and 2 first", name, codes)
		}
		if len(row.Examples) == 0 {
			t.Errorf("catalogue row %q has no example", name)
		}
		for _, example := range row.Examples {
			if !strings.HasPrefix(example.Command, "envoy ") || !(example.Class == "fake" || example.Class == "dry-run" || example.Class == "syntax" && example.Reason != "") {
				t.Errorf("catalogue row %q example %+v", name, example)
			}
		}
		for _, argument := range row.Arguments {
			if argument.Name == "" || argument.Binding == "" {
				t.Errorf("catalogue row %q argument %+v has no name or binding", name, argument)
			}
		}
		for _, flag := range row.Flags {
			if flag.Name == "" || flag.Type == "" {
				t.Errorf("catalogue row %q flag %+v has no name or type", name, flag)
			}
			if flag.Name == "fields" && len(row.OutputFields) == 0 {
				t.Errorf("catalogue row %q takes --fields and declares no output field", name)
			}
		}
		got = append(got, name)
	}
	want := expectedPaths(t)
	for _, path := range want {
		if !slices.Contains(got, path) {
			t.Errorf("help --json lacks %q, a path of the inventory", path)
		}
	}
	for _, path := range got {
		if !slices.Contains(want, path) {
			t.Errorf("help --json lists %q, which the inventory does not hold on this branch", path)
		}
	}
	if len(got) != len(want) {
		t.Errorf("help --json lists %d paths; the inventory holds %d", len(got), len(want))
	}
	if string(doc["schema"]) != `"legion-cli-catalogue/v1"` || !json.Valid(doc["build"]) {
		t.Fatalf("invalid catalogue schema or build")
	}
	digest := string(doc["contract_digest"])
	delete(doc, "contract_digest")
	delete(doc, "build")
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	canonical := jsontext.Value(data)
	if err := canonical.Canonicalize(); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%q", fmt.Sprintf("%x", sha256.Sum256(canonical))); digest != want {
		t.Errorf("catalogue digest = %s, want %s", digest, want)
	}
}

func TestEnvoyScripts(t *testing.T) {
	clitest.Scripts(t, cmdtest.Build(t, "envoy"), testscript.Params{Dir: filepath.Join("testdata", "frame")})
}

// TestTreeScripts runs the c-tree scenarios of testdata/tree.
func TestTreeScripts(t *testing.T) {
	clitest.Scripts(t, cmdtest.Build(t, "envoy", "testhooks"), testscript.Params{
		Dir:  filepath.Join("testdata", "tree"),
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"envoy-exit": envoyExit},
	})
}

// TestInventoryHoldsEachNewForm: the path of each new form of the spec's migration table is a
// leaf of the inventory, so the two fixtures agree. The path is the words after envoy up to the
// first flag or placeholder.
func TestInventoryHoldsEachNewForm(t *testing.T) {
	table := specMigration(t)
	data, err := os.ReadFile(filepath.Join("testdata", "tree", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	type inventoryEntry struct {
		Path string `json:"path"`
	}
	var inventory struct {
		Leaves []inventoryEntry `json:"leaves"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, row := range table.Rows {
		for _, form := range row.New {
			path, _ := formPath(form)
			path = strings.TrimPrefix(path, "envoy ")
			if !slices.ContainsFunc(inventory.Leaves, func(entry inventoryEntry) bool { return entry.Path == path }) {
				t.Errorf("row %q names %q, whose path %q is no leaf of the inventory", row.Old, form, path)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("the table names no new form: UNKNOWN")
	}
}
