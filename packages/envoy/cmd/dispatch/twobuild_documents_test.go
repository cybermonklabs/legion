//go:build twobuild

package main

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

const referenceServerURL = "https://dispatch.test"

func referenceEnv() map[string]string {
	return map[string]string{"DISPATCH_SERVER_URL": referenceServerURL}
}

type documentSide struct {
	name     string
	process  *dispatchProcess
	corpus   string
	fixtures string
	manifest blockManifest
	page     pageParameters
}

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
			page:     currentManifest.page(true),
		},
	}
}

type elementVersions struct {
	Since          *int `json:"since"`
	CreatableSince *int `json:"creatable_since"`
}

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
	Parents    []string                     `json:"parents"`
}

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

func (m blockManifest) creatable() int {
	creatable := 0
	for _, element := range m.declared() {
		if since, _ := element.numbers(); m.creates(element) {
			creatable = max(creatable, since)
		}
	}
	return creatable
}

func (m blockManifest) creates(element elementVersions) bool {
	_, creatableSince := element.numbers()
	return creatableSince <= m.Version
}

type pageParameters struct {
	query     url.Values
	token     string
	version   int
	creatable int
}

func (p pageParameters) String() string { return "?" + p.query.Encode() + " with token " + p.token }

func (m blockManifest) page(sendsCreatable bool) pageParameters {
	query := url.Values{"schema_version": {strconv.Itoa(m.Version)}}
	creatable := 1
	if sendsCreatable {
		creatable = m.creatable()
		query.Set("schema_creatable", strconv.Itoa(creatable))
	}
	return pageParameters{query: query, token: strconv.Itoa(m.Version), version: m.Version, creatable: creatable}
}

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

func appendParagraph(t *testing.T, p *dispatchProcess, artifactID, paragraph string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", paragraphEdit(t, paragraph), http.StatusOK)
}

func paragraphEdit(t *testing.T, paragraph string) string {
	t.Helper()
	return jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": paragraph + "\n"}}})
}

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

const (
	hocuspocusSync          = 0
	hocuspocusAuth          = 2
	hocuspocusAuthToken     = 0
	hocuspocusAuthDenied    = 1
	hocuspocusAuthenticated = 2
	writableScope           = "read-write"
	readOnlyScope           = "readonly"
)

type fleetNumbers struct {
	minVersion, maxCreatable int
	live                     int
}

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

func admittedScope(writer, reader documentSide, fleet fleetNumbers) string {
	if len(reader.manifest.Nodes) == 0 {
		if writer.page.token == strconv.Itoa(reader.manifest.Version) {
			return writableScope
		}
		return readOnlyScope
	}
	if writer.page.creatable <= min(fleet.minVersion, fleet.maxCreatable) &&
		writer.page.version >= max(fleet.maxCreatable, writer.manifest.Version) {
		return writableScope
	}
	return readOnlyScope
}

type documentSocket struct {
	artifactID string
	scope      string
	connection *gws.Conn
	answered   chan struct{}
	ended      chan struct{}
	endErr     error
}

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

var corpusSkipped = map[string]string{
	"requirements-tasks-and-checks.md":               "its plan tasks and checks point at blocks of a document no project this row creates holds, and a stored block pointer is held to a block the database has (CheckBlockPointers)",
	"task-form-typed-check.md":                       "its check points at a block of a document no project this row creates holds, and a stored block pointer is held to a block the database has (CheckBlockPointers)",
	"task-form-typed-plan_task.md":                   "its plan task points at a block of a document no project this row creates holds, and a stored block pointer is held to a block the database has (CheckBlockPointers)",
	"ask-opening-with-a-list.md":                     "its ask writes its options and no question, which a whole write refuses, whichever build takes it (pmdoc.AskWrittenContentError)",
	"footnote-definition-ask-opening-with-a-list.md": "its ask writes its options and no question, which a whole write refuses, whichever build takes it (pmdoc.AskWrittenContentError)",
}

func corpusSkips(file string, markdown []byte) bool {
	if _, skipped := corpusSkipped[file]; skipped {
		return true
	}
	return bytes.ContainsRune(markdown, 0)
}

var corpusSkippedWhereTheReaderLacksTheFix = map[string]string{
	"hard-breaks-before-inline-html.md": "the previous build writes a hard break before HTML that opens a block at the start of a line in a form that Go's reader refuses, the defect this build fixes, so its edit cannot keep this build's bytes for those blocks",
}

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
		if corpusSkips(file, markdown) {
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

func typedBlockID(name string) string { return "tb-" + name }

func typedBlocksMarkdown(t *testing.T, writer, reader blockManifest) string {
	t.Helper()
	byWriter, byReader := writer.declared(), reader.declared()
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

type servedReview struct {
	Version int         `json:"version"`
	State   string      `json:"state"`
	Actor   model.Actor `json:"actor"`
}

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

type hrefRow struct {
	Href string `json:"href"`
	Ref  string `json:"ref"`
}

func hrefTable(t *testing.T, fixtures string) []hrefRow {
	t.Helper()
	var hrefs []hrefRow
	readFixture(t, fixtures, "dispatch-href-references.json", &hrefs)
	return hrefs
}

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

type hrefReadApart struct {
	href, writerRef, readerRef string
	writerRow, readerRow       string
	d10                        bool
}

var decisionsPage = regexp.MustCompile(`^/issues/([A-Z][A-Z0-9]*-[1-9][0-9]*)/decisions(#.*)?$`)

func decisionsReadings(href string, readings ...string) bool {
	match := decisionsPage.FindStringSubmatch(href)
	if match == nil || len(readings) != 2 {
		return false
	}
	issue, document := "dispatch://"+match[1]+"/decisions", "dispatch://"+match[1]+"/artifact/"+refs.RetiredDecisionsSlug
	return (readings[0] == issue && readings[1] == document) || (readings[0] == document && readings[1] == issue)
}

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

func refRow(t *testing.T, side documentSide, href, ref string) string {
	t.Helper()
	parsed, ok := text.ParseRef(ref, text.Origins{})
	if !ok {
		t.Fatalf("the %s's href table maps %s to %s, which names no reference", side.name, href, ref)
	}
	return parsed.Kind + " " + text.TargetID(parsed)
}

func (href hrefReadApart) documentReading() string {
	if strings.HasPrefix(href.writerRow, "artifact ") {
		return href.writerRow
	}
	return href.readerRow
}

func (href hrefReadApart) otherReading(row string) string {
	if row == href.writerRow {
		return href.readerRow
	}
	return href.writerRow
}

func opensTypedBlock(body string) bool {
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, ":::") {
			return true
		}
	}
	return false
}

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

