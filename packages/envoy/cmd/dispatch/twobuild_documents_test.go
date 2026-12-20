//go:build twobuild

// The stored-document half of the two-build suite: each build reading, editing and keeping the
// references of the other's documents, over the API and the document socket, the list of terms
// of The Spec that this build reads after the other build's moves, and what the previous build
// writes to a document this build deleted and leaves of its asks (twobuild_harness_test.go holds
// the harness both halves start their builds with).

package main

// The two-build suite's stored-document half reads this tree's side of what each build holds
// (documentSides, whose tree is ../../internal/dispatch); the previous build's side is the copy
// packages/envoy/scripts/build-dispatch-build.sh writes outside the checkout.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/heavybodies"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── stored documents ─────────────────────────────────────────────────────

// referenceServerURL is DISPATCH_SERVER_URL for the document rows: the origin the reference
// fixtures' dashboard links name (text/testdata), so both builds read those links as references.
const referenceServerURL = "https://dispatch.test"

// referenceEnv is what both builds' processes start with in the document rows, and a restart of
// either takes again: DISPATCH_SERVER_URL at referenceServerURL.
func referenceEnv() map[string]string {
	return map[string]string{"DISPATCH_SERVER_URL": referenceServerURL}
}

// documentSide is one build as a writer or a reader of documents: its process, the corpus and
// reference fixtures of its own tree, its block manifest, and what its page presents on a
// document socket.
type documentSide struct {
	name     string
	process  *dispatchProcess
	corpus   string
	fixtures string
	manifest blockManifest
	page     pageParameters
}

// documentSides is the previous build's side and the current build's, each from its own tree.
func (b *twoBuilds) documentSides(t *testing.T) []documentSide {
	t.Helper()
	tree := filepath.Join("..", "..", "internal", "dispatch")
	previousManifest := readManifest(t, b.build.path("pmdoc", "schema", "blocks.json"))
	currentManifest := readManifest(t, filepath.Join(tree, "pmdoc", "schema", "blocks.json"))
	return []documentSide{
		{
			name:     b.buildName(b.previous()),
			process:  b.previous(),
			corpus:   b.build.path("pmdoc", "testdata", "corpus"),
			fixtures: b.build.path("text", "testdata"),
			manifest: previousManifest,
			page:     previousManifest.page(pageSendsCreatable(t, b.build.path("web"))),
		},
		{
			name:     b.buildName(b.current()),
			process:  b.current(),
			corpus:   filepath.Join(tree, "pmdoc", "testdata", "corpus"),
			fixtures: filepath.Join(tree, "text", "testdata"),
			manifest: currentManifest,
			// The current page sends schema_creatable (packages/proof-editor/src/transport.ts, createDocumentConnection).
			page: currentManifest.page(true),
		},
	}
}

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

