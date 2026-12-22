package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// elementVersions are the two numbers the manifest may give an element: the schema version that
// first reads it and the one that first creates it, each 1 where it names none (numbers).
type elementVersions struct {
	Since          *int `json:"since"`
	CreatableSince *int `json:"creatable_since"`
}

// numbers is the element's since and creatable_since, each 1 where the manifest names none.
func (e elementVersions) numbers() (since, creatableSince int) {
	since, creatableSince = 1, 1
	if e.Since != nil {
		since = *e.Since
	}
	if e.CreatableSince != nil {
		creatableSince = *e.CreatableSince
	}
	return since, creatableSince
}

// manifestElement is a node or a mark of the manifest: its name and its two numbers.
type manifestElement struct {
	elementVersions
	Name string `json:"name"`
}

type manifestAttribute struct {
	elementVersions
	Kind           string                     `json:"kind"`
	Choices        []string                   `json:"choices"`
	ChoiceVersions map[string]elementVersions `json:"choice_versions"`
	Default        json.RawMessage            `json:"default"`
	Server         bool                       `json:"server"`
}

type manifestType struct {
	elementVersions
	Name       string                       `json:"name"`
	Content    string                       `json:"content"`
	Attributes map[string]manifestAttribute `json:"attributes"`
	// Parents are the typed blocks this type stands in, at the end of that block's own content; a
	// type that names none is a block of its own wherever a block stands.
	Parents []string `json:"parents"`
}

// blockManifest is a build's pmdoc/schema/blocks.json.
type blockManifest struct {
	Version int               `json:"version"`
	Nodes   []manifestElement `json:"nodes"`
	Marks   []manifestElement `json:"marks"`
	Types   []manifestType    `json:"types"`
}

func readManifest(t *testing.T, path string) blockManifest {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the block manifest: %v", err)
	}
	var manifest blockManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode the block manifest %s: %v", path, err)
	}
	return manifest
}

// declared is every element the manifest declares, by name: a node or a mark by its own name
// after "node " or "mark ", a typed block by its name, an attribute as <block>.<attribute>, and an
// enum choice as <block>.<attribute>=<choice>.
func (m blockManifest) declared() map[string]elementVersions {
	declared := map[string]elementVersions{}
	for _, node := range m.Nodes {
		declared["node "+node.Name] = node.elementVersions
	}
	for _, mark := range m.Marks {
		declared["mark "+mark.Name] = mark.elementVersions
	}
	for _, typed := range m.Types {
		declared[typed.Name] = typed.elementVersions
		for name, attribute := range typed.Attributes {
			declared[typed.Name+"."+name] = attribute.elementVersions
			for _, choice := range attribute.Choices {
				declared[typed.Name+"."+name+"="+choice] = attribute.ChoiceVersions[choice]
			}
		}
	}
	return declared
}

// creatable is R for the manifest: the highest since among the elements an editor of its version
// may create (creates), by the rule the page states (schemaCreatable in
// packages/dispatch/web/src/features/doc/schema-creatable.ts) and pmdoc.SchemaCreatable computes.
func (m blockManifest) creatable() int {
	creatable := 0
	for _, element := range m.declared() {
		if since, _ := element.numbers(); m.creates(element) {
			creatable = max(creatable, since)
		}
	}
	return creatable
}

// creates reports whether a build of the manifest may create an element of these numbers: one
// whose creatable_since, 1 where the manifest names none, is at most the manifest's version.
func (m blockManifest) creates(element elementVersions) bool {
	_, creatableSince := element.numbers()
	return creatableSince <= m.Version
}

// pageParameters is what a build's page presents when it opens a document socket
// (packages/proof-editor/src/transport.ts, createDocumentConnection): the query its provider's
// websocket carries, and the token its provider authenticates with, which is the schema version
// alone.
type pageParameters struct {
	query url.Values
	token string
	// version is the schema_version the page presents and creatable the schema_creatable, 1 for
	// a page that sends none: every element of a manifest before them has since 1.
	version   int
	creatable int
}

func (p pageParameters) String() string { return "?" + p.query.Encode() + " with token " + p.token }

// page is what a page built with this manifest presents: schema_version, and schema_creatable
// when that build's page sends it.
func (m blockManifest) page(sendsCreatable bool) pageParameters {
	query := url.Values{"schema_version": {strconv.Itoa(m.Version)}}
	creatable := 1
	if sendsCreatable {
		creatable = m.creatable()
		query.Set("schema_creatable", strconv.Itoa(creatable))
	}
	return pageParameters{query: query, token: strconv.Itoa(m.Version), version: m.Version, creatable: creatable}
}

// deploymentPage models the build-owned browser schema plus the creation mode in its HTML.
// A build whose HTML has no mode predates the switch and uses the compiled manifest alone.
func (m blockManifest) deploymentPage(mode string, sendsCreatable bool) pageParameters {
	if mode == "off" {
		for i, typ := range m.Types {
			if typ.Name != "plan_task" {
				continue
			}
			attr, ok := typ.Attributes["pull_request"]
			if ok && m.creates(attr.elementVersions) {
				later := m.Version + 1
				attr.CreatableSince = &later
				m.Types = slices.Clone(m.Types)
				m.Types[i].Attributes = maps.Clone(typ.Attributes)
				m.Types[i].Attributes["pull_request"] = attr
			}
			break
		}
	}
	return m.page(sendsCreatable)
}

func currentBlockManifest(t *testing.T) blockManifest {
	t.Helper()
	return readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
}

func readTaskPullRequestPageMode(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	const marker = `<meta name="dispatch-create-task-pull-request" content="`
	page := process.call(t, http.MethodGet, "/", "", http.StatusOK)
	if _, after, found := strings.Cut(string(page), marker); found {
		if mode, _, closed := strings.Cut(after, `">`); closed {
			return mode
		}
	}
	return ""
}

func schemaAdmissionPageDist(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><html><head></head><body></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
