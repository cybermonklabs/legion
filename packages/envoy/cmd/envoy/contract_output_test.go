package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gowebpki/jcs"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clikit/compat"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

var straceScripts = []string{"help_reads.txtar", "help_rights_trace.txtar"}

// TestContractOutputScripts runs the c-contract-output scenarios of testdata/script: help_* for
// parts (1) and (2), completion_* for part (3) and output_* for parts (4) and (5), and the
// help_rights_* scenarios of c-help-rights, each file but straceScripts.
func TestContractOutputScripts(t *testing.T) {
	files := outputScripts(t)
	if len(files) == 0 {
		t.Fatal("testdata/script holds no c-contract-output scenario: UNKNOWN")
	}
	clitest.Scripts(t, cmdtest.Build(t, "envoy", "testhooks"), testscript.Params{
		Files: files,
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"envoy-exit":   envoyExit,
			"envoy-timed":  envoyTimed,
			"problem-only": problemOnly,
		},
	})
}

func outputScripts(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "script", "*.txtar"))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(files, func(file string) bool { return slices.Contains(straceScripts, filepath.Base(file)) })
}

// TestEachScriptHasOneRunner: each file of straceScripts exists in testdata/script, so a renamed one
// cannot drop out of both runners, and every other file there is an output scenario.
func TestEachScriptHasOneRunner(t *testing.T) {
	all, err := filepath.Glob(filepath.Join("testdata", "script", "*.txtar"))
	if err != nil || len(all) == 0 {
		t.Fatalf("testdata/script lists %d scenarios (%v): UNKNOWN", len(all), err)
	}
	for _, name := range straceScripts {
		if !slices.Contains(all, filepath.Join("testdata", "script", name)) {
			t.Errorf("straceScripts names %s, which testdata/script does not hold", name)
		}
	}
	if output := outputScripts(t); len(output)+len(straceScripts) != len(all) {
		t.Errorf("%d output scenarios and %d strace scenarios of %d files", len(output), len(straceScripts), len(all))
	}
}

// TestCatalogueSchemaDigestAndBuild is the catalogue half of c-contract-output part (2). The
// printed catalogue validates against testdata/script/catalogue.parent.schema.json, the schema of
// legion-cli-catalogue/v1 written from the parent design's definition. contract_digest is the SHA-256 of the contract members, every member
// but contract_digest and build, in the RFC 8785 form that github.com/gowebpki/jcs writes, and
// compat.Decode computes the same digest. build must be the build identity that the binary's own
// build information holds.
func TestCatalogueSchemaDigestAndBuild(t *testing.T) {
	bin := cmdtest.Build(t, "envoy")
	output, err := frameCall(t, bin, "help", "--json")
	if err != nil {
		t.Fatalf("envoy help --json: %v\n%s", err, output)
	}
	compiler := jsonschema.NewCompiler()
	schema, err := compiler.Compile(filepath.Join("testdata", "script", "catalogue.parent.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	document, err := jsonschema.UnmarshalJSON(strings.NewReader(output))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(document); err != nil {
		t.Errorf("envoy help --json does not validate against legion-cli-catalogue/v1: %#v", err)
	}
	if _, err := compat.Decode([]byte(output)); err != nil {
		t.Errorf("envoy help --json: %v", err)
	}
	printed, computed := jcsDigest(t, output)
	if printed != computed {
		t.Errorf("help --json names contract_digest %q; the SHA-256 of the RFC 8785 form (gowebpki/jcs) of its contract members is %q", printed, computed)
	}
	var catalogue struct {
		Build map[string]any `json:"build"`
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(output)))
	if err := decoder.Decode(&catalogue); err != nil {
		t.Fatal(err)
	}
	if want := releaseIdentity(t, bin); !reflect.DeepEqual(catalogue.Build, want) {
		t.Errorf("help --json names build %v; the binary's build information gives %v", catalogue.Build, want)
	}
}

// TestEnvoyCatalogueHoldsNoRemovedCapabilityCheck is c-contract-output part (2)'s sentence on the
// removed capability check for envoy: clikit's catalogue check of envoy's own program reads its
// catalogue and the request templates of its declarations and finds no verdict allowed, denied or
// at-call and no reference to POST /me/capability-checks. The test fails UNKNOWN when the catalogue
// of that program lists no command or no request template (operation, step or client check).
func TestEnvoyCatalogueHoldsNoRemovedCapabilityCheck(t *testing.T) {
	program := newProgram(migration)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	program.Root.SetOut(&stdout)
	program.Root.SetErr(&stderr)
	if exit := program.Run(t.Context(), []string{"help", "--json"}); exit != 0 {
		t.Fatalf("envoy help --json: exit %d, stderr %q", exit, stderr.String())
	}
	var catalogue struct {
		Commands []struct {
			Path      []string          `json:"path"`
			Kind      clikit.Kind       `json:"kind"`
			Operation string            `json:"operation"`
			Steps     []json.RawMessage `json:"steps"`
			Checks    []json.RawMessage `json:"checks"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &catalogue); err != nil {
		t.Fatal(err)
	}
	entries, templates := 0, 0
	for _, command := range catalogue.Commands {
		if command.Kind == clikit.Group || len(command.Path) == 0 || command.Path[0] == "help" || command.Path[0] == "completion" {
			continue
		}
		entries++
		templates += len(command.Steps) + len(command.Checks)
		if command.Operation != "" {
			templates++
		}
	}
	if entries == 0 || templates == 0 {
		t.Fatalf("the check passed a catalogue of %d envoy commands and %d request templates, so it read nothing to refuse: UNKNOWN", entries, templates)
	}
}

func jcsDigest(t *testing.T, catalogue string) (printed, computed string) {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(catalogue), &members); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(members["contract_digest"], &printed); err != nil {
		t.Fatalf("contract_digest: %v", err)
	}
	delete(members, "contract_digest")
	delete(members, "build")
	contract, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := jcs.Transform(contract)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	return printed, hex.EncodeToString(sum[:])
}

func releaseIdentity(t *testing.T, bin string) map[string]any {
	t.Helper()
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	const stamped = "github.com/sjawhar/envoy/internal/buildversion."
	identity := map[string]any{"Tag": "", "Commit": "", "Revision": "", "Modified": false}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			identity["Revision"] = setting.Value
		case "vcs.modified":
			identity["Modified"] = setting.Value == "true"
		case "-ldflags":
			words := strings.Fields(setting.Value)
			for i, word := range words {
				definition, ok := strings.CutPrefix(word, "-X=")
				if !ok && word == "-X" && i+1 < len(words) {
					definition, ok = words[i+1], true
				}
				name, value, found := strings.Cut(strings.TrimPrefix(definition, stamped), "=")
				if !ok || !found || !strings.HasPrefix(definition, stamped) {
					continue
				}
				switch name {
				case "tag":
					identity["Tag"] = value
				case "commit":
					identity["Commit"] = value
				}
			}
		}
	}
	return identity
}