// manifestElement is a node or a mark of the manifest: its name and its two numbers, and for a
// node the numbers of each attribute it gives versions of its own (attribute_versions: the image's
// link and link title, from manifest version 20 on).
type manifestElement struct {
	elementVersions
	Name              string                     `json:"name"`
	AttributeVersions map[string]elementVersions `json:"attribute_versions"`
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
// after "node " or "mark ", a node's attribute as "node <node>.<attribute>", a typed block by its
// name, an attribute as <block>.<attribute>, and an enum choice as <block>.<attribute>=<choice>.
func (m blockManifest) declared() map[string]elementVersions {
	declared := map[string]elementVersions{}
	for _, node := range m.Nodes {
		declared["node "+node.Name] = node.elementVersions
		for name, versions := range node.AttributeVersions {
			declared["node "+node.Name+"."+name] = versions
		}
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
	// sendsCreatable is whether the page sends schema_creatable at all.
	version        int
	creatable      int
	sendsCreatable bool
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
	return pageParameters{query: query, token: strconv.Itoa(m.Version), version: m.Version, creatable: creatable, sendsCreatable: sendsCreatable}
}

// refusesAPageWithoutCreatable reports whether a build of this manifest holds read-only a page
// that sends no schema_creatable (docs' schemaPageOf): a build whose manifest gives a node's
// attributes versions of their own (attribute_versions, from manifest version 20 on), the first
// to carry that rule. An earlier build counts such a page as creating up to 1. A readable element
// stays in every later manifest, so every build after the first that carries the rule declares
// such an attribute too.
func (m blockManifest) refusesAPageWithoutCreatable() bool {
	return slices.ContainsFunc(m.Nodes, func(node manifestElement) bool { return len(node.AttributeVersions) > 0 })
}

// pageSendsCreatable reports whether a built web app's scripts name schema_creatable, the
// parameter a page sends from the build that adds the fleet columns on. A page of a build that
// predates them sends schema_version alone.
func pageSendsCreatable(t *testing.T, web string) bool {
	t.Helper()
	scripts, err := filepath.Glob(filepath.Join(web, "assets", "*.js"))
	if err != nil || len(scripts) == 0 {
		t.Fatalf("the previous build's web app at %s holds no assets/*.js: %v", web, err)
	}
	for _, script := range scripts {
		raw, err := os.ReadFile(script)
		if err != nil {
			t.Fatalf("read %s: %v", script, err)
		}
		if bytes.Contains(raw, []byte("schema_creatable")) {
			return true
		}
	}
	return false
}

// createDocument creates an issue in project whose spec is markdown, through p, and returns its key
// and its spec's id. It is forced past the duplicate check: the rows create many issues of one
// shape on purpose.
func createDocument(t *testing.T, p *dispatchProcess, project, title, markdown string) (string, string) {
	t.Helper()
	created := p.call(t, http.MethodPost, "/api/v1/issues",
		jsonBody(t, map[string]any{"project": project, "title": title, "spec": markdown, "force": true}), http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the document %q: %v: %s", title, err, created)
	}
	return issue.Key, issue.PrimaryArtifactID
}

// appendParagraph appends paragraph at the end of the document through p, an edit that versions
// the document in the request's own transaction.
func appendParagraph(t *testing.T, p *dispatchProcess, artifactID, paragraph string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", paragraphEdit(t, paragraph), http.StatusOK)
}

// paragraphEdit is the body of an edit that appends paragraph at the end of a document.
func paragraphEdit(t *testing.T, paragraph string) string {
	t.Helper()
	return jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": paragraph + "\n"}}})
}

// withParagraph is render with paragraph appended as the document's last block.
func withParagraph(render, paragraph string) string {
	switch {
	case render == "":
		return paragraph + "\n"
	case strings.HasSuffix(render, "\n"):
		return render + "\n" + paragraph + "\n"
	default:
		return render + "\n\n" + paragraph + "\n"
	}
}

// The Hocuspocus frames a document socket's admission is read from (ygo provider/websocket), and
// the sync frame that carries a y-protocols sync message.
const (
	hocuspocusSync          = 0
	hocuspocusAuth          = 2
	hocuspocusAuthToken     = 0
	hocuspocusAuthDenied    = 1
	hocuspocusAuthenticated = 2
	// writableScope is the scope an Authenticated frame names for a socket that may write, and
	// readOnlyScope the one it names for a socket that may not.
	writableScope = "read-write"
	readOnlyScope = "readonly"
)

// fleetNumbers are the numbers the document socket's admission reads off the live registry rows
// (docs.readSchemaFleet): the lowest schema_version and the highest schema_creatable among the
// live server processes. A process of a build that predates those columns registers neither, and
// the zeros its row holds are what it counts as, so one live process of such a build puts the
// lowest version at 0. live is how many live rows the numbers were read from.
type fleetNumbers struct {
	minVersion, maxCreatable int
	live                     int
}

// fleet reads the live rows' numbers now. It fails when the registry holds no live row: the
// processes a row of this suite started are in it, and numbers read off an empty registry would
// say every page is read-only for a reason no build has.
func (b *twoBuilds) fleet(t *testing.T) fleetNumbers {
	t.Helper()
	var numbers fleetNumbers
	if err := b.database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(min(schema_version), 0), coalesce(max(schema_creatable), 0)
		from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)`,
		processes.LiveWindow.Seconds()).Scan(&numbers.live, &numbers.minVersion, &numbers.maxCreatable); err != nil {
		t.Fatalf("read the live fleet's schema numbers: %v", err)
	}
	if numbers.live == 0 {
		t.Fatal("the registry holds no live server process, so there is no fleet to admit a page by")
	}
	return numbers
}

// admittedScope is the scope reader admits a socket with writer's page parameters in, by the rule
// the page admission states (docs.schemaFleet.admits): the page creates no more than every live
// process reads and no more than the highest any of them creates, and it reads at least what they
// create and what the document holds. fleet is what those live processes register. The document
// is one the writer created, so the highest since it holds is at most the writer's own schema
// version.
//
// While a process of a build that predates the fleet columns is live, the lowest version in the
// fleet is 0, which no page's schema_creatable is at or under, so a reader of this build admits
// every page read-only until that process is gone.
//
// A reader that predates the admission - its manifest names no nodes - knows no fleet: it
// compares the page's token, which is the page's schema version alone, with its own version, and
// answers read-only when they differ (the socket's token in
// packages/proof-editor/src/transport.ts, createDocumentConnection).
// So a release that raises the manifest version makes every page of the newer build read-only on
// a process of the older one until the older build is gone, whatever the elements are creatable
// from.
//
// A page that sends no schema_creatable is admitted by the rule of the process that admits it: a
// reader that holds such a page read-only (blockManifest.refusesAPageWithoutCreatable, this tree's
// build and every build after it) answers read-only whatever the fleet, and an earlier reader
// counts the page as creating up to 1 (pageParameters.creatable).
func admittedScope(writer, reader documentSide, fleet fleetNumbers) string {
	if len(reader.manifest.Nodes) == 0 {
		if writer.page.token == strconv.Itoa(reader.manifest.Version) {
			return writableScope
		}
		return readOnlyScope
	}
	if !writer.page.sendsCreatable && reader.manifest.refusesAPageWithoutCreatable() {
		return readOnlyScope
	}
	if writer.page.creatable <= min(fleet.minVersion, fleet.maxCreatable) &&
		writer.page.version >= max(fleet.maxCreatable, writer.manifest.Version) {
		return writableScope
	}
	return readOnlyScope
}

// documentSocket is a document socket as a page's provider holds it: authenticated with the
// page's token, reading every frame the room sends until the connection ends. answered closes once
// the room has sent its first sync step 2, its answer to a sync step 1 (awaitRoomAnswer).
type documentSocket struct {
	artifactID string
	scope      string
	connection *gws.Conn
	answered   chan struct{}
	ended      chan struct{}
	endErr     error
}

// openDocumentSocket opens server's socket for the document with page's parameters, authenticates
// as the page's provider does, and returns once the server has answered with the socket's scope.
func openDocumentSocket(t *testing.T, server *dispatchProcess, artifactID string, page pageParameters) *documentSocket {
	t.Helper()
	address := "ws://127.0.0.1:" + strconv.Itoa(server.port) + "/ws/doc/" + artifactID + "?" + page.query.Encode()
	connection, response, err := gws.DefaultDialer.Dial(address, http.Header{"X-Dispatch-User": {dispatchTestLogin}})
	if err != nil {
		status := 0
		var body []byte
		if response != nil {
			status = response.StatusCode
			body, _ = io.ReadAll(response.Body)
		}
		t.Fatalf("open the document socket %s: status %d %s: %v", address, status, body, err)
	}
	socket := &documentSocket{artifactID: artifactID, connection: connection, answered: make(chan struct{}), ended: make(chan struct{})}
	t.Cleanup(func() {
		_ = connection.Close()
		<-socket.ended
	})
	auth := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(hocuspocusAuth)
		encoder.WriteVarUint(hocuspocusAuthToken)
		encoder.WriteVarString(page.token)
	})
	if err := connection.WriteMessage(gws.BinaryMessage, auth); err != nil {
		t.Fatalf("authenticate the document socket: %v", err)
	}
	scopes := make(chan string, 1)
	// read counts the messages the socket has read, which the wait for the answer names when it
	// gives up: none, or messages of other kinds than the answer.
	var read atomic.Int64
	go func() {
		roomAnswered := false
		defer close(socket.ended)
		for {
			_, message, err := connection.ReadMessage()
			if err != nil {
				socket.endErr = err
				return
			}
			read.Add(1)
			decoder := encoding.NewDecoder(message)
			if _, err := decoder.ReadVarString(); err != nil {
				continue
			}
			kind, err := decoder.ReadVarUint()
			if err != nil {
				continue
			}
			if kind == hocuspocusSync {
				if step, _, err := ygsync.ReadSyncMessage(decoder.RemainingBytes()); err == nil && step == ygsync.MsgSyncStep2 && !roomAnswered {
					roomAnswered = true
					close(socket.answered)
				}
				continue
			}
			if kind != hocuspocusAuth {
				continue
			}
			answer, err := decoder.ReadVarUint()
			if err != nil {
				continue
			}
			text, _ := decoder.ReadVarString()
			switch answer {
			case hocuspocusAuthenticated:
				text = "scope " + text
			case hocuspocusAuthDenied:
				text = "denied: " + text
			default:
				continue
			}
			select {
			case scopes <- text:
			default:
			}
		}
	}()
	answer := testwait.Until(t, "the server to answer the document socket's authentication for "+artifactID, func() (string, bool) {
		select {
		case answer := <-scopes:
			return answer, true
		case <-socket.ended:
			t.Fatalf("the document socket for %s closed before the server answered its authentication: %v", artifactID, socket.endErr)
		default:
		}
		return fmt.Sprintf("no answer to the authentication among the %d messages the socket has read, and the socket is open", read.Load()), false
	})
	socket.scope = strings.TrimPrefix(answer, "scope ")
	return socket
}

// awaitRoomAnswer sends the socket's room a sync step 1 naming no state, as a page's provider does
// once its socket is authenticated, and waits for the room's sync step 2 in answer: the room has
// then loaded the document and serves the socket, so a close the server makes as it loads the room
// or takes the socket's first frames has come before it. It fails the test when the socket closes
// before the answer.
func (s *documentSocket) awaitRoomAnswer(t *testing.T) {
	t.Helper()
	ask := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(s.artifactID)
		encoder.WriteVarUint(hocuspocusSync)
		encoder.WriteRaw(ygsync.EncodeSyncStep1(crdt.New()))
	})
	if err := s.connection.WriteMessage(gws.BinaryMessage, ask); err != nil {
		t.Fatalf("send the room of document %s a sync step 1: %v", s.artifactID, err)
	}
	testwait.Until(t, "the room of document "+s.artifactID+" to answer the socket's sync step 1", func() (string, bool) {
		select {
		case <-s.answered:
			return "answered", true
		default:
		}
		if s.closed() {
			t.Fatalf("the socket for document %s closed before its room answered its sync step 1: %v", s.artifactID, s.endErr)
		}
		return "no sync step 2 from the room yet, and the socket is open", false
	})
}

func (s *documentSocket) closed() bool {
	select {
	case <-s.ended:
		return true
	default:
		return false
	}
}

// corpusFiles is every markdown file of a corpus directory, by name.
func corpusFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the corpus %s: %v", dir, err)
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") {
			files = append(files, entry.Name())
		}
	}
	if len(files) == 0 {
		t.Fatalf("the corpus %s holds no markdown file", dir)
	}
	return files
}

// A document either build wrote reads and edits on the other. For each writer X and each file of
// X's own corpus: a document created on X and settled answers /text on Y and takes an append edit
// there, and X then renders it as its first render with the appended paragraph after it; on Y, a
// document socket opened with X's page parameters is admitted writable, its room answers its sync
// step 1, and it is still open once every socket's room has answered. A version X wrote holding
// every typed block X creates and Y reads is approved, the answer to its ask block makes Y write
// the next version, and the approval is carried to it: Y's version keeps each block X wrote, those
// Y reads but does not create yet included (typedBlocksMarkdown). A body holding every reference
// form of X's text/testdata that Y's own table holds too keeps its refs rows after Y rewrites it,
// but for the edges a Y from before the unknown-kind guard drops and the rows D10's grammar change
// makes Y add, each of which it logs (requireRefsKept); a body holding the forms only X's table
// holds has every row X wrote back, its blocks' edges included, within two block-index intervals
// of Y's rewrite (requireWriterOnlyReferencesBack). Where Y reads no tab address and X does, each
// trigger that owes X a document Y re-indexed is shown needed on its own: a version Y writes, Y's
// rebuild-refs' delete from refs, and Y's block index's delete from
// block_refs (requireEachTriggerOwesTheDocument), a row that stops and restarts both processes and
// so runs last.
func TestTwoBuildsReadAndEditEachOthersDocuments(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// Finish the shared lane template before taking the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	env := referenceEnv()
	builds.startPrevious(t, env)
	builds.startCurrent(t, env)
	sides := builds.documentSides(t)
	for index, writer := range sides {
		reader := sides[1-index]
		t.Run(writer.name+" writes, "+reader.name+" reads", func(t *testing.T) {
			project := uniqueProjectKey(t, "DOC")
			writer.process.createProject(t, project, "Two builds")
			t.Run("corpus", func(t *testing.T) {
				requireCorpusCrossesBuilds(t, builds, writer, reader, project)
			})
			t.Run("approval carry", func(t *testing.T) {
				requireApprovalCarriedAcrossBuilds(t, writer, reader, project)
			})
			t.Run("references", func(t *testing.T) {
				requireReferencesKeptAcrossBuilds(t, builds, writer, reader, project)
			})
		})
	}
}

// readsLinkedImages reports whether a build of this manifest reads a link around a whole image as
// the image's link and link title: a manifest that gives the image node's link a version of its own
// (attribute_versions, from manifest version 20 on). A build before it reads the image alone, and
// drops the link from what it writes, as it does on every write.
func (m blockManifest) readsLinkedImages() bool {
	return slices.ContainsFunc(m.Nodes, func(node manifestElement) bool {
		_, declared := node.AttributeVersions["link"]
		return node.Name == "image" && declared
	})
}

// linkedImagesCorpus is the corpus file of linked images (pmdoc/testdata/corpus), which the corpus
// row leaves out where the reader does not read linked images (requireCorpusCrossesBuilds):
// TestTheReleaseBeforeEditsADocumentHoldingALinkedImage holds what such a reader keeps.
const linkedImagesCorpus = "linked-images.md"

// A document this build wrote holding a linked image is read, edited and settled by the previous
// build with no error, and this build reads it again. A previous
// build before linked images reads the image alone: it renders and settles the document with its
// own pmdoc, which drops the image's link and link title, as it does on every write, so the row
// holds every other byte - the paragraph around the image, a plain image beside it, and the
// paragraph it appended - and the linked image either kept or read as the image alone. A previous
// build that reads linked images (the same-build pairing, or any later release) keeps the link,
// and the row holds every byte.
func TestTheReleaseBeforeEditsADocumentHoldingALinkedImage(t *testing.T) {
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	sides := builds.documentSides(t)
	previous, current := sides[0], sides[1]
	project := uniqueProjectKey(t, "LIM")
	current.process.createProject(t, project, "Linked images across two builds")
	const (
		linked   = `[![x](i.png "t")](https://u.com "lt")`
		unlinked = `![x](i.png "t")`
		markdown = "# Linked images\n\nBefore " + linked + " after.\n\nA plain ![y](j.png) picture.\n"
	)
	// asTheImageAlone is text with the linked image read as the image alone, as a build before
	// linked images writes it.
	asTheImageAlone := func(text string) string { return strings.ReplaceAll(text, linked, unlinked) }
	_, artifactID := createDocument(t, current.process, project, "A linked image", markdown)
	first := current.process.documentText(t, artifactID)
	if !strings.Contains(first, linked) {
		t.Fatalf("the %s stored %q as %q, which does not hold the linked image %q", current.name, markdown, first, linked)
	}
	keepsTheLink := previous.manifest.readsLinkedImages()

	read := previous.process.documentText(t, artifactID)
	if (keepsTheLink && read != first) || asTheImageAlone(read) != asTheImageAlone(first) {
		t.Errorf("the %s reads the document as\n%q\nwant the %s's\n%q (the linked image may read as the image alone: %t)",
			previous.name, read, current.name, first, !keepsTheLink)
	}
	paragraph := "Appended on the " + previous.name + "."
	appendParagraph(t, previous.process, artifactID, paragraph)
	waitForSettled(t, builds, artifactID)

	got, want := current.process.documentText(t, artifactID), withParagraph(first, paragraph)
	if (keepsTheLink && got != want) || asTheImageAlone(got) != asTheImageAlone(want) {
		t.Errorf("after the %s appended a paragraph and the document settled, the %s renders\n%q\nwant its first render with the paragraph after it\n%q (the linked image may read as the image alone: %t)",
			previous.name, current.name, got, want, !keepsTheLink)
	}
	t.Logf("the %s read, edited and settled the document; the %s reads it back with the link %s",
		previous.name, current.name, map[bool]string{true: "kept", false: "dropped"}[strings.Contains(got, linked)])
}

// A move that the previous build makes changes no definition of the list of terms of The Spec
// that this build reads. The previous build knows no root of The Spec: its move takes no lock of a
// list and writes the issue and its events alone. This build orders each definition of a root's
// list by when it joined the list, the later of its approval and the event of the move that
// brought it under the root, and both builds write that event (api/spec_terms.go,
// approvedSpecTexts). The row: through this build the person approves lease outside the root
// first, then another definition under the root; the previous build then moves the first issue
// under the root, and moves the keeper to a level inside the root. This build's list keeps the
// definition approved under the root, and its read of the moved issue names that definition.
func TestAMoveByThePreviousBuildChangesNoDefinitionOfTheListOfTerms(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	project := uniqueProjectKey(t, "XST")
	root := project + "-1"
	builds.startPrevious(t, nil)
	builds.startCurrent(t, map[string]string{"DISPATCH_SPEC_ROOTS": root})
	current, previous := builds.current(), builds.previous()
	current.createProject(t, project, "The list of terms across two builds")
	if key, _ := createDocument(t, current, project, "The root of the written account", "# The Spec\n\nThe design of the written account.\n"); key != root {
		t.Fatalf("the first issue of %s is %s, want %s", project, key, root)
	}
	move := func(p *dispatchProcess, issue, parent string) {
		t.Helper()
		p.call(t, http.MethodPatch, "/api/v1/issues/"+issue, jsonBody(t, map[string]any{"parent": parent}), http.StatusOK)
	}
	approve := func(artifactID string) {
		t.Helper()
		current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	}
	const (
		earlierLease = "The time for which one session holds one work unit."
		listedLease  = "The right of one session to one work unit for a time."
	)
	level, _ := createDocument(t, current, project, "A level under the root", "# Level\n\nA level of the written account.\n")
	move(current, level, root)
	earlier, earlierID := createDocument(t, current, project, "Defines lease outside the root, first", "# Spec\n\n## Terms\n\n- **lease**: "+earlierLease+"\n")
	approve(earlierID)
	keeper, keeperID := createDocument(t, current, project, "Defines lease under the root", "# Spec\n\n## Terms\n\n- **lease**: "+listedLease+"\n")
	move(current, keeper, root)
	approve(keeperID)

	move(previous, earlier, root)
	move(previous, keeper, level)

	type specForm struct {
		Terms    []struct{ Term, Definition, Issue string } `json:"terms"`
		Findings []struct{ Rule, Detail string }            `json:"findings"`
	}
	var read specForm
	getJSON(t, current, "/api/v1/artifacts/"+keeperID+"/spec-form", &read)
	if len(read.Terms) != 1 || read.Terms[0].Term != "lease" || read.Terms[0].Issue != keeper || read.Terms[0].Definition != listedLease {
		t.Errorf("after the %s moved %s under %s and %s under %s, the current build's list is %+v; want lease once, from %s: %q",
			builds.previousName(), earlier, root, keeper, level, read.Terms, keeper, listedLease)
	}
	var moved specForm
	getJSON(t, current, "/api/v1/artifacts/"+earlierID+"/spec-form", &moved)
	if want := "spec.md version 1 of " + keeper + " already defines this term."; len(moved.Findings) != 1 || moved.Findings[0].Rule != "term-second-definition" ||
		!strings.HasPrefix(moved.Findings[0].Detail, want) {
		t.Errorf("the current build's read of %s, which the %s moved under the root, has findings %+v; want one term-second-definition that starts %q",
			earlier, builds.previousName(), moved.Findings, want)
	}
}

// corpusSkipped are the corpus files this row leaves out, each with why. A corpus file is
// markdown for the parsers' fixtures, which a server does not have to be able to store.
var corpusSkipped = map[string]string{
	"requirements-tasks-and-checks.md":               "its plan tasks and checks point at blocks of a document no project this row creates holds, and a stored block pointer is held to a block the database has (CheckBlockPointers)",
	"task-form-typed-check.md":                       "its check points at a block of a document no project this row creates holds, and a stored block pointer is held to a block the database has (CheckBlockPointers)",
	"task-form-typed-plan_task.md":                   "its plan task points at a block of a document no project this row creates holds, and a stored block pointer is held to a block the database has (CheckBlockPointers)",
	"ask-opening-with-a-list.md":                     "its ask writes its options and no question, which a whole write refuses, whichever build takes it (pmdoc.AskWrittenContentError)",
	"footnote-definition-ask-opening-with-a-list.md": "its ask writes its options and no question, which a whole write refuses, whichever build takes it (pmdoc.AskWrittenContentError)",
}

// corpusSkips reports whether this row leaves a corpus document out: by name, for the five
// above, or by what the document HOLDS, for the one class a name cannot be trusted for. A
// document carrying U+0000 is refused by either build at the create (NUL_CHARACTER, decodeJSON),
// and the corpus gains such documents as the parsers gain fixtures, so this reads the markdown
// rather than its file name: a fixture added under any name is covered, and one named nul-
// something that holds no NUL is written through both builds like any other.
func corpusSkips(file string, markdown []byte) bool {
	if _, skipped := corpusSkipped[file]; skipped {
		return true
	}
	return bytes.ContainsRune(markdown, 0)
}

// corpusSkippedWhereTheReaderLacksTheFix are the corpus files this row leaves out only where this
// build writes and the previous build reads, and only while the previous build's own corpus does
// not hold the file, each with why. A previous build whose corpus holds the file carries the fix
// the file tests, so the next release's run writes the file through both builds again, with no
// edit here.
var corpusSkippedWhereTheReaderLacksTheFix = map[string]string{
	"hard-breaks-before-inline-html.md": "the previous build writes a hard break before HTML that opens a block at the start of a line in a form that Go's reader refuses, the defect this build fixes, so its edit cannot keep this build's bytes for those blocks",
	"writer-spellings.md":               "the previous build writes a link title's, a code span's and a code language's line breaks, front matter and HTML values as their text stands, the defect this build fixes, so its edit cannot keep this build's bytes for those blocks",
}

// skipsWhereTheReaderLacksTheFix is the reason this row leaves file out of the pairing of writer
// and reader (corpusSkippedWhereTheReaderLacksTheFix), and whether it does.
func skipsWhereTheReaderLacksTheFix(t *testing.T, builds *twoBuilds, writer, reader documentSide, file string) (string, bool) {
	t.Helper()
	reason, listed := corpusSkippedWhereTheReaderLacksTheFix[file]
	if !listed || writer.process != builds.current() {
		return "", false
	}
	switch _, err := os.Stat(filepath.Join(reader.corpus, file)); {
	case err == nil:
		return "", false
	case errors.Is(err, fs.ErrNotExist):
		return reason, true
	default:
		t.Fatalf("read %s in the %s's corpus: %v", file, reader.name, err)
		return "", false
	}
}

// requireCorpusCrossesBuilds creates every corpus document of the writer's on the writer, then
// waits for each to settle before any build reads it: while two builds serve, an ask block's state
// reaches its markdown at its document's settlement alone, which keeps it in step with the ask's
// row for the earlier build's pages (docs' rollWindowAskAttributes), since this build gives a
// server attribute no written default (pmdoc's writtenDefault) and the earlier build writes the
// default `state="open"` into every ask block it renders. So the writer's first render, taken once
// the document has settled, is the document as the roll window keeps it, and the reader's append
// changes nothing else in it. The documents are all created before the first wait, so their
// settle delays run together.
func requireCorpusCrossesBuilds(t *testing.T, builds *twoBuilds, writer, reader documentSide, project string) {
	fleet := builds.fleet(t)
	type corpusDocument struct{ file, artifactID string }
	var created []corpusDocument
	files := corpusFiles(t, writer.corpus)
	for _, file := range files {
		markdown, err := os.ReadFile(filepath.Join(writer.corpus, file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if corpusSkips(file, markdown) || (file == linkedImagesCorpus && !reader.manifest.readsLinkedImages()) {
			continue
		}
		if reason, skipped := skipsWhereTheReaderLacksTheFix(t, builds, writer, reader, file); skipped {
			t.Logf("%s: left out where the %s writes and the %s reads: %s", file, writer.name, reader.name, reason)
			continue
		}
		_, artifactID := createDocument(t, writer.process, project, "Corpus "+file, string(markdown))
		created = append(created, corpusDocument{file: file, artifactID: artifactID})
	}
	for _, document := range created {
		waitForSettlementOwed(t, builds.database, document.artifactID, false)
	}
	var sockets []*documentSocket
	for _, document := range created {
		file, artifactID := document.file, document.artifactID
		first := writer.process.documentText(t, artifactID)
		reader.process.documentText(t, artifactID)

		paragraph := "Appended on the " + reader.name + " to " + file + "."
		appendParagraph(t, reader.process, artifactID, paragraph)
		if got, want := writer.process.documentText(t, artifactID), withParagraph(first, paragraph); got != want {
			t.Errorf("%s: after the %s appended a paragraph, the %s renders\n%q\nwant its first render with the paragraph after it\n%q",
				file, reader.name, writer.name, got, want)
		}

		socket := openDocumentSocket(t, reader.process, artifactID, writer.page)
		if want := admittedScope(writer, reader, fleet); socket.scope != want {
			t.Errorf("%s: the %s admits a socket with the %s page's parameters (%s) as %q, want %q",
				file, reader.name, writer.name, writer.page, socket.scope, want)
		}
		sockets = append(sockets, socket)
	}
	// A close the server makes as it loads a socket's room, or as it takes the socket's first
	// frames, comes before the room's answer to the socket's sync step 1, so once every room has
	// answered, a socket still open was not closed on its admission. A close on a server timer after
	// that (the re-check of the writable sockets against the live fleet, every
	// processes.LiveWindow) is twobuild_transition_test.go's row, which waits a whole re-check out.
	for _, socket := range sockets {
		socket.awaitRoomAnswer(t)
	}
	for _, socket := range sockets {
		if socket.closed() {
			t.Errorf("the %s closed the socket it admitted for document %s: %v", reader.name, socket.artifactID, socket.endErr)
		}
	}
	t.Logf("%d corpus documents of the %s read, took an edit and kept a socket open on the %s, admitted %s by a fleet reading version %d and creating up to %d",
		len(files), writer.name, reader.name, admittedScope(writer, reader, fleet), fleet.minVersion, fleet.maxCreatable)
}

// typedBlockID is the block id the typed-block document gives each typed block: tb-<type name>.
func typedBlockID(name string) string { return "tb-" + name }

// typedBlocksMarkdown is a document holding one block of every typed block the writer creates and
// the reader reads (writerCreatesReaderReads), each with its id and every attribute the writer
// creates and the reader reads that a writer sets at its default. The reader's build reads the
// document and writes its next version when it takes the answer to an ask block. An ask block
// (the ask type) is given two choices, First and Second. A build creates an element its manifest
// declares at a creatable_since no later than the manifest's version, and reads one its manifest
// declares at a since no later than that version, so what is written is read off both manifests,
// whichever commit each build is.
//
// An element the reader reads but does not create yet is written too. A build refuses a write that
// creates an element it reads but does not create yet, and not a write that keeps such an element
// the document already holds (pmdoc's refuseUncreatable), so the reader's next version keeps what
// the writer wrote. That is the order of releases this row exists for, where one release reads an
// element before the next creates it: a build reads the decision and the reading at its version V
// and creates them from V+1, so a writer at V+1 writes them for a reader at V. An element the
// writer does not create, or the reader does not read, is left out: the writer would refuse the
// create, or the reader could not read the document at all, which is the point of the manifest's
// own staging tests and not of this row.
//
// Where each block stands is the manifest's to say. A type that names no parents is a block of
// the document's own, in manifest order. A type that names parents, as the reading names the
// decision and the ask, stands only at the end of a block of one of them, so it is written there:
// in the block of the first of its parents the document writes, after that block's own content,
// in manifest order among that parent's other such types. A parent's fence is one colon longer
// than the longest fence inside it, which is how markdown closes the inner block before the outer
// one. A type none of whose parents the document writes fails the test, as does one the document
// reaches through no block of its own. So a document of types that name no parents, as every
// manifest before the reading's is, is each type's three-colon block in manifest order, under the
// document's heading.
func typedBlocksMarkdown(t *testing.T, writer, reader blockManifest) string {
	t.Helper()
	byWriter, byReader := writer.declared(), reader.declared()
	// writerCreatesReaderReads is the rule above, for an element by its name in
	// blockManifest.declared.
	writerCreatesReaderReads := func(name string) bool {
		writing, writerDeclares := byWriter[name]
		reading, readerDeclares := byReader[name]
		since, _ := reading.numbers()
		return writerDeclares && readerDeclares && writer.creates(writing) && since <= reader.Version
	}
	var written []manifestType
	for _, typed := range writer.Types {
		if writerCreatesReaderReads(typed.Name) {
			written = append(written, typed)
		}
	}
	// own are the types written as blocks of the document's own, and inside the types written at
	// the end of each parent's block.
	var own []manifestType
	inside := map[string][]manifestType{}
	for _, typed := range written {
		if len(typed.Parents) == 0 {
			own = append(own, typed)
			continue
		}
		at := slices.IndexFunc(typed.Parents, writerCreatesReaderReads)
		if at < 0 {
			t.Fatalf("the %s block stands only at the end of a block of %q, none of which the writer (version %d) creates and the reader (version %d) reads; teach typedBlocksMarkdown where to write it", typed.Name, typed.Parents, writer.Version, reader.Version)
		}
		inside[typed.Parents[at]] = append(inside[typed.Parents[at]], typed)
	}
	placed := 0
	// block is typed's block, the blocks inside it included, and the length of its fence.
	var block func(typed manifestType) (string, int)
	block = func(typed manifestType) (string, int) {
		placed++
		attributes := []string{"#" + typedBlockID(typed.Name)}
		for _, name := range slices.Sorted(maps.Keys(typed.Attributes)) {
			attribute := typed.Attributes[name]
			if attribute.Server || len(attribute.Default) == 0 || !writerCreatesReaderReads(typed.Name+"."+name) {
				continue
			}
			var value any
			if err := json.Unmarshal(attribute.Default, &value); err != nil {
				t.Fatalf("decode the default of %s.%s: %v", typed.Name, name, err)
			}
			switch value := value.(type) {
			case string:
				if value == "" {
					attributes = append(attributes, name)
				} else {
					attributes = append(attributes, fmt.Sprintf("%s=%q", name, value))
				}
			case bool:
				attributes = append(attributes, fmt.Sprintf("%s=%q", name, strconv.FormatBool(value)))
			default:
				t.Fatalf("the harness writes no %T default, as %s.%s has; teach typedBlocksMarkdown to write it", value, typed.Name, name)
			}
		}
		var content []string
		for _, token := range strings.Fields(typed.Content) {
			switch strings.TrimRight(token, "+*?") {
			case "block", "paragraph":
				content = append(content, "The "+typed.Name+" block says one thing.")
			case "bullet_list":
				content = append(content, "- First: The first choice.\n- Second: The second choice.")
			default:
				t.Fatalf("the harness writes no %q content, as the %s block takes; teach typedBlocksMarkdown to write it", token, typed.Name)
			}
		}
		fence := 3
		for _, child := range inside[typed.Name] {
			markdown, childFence := block(child)
			content = append(content, strings.TrimSuffix(markdown, "\n"))
			fence = max(fence, childFence+1)
		}
		colons := strings.Repeat(":", fence)
		return colons + typed.Name + "{" + strings.Join(attributes, " ") + "}\n" + strings.Join(content, "\n\n") + "\n" + colons + "\n", fence
	}
	blocks := []string{"# Every typed block\n"}
	for _, typed := range own {
		markdown, _ := block(typed)
		blocks = append(blocks, markdown)
	}
	if placed != len(written) {
		t.Fatalf("the document reaches %d of the %d typed blocks the writer (version %d) creates and the reader (version %d) reads: a type whose parents stand only inside one another is in no block of the document's own; teach typedBlocksMarkdown where to write it", placed, len(written), writer.Version, reader.Version)
	}
	return strings.Join(blocks, "\n")
}

// The typed-block document of the approval-carry row holds a typed block or an attribute only
// where the writer of the pair may write it for the reader (typedBlocksMarkdown's
// writerCreatesReaderReads). The manifest here is a small one of its own, apart from the shipped
// one, and stages two elements as the release that adds an element stages it: the typed block role
// and the attribute tone of note, read from 13 and created only from 14. mood, read and created
// from 13, is created at the version that first reads it, and a manifest before 13 declares none of
// the three. Each pair of versions must write exactly the opening lines it lists. A helper that
// writes what the writer may not create yet writes role and tone at a writer of 13; one that holds
// the reader to creating them leaves them out at a reader of 13, which reads them and only edits
// beside them; and one that asks the reader to declare the type alone writes mood for a reader of
// 12.
func TestTheTypedBlockDocumentHoldsWhatTheWriterCreatesAndTheReaderReads(t *testing.T) {
	t.Parallel()
	empty := json.RawMessage(`""`)
	versions := func(since, creatableSince int) elementVersions {
		return elementVersions{Since: new(since), CreatableSince: new(creatableSince)}
	}
	manifest := func(version int) blockManifest {
		note := manifestType{Name: "note", Content: "paragraph+", Attributes: map[string]manifestAttribute{
			"title": {Kind: "string", Default: empty},
		}}
		if version < 13 {
			return blockManifest{Version: version, Types: []manifestType{note}}
		}
		note.Attributes["mood"] = manifestAttribute{elementVersions: versions(13, 13), Kind: "string", Default: empty}
		note.Attributes["tone"] = manifestAttribute{elementVersions: versions(13, 14), Kind: "string", Default: empty}
		role := manifestType{elementVersions: versions(13, 14), Name: "role", Content: "block+", Attributes: map[string]manifestAttribute{
			"type": {Kind: "string", Default: empty},
		}}
		return blockManifest{Version: version, Types: []manifestType{note, role}}
	}
	created := []string{":::note{#tb-note mood title}"}
	staged := []string{":::note{#tb-note mood title tone}", ":::role{#tb-role type}"}
	for _, pair := range []struct {
		writer, reader int
		openers        []string
	}{
		{writer: 13, reader: 13, openers: created},
		{writer: 13, reader: 14, openers: created},
		{writer: 14, reader: 13, openers: staged},
		{writer: 14, reader: 14, openers: staged},
		{writer: 13, reader: 12, openers: []string{":::note{#tb-note title}"}},
	} {
		markdown := typedBlocksMarkdown(t, manifest(pair.writer), manifest(pair.reader))
		var openers []string
		for line := range strings.Lines(markdown) {
			if line = strings.TrimSuffix(line, "\n"); strings.HasPrefix(line, ":::") && line != ":::" {
				openers = append(openers, line)
			}
		}
		if !slices.Equal(openers, pair.openers) {
			t.Errorf("a writer at version %d and a reader at %d: the typed-block document opens %q, want %q:\n%s",
				pair.writer, pair.reader, openers, pair.openers, markdown)
		}
	}
}

// servedReview is a review as GET /api/v1/artifacts/{id}/reviews lists it, newest first.
type servedReview struct {
	Version int         `json:"version"`
	State   string      `json:"state"`
	Actor   model.Actor `json:"actor"`
}

// requireApprovalCarriedAcrossBuilds has the writer create a version holding every typed block of
// its manifest and approve it, and the reader answer its decision block, which writes the next
// version and carries the approval to it in the approver's name. It answers the document, the
// version approved and the version the approval was carried to.
func requireApprovalCarriedAcrossBuilds(t *testing.T, writer, reader documentSide, project string) (artifactID string, approved, carried int) {
	if !slices.ContainsFunc(writer.manifest.Types, func(typed manifestType) bool { return typed.Name == "ask" }) {
		t.Fatalf("the %s's manifest declares no ask block, the block an approval is carried by", writer.name)
	}
	issueKey, artifactID := createDocument(t, writer.process, project, "Every typed block", typedBlocksMarkdown(t, writer.manifest, reader.manifest))
	askID := waitForBlockAsk(t, writer.process, issueKey, typedBlockID("ask"))

	var approval servedReview
	answer := writer.process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	if err := json.Unmarshal(answer, &approval); err != nil || approval.State != "approved" {
		t.Fatalf("approve the typed-block document on the %s: %v: %s", writer.name, err, answer)
	}
	reader.process.call(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		`{"selected":["First"],"expected_edited_at":null}`, http.StatusOK)

	// The carried approval is in the approver's name, and its whole actor crosses the builds, the
	// proven flag included: neither build may lose the mark when it carries the other's review.
	// Every release from legion-envoy-v30.44.0 on stores model.Actor.Proven (main's #4281), and
	// no pair the harness makes holds a build older than that: dispatch_twobuild_previous_test pairs
	// this tree with the newest release before it, which only moves forward, and
	// dispatch_twobuild_same_test pairs it with its own build. So the comparison holds every field
	// of the actor, the flag too.
	reviews := testwait.Until(t, fmt.Sprintf("the answer on the %s to the ask block of a version the %s wrote and %s approved (version %d) to carry the approval to the next version",
		reader.name, writer.name, dispatchTestLogin, approval.Version), func() (withOutput[[]servedReview], bool) {
		var reviews []servedReview
		getJSON(t, writer.process, "/api/v1/artifacts/"+artifactID+"/reviews", &reviews)
		return readWith(reviews, reader.process.Output), len(reviews) > 1 && reviews[0].State == "approved" && reviews[0].Version > approval.Version &&
			reviews[0].Actor == (model.Actor{Kind: "user", ID: dispatchTestLogin, Proven: true})
	}).read
	t.Logf("the %s carried the approval of version %d to version %d", reader.name, approval.Version, reviews[0].Version)
	return artifactID, approval.Version, reviews[0].Version
}

// A carry the previous build writes, on a database this build migrated, is recorded as a carry:
// the previous build's insert of the carried review names no carries_version, so the row takes
// the column's default, and the insert trigger of migration 20261130181700 gives it the version of
// the approval it carries, the one the person approved; this build's reviews read then
// serves that version. This build writes and approves a version holding a decision block, and the
// previous build's answer to the block writes the next version and carries the approval, as
// requireApprovalCarriedAcrossBuilds drives it. Where the previous build is this tree's own
// (dispatch_twobuild_same_test), its insert names the version itself, and the read is the same.
func TestACarriedApprovalIsRecordedAsACarryWhenThePreviousBuildWritesIt(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	env := referenceEnv()
	builds.startPrevious(t, env)
	builds.startCurrent(t, env)
	sides := builds.documentSides(t)
	previous, current := sides[0], sides[1]
	project := uniqueProjectKey(t, "CRY")
	current.process.createProject(t, project, "A carry the previous build writes")
	artifactID, approved, carried := requireApprovalCarriedAcrossBuilds(t, current, previous, project)

	var reviews []map[string]json.RawMessage
	getJSON(t, current.process, "/api/v1/artifacts/"+artifactID+"/reviews", &reviews)
	for _, review := range reviews {
		if string(review["version"]) != strconv.Itoa(carried) {
			continue
		}
		if got, present := review["carries_version"]; !present || string(got) != strconv.Itoa(approved) {
			t.Fatalf("the %s's reviews read serves the %s's carry to version %d with carries_version %s (key present: %t), want %d, the version of the approval it carried",
				current.name, previous.name, carried, got, present, approved)
		}
		return
	}
	t.Fatalf("the %s's reviews read lists no review of version %d", current.name, carried)
}

// waitForBlockAsk waits for the ask settlement indexed from the ask block blockID of the
// issue's documents, and returns its id.
func waitForBlockAsk(t *testing.T, p *dispatchProcess, issueKey, blockID string) string {
	t.Helper()
	var id string
	testwait.Until(t, fmt.Sprintf("an ask to be indexed from the block %s of %s", blockID, issueKey), func() ([]blockAsk, bool) {
		var asks []blockAsk
		getJSON(t, p, "/api/v1/issues/"+issueKey+"/asks?state=all", &asks)
		for _, ask := range asks {
			if ask.BlockID != nil && *ask.BlockID == blockID {
				id = ask.ID
				return asks, true
			}
		}
		return asks, false
	})
	return id
}

// blockAsk is an ask as an issue's asks list it: its id, and the decision block it was indexed
// from, nil for an ask no block made.
type blockAsk struct {
	ID      string  `json:"id"`
	BlockID *string `json:"block_id"`
}

func (a blockAsk) String() string {
	if a.BlockID == nil {
		return a.ID + " from no block"
	}
	return a.ID + " from block " + *a.BlockID
}

// referenceTables is a build's two reference tables of text/testdata: the bodies of its text table
// and the links of its href table.
type referenceTables struct {
	texts []struct {
		Body   string   `json:"body"`
		Origin string   `json:"origin"`
		Refs   []string `json:"refs"`
	}
	hrefs []hrefRow
}

func readReferenceTables(t *testing.T, fixtures string) referenceTables {
	t.Helper()
	var tables referenceTables
	readFixture(t, fixtures, "dispatch-text-references.json", &tables.texts)
	tables.hrefs = hrefTable(t, fixtures)
	return tables
}

// referencesMarkdown is two bodies holding every reference form of the writer's text/testdata that
// stands alone as a document body: each body of its text table, and each link of its href table as
// the dashboard writes it and as its dispatch:// form, a paragraph each. shared holds the forms the
// reader's own tables hold too - a text row whose body the reader's text table holds, a link whose
// href its href table holds - and writerOnly the rest, the forms only the writer reads, or nothing
// where the reader's tables hold every one. Five kinds of text row are left out, each logged:
//   - A row that names an origin of its own: its links are references only to a server at that
//     origin, and both builds serve referenceServerURL here.
//   - A row that opens a typed block (a line that starts with `:::`): the table holds the opening
//     line alone, so the text reader is tested on an attribute's value. A document must close
//     the block, and the writer's manifest must declare the attribute. The row carries neither,
//     so the writer refuses it as a document (`typed block "callout" is unclosed at document
//     level`).
//   - A row that nests blocks past the bound a document is held to (nestsPastTheBound): the
//     server refuses such a document whole.
//   - A row that starts with a byte order mark: a reader drops the one mark a whole text starts
//     with, and only there, so written as a paragraph after the heading the mark is that
//     paragraph's first character, and the row is not the form it holds as a body of its own.
//     Behind such a mark a fence row's closing fence opens a block that nothing closes, which
//     would swallow every row written after it.
//   - A row the writer's table lists with no reference (a negative) and the reader's text table
//     does not hold. A negative both tables hold stays in shared, where each build must read it as
//     no reference. One only the writer holds is no form only the writer reads, which is what
//     writerOnly is for: the writer writes no edge for it, so a rewrite has none to drop and the
//     writer's index none to write back, and a reader whose grammar is a later one can read a
//     reference in it. The previous build's `No tab` row ends with `dispatch://CORE-49/decisions`,
//     a negative there, which this build reads as the issue (D10, text.parseDispatch), and this
//     build's own row stands in its place with the other negatives alone. Only a negative is left
//     out on this account: every row that names a reference stays in writerOnly, so the check of
//     the forms only the writer reads is as strict for them as it was.
//
// Every other row must stand alone. A writer that refuses one fails the row, so a refused row is
// never dropped without a trace.
func referencesMarkdown(t *testing.T, writer, reader string) (shared, writerOnly string) {
	t.Helper()
	written, read := readReferenceTables(t, writer), readReferenceTables(t, reader)
	bodies := map[string]bool{}
	for _, row := range read.texts {
		bodies[row.Body] = true
	}
	hrefs := map[string]bool{}
	for _, row := range read.hrefs {
		hrefs[row.Href] = true
	}
	both := []string{"# Every reference form"}
	only := []string{"# Every reference form only the writer reads"}
	for _, row := range written.texts {
		switch {
		case row.Origin != "" && row.Origin != referenceServerURL:
			t.Logf("left out the text row %q: it names the origin %s", row.Body, row.Origin)
		case opensTypedBlock(row.Body):
			t.Logf("left out the text row %q: it opens a typed block it does not close", row.Body)
		case nestsPastTheBound(row.Body):
			t.Logf("left out the text row %q: it nests blocks past the bound a document is held to", row.Body)
		case strings.HasPrefix(row.Body, "\ufeff"):
			t.Logf("left out the text row %q: it starts with a byte order mark, which a reader drops only at the start of a whole text", row.Body)
		case bodies[row.Body]:
			both = append(both, row.Body)
		case len(row.Refs) == 0:
			t.Logf("left out the text row %q: it is a negative of the writer's table, which the reader's table does not hold, so it is no reference form only the writer reads: the writer writes no edge for it that a rewrite could drop, and a reader of a later grammar may read a reference in it", row.Body)
		default:
			only = append(only, row.Body)
		}
	}
	for _, row := range written.hrefs {
		if hrefs[row.Href] {
			both = append(both, referenceServerURL+row.Href, row.Ref)
		} else {
			only = append(only, referenceServerURL+row.Href, row.Ref)
		}
	}
	shared = strings.Join(both, "\n\n") + "\n"
	if len(only) > 1 {
		writerOnly = strings.Join(only, "\n\n") + "\n"
	}
	return shared, writerOnly
}

// hrefRow is a row of a build's text/testdata/dispatch-href-references.json: a dashboard link's
// path and the reference that build reads it as.
type hrefRow struct {
	Href string `json:"href"`
	Ref  string `json:"ref"`
}

// hrefTable is the href table of a build's text/testdata.
func hrefTable(t *testing.T, fixtures string) []hrefRow {
	t.Helper()
	var hrefs []hrefRow
	readFixture(t, fixtures, "dispatch-href-references.json", &hrefs)
	return hrefs
}

// readFixture decodes the JSON file name of a build's text/testdata into into.
func readFixture(t *testing.T, fixtures, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtures, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

// hrefReadApart is an href the writer's and the reader's href tables both hold and map to
// different references: the reference grammar changed between the two builds. writerRow and
// readerRow are the refs rows the two references name (`kind id`, as documentRefs reads them), and
// d10 is whether the two readings are D10's (decisionsReadings).
type hrefReadApart struct {
	href, writerRef, readerRef string
	writerRow, readerRow       string
	d10                        bool
}

// decisionsPage is D10's href form, the Decisions tab of an issue: `/issues/KEY/decisions`, with
// or without a fragment.
var decisionsPage = regexp.MustCompile(`^/issues/([A-Z][A-Z0-9]*-[1-9][0-9]*)/decisions(#.*)?$`)

// decisionsReadings reports whether href is the Decisions tab of an issue (decisionsPage) and
// readings are exactly the two readings of it D10 names, in either order: the issue KEY,
// `dispatch://KEY/decisions`, in a build that carries D10, and the issue's decisions document,
// `dispatch://KEY/artifact/decisions-md`, in a build before it.
func decisionsReadings(href string, readings ...string) bool {
	match := decisionsPage.FindStringSubmatch(href)
	if match == nil || len(readings) != 2 {
		return false
	}
	issue, document := "dispatch://"+match[1]+"/decisions", "dispatch://"+match[1]+"/artifact/"+refs.RetiredDecisionsSlug
	return (readings[0] == issue && readings[1] == document) || (readings[0] == document && readings[1] == issue)
}

// hrefsReadApart is each href the reader's own href table maps to another reference than the
// writer's table does, keyed by both refs rows it reads as: the writer's reading and the reader's.
// Either build rewrites a body holding that href with its own reading, and so does either build's
// block-index pass that re-indexes it (awaitReferencesSettled). The one such href is D10's grammar
// change: the Decisions tab's `/issues/KEY/decisions` reads as the issue KEY in a build that
// carries it, and as the document KEY/decisions-md in a build before it.
func hrefsReadApart(t *testing.T, writer, reader documentSide) map[string]hrefReadApart {
	t.Helper()
	writerRefs := map[string]string{}
	for _, row := range hrefTable(t, writer.fixtures) {
		writerRefs[row.Href] = row.Ref
	}
	apart := map[string]hrefReadApart{}
	for _, row := range hrefTable(t, reader.fixtures) {
		writerRef, both := writerRefs[row.Href]
		if !both || writerRef == row.Ref {
			continue
		}
		href := hrefReadApart{
			href: row.Href, writerRef: writerRef, readerRef: row.Ref,
			writerRow: refRow(t, writer, row.Href, writerRef), readerRow: refRow(t, reader, row.Href, row.Ref),
			d10: decisionsReadings(row.Href, writerRef, row.Ref),
		}
		apart[href.writerRow], apart[href.readerRow] = href, href
	}
	return apart
}

// refRow is the refs row the reference ref names, `kind id`, as documentRefs reads it; side's href
// table maps href to ref.
func refRow(t *testing.T, side documentSide, href, ref string) string {
	t.Helper()
	parsed, ok := text.ParseRef(ref, text.Origins{})
	if !ok {
		t.Fatalf("the %s's href table maps %s to %s, which names no reference", side.name, href, ref)
	}
	return parsed.Kind + " " + text.TargetID(parsed)
}

// documentReading is, for D10's href, the refs row of the reading that names the decisions
// document: the reading of a build before D10, which only that reading of the href writes.
func (href hrefReadApart) documentReading() string {
	if strings.HasPrefix(href.writerRow, "artifact ") {
		return href.writerRow
	}
	return href.readerRow
}

// otherReading is, for a refs row that is one build's reading of an href the two builds read
// apart, the row the other build reads that href as.
func (href hrefReadApart) otherReading(row string) string {
	if row == href.writerRow {
		return href.readerRow
	}
	return href.writerRow
}

// opensTypedBlock reports whether a line of body starts with the `:::` of a typed block's fence.
func opensTypedBlock(body string) bool {
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, ":::") {
			return true
		}
	}
	return false
}

// nestsPastTheBound reports whether a line of body opens more blocks inside one another than a
// document may hold (heavybodies.MaxNesting, pmdoc's own bound): a quote marker opens one, and a
// list marker opens a list and its first item. The server refuses such a document whole
// (`opens a block inside 100 blocks`), where a comment, an ask and a message store the row's text
// as it is, so the table holds rows that nest past the bound on purpose.
func nestsPastTheBound(body string) bool {
	for line := range strings.Lines(body) {
		opened := 0
		for rest := strings.TrimLeft(line, " \t"); ; rest = strings.TrimLeft(rest, " \t") {
			if quoted, ok := strings.CutPrefix(rest, ">"); ok {
				opened++
				rest = quoted
				continue
			}
			marker := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
			switch {
			case marker > 0 && marker <= 9 && strings.ContainsRune(".)", rune(rest[marker])):
				marker++
			case marker == 0 && strings.ContainsRune("-*+", rune(rest[0])):
				marker = 1
			default:
				marker = -1
			}
			if marker < 0 || marker >= len(rest) || (rest[marker] != ' ' && rest[marker] != '\t') {
				break
			}
			opened += 2
			rest = rest[marker:]
		}
		if opened > heavybodies.MaxNesting {
			return true
		}
	}
	return false
}

// documentRefs is every refs row the document is the source of, as `kind id`, sorted.
func documentRefs(t *testing.T, builds *twoBuilds, artifactID string) []string {
	t.Helper()
	return queryRows(t, builds, "read the document's refs", `
		select to_kind || ' ' || to_id from refs
		where from_kind = 'artifact' and from_id = $1
		order by 1
	`, artifactID)
}

// documentBlockEdges is the target of every edge the document's blocks hold (block_refs), as
// `kind id`, once per edge, sorted. A block's id is left out, so the list reads the same however a
// build numbers the blocks of one text, and still counts an edge one block lost while another
// kept its own to the same target.
func documentBlockEdges(t *testing.T, builds *twoBuilds, artifactID string) []string {
	t.Helper()
	return queryRows(t, builds, "read the document's block edges", `
		select to_kind || ' ' || to_id from block_refs
		where artifact_id = $1::uuid
		order by 1
	`, artifactID)
}

// queryRows is the one text column query answers for args, in the order it answers them.
func queryRows(t *testing.T, builds *twoBuilds, what, query string, args ...any) []string {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	defer rows.Close()
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return read
}

// awaitReferencesSettled waits until the document owes no pass that rewrites its refs rows
// (testwait.Until). Every version either build writes owes the document's scope a re-index
// (refs_grammar_owed, migration 20261103205041). The block-index tick of whichever build takes it
// next drains that row by owing the document a block index (docs' reindexScope), and a batch of
// the same build indexes the document's latest version whole, its references with that build's
// own grammar (indexOwedDocument). So the rows after a write stand only once that queue holds no
// row naming the document and its block index is at its latest version with no store mark owed
// (document_block_versions). A wait of fixed length reads the rows before a tick that is due, or
// between a tick of the one build and one of the other.
func awaitReferencesSettled(t *testing.T, builds *twoBuilds, artifactID string) {
	t.Helper()
	testwait.Until(t, "the document "+artifactID+" to owe no re-index", func() (string, bool) {
		var queued, indexed bool
		var owed string
		if err := builds.database.Pool.QueryRow(context.Background(), `
			select exists (select 1 from refs_grammar_owed where id = $1::uuid),
			       coalesce((select b.version = (select max(v.number) from artifact_versions v where v.artifact_id = $1::uuid)
			                   and b.store_owed_at is null
			                 from document_block_versions b where b.artifact_id = $1::uuid), false),
			       coalesce((select string_agg(kind, ', ' order by kind) from refs_grammar_owed where id = $1::uuid), '')
		`, artifactID).Scan(&queued, &indexed, &owed); err != nil {
			t.Fatalf("read what the document %s owes: %v", artifactID, err)
		}
		return fmt.Sprintf("re-index queue rows %q, block index at its latest version with no store mark %v", owed, indexed),
			!queued && indexed
	})
}

// waitForSettled waits until the document owes no settlement. The write that appends an update
// records a doc_settlements_pending row in its own transaction, so the row is there when the
// edit's call returns, and the settlement that covers the update deletes it in the transaction
// that commits the version it writes (migration 0063): a rewrite the settlement makes is in the
// refs rows by then.
func waitForSettled(t *testing.T, builds *twoBuilds, artifactID string) {
	t.Helper()
	testwait.Eventually(t, "the document's settlement to have run", func() bool {
		var owed bool
		if err := builds.database.Pool.QueryRow(context.Background(),
			`select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read whether the document owes a settlement: %v", err)
		}
		return !owed
	})
}

// requireReferencesKeptAcrossBuilds creates the reference forms of X's text/testdata on X as two
// bodies, split by Y's own tables (referencesMarkdown), appends a paragraph to each on Y, and
// checks each body's refs rows:
//   - the forms Y's tables hold too, after the rewrite and after its settlement and every pass it
//     owed have rewritten them, as this row always has (waitForSettled, awaitReferencesSettled,
//     requireRefsKept);
//   - the forms only X's table holds, every row X wrote, its blocks' edges included, back within
//     two block-index intervals of Y's rewrite (requireWriterOnlyReferencesBack), where Y may drop
//     the rows of those forms on its rewrite. When Y's tables hold every form of X's, as the
//     current build's hold the previous build's, that body is empty and skipped.
//
// Then, where Y is the previous build and reads no tab address while X does, it shows each trigger
// that owes X a document Y re-indexed needed on its own (requireEachTriggerOwesTheDocument).
//
// This changes main's row, which held one body of every form to requireRefsKept. No old binary can
// keep an edge of a form it cannot parse: its rewrite re-extracts the body and deletes every edge
// of a kind it knows that it did not find, so the current build's new forms of the issue and
// artifact kinds the previous build knows were 8 of 102 rows lost on CI. The guarantee for the
// forms the reader reads is unchanged, and a new one is added for the rest: the writer's forms
// drain (docs.Service.RunRefsFormsReconciliation) indexes the text again and writes them back,
// read here while both builds' loops run, with no hook a real deploy lacks.
func requireReferencesKeptAcrossBuilds(t *testing.T, builds *twoBuilds, writer, reader documentSide, project string) {
	shared, writerOnly := referencesMarkdown(t, writer.fixtures, reader.fixtures)
	key, artifactID := createDocument(t, writer.process, project, "Every reference form", shared)
	written := documentRefs(t, builds, artifactID)
	if len(written) == 0 {
		t.Fatalf("the %s wrote no refs rows for the body holding every reference form of its text/testdata", writer.name)
	}
	apart := hrefsReadApart(t, writer, reader)
	appendParagraph(t, reader.process, artifactID, "Rewritten on the "+reader.name+".")
	requireRefsKept(t, documentRefs(t, builds, artifactID), written, apart, "after the "+reader.name+" rewrote the body", writer.name, reader)
	waitForSettled(t, builds, artifactID)
	awaitReferencesSettled(t, builds, artifactID)
	dropped := requireRefsKept(t, documentRefs(t, builds, artifactID), written, apart, "after the "+reader.name+"'s rewrite settled", writer.name, reader)
	t.Logf("%d of the %d refs rows the %s wrote survived the %s's rewrite", len(written)-len(dropped), len(written), writer.name, reader.name)
	if writerOnly == "" {
		t.Logf("the %s's tables hold every reference form of the %s's: no body of forms only the %s reads", reader.name, writer.name, writer.name)
		return
	}
	requireWriterOnlyReferencesBack(t, builds, writer, reader, project, writerOnly)
	switch {
	case reader.process != builds.previous():
		t.Logf("the %s is not the previous build, whose rebuild-refs the trigger rows run", reader.name)
	case !readsTabAddresses(t, writer.fixtures) || readsTabAddresses(t, reader.fixtures):
		t.Logf("the tab addresses are not a form only the %s reads: no trigger row", writer.name)
	default:
		requireEachTriggerOwesTheDocument(t, builds, writer, reader, project, key)
	}
}

// requireWriterOnlyReferencesBack creates markdown, the forms only the writer's table holds, on the
// writer, appends a paragraph on the reader, and waits through the shared wait until the
// document's edges are the ones the writer wrote again: every refs row back, and no row of a kind
// the writer wrote that it did not write, which would mean the writer's index of the reader's text
// read one form as another target, and its blocks' edges as the writer wrote them. Until then the
// reader's rewrite may have dropped rows of the kinds it extracts, which is logged; the wait runs
// once the rewrite's settlement has run (waitForSettled), so a settlement that rewrites the
// document after the edit has dropped them too.
func requireWriterOnlyReferencesBack(t *testing.T, builds *twoBuilds, writer, reader documentSide, project, markdown string) {
	_, artifactID := createDocument(t, writer.process, project, "Every reference form only the writer reads", markdown)
	written, writtenBlocks := documentRefs(t, builds, artifactID), documentBlockEdges(t, builds, artifactID)
	appendParagraph(t, reader.process, artifactID, "Rewritten on the "+reader.name+".")
	if lost, _ := refRowsMoved(documentRefs(t, builds, artifactID), written); len(lost) > 0 {
		t.Logf("after the %s rewrote the body of the forms only the %s reads, it dropped %d of the %d rows the %s wrote:\n%s",
			reader.name, writer.name, len(lost), len(written), writer.name, refRowsText(lost))
	}
	waitForSettled(t, builds, artifactID)
	testwait.Until(t, fmt.Sprintf("all %d refs rows and %d block edges the %s wrote of the forms only it reads to be back after the %s's rewrite",
		len(written), len(writtenBlocks), writer.name, reader.name), func() (string, bool) {
		got, blocks := documentRefs(t, builds, artifactID), documentBlockEdges(t, builds, artifactID)
		lost, added := refRowsMoved(got, written)
		if len(lost) == 0 && len(added) == 0 && slices.Equal(blocks, writtenBlocks) {
			return "all back", true
		}
		return fmt.Sprintf("its refs rows lack %d of the %d the %s wrote\n%s\nand hold %d rows of kinds the %s wrote that it did not write\n%s\nall rows now:\n%s\nits blocks hold the edges\n%s\nwhere the %s wrote\n%s",
			len(lost), len(written), writer.name, refRowsText(lost),
			len(added), writer.name, refRowsText(added), refRowsText(got), refRowsText(blocks), writer.name, refRowsText(writtenBlocks)), false
	})
	t.Logf("all %d refs rows and %d block edges the %s wrote of the forms only it reads were back after the %s's rewrite",
		len(written), len(writtenBlocks), writer.name, reader.name)
}

// readsTabAddresses reports whether a build's text table holds the row naming an issue's plan tab,
// the form the trigger rows write (formsOnlyMarkdown): a build whose table holds it reads it.
func readsTabAddresses(t *testing.T, fixtures string) bool {
	t.Helper()
	for _, row := range readReferenceTables(t, fixtures).texts {
		if strings.Contains(row.Body, "dispatch://CORE-45/plan") {
			return true
		}
	}
	return false
}

// formsOnlyMarkdown is a document whose every reference is a form a build that reads no tab
// address cannot read: issue key's plan tab and its verification tab as dispatch:// addresses, a
// paragraph each. Such a build writes no edge for it, and its re-index of a text the writer indexed
// deletes every edge the writer wrote.
func formsOnlyMarkdown(key string) string {
	return "# Forms only the writer reads\n\nThe plan: dispatch://" + key + "/plan.\n\nThe verification: dispatch://" + key + "/verification.\n"
}

// issueTwiceMarkdown names issue key twice, as a bare key in one paragraph and as its plan tab in
// another. A build that reads no tab address keeps the document's refs row to the issue, which the
// bare key still finds, and its block index drops the second paragraph's edge alone.
func issueTwiceMarkdown(key string) string {
	return "# The issue twice\n\nThe issue is " + key + ".\n\nIts plan: dispatch://" + key + "/plan.\n"
}

// documentEdgesWritten is a document's refs rows and its blocks' edges as the writer indexed them.
type documentEdgesWritten struct {
	id           string
	refs, blocks []string
}

// writtenEdges reads document artifactID's edges as they stand, which the caller has just had the
// writer index.
func writtenEdges(t *testing.T, builds *twoBuilds, artifactID string) documentEdgesWritten {
	t.Helper()
	written := documentEdgesWritten{id: artifactID, refs: documentRefs(t, builds, artifactID), blocks: documentBlockEdges(t, builds, artifactID)}
	if len(written.refs) == 0 || len(written.blocks) == 0 {
		t.Fatalf("the writer indexed document %s to refs rows %v and block edges %v, want both", artifactID, written.refs, written.blocks)
	}
	return written
}

// back reports whether the document's edges are the ones the writer wrote.
func (written documentEdgesWritten) back(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	return slices.Equal(documentRefs(t, builds, written.id), written.refs) &&
		slices.Equal(documentBlockEdges(t, builds, written.id), written.blocks)
}

// formsOwed reports whether refs_forms_owed holds document artifactID.
func formsOwed(t *testing.T, builds *twoBuilds, artifactID string) bool {
	t.Helper()
	var owed bool
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from refs_forms_owed where kind = 'artifact' and id = $1::uuid)
	`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read whether %s is owed: %v", artifactID, err)
	}
	return owed
}

// requireEachTriggerOwesTheDocument shows each trigger that owes the writer (X, this build) a
// document the reader (Y, the previous build, which reads no tab address) re-indexed needed on its
// own, each through a re-index the other two do not see:
//   - A version Y writes (migration 20261117025904): Y creates a document holding forms only X
//     reads, so no edge of them exists for Y to delete, and only its version owes it. X's edges for
//     that text, its own and its blocks', must appear.
//   - Y's rebuild-refs' delete from refs (20261117025906): with both processes stopped, so nothing
//     else re-indexes or drains, Y's rebuild-refs re-indexes every source's references alone,
//     writing no version and no block edge, and the document holding forms only X reads must be
//     owed when it returns.
//   - Y's block index's delete from block_refs (20261117025907): a document naming one issue as a
//     bare key in one block and as its plan tab in another keeps its refs row through that
//     rebuild, so it is not owed, and Y alone, started again, indexes the blocks rebuild-refs
//     marked owed with no version, dropping the second block's edge; the document must then be
//     owed.
//
// X, started again, must then write both documents' edges back. A run with any one of the three
// triggers removed fails its own step, where today's rewrite row passes with either of the first
// two removed. The rows stop and restart both builds' processes, and so run last.
func requireEachTriggerOwesTheDocument(t *testing.T, builds *twoBuilds, writer, reader documentSide, project, key string) {
	_, twin := createDocument(t, writer.process, project, "Forms only the writer reads, written by it", formsOnlyMarkdown(key))
	onlyForms := writtenEdges(t, builds, twin)
	_, issueTwice := createDocument(t, writer.process, project, "The issue twice", issueTwiceMarkdown(key))
	twice := writtenEdges(t, builds, issueTwice)

	// A version alone: the reader creates the same text the writer indexed in twin.
	_, readerWrote := createDocument(t, reader.process, project, "Forms only the writer reads, written by the reader", formsOnlyMarkdown(key))
	versionOwed := documentEdgesWritten{id: readerWrote, refs: onlyForms.refs, blocks: onlyForms.blocks}
	// The waits on a build's block index here (this one, the wait for the writer's documents to owe
	// nothing, the reader's below and the writer's last) wait with Until, which has no minute: a
	// block index drains every docs.BlockIndexReconcileInterval (30 s), a document owed stays owed
	// until the writer's pass on that interval indexes it (RunRefsFormsReconciliation), and after
	// rebuild-refs its first passes take every text that rebuild re-indexed and every document it
	// marked owed a block index, which can take longer than Eventually's minute.
	testwait.Until(t, "the "+writer.name+" to write its edges of the forms only it reads for the document the "+reader.name+" created holding them, owed by its version alone",
		func() (bool, bool) {
			back := versionOwed.back(t, builds)
			return back, back
		})

	// Nothing runs from here until the reader starts again: the settlements of the writer's two
	// documents have written their versions, and the reader holds no room of them.
	waitForSettled(t, builds, twin)
	waitForSettled(t, builds, issueTwice)
	testwait.Until(t, "the "+writer.name+"'s documents to owe nothing", func() (string, bool) {
		twinOwed, twiceOwed := formsOwed(t, builds, twin), formsOwed(t, builds, issueTwice)
		return fmt.Sprintf("the document holding forms only it reads owed: %t; the document naming its issue twice owed: %t", twinOwed, twiceOwed),
			!twinOwed && !twiceOwed
	})
	stop(t, reader.process)
	stop(t, writer.process)
	if formsOwed(t, builds, twin) || formsOwed(t, builds, issueTwice) {
		t.Fatalf("a document the %s wrote was owed once both processes stopped", writer.name)
	}

	output := builds.rebuildRefsOnPrevious(t)
	t.Logf("the %s's rebuild-refs: %s", reader.name, strings.TrimSpace(output))
	if !formsOwed(t, builds, twin) {
		t.Fatalf("after the %s's rebuild-refs deleted the edges of the forms only the %s reads, the document is not owed: its refs rows are %v",
			reader.name, writer.name, documentRefs(t, builds, twin))
	}
	if formsOwed(t, builds, issueTwice) {
		t.Fatalf("after the %s's rebuild-refs the document naming its issue twice is owed, though its refs rows %v keep the edge the bare key finds",
			reader.name, documentRefs(t, builds, issueTwice))
	}

	reader.process = builds.startPrevious(t, referenceEnv())
	testwait.Until(t, "the "+reader.name+"'s block index to index the document naming its issue twice", func() (*int, bool) {
		var version *int
		if err := builds.database.Pool.QueryRow(context.Background(),
			`select version from document_block_versions where artifact_id = $1::uuid`, issueTwice).Scan(&version); err != nil {
			t.Fatalf("read the block index of %s: %v", issueTwice, err)
		}
		return version, version != nil
	})
	if !formsOwed(t, builds, issueTwice) {
		t.Fatalf("after the %s's block index dropped a block's edge of the document naming its issue twice, the document is not owed: its blocks hold %v",
			reader.name, documentBlockEdges(t, builds, issueTwice))
	}

	writer.process = builds.startCurrent(t, referenceEnv())
	testwait.Until(t, "the "+writer.name+" to write back the edges of the documents the "+reader.name+"'s rebuild-refs and block index re-indexed",
		func() (bool, bool) {
			back := onlyForms.back(t, builds) && twice.back(t, builds)
			return back, back
		})
}

// rebuildRefsOnPrevious runs the previous build's `envoy-dispatch rebuild-refs` against the pair's
// database, as an operator runs it during a roll, and returns what it printed.
func (b *twoBuilds) rebuildRefsOnPrevious(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	cmd := exec.CommandContext(testwait.Context(t), b.build.path("envoy-dispatch"), "rebuild-refs")
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + b.databaseURL(t), "DISPATCH_SERVER_URL=" + referenceServerURL,
	}
	output, err := runTwoBuildCommand(t, b.build.executable(), cmd)
	if err != nil {
		t.Fatalf("the previous build's rebuild-refs: %v\n%s", err, output)
	}
	return string(output)
}

// refRowsMoved is what got lacks of written, and what it holds of a kind written holds a row of
// that written does not.
func refRowsMoved(got, written []string) (lost, added []string) {
	kinds := map[string]bool{}
	for _, row := range written {
		kind, _, _ := strings.Cut(row, " ")
		kinds[kind] = true
		if !slices.Contains(got, row) {
			lost = append(lost, row)
		}
	}
	for _, row := range got {
		if kind, _, _ := strings.Cut(row, " "); kinds[kind] && !slices.Contains(written, row) {
			added = append(added, row)
		}
	}
	return lost, added
}

// requireRefsKept fails unless got holds every row of written that the reader owes it: every edge
// of a kind it extracts from the body, and, from a reader that keeps edges to the node kinds it
// does not know, those edges too. Whether it keeps them is read from its manifest: the guard that
// keeps one (refs.replaceRefs) ships with the node list this release added to the block manifest,
// so a build whose manifest names its nodes carries it. A reader from before that guard deletes
// every edge of the source it rewrites, so each edge of a kind it extracts none of is logged as
// dropped rather than failed: the protection binds from the release after the one that carries it
// (see "Two builds at once" in docs/site/src/content/docs/dispatch/server/processes.md).
// The edges are gone until a build that knows those kinds rewrites the body. The kinds the
// reader extracts are the kinds its rewrite left a row of.
// It may add rows, but only of a kind that written holds no row of: a kind it extracts and the
// writer does not, such as `block` from a `#b-` link when the writer is a build before the block
// graph. A row it adds of a kind the writer wrote means the two builds read one reference form as
// different targets, unless that row is one build's reading of an href the two builds read apart
// (apart, hrefsReadApart): that is D10's grammar change, which is logged. D10's href stands in the
// rows by the reading of whichever build last indexed the body - the writer's own write, the
// reader's rewrite, or the block-index pass of either build that re-indexes it after each - so the
// row of written that is its document reading (`artifact KEY/decisions-md`, which only a build
// before D10 writes from it, documentReading) is kept while the issue reading's row is held. No
// other row of written is kept by another row. It returns the edges the reader dropped.
func requireRefsKept(t *testing.T, got, written []string, apart map[string]hrefReadApart, when, writer string, reader documentSide) []string {
	t.Helper()
	keepsUnknownKinds := len(reader.manifest.Nodes) > 0
	kinds := map[string]bool{}
	for _, row := range written {
		kind, _, _ := strings.Cut(row, " ")
		kinds[kind] = true
	}
	extracted := map[string]bool{}
	for _, row := range got {
		kind, _, _ := strings.Cut(row, " ")
		extracted[kind] = true
	}
	regrammar := func(row string, href hrefReadApart) string {
		return fmt.Sprintf("\t%s: %s reads as %s in the %s and as %s in the %s\n",
			row, href.href, href.writerRef, writer, href.readerRef, reader.name)
	}
	var lost, dropped, added, regrammared []string
	for _, row := range written {
		if slices.Contains(got, row) {
			continue
		}
		if href, ok := apart[row]; ok && href.d10 && row == href.documentReading() && slices.Contains(got, href.otherReading(row)) {
			regrammared = append(regrammared, regrammar(href.otherReading(row), href))
			continue
		}
		if kind, _, _ := strings.Cut(row, " "); !keepsUnknownKinds && !extracted[kind] {
			dropped = append(dropped, row)
			continue
		}
		lost = append(lost, row)
	}
	for _, row := range got {
		if kind, _, _ := strings.Cut(row, " "); !kinds[kind] || slices.Contains(written, row) {
			continue
		}
		if href, ok := apart[row]; ok {
			if !slices.Contains(regrammared, regrammar(row, href)) {
				regrammared = append(regrammared, regrammar(row, href))
			}
			continue
		}
		added = append(added, row)
	}
	if len(dropped) > 0 {
		t.Logf("%s, the %s dropped %d of the %d edges the %s wrote, each to a node kind it extracts none of and keeps no edge to:\n%s",
			when, reader.name, len(dropped), len(written), writer, refRowsText(dropped))
	}
	if len(regrammared) > 0 {
		t.Logf("%s, %d rows are the reading of an href the two builds read apart by D10's grammar change, other than the one written holds:\n%s",
			when, len(regrammared), strings.Join(regrammared, ""))
	}
	if len(lost) > 0 || len(added) > 0 {
		t.Fatalf("%s, the body's refs rows lack %d of the %d the %s wrote\n%s\nand hold %d rows of kinds the %s wrote that it did not write\n%s\nall rows now:\n%s",
			when, len(lost), len(written), writer, refRowsText(lost), len(added), writer, refRowsText(added), refRowsText(got))
	}
	return dropped
}

// refRowsText is rows one per line, each row longer than 120 bytes cut to its first 120 and its
// length: the text tables hold target ids of about 2 KB.
func refRowsText(rows []string) string {
	var text strings.Builder
	for _, row := range rows {
		if len(row) > 120 {
			row = fmt.Sprintf("%s… (%d bytes)", row[:120], len(row))
		}
		text.WriteString("\t" + row + "\n")
	}
	return text.String()
}

// ───── document removal and restore ─────────────────────────────────────────

// removalCase is one request of the delete table: what it is, the document or id it names, the
// header and body it is sent with, the answer the build must give, and what the build leaves of
// the document: removed (no row of it in any table removalFingerprint reads) or the row as it stood
// (the same fingerprint as before the request), and whether its delete mark stands after.
type removalCase struct {
	what    string
	id      string
	header  http.Header
	body    string
	status  int
	code    string
	removed bool
	marked  bool
}

// agentRemovalHeader and agentRemovalBody are a delete an agent sends: the agent token, and the
// session it acts as.
const agentRemovalBody = `{"actor":{"kind":"session","id":"two-builds-agent"}}`

func agentRemovalHeader() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

// seedRemovalRow runs statement over the document id through the database both builds serve, as
// the row a case needs: a comment or an ask that points at an untouched document, or the delete
// mark a build of the marked delete left.
func seedRemovalRow(t *testing.T, builds *twoBuilds, what, statement string, args ...any) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("write %s: %v", what, err)
	}
}

// removalCases makes, through p, one fresh document for each case of the delete table under the
// open issue open, the closed issue closed (made here and closed once its document stands) and
// the project, and answers the table with what the build serving it - this build where current,
// legion-envoy-v36.7.0 where not - answers each case: only a person removes a document, and only an
// untouched document of an open issue, whole; everything else is refused with that release's
// code. The one answer the two builds give differently is the delete of a document a database
// holds marked deleted, which only a build of the marked delete writes: this build answers it 204
// and leaves it as it stands, mark and all, and legion-envoy-v36.7.0, which reads no mark, removes
// the untouched document whole, its mark with it.
func removalCases(t *testing.T, builds *twoBuilds, p *dispatchProcess, project, open, spec, label string, current bool) []removalCase {
	t.Helper()
	person := asUser(dispatchTestLogin)
	untouched := makeTypedDocument(t, p, label, open, "Untouched by "+label+".md")
	agents := makeTypedDocument(t, p, label, open, "Asked of an agent by "+label+".md")
	written, _ := uploadVersionedDocument(t, p, open, "Written by "+label+".md", "# Written\n\nWords somebody wrote.\n")
	// Two untouched documents that something points at, and nothing else: a comment anchored in
	// one, and an ask written back as a question block of the other. Each is refused for that alone.
	commented := makeTypedDocument(t, p, label, open, "Commented by "+label+".md")
	seedRemovalRow(t, builds, "a comment anchored in "+commented.id, `
		insert into comments (issue_key, author, body, anchor)
		values ($1, '{"kind":"user","id":"`+dispatchTestLogin+`"}', 'A remark.', jsonb_build_object('artifact_id', $2::text))
	`, open, commented.id)
	asked := makeTypedDocument(t, p, label, open, "Asked by "+label+".md")
	seedRemovalRow(t, builds, "an ask pointing at "+asked.id, `
		insert into asks (issue_key, author, question, block_artifact_id, block_id)
		values ($1, '{"kind":"user","id":"`+dispatchTestLogin+`"}', 'Which way?', $2::uuid, 'q1')
	`, open, asked.id)
	marked := makeTypedDocument(t, p, label, open, "Marked by "+label+".md")
	seedRemovalRow(t, builds, "the delete mark of "+marked.id, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), '{"kind":"user","id":"bob"}', 1)
	`, marked.id)
	closed, _ := createDocument(t, p, project, "A closed issue of "+label, "The spec.\n")
	closedDocument := makeTypedDocument(t, p, label, closed, "Closed under "+label+".md")
	p.call(t, http.MethodPatch, "/api/v1/issues/"+closed, `{"status":"done"}`, http.StatusOK)
	var projectDocument struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		jsonBody(t, map[string]string{"name": "Runbook of " + label + ".md"}), http.StatusCreated), &projectDocument); err != nil {
		t.Fatalf("read the project document %s made: %v", label, err)
	}
	return []removalCase{
		{what: "an agent's delete of an untouched document", id: agents.id, header: agentRemovalHeader(), body: agentRemovalBody,
			status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED"},
		{what: "an agent's delete of an id that names nothing", id: "00000000-0000-4000-8000-000000000000", header: agentRemovalHeader(),
			body: agentRemovalBody, status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED", removed: true},
		{what: "a closed issue's untouched document", id: closedDocument.id, header: person, status: http.StatusConflict, code: "ISSUE_CLOSED"},
		{what: "the issue's spec", id: spec, header: person, status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED"},
		{what: "a project's document", id: projectDocument.Artifact.ID, header: person, status: http.StatusBadRequest, code: "ARTIFACT_PROJECT_DOCUMENT"},
		{what: "a written document", id: written, header: person, status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED"},
		{what: "an untouched document a comment points at", id: commented.id, header: person, status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED"},
		{what: "an untouched document an ask points at", id: asked.id, header: person, status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED"},
		{what: "an untouched document a database holds marked deleted", id: marked.id, header: person, status: http.StatusNoContent,
			removed: !current, marked: current},
		{what: "an untouched document of an open issue", id: untouched.id, header: person, status: http.StatusNoContent, removed: true},
	}
}

// removalFingerprint is what the database holds of the document id, read in one statement: its
// row's name, slug, kind and owner, the count of its rows in artifact_versions, doc_updates,
// document_search, comments, asks and artifact_deletions, the count of refs rows written from it,
// and its delete count. A document no table names reads removedFingerprint.
func removalFingerprint(t *testing.T, builds *twoBuilds, id string) string {
	t.Helper()
	var held string
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select concat_ws('|',
			coalesce((select concat_ws(',', name, slug, kind, issue_key, project_key) from artifacts where id = $1::uuid), ''),
			(select count(*) from artifact_versions where artifact_id = $1::uuid),
			(select count(*) from doc_updates where artifact_id = $1::uuid),
			(select count(*) from document_search where artifact_id = $1::uuid),
			(select count(*) from comments where anchor->>'artifact_id' = $1::text),
			(select count(*) from asks where block_artifact_id = $1::uuid),
			(select count(*) from artifact_deletions where artifact_id = $1::uuid),
			(select count(*) from refs where from_kind = 'artifact' and from_id = $1::text),
			coalesce((select delete_count from artifact_deletions where artifact_id = $1::uuid), 0))
	`, id).Scan(&held); err != nil {
		t.Fatalf("read what the database holds of document %s: %v", id, err)
	}
	return held
}

