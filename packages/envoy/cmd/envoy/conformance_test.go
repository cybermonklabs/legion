package main

import (
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestEnvoyConformance(t *testing.T) {
	program := newProgram()
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
	visible, hidden := program.Paths()
	recorder := clitest.NewRecorder(t)
	bin := cmdtest.Build(t, "envoy")
	clitest.Conformance(t, bin, clitest.Case{Commands: visible, Hidden: hidden, Env: []string{"ENVOY_URL=" + recorder.URL()}, Server: recorder, RedactUnknown: true})
	if contacts := recorder.Requests(); len(contacts) != 0 {
		t.Fatalf("conformance made listener requests: %q", contacts)
	}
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
		Path []string `json:"path"`
		Kind string   `json:"kind"`
	}
	if err := json.Unmarshal(doc["commands"], &rows); err != nil || len(rows) == 0 {
		t.Fatalf("no catalogue commands: %v", err)
	}
	var got []string
	for _, row := range rows {
		if row.Kind == "" {
			t.Errorf("catalogue row %v has no kind", row.Path)
		}
		got = append(got, strings.Join(row.Path, " "))
	}
	paths, _ := newProgram().Paths()
	var want []string
	for _, path := range paths {
		want = append(want, strings.Join(path, " "))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("catalogue paths = %v, tree = %v", got, want)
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

func TestAccessorRejectsReadsDuringParsing(t *testing.T) {
	bin := cmdtest.Build(t, "envoy", "testhooks")
	if out, err := frameCall(t, bin, "--help"); err != nil || !strings.Contains(out, "Usage:") {
		t.Fatalf("unplanted help = %q, %v", out, err)
	}
	for _, tc := range []struct {
		stage string
		args  []string
	}{
		{"init", []string{"--help"}},
		{"constructor", []string{"--help"}},
		{"help", []string{"session", "send", "--help"}},
		{"flag-set", []string{"--read-probe", "test"}},
		{"flag-error", []string{"--unknown"}},
		{"args", []string{"unknown"}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			out, err := frameCall(t, bin, append([]string{"--test-read=" + tc.stage}, tc.args...)...)
			exit, failed := err.(*exec.ExitError)
			if out != "" || !failed || !strings.Contains(string(exit.Stderr), "panic: clikit: read of ENVOY_URL before argument parsing ended") {
				t.Fatalf("planted read at %s stdout = %q, error = %v", tc.stage, out, err)
			}
			t.Logf("%s", strings.SplitN(string(exit.Stderr), "\n", 2)[0])
		})
	}
}