func documentRefs(t *testing.T, builds *twoBuilds, artifactID string) []string {
	t.Helper()
	return queryRows(t, builds, "read the document's refs", `
		select to_kind || ' ' || to_id from refs
		where from_kind = 'artifact' and from_id = $1
		order by 1
	`, artifactID)
}

func documentBlockEdges(t *testing.T, builds *twoBuilds, artifactID string) []string {
	t.Helper()
	return queryRows(t, builds, "read the document's block edges", `
		select to_kind || ' ' || to_id from block_refs
		where artifact_id = $1::uuid
		order by 1
	`, artifactID)
}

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

func readsTabAddresses(t *testing.T, fixtures string) bool {
	t.Helper()
	for _, row := range readReferenceTables(t, fixtures).texts {
		if strings.Contains(row.Body, "dispatch://CORE-45/plan") {
			return true
		}
	}
	return false
}

func formsOnlyMarkdown(key string) string {
	return "# Forms only the writer reads\n\nThe plan: dispatch://" + key + "/plan.\n\nThe verification: dispatch://" + key + "/verification.\n"
}

func issueTwiceMarkdown(key string) string {
	return "# The issue twice\n\nThe issue is " + key + ".\n\nIts plan: dispatch://" + key + "/plan.\n"
}

type documentEdgesWritten struct {
	id           string
	refs, blocks []string
}

func writtenEdges(t *testing.T, builds *twoBuilds, artifactID string) documentEdgesWritten {
	t.Helper()
	written := documentEdgesWritten{id: artifactID, refs: documentRefs(t, builds, artifactID), blocks: documentBlockEdges(t, builds, artifactID)}
	if len(written.refs) == 0 || len(written.blocks) == 0 {
		t.Fatalf("the writer indexed document %s to refs rows %v and block edges %v, want both", artifactID, written.refs, written.blocks)
	}
	return written
}

func (written documentEdgesWritten) back(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	return slices.Equal(documentRefs(t, builds, written.id), written.refs) &&
		slices.Equal(documentBlockEdges(t, builds, written.id), written.blocks)
}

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

func requireEachTriggerOwesTheDocument(t *testing.T, builds *twoBuilds, writer, reader documentSide, project, key string) {
	_, twin := createDocument(t, writer.process, project, "Forms only the writer reads, written by it", formsOnlyMarkdown(key))
	onlyForms := writtenEdges(t, builds, twin)
	_, issueTwice := createDocument(t, writer.process, project, "The issue twice", issueTwiceMarkdown(key))
	twice := writtenEdges(t, builds, issueTwice)

	_, readerWrote := createDocument(t, reader.process, project, "Forms only the writer reads, written by the reader", formsOnlyMarkdown(key))
	versionOwed := documentEdgesWritten{id: readerWrote, refs: onlyForms.refs, blocks: onlyForms.blocks}
	testwait.Until(t, "the "+writer.name+" to write its edges of the forms only it reads for the document the "+reader.name+" created holding them, owed by its version alone",
		func() (bool, bool) {
			back := versionOwed.back(t, builds)
			return back, back
		})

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

const agentRemovalBody = `{"actor":{"kind":"session","id":"two-builds-agent"}}`

func agentRemovalHeader() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func seedRemovalRow(t *testing.T, builds *twoBuilds, what, statement string, args ...any) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("write %s: %v", what, err)
	}
}

func removalCases(t *testing.T, builds *twoBuilds, p *dispatchProcess, project, open, spec, label string, current bool) []removalCase {
	t.Helper()
	person := asUser(dispatchTestLogin)
	untouched := makeTypedDocument(t, p, label, open, "Untouched by "+label+".md")
	agents := makeTypedDocument(t, p, label, open, "Asked of an agent by "+label+".md")
	written, _ := uploadVersionedDocument(t, p, open, "Written by "+label+".md", "# Written\n\nWords somebody wrote.\n")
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

const removedFingerprint = "|0|0|0|0|0|0|0|0"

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

func documentUpload(t *testing.T, name, markdown string) string {
	t.Helper()
	return jsonBody(t, map[string]string{"name": name, "content": markdown})
}

func uploadVersionedDocument(t *testing.T, p *dispatchProcess, issue, name, markdown string) (string, int) {
	t.Helper()
	uploaded := p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", documentUpload(t, name, markdown), http.StatusCreated)
	id, version, err := uploadedDocument(uploaded)
	if err != nil || id == "" || version == 0 {
		t.Fatalf("upload %s to %s: %v: %s", name, issue, err, uploaded)
	}
	return id, version
}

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