// removedFingerprint is removalFingerprint of a document no table names.
const removedFingerprint = "|0|0|0|0|0|0|0|0"

// requireRemovalAnswers sends each case of the table through p at /api/version and fails the test
// unless p gives the case's answer and leaves the document as the case says: removed, with no row
// of it in any table removalFingerprint reads, or exactly as it stood before the request; and its
// delete mark standing only where the case keeps it.
func requireRemovalAnswers(t *testing.T, builds *twoBuilds, p *dispatchProcess, version string, cases []removalCase) {
	t.Helper()
	for _, c := range cases {
		before := removalFingerprint(t, builds, c.id)
		answer := p.send(t, http.MethodDelete, "/api/"+version+"/artifacts/"+c.id, c.body, c.header)
		if answer.status != c.status || answer.code() != c.code {
			t.Errorf("the %s answers %s at /api/%s with %s, want %d %s", builds.buildName(p), c.what, version, answer, c.status, c.code)
			continue
		}
		after := removalFingerprint(t, builds, c.id)
		want := before
		if c.removed {
			want = removedFingerprint
		}
		if after != want {
			t.Errorf("after the %s answered %s at /api/%s the database holds %q of it, want %q (before the request: %q)",
				builds.buildName(p), c.what, version, after, want, before)
		}
		if _, markStands := documentRow(t, builds, c.id); markStands != c.marked {
			t.Errorf("after the %s answered %s at /api/%s its delete mark stands %t, want %t", builds.buildName(p), c.what, version, markStands, c.marked)
		}
	}
}

