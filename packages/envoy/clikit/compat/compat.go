// Package compat is the compatibility diff of the command contract of a clikit program
// (dispatch://INFRA-6496/spec#b-r6, spec check c-review-gate parts (1) and (2) of INFRA-3469).
//
// Before the first Go release of a program, CheckTable compares the head's catalogue with the
// program's migration table: each new form that a retired or split row names must be a whole call
// that the head accepts, and the old form of each unchanged row must still be one. After that
// release, Diff compares the catalogue of each supported release with the head's, and lists each
// change by its Key: kind, command path and subject. A breaking change passes only when a row of
// the migration table names its Key. Compare picks the mode, and Verify runs it from a program's
// own test on the program's live catalogue and writes the diff as text for the record and the pull
// request body. Nothing here reads or writes a golden catalogue.
package compat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/clikit"
)

// Catalogue holds the contract facts of a legion-cli-catalogue/v1 document that the diff reads.
type Catalogue struct {
	Schema         string                `json:"schema"`
	Program        string                `json:"program"`
	Commands       []Command             `json:"commands"`
	Migration      []clikit.MigrationRow `json:"migration,omitempty"`
	ContractDigest string                `json:"contract_digest"`
	Build          json.RawMessage       `json:"build,omitempty"`
}

// Command is one command of a catalogue.
type Command struct {
	Path         []string          `json:"path"`
	Kind         clikit.Kind       `json:"kind"`
	Arguments    []clikit.Argument `json:"arguments"`
	Flags        []Flag            `json:"flags"`
	OutputFields []string          `json:"output_fields,omitempty"`
	OutputSchema map[string]any    `json:"output_schema,omitempty"`
	Operation    string            `json:"operation,omitempty"`
	ExitCodes    []clikit.Exit     `json:"exit_codes"`
}

// Flag is one flag of a command, local or inherited.
type Flag struct {
	Name      string   `json:"name"`
	Shorthand string   `json:"shorthand,omitempty"`
	Type      string   `json:"type"`
	Default   string   `json:"default"`
	Required  bool     `json:"required"`
	Values    []string `json:"values,omitempty"`
}

// Decode reads a catalogue that `help --json` printed. It refuses another schema, a catalogue with
// no program name, and a contract_digest that is not the SHA-256 of the RFC 8785 form of the
// catalogue's members other than contract_digest and build.
func Decode(data []byte) (*Catalogue, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, fmt.Errorf("catalogue: %w", err)
	}
	var catalogue Catalogue
	if err := json.Unmarshal(data, &catalogue); err != nil {
		return nil, fmt.Errorf("catalogue: %w", err)
	}
	if catalogue.Schema != clikit.CatalogueSchema {
		return nil, fmt.Errorf("catalogue: schema %q, want %q", catalogue.Schema, clikit.CatalogueSchema)
	}
	if catalogue.Program == "" {
		return nil, fmt.Errorf("catalogue: no program name")
	}
	contract := maps.Clone(members)
	delete(contract, "contract_digest")
	delete(contract, "build")
	encoded, err := json.Marshal(contract)
	if err != nil {
		return nil, fmt.Errorf("catalogue of %s: %w", catalogue.Program, err)
	}
	value := jsontext.Value(encoded)
	if err := value.Canonicalize(); err != nil {
		return nil, fmt.Errorf("catalogue of %s: %w", catalogue.Program, err)
	}
	sum := sha256.Sum256(value)
	if digest := hex.EncodeToString(sum[:]); digest != catalogue.ContractDigest {
		return nil, fmt.Errorf("catalogue of %s: contract_digest %q is not the digest of its contract fields, %s", catalogue.Program, catalogue.ContractDigest, digest)
	}
	return &catalogue, nil
}

// ReadFile decodes the catalogue in a file, such as the catalogue attached to a release.
func ReadFile(path string) (*Catalogue, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Decode(data)
}

// FromProgram runs `help --json` on a program in the process and decodes what it prints. Give it
// a program built for this call: Run prepares the tree and keeps the output streams set here.
func FromProgram(program *clikit.Program) (*Catalogue, error) {
	var stdout, stderr bytes.Buffer
	program.Root.SetOut(&stdout)
	program.Root.SetErr(&stderr)
	if exit := program.Run(context.Background(), []string{"help", "--json"}); exit != clikit.Done {
		return nil, fmt.Errorf("%s help --json exited %d: %s", program.Root.Name(), exit, stderr.String())
	}
	return Decode(stdout.Bytes())
}

// Clone returns a deep copy, a scratch catalogue that a control can change.
func (c *Catalogue) Clone() *Catalogue {
	data, err := json.Marshal(c)
	if err != nil {
		panic(fmt.Sprintf("compat: copy the catalogue of %s: %v", c.Program, err))
	}
	var clone Catalogue
	if err := json.Unmarshal(data, &clone); err != nil {
		panic(fmt.Sprintf("compat: copy the catalogue of %s: %v", c.Program, err))
	}
	return &clone
}

// Command returns the command at a path, given without the program name, or nil.
func (c *Catalogue) Command(path ...string) *Command {
	want := strings.Join(path, " ")
	for i := range c.Commands {
		if strings.Join(c.Commands[i].Path, " ") == want {
			return &c.Commands[i]
		}
	}
	return nil
}

// Flag returns the flag of a command with a long name, or nil.
func (c *Command) Flag(name string) *Flag {
	for i := range c.Flags {
		if c.Flags[i].Name == name {
			return &c.Flags[i]
		}
	}
	return nil
}

// Release is the catalogue that one supported release of the program published.
type Release struct {
	Name      string
	Catalogue *Catalogue
}

// LoadReleases reads the released catalogues of a list of files separated by the operating
// system's list separator, as a CI step that fetched the release assets passes them. An entry
// NAME=PATH names its release; otherwise the file name does. An empty list gives no release.
func LoadReleases(list string) ([]Release, error) {
	var releases []Release
	for _, entry := range filepath.SplitList(list) {
		if entry == "" {
			continue
		}
		name, path, named := strings.Cut(entry, "=")
		if !named {
			name, path = filepath.Base(entry), entry
		}
		catalogue, err := ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("release %s: %w", name, err)
		}
		releases = append(releases, Release{Name: name, Catalogue: catalogue})
	}
	return releases, nil
}
