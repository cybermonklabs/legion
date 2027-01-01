package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/clikit/compat"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestContractOutputScripts runs the c-contract-output scenarios of testdata/script: help_* for
// parts (1) and (2), completion_* for part (3) and output_* for parts (4) and (5).
// help_reads.txtar there is c-contract-reads, which TestContractReads runs.
func TestContractOutputScripts(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "script", "*.txtar"))
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(file string) bool { return filepath.Base(file) == "help_reads.txtar" })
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

// TestCatalogueSchemaDigestAndBuild is the catalogue half of c-contract-output part (2). The
// repository holds no schema file of legion-cli-catalogue/v1, so testdata/script/catalogue.schema.json
// is the schema that clikit's catalogue types declare, closed to other members. compat.Decode
// recomputes contract_digest over the RFC 8785 form of the contract members, and build must be
// the build identity that the binary's own build information holds.
func TestCatalogueSchemaDigestAndBuild(t *testing.T) {
	bin := cmdtest.Build(t, "envoy")
	output, err := frameCall(t, bin, "help", "--json")
	if err != nil {
		t.Fatalf("envoy help --json: %v\n%s", err, output)
	}
	compiler := jsonschema.NewCompiler()
	schema, err := compiler.Compile(filepath.Join("testdata", "script", "catalogue.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	document, err := jsonschema.UnmarshalJSON(strings.NewReader(output))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(document); err != nil {
		t.Errorf("envoy help --json does not validate against legion-cli-catalogue/v1: %v", err)
	}
	if _, err := compat.Decode([]byte(output)); err != nil {
		t.Errorf("envoy help --json: %v", err)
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