// requireNoDeletionState fails the test unless the database holds no row of artifact_deletions
// but those of seeded, the documents the test marked itself as a build of the marked delete marks
// them, and no artifact.restored event: what a rollback to legion-envoy-v36.7.0, which reads
// neither, must find. The first count reads a table this tree's migrations made, so a zero is a
// count and not a missing table.
func requireNoDeletionState(t *testing.T, builds *twoBuilds, when string, seeded ...string) {
	t.Helper()
	var marks, restores int
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from artifact_deletions where not (artifact_id::text = any($1::text[]))),
		       (select count(*)::int from events where type = 'artifact.restored')
	`, append([]string{}, seeded...)).Scan(&marks, &restores); err != nil {
		t.Fatalf("count the delete marks and the restores %s: %v", when, err)
	}
	if marks != 0 || restores != 0 {
		t.Errorf("%s the database holds %d rows of artifact_deletions the test did not write and %d artifact.restored events, want none", when, marks, restores)
	}
}

// This build answers every delete as legion-envoy-v36.7.0 does and serves no restore, while both
// builds serve one database. The delete table (removalCases) runs through this build at /api/v1
// and /api/v2, and through the previous build too where it serves no restore (legion-envoy-v36.7.0,
// or this tree built as the previous build): each case gets the same status and code from each
// build; only an untouched document of an open issue is removed, with no row of it left, and its
// name then takes a new upload through the previous build, which both builds read back
// (requirePreviousUploadIsNew), and one through this build; every refused document is left
// exactly as it stood; and no case writes a delete mark. A document a database holds marked
// deleted is the one case the builds answer differently, as removalCases says. Every restore
// this build answers is 409 RESTORE_NOT_AVAILABLE and writes nothing, of a live document and of a
// removed one's id (404 ARTIFACT_NOT_FOUND) alike. The expected answers are legion-envoy-v36.7.0's
// own, which the previous build gives in the same run where it is that release. Beside a release
// of the marked delete as the previous build, which answers its deletes otherwise, the table runs
// through this build alone. The row fails at a build that marks a document instead of removing it,
// takes a session's delete or a written or pointed-at document's, changes a document it refuses, or
// restores one.
func TestTwoBuildsRemoveOnlyAnUntouchedDocumentAndRestoreNone(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// The lane template is resolved; reserve the two slots the running pair needs.
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "DELR")
	current.createProject(t, project, "Documents two builds remove")
	open, spec := createDocument(t, current, project, "Documents a delete removes or refuses", "The spec.\n")

	var seeded []string
	var cases []removalCase
	removedAt := make(map[string]removalCase, 2)
	for _, version := range []string{"v1", "v2"} {
		cases = removalCases(t, builds, current, project, open, spec, builds.currentName()+" at "+version, true)
		seeded = append(seeded, cases[len(cases)-2].id)
		requireRemovalAnswers(t, builds, current, version, cases)
		removedAt[version] = cases[len(cases)-1]
	}
	requirePreviousUploadIsNew(t, builds, open, "Untouched by "+builds.currentName()+" at v1.md", removedAt["v1"].id)
	removed := removedAt["v2"]
	if again, _ := uploadVersionedDocument(t, current, open, "Untouched by "+builds.currentName()+" at v2.md", "# Again\n\nWritten after the removal.\n"); again == removed.id {
		t.Errorf("the upload under the removed document's name stored itself as %s, the removed id, want a new document", again)
	}
	written := cases[5].id
	for _, restore := range []struct {
		what, id string
		status   int
		code     string
	}{
		{"a live document", written, http.StatusConflict, "RESTORE_NOT_AVAILABLE"},
		{"a removed document's id", removed.id, http.StatusNotFound, "ARTIFACT_NOT_FOUND"},
	} {
		for _, version := range []string{"v1", "v2"} {
			answer := current.send(t, http.MethodPost, "/api/"+version+"/artifacts/"+restore.id+"/restores", "", asUser(dispatchTestLogin))
			if answer.status != restore.status || answer.code() != restore.code {
				t.Errorf("the %s answers the restore of %s at /api/%s with %s, want %d %s", builds.currentName(), restore.what, version, answer, restore.status, restore.code)
			}
		}
	}
	if text := current.send(t, http.MethodGet, "/api/v1/artifacts/"+removed.id+"/text", "", asUser(dispatchTestLogin)); text.status != http.StatusNotFound || text.code() != "ARTIFACT_TEXT_NOT_FOUND" {
		t.Errorf("the %s answers the by-id text of the removed document with %s, want 404 ARTIFACT_TEXT_NOT_FOUND", builds.currentName(), text)
	}
	requireNoDeletionState(t, builds, "after the "+builds.currentName()+"'s deletes and restores", seeded...)

	// The previous build's answer to the restore of a live document says which build it is: 200
	// from a release of the marked delete, 409 RESTORE_NOT_AVAILABLE from this tree built as the
	// previous build, and any other answer from legion-envoy-v36.7.0, which serves no such route.
	previousIsThisTree := false
	switch answer := previous.send(t, http.MethodPost, "/api/v1/artifacts/"+written+"/restores", "", asUser(dispatchTestLogin)); answer.status {
	case http.StatusOK:
		t.Logf("the %s serves the marked delete and the restore, so it answers its deletes otherwise than legion-envoy-v36.7.0, and the table runs through the %s alone",
			builds.previousName(), builds.currentName())
		return
	case http.StatusConflict:
		previousIsThisTree = true
	}
	for _, version := range []string{"v1", "v2"} {
		cases := removalCases(t, builds, current, project, open, spec, builds.previousName()+" at "+version, previousIsThisTree)
		if previousIsThisTree {
			seeded = append(seeded, cases[len(cases)-2].id)
		}
		requireRemovalAnswers(t, builds, previous, version, cases)
	}
	requireNoDeletionState(t, builds, "after the "+builds.previousName()+"'s deletes", seeded...)
}

// requirePreviousUploadIsNew uploads a document through the previous build under name, the name of
// the document removedID that this build removed from issue, and fails the test unless the upload
// answers 201 with a new document at version 1, which both builds then read. legion-envoy-v37.0.0
// and v36.7.0 find an upload's document by its name or slug and read no delete mark, so the upload
// makes a new document only where the removal left no row of the removed one: beside a build that
// marks a document deleted instead, it writes the next version of the marked document, under its id.
func requirePreviousUploadIsNew(t *testing.T, builds *twoBuilds, issue, name, removedID string) {
	t.Helper()
	const words = "Written by the previous build after the removal."
	answer := builds.previous().send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		documentUpload(t, name, "# Again\n\n"+words+"\n"), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated {
		t.Errorf("the %s answers the upload under the name of the document the %s removed with %s, want 201",
			builds.previousName(), builds.currentName(), answer)
		return
	}
	id, version, err := uploadedDocument(answer.body)
	if err != nil || id == "" {
		t.Errorf("read the %s's upload under the name of the document the %s removed: %v: %s",
			builds.previousName(), builds.currentName(), err, answer.body)
		return
	}
	if id == removedID || version != 1 {
		t.Errorf("the %s stored the upload under the name of the document the %s removed as version %d of %s, want version 1 of a new document, not of the removed %s",
			builds.previousName(), builds.currentName(), version, id, removedID)
		return
	}
	for _, reader := range []*dispatchProcess{builds.previous(), builds.current()} {
		if text := reader.documentText(t, id); !strings.Contains(text, words) {
			t.Errorf("the %s reads the document the %s uploaded under the removed document's name as %q, want it to hold %q",
				builds.buildName(reader), builds.previousName(), text, words)
		}
	}
}

// documentUpload is the JSON upload of markdown under name.
func documentUpload(t *testing.T, name, markdown string) string {
	t.Helper()
	return jsonBody(t, map[string]string{"name": name, "content": markdown})
}

// uploadVersionedDocument uploads markdown as the issue's document name through p: a new document, or the
// next version of the document the name finds. It answers the document's id and the number of
// the version the upload wrote.
func uploadVersionedDocument(t *testing.T, p *dispatchProcess, issue, name, markdown string) (string, int) {
	t.Helper()
	uploaded := p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", documentUpload(t, name, markdown), http.StatusCreated)
	id, version, err := uploadedDocument(uploaded)
	if err != nil || id == "" || version == 0 {
		t.Fatalf("upload %s to %s: %v: %s", name, issue, err, uploaded)
	}
	return id, version
}

// uploadedDocument reads an upload's answer: the id of the document it wrote and the number of the
// version it wrote, each zero where the answer names none, and the error of a body that is not
// JSON of that shape.
func uploadedDocument(body []byte) (id string, version int, err error) {
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err = json.Unmarshal(body, &answer); err != nil {
		return "", 0, err
	}
	return answer.Artifact.ID, answer.Version.Number, nil
}
