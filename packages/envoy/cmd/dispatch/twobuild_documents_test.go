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
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/heavybodies"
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

func (b *twoBuilds) previousManifest(t *testing.T) blockManifest {
	t.Helper()
	return readManifest(t, b.build.path("pmdoc", "schema", "blocks.json"))
}

func (b *twoBuilds) previousPage(t *testing.T) pageParameters {
	t.Helper()
	return b.previousManifest(t).page(pageSendsCreatable(t, b.build.path("web")))
}

func (b *twoBuilds) documentSides(t *testing.T) []documentSide {
	t.Helper()
	tree := filepath.Join("..", "..", "internal", "dispatch")
	currentManifest := readManifest(t, filepath.Join(tree, "pmdoc", "schema", "blocks.json"))
	return []documentSide{
		{
			name:     b.buildName(b.previous()),
			process:  b.previous(),
			corpus:   b.build.path("pmdoc", "testdata", "corpus"),
			fixtures: b.build.path("text", "testdata"),
			manifest: b.previousManifest(t),
			page:     b.previousPage(t),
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

func (m blockManifest) creatable() int {
	counted := m.declared()
	for _, name := range contracts.UncountedImageAttributes {
		delete(counted, "node image."+name)
	}
	creatable := 0
	for _, element := range counted {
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
	query          url.Values
	token          string
	version        int
	creatable      int
	sendsCreatable bool
}

func (p pageParameters) String() string { return "?" + p.query.Encode() + " with token " + p.token }

func newPageParameters(version, creatable int, sendsCreatable bool) pageParameters {
	query := url.Values{"schema_version": {strconv.Itoa(version)}}
	if sendsCreatable {
		query.Set("schema_creatable", strconv.Itoa(creatable))
	} else {
		creatable = 1
	}
	return pageParameters{query: query, token: strconv.Itoa(version), version: version, creatable: creatable, sendsCreatable: sendsCreatable}
}

func (m blockManifest) page(sendsCreatable bool) pageParameters {
	return newPageParameters(m.Version, m.creatable(), sendsCreatable)
}

func (m blockManifest) refusesAPageWithoutCreatable() bool {
	return slices.ContainsFunc(m.Nodes, func(node manifestElement) bool { return len(node.AttributeVersions) > 0 })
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
	numbers, err := b.tryFleet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return numbers
}

func (b *twoBuilds) liveWindow(ctx context.Context) (time.Duration, error) {
	server := b.current()
	select {
	case <-server.Exited:
		server = b.previous()
	default:
	}
	var rechecks struct {
		LiveWindowMs int64 `json:"live_window_ms"`
	}
	if _, err := tryGetJSON(ctx, server, "/api/v1/artifacts/_test/schema-rechecks", &rechecks); err != nil {
		return 0, err
	}
	return time.Duration(rechecks.LiveWindowMs) * time.Millisecond, nil
}

func (b *twoBuilds) tryFleet(ctx context.Context) (fleetNumbers, error) {
	window, err := b.liveWindow(ctx)
	if err != nil {
		return fleetNumbers{}, fmt.Errorf("read the server's live window: %w", err)
	}
	var numbers fleetNumbers
	if err := b.database.Pool.QueryRow(ctx, `
		select count(*), coalesce(min(schema_version), 0), coalesce(max(schema_creatable), 0)
		from server_processes
		where heartbeat_at > now() - make_interval(secs => $1)`,
		window.Seconds()).Scan(&numbers.live, &numbers.minVersion, &numbers.maxCreatable); err != nil {
		return fleetNumbers{}, fmt.Errorf("read the live fleet's schema numbers: %w", err)
	}
	if numbers.live == 0 {
		return fleetNumbers{}, answerError{errors.New("the registry holds no live server process, so there is no fleet to admit a page by")}
	}
	return numbers, nil
}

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

type documentSocket struct {
	artifactID string
	scope      string
	connection *gws.Conn
	answered   chan bool
	ended      chan struct{}
	endErr     error
	doc        *crdt.Doc
	mu         sync.Mutex
	applyErr   error
}

func openDocumentSocket(t *testing.T, server *dispatchProcess, artifactID string, page pageParameters) *documentSocket {
	t.Helper()
	return openDocumentSocketUntil(t, t, server, artifactID, page)
}

func openDocumentSocketUntil(t, owner *testing.T, server *dispatchProcess, artifactID string, page pageParameters) *documentSocket {
	t.Helper()
	address := "ws://127.0.0.1:" + strconv.Itoa(server.port) + "/ws/doc/" + artifactID + "?" + page.query.Encode()
	connection, response, err := socketDialer(t).Dial(address, http.Header{"X-Dispatch-User": {dispatchTestLogin}})
	if err != nil {
		status := 0
		var body []byte
		if response != nil {
			status = response.StatusCode
			body, _ = io.ReadAll(response.Body)
		}
		t.Fatalf("open the document socket %s: status %d %s: %v", address, status, body, err)
	}
	socket := &documentSocket{artifactID: artifactID, connection: connection, answered: make(chan bool, 1), ended: make(chan struct{}), doc: crdt.New()}
	owner.Cleanup(func() {
		_ = connection.Close()
		<-socket.ended
	})
	auth := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(hocuspocusAuth)
		encoder.WriteVarUint(hocuspocusAuthToken)
		encoder.WriteVarString(page.token)
	})
	scopes := make(chan string, 1)
	go func() {
		roomAnswered := false
		defer close(socket.ended)
		defer close(socket.answered)
		defer close(scopes)
		for {
			_, message, err := connection.ReadMessage()
			if err != nil {
				socket.endErr = err
				return
			}
			decoder := encoding.NewDecoder(message)
			if _, err := decoder.ReadVarString(); err != nil {
				continue
			}
			kind, err := decoder.ReadVarUint()
			if err != nil {
				continue
			}
			if kind == hocuspocusSync {
				if step := socket.applySync(decoder.RemainingBytes()); step == ygsync.MsgSyncStep2 && !roomAnswered {
					roomAnswered = true
					socket.answered <- true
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
	if err := connection.WriteMessage(gws.BinaryMessage, auth); err != nil {
		t.Fatalf("authenticate the document socket: %v", err)
	}
	answer := testwait.Receive(t, "the server to answer the document socket's authentication for "+artifactID, scopes)
	if answer == "" {
		t.Fatalf("the document socket for %s closed before the server answered its authentication: %v", artifactID, socket.endErr)
	}
	socket.scope = strings.TrimPrefix(answer, "scope ")
	return socket
}

func (s *documentSocket) askRoomForState(t *testing.T) {
	t.Helper()
	ask := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(s.artifactID)
		encoder.WriteVarUint(hocuspocusSync)
		encoder.WriteRaw(ygsync.EncodeSyncStep1(crdt.New()))
	})
	if err := s.connection.WriteMessage(gws.BinaryMessage, ask); err != nil {
		t.Fatalf("send the room of document %s a sync step 1: %v", s.artifactID, err)
	}
}

func (s *documentSocket) awaitRoomAnswer(t *testing.T) {
	t.Helper()
	if !testwait.Receive(t, "the room of document "+s.artifactID+" to answer the socket's sync step 1", s.answered) {
		t.Fatalf("the socket for document %s closed before its room answered its sync step 1: %v", s.artifactID, s.endErr)
	}
}

func (s *documentSocket) closed() bool {
	select {
	case <-s.ended:
		return true
	default:
		return false
	}
}

func (s *documentSocket) applySync(payload []byte) int {
	kind, _, err := ygsync.ReadSyncMessage(payload)
	if err != nil {
		s.noteApplyFailure(fmt.Errorf("read a sync message of document %s: %w", s.artifactID, err))
		return -1
	}
	if _, err := ygsync.ApplySyncMessage(s.doc, payload, nil); err != nil {
		s.noteApplyFailure(fmt.Errorf("apply a sync message of document %s: %w", s.artifactID, err))
	}
	return kind
}

func (s *documentSocket) noteApplyFailure(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applyErr == nil {
		s.applyErr = err
	}
}

func (s *documentSocket) text(t *testing.T) string {
	t.Helper()
	s.mu.Lock()
	failed := s.applyErr
	s.mu.Unlock()
	if failed != nil {
		t.Fatalf("the socket for document %s holds no copy of it: %v", s.artifactID, failed)
	}
	return renderDocument(s.doc)
}

func (s *documentSocket) awaitText(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, "the room of document "+s.artifactID+" to send the socket the document it renders as "+strconv.Quote(want)+" (what the socket's copy renders, last read)", func() (string, bool) {
		got := s.text(t)
		if got == want {
			return got, true
		}
		if s.closed() {
			t.Fatalf("the socket for document %s closed before its copy rendered\n%q\nit renders\n%q: %v", s.artifactID, want, got, s.endErr)
		}
		return got, false
	})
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

func TestTwoBuildsReadAndEditEachOthersDocuments(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	previousRecordsRoomState := hasTable(t, soloDatabase(t, build.executable()), "doc_room_state")
	t.Logf("previous build %s records document room state: %t", build.commit, previousRecordsRoomState)
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	env := referenceIndexWakeEnv()
	builds.startPrevious(t, env)
	builds.startCurrent(t, env)
	sides := builds.documentSides(t)
	requests := testwait.Context(t)
	for _, side := range sides {
		side.process.requests = requests
	}
	if _, err := builds.database.Pool.Exec(t.Context(), `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("enable corpus SQL observation: %v", err)
	}
	liveSQL := readCorpusSQL(t, builds)
	liveSQLStart := time.Now()
	var corpora [2][]corpusDocument
	var directions, projects [2]string
	var running sync.WaitGroup
	var afterCorpus [2]func(*testing.T)
	for index, writer := range sides {
		reader := sides[1-index]
		directions[index] = writer.name + " writes, " + reader.name + " reads"
		projects[index] = uniqueProjectKey(t, "DOC")
		writer.process.createProject(t, projects[index], "Two builds")
	}
	for index, writer := range sides {
		reader := sides[1-index]
		running.Go(func() {
			t.Run(directions[index]+" corpus", func(t *testing.T) {
				corpora[index] = requireCorpusCrossesBuilds(t, builds, writer, reader, projects[index])
			})
		})
		running.Go(func() {
			t.Run(directions[index], func(t *testing.T) {
				project := projects[index]
				t.Run("a room resident on the reader takes the writer's edit", func(t *testing.T) {
					requireResidentRoomTakesTheWritersEdit(t, builds, writer, reader, project, previousRecordsRoomState)
				})
				t.Run("approval carry", func(t *testing.T) {
					requireApprovalCarriedAcrossBuilds(t, writer, reader, project)
				})
				t.Run("references", func(t *testing.T) {
					afterCorpus[index] = requireReferencesKeptAcrossBuilds(t, builds, writer, reader, project)
				})
			})
		})
	}
	running.Wait()
	for index, requireRebuiltEdges := range afterCorpus {
		if requireRebuiltEdges != nil {
			t.Run(directions[index]+" restores edges after rebuild", requireRebuiltEdges)
		}
	}
	if t.Failed() {
		return
	}
	reportCorpusSQL(t, builds, "live", liveSQL, time.Since(liveSQLStart), len(corpora[0])+len(corpora[1]))
	profileCorpusOperations(t, builds, sides, projects, corpora)
}

func (m blockManifest) readsLinkedImages() bool {
	return slices.ContainsFunc(m.Nodes, func(node manifestElement) bool {
		link, declared := node.AttributeVersions["link"]
		since, _ := link.numbers()
		return node.Name == "image" && declared && since <= m.Version
	})
}

func (m blockManifest) createsLinkedImages() bool {
	return slices.ContainsFunc(m.Nodes, func(node manifestElement) bool {
		link, declared := node.AttributeVersions["link"]
		return node.Name == "image" && declared && m.creates(link)
	})
}

const linkedImagesCorpus = "linked-images.md"

func TestTwoReleasesEditAPictureAfterEachOther(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	sides := builds.documentSides(t)
	previous, current := sides[0], sides[1]
	project := uniqueProjectKey(t, "LIM")
	current.process.createProject(t, project, "Pictures across two builds")
	const (
		plain  = `![x](i.png "t")`
		linked = `[![x](i.png "t")](https://u.com "lt")`
	)
	document := func(picture string) string { return "# Pictures\n\nBefore " + picture + " after.\n\nThe last line.\n" }
	requireReadings := func(t *testing.T, artifactID, after, want string) {
		t.Helper()
		waitForSettlementOwed(t, builds.database, artifactID, false)
		for _, side := range sides {
			if got := side.process.documentText(t, artifactID); got != want {
				t.Fatalf("after %s, the %s reads\n%q\nwant\n%q", after, side.name, got, want)
			}
		}
	}
	editReadOn := func(t *testing.T, reader, writer documentSide, artifactID, find, with string) {
		t.Helper()
		writer.process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", jsonBody(t, map[string]any{
			"ops":          []map[string]string{{"op": "replace", "find": find, "with": with}},
			"precondition": map[string]string{"document": reader.process.documentToken(t, artifactID)},
		}), http.StatusOK)
	}

	for _, order := range [][2]documentSide{{previous, current}, {current, previous}} {
		for _, picture := range []string{plain, linked} {
			_, artifactID := createDocument(t, order[0].process, project, "A picture", document(picture))
			t.Run(fmt.Sprintf("the %s writes %s first", order[0].name, picture), func(t *testing.T) {
				t.Parallel()
				want := document(picture)
				if order[0].name == previous.name && !previous.manifest.createsLinkedImages() {
					want = document(plain)
				}
				requireReadings(t, artifactID, "the document's creation", want)
				last := "The last line."
				for round := range 4 {
					writer, reader := order[(round+1)%2], order[round%2]
					line := fmt.Sprintf("Edit %d, on the %s.", round+1, writer.name)
					editReadOn(t, reader, writer, artifactID, last, line)
					want, last = strings.Replace(want, last, line, 1), line
					requireReadings(t, artifactID, line, want)
				}
			})
		}
	}

	decided := strings.Replace(document(linked), "The last line.\n", ":::decision{#d1 replaced=\"false\"}\nThe census runs first.\n:::\n\nThe last line.\n", 1)
	_, approved := createDocument(t, current.process, project, "An approved picture", decided)
	t.Run("an approved document with a decision", func(t *testing.T) {
		t.Parallel()
		want, artifactID := decided, approved
		requireReadings(t, artifactID, "the document's creation", want)
		current.process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", `{"state":"approved"}`, http.StatusCreated)
		last := "The last line."
		for _, writer := range []documentSide{previous, current} {
			line := "An edit on the " + writer.name + "."
			editReadOn(t, writer, writer, artifactID, last, line)
			want, last = strings.Replace(want, last, line, 1), line
			requireReadings(t, artifactID, line, want)
		}
	})

	issue, _ := createDocument(t, current.process, project, "A picture's link", "The picture stands in a file.\n")
	t.Run("a link set and removed again", func(t *testing.T) {
		t.Parallel()
		const name = "picture.md"
		uploads := "/api/v1/issues/" + issue + "/artifacts"
		uploadReadOn := func(reader, writer documentSide, picture string) string {
			body := excerptUploadBody(t, reader.process, uploads, name, document(picture))
			answer := writer.process.send(t, http.MethodPost, uploads, body, asUser(dispatchTestLogin))
			return decodeExcerptUpload(t, issue, name, answer).ID
		}
		artifactID := uploadReadOn(previous, previous, plain)
		uploadReadOn(previous, current, linked)
		requireReadings(t, artifactID, "the link is set", document(linked))
		uploadReadOn(previous, current, plain)
		requireReadings(t, artifactID, "the link is removed", document(plain))
		editReadOn(t, current, previous, artifactID, "The last line.", "The end.")
		requireReadings(t, artifactID, "an edit on the "+previous.name, strings.Replace(document(plain), "The last line.", "The end.", 1))
	})
}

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

type corpusDocument struct{ file, artifactID string }

func requireCorpusCrossesBuilds(t *testing.T, builds *twoBuilds, writer, reader documentSide, project string) []corpusDocument {
	fleet := builds.fleet(t)
	files := corpusFiles(t, writer.corpus)
	phase := time.Now()
	created := make([]corpusDocument, len(files))
	const workers = 3
	t.Run("write corpus", func(t *testing.T) {
		for worker := range workers {
			t.Run(strconv.Itoa(worker), func(t *testing.T) {
				t.Parallel()
				step := "creating its issue"
				defer func() {
					if t.Failed() {
						t.Logf("worker %d ended while %s", worker, step)
					}
				}()
				holder := createExcerptIssue(t, writer.process, project, "Corpus documents")
				artifacts := "/api/v1/issues/" + holder + "/artifacts"
				for index := worker; index < len(files); index += workers {
					file := files[index]
					step = "reading " + file
					var markdown []byte
					var err error
					testwait.Returns(t, "the read of "+file, func() { markdown, err = os.ReadFile(filepath.Join(writer.corpus, file)) })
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
					name := fmt.Sprintf("corpus-%d.md", index)
					step = "uploading " + file
					artifactID, version := uploadText(t, writer.process, artifacts, name, string(markdown), nil)
					if version != 1 {
						t.Fatalf("%s: the %s stored the corpus document at version %d, want 1", file, writer.name, version)
					}
					created[index] = corpusDocument{file: file, artifactID: artifactID}
				}
			})
		}
	})
	created = slices.DeleteFunc(created, func(document corpusDocument) bool { return document.artifactID == "" })
	t.Logf("created the corpus documents in %s", time.Since(phase))
	phase = time.Now()
	ids := make([]string, len(created))
	for i := range created {
		ids[i] = created[i].artifactID
	}
	if len(ids) == 0 {
		t.Fatalf("no corpus documents were created from %s", writer.corpus)
	}
	reading := testwait.ReadingContext(t)
	type settlementReading struct {
		Pending int
		Err     error
	}
	testwait.Until(t, "every corpus document to settle (pending settlements)", func() (settlementReading, bool) {
		var got settlementReading
		got.Err = builds.database.Pool.QueryRow(reading, `
			select count(*) from doc_settlements_pending where artifact_id = any($1::uuid[])
		`, ids).Scan(&got.Pending)
		return got, got.Err == nil && got.Pending == 0
	})
	t.Logf("settled the corpus documents in %s", time.Since(phase))
	phase = time.Now()
	sockets := make([]*documentSocket, len(created))
	scope := admittedScope(writer, reader, fleet)
	if !t.Run("read and edit corpus", func(group *testing.T) {
		for worker := range workers {
			group.Run(strconv.Itoa(worker), func(row *testing.T) {
				row.Parallel()
				step := "starting"
				defer func() {
					if row.Failed() {
						row.Logf("worker %d ended while %s", worker, step)
					}
				}()
				for index := worker; index < len(created); index += workers {
					document := created[index]
					file, artifactID := document.file, document.artifactID
					step = "reading and editing " + file
					first := writer.process.documentText(row, artifactID)
					reader.process.documentText(row, artifactID)

					paragraph := "Appended on the " + reader.name + " to " + file + "."
					appendParagraph(row, reader.process, artifactID, paragraph)
					if got, want := writer.process.documentText(row, artifactID), withParagraph(first, paragraph); got != want {
						row.Errorf("%s: after the %s appended a paragraph, the %s renders\n%q\nwant its first render with the paragraph after it\n%q",
							file, reader.name, writer.name, got, want)
					}

					socket := openDocumentSocketUntil(row, t, reader.process, artifactID, writer.page)
					if socket.scope != scope {
						row.Errorf("%s: the %s admits a socket with the %s page's parameters (%s) as %q, want %q",
							file, reader.name, writer.name, writer.page, socket.scope, scope)
					}
					socket.askRoomForState(row)
					sockets[index] = socket
				}
			})
		}
	}) {
		return nil
	}
	t.Logf("read and edited the corpus and started room sync in %s", time.Since(phase))
	phase = time.Now()
	for _, socket := range sockets {
		socket.awaitRoomAnswer(t)
	}
	t.Logf("received the remaining room answers in %s", time.Since(phase))
	for _, socket := range sockets {
		if socket.closed() {
			t.Errorf("the %s closed the socket it admitted for document %s: %v", reader.name, socket.artifactID, socket.endErr)
		}
	}
	t.Logf("%d corpus documents of the %s read, took an edit and kept a socket open on the %s, admitted %s by a fleet reading version %d and creating up to %d",
		len(created), writer.name, reader.name, admittedScope(writer, reader, fleet), fleet.minVersion, fleet.maxCreatable)
	return created
}

func requireResidentRoomTakesTheWritersEdit(t *testing.T, builds *twoBuilds, writer, reader documentSide, project string, previousRecordsRoomState bool) {
	t.Helper()
	const seed = "The reader's room is open across the writer's edit.\n"
	_, artifactID := createDocument(t, builds.current(), project, "A room resident on the "+reader.name, seed)
	type storedRoomState struct {
		generation int64
		head       int64
		removed    bool
		storedHead int64
	}
	readState := func() storedRoomState {
		t.Helper()
		var state storedRoomState
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `
			select generation, head, removed,
			       coalesce((select ceiling from doc_checkpoints where artifact_id = $1),
			                (select max(version) from doc_updates where artifact_id = $1), 0)
			from doc_room_state where artifact_id = $1
		`, artifactID).Scan(&state.generation, &state.head, &state.removed, &state.storedHead); err != nil {
			t.Fatalf("read the raw room state row for document %s: %v", artifactID, err)
		}
		return state
	}
	seeded := readState()
	if seeded.removed || seeded.head == 0 || seeded.head != seeded.storedHead {
		t.Fatalf("candidate-created document %s has raw room state %+v, want a present row recording its stored history", artifactID, seeded)
	}
	socket := openDocumentSocket(t, reader.process, artifactID, reader.page)
	socket.askRoomForState(t)
	socket.awaitRoomAnswer(t)
	before := socket.text(t)
	if before != seed {
		t.Fatalf("the room of document %s on the %s answered the socket's sync step 1 with\n%q\nwant the document as the current build created it\n%q",
			artifactID, reader.name, before, seed)
	}
	paragraph := "Appended on the " + writer.name + " while the " + reader.name + " held its room open."
	appendParagraph(t, writer.process, artifactID, paragraph)
	written := readState()
	if written.removed || written.generation != seeded.generation || written.storedHead <= seeded.storedHead {
		t.Fatalf("the %s's append changed raw room state from %+v to %+v, want the same present generation and a higher stored head", writer.name, seeded, written)
	}
	if writer.process == builds.previous() && !previousRecordsRoomState {
		if written.head != seeded.head || written.head >= written.storedHead {
			t.Fatalf("the previous build's append left raw room state %+v after seed %+v, want the existing row unchanged and behind the stored history", written, seeded)
		}
	} else if written.head != written.storedHead {
		t.Fatalf("the %s's append left raw room state %+v, want its row to record the stored head", writer.name, written)
	}
	socket.awaitText(t, withParagraph(before, paragraph))
	if socket.closed() {
		t.Errorf("the %s closed the socket its room sent the %s's edit to: %v", reader.name, writer.name, socket.endErr)
	}
	afterRead := readState()
	if afterRead != written {
		t.Errorf("the %s's resident read changed raw room state from %+v to %+v, want the writer's row and history unchanged", reader.name, written, afterRead)
	}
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
	askID := blockAskOf(t, writer.process, issueKey, typedBlockID("ask"))

	var approval servedReview
	answer := writer.process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	if err := json.Unmarshal(answer, &approval); err != nil || approval.State != "approved" {
		t.Fatalf("approve the typed-block document on the %s: %v: %s", writer.name, err, answer)
	}
	reader.process.call(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		`{"selected":["First"],"expected_edited_at":null}`, http.StatusOK)

	reading := testwait.ReadingContext(t)
	var reviews []servedReview
	testwait.Until(t, fmt.Sprintf("the answer on the %s to the ask block of a version the %s wrote and %s approved (version %d) to carry the approval to the next version",
		reader.name, writer.name, dispatchTestLogin, approval.Version), func() (withOutput[string], bool) {
		reviews = nil
		if _, err := tryGetJSON(reading, writer.process, "/api/v1/artifacts/"+artifactID+"/reviews", &reviews); err != nil {
			failOnAnswer(t, err)
			return readWith(err.Error(), reader.process.Output), false
		}
		return readWith(fmt.Sprintf("%+v", reviews), reader.process.Output), len(reviews) > 1 && reviews[0].State == "approved" && reviews[0].Version > approval.Version &&
			reviews[0].Actor == (model.Actor{Kind: "user", ID: dispatchTestLogin, Proven: true})
	})
	t.Logf("the %s carried the approval of version %d to version %d", reader.name, approval.Version, reviews[0].Version)
	return artifactID, approval.Version, reviews[0].Version
}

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
	refs, err := tryDocumentRefs(context.Background(), builds, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

func tryDocumentRefs(ctx context.Context, builds *twoBuilds, artifactID string) ([]string, error) {
	return tryQueryRows(ctx, builds, "read the document's refs", `
		select to_kind || ' ' || to_id from refs
		where from_kind = 'artifact' and from_id = $1
		order by 1
	`, artifactID)
}

func documentBlockEdges(t *testing.T, builds *twoBuilds, artifactID string) []string {
	t.Helper()
	edges, err := tryDocumentBlockEdges(context.Background(), builds, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return edges
}

func tryDocumentBlockEdges(ctx context.Context, builds *twoBuilds, artifactID string) ([]string, error) {
	return tryQueryRows(ctx, builds, "read the document's block edges", `
		select to_kind || ' ' || to_id from block_refs
		where artifact_id = $1::uuid
		order by 1
	`, artifactID)
}

func queryRows(t *testing.T, builds *twoBuilds, what, query string, args ...any) []string {
	t.Helper()
	read, err := tryQueryRows(context.Background(), builds, what, query, args...)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func tryQueryRows(ctx context.Context, builds *twoBuilds, what, query string, args ...any) ([]string, error) {
	rows, err := builds.database.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return read, nil
}

func awaitReferencesSettled(t *testing.T, builds *twoBuilds, artifactID string) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	wakeTwoBuildBlockIndexUntil(t, builds.database, "the document "+artifactID+" to owe no re-index", func() (string, bool) {
		var queued, indexed bool
		var owed string
		if err := builds.database.Pool.QueryRow(reading, `
			select exists (select 1 from refs_grammar_owed where id = $1::uuid),
			       coalesce((select b.version = (select max(v.number) from artifact_versions v where v.artifact_id = $1::uuid)
			                   and b.store_owed_at is null
			                 from document_block_versions b where b.artifact_id = $1::uuid), false),
			       coalesce((select string_agg(kind, ', ' order by kind) from refs_grammar_owed where id = $1::uuid), '')
		`, artifactID).Scan(&queued, &indexed, &owed); err != nil {
			return fmt.Sprintf("read what the document %s owes: %v", artifactID, err), false
		}
		return fmt.Sprintf("re-index queue rows %q, block index at its latest version with no store mark %v", owed, indexed),
			!queued && indexed
	})
}

func requireReferencesKeptAcrossBuilds(t *testing.T, builds *twoBuilds, writer, reader documentSide, project string) func(*testing.T) {
	shared, writerOnly := referencesMarkdown(t, writer.fixtures, reader.fixtures)
	key, artifactID := createDocument(t, writer.process, project, "Every reference form", shared)
	written := documentRefs(t, builds, artifactID)
	if len(written) == 0 {
		t.Fatalf("the %s wrote no refs rows for the body holding every reference form of its text/testdata", writer.name)
	}
	apart := hrefsReadApart(t, writer, reader)
	appendParagraph(t, reader.process, artifactID, "Rewritten on the "+reader.name+".")
	requireRefsKept(t, documentRefs(t, builds, artifactID), written, apart, "after the "+reader.name+" rewrote the body", writer.name, reader)
	var rewritten documentEdgesWritten
	var triggers formsTriggerDocuments
	if writerOnly != "" {
		rewritten = rewriteWriterOnlyReferences(t, builds, writer, reader, project, writerOnly)
		if reader.process == builds.previous() && readsTabAddresses(t, writer.fixtures) && !readsTabAddresses(t, reader.fixtures) {
			triggers = seedFormsTriggerDocuments(t, builds, writer, reader, project, key)
		}
	}
	waitForSettlementOwed(t, builds.database, artifactID, false)
	awaitReferencesSettled(t, builds, artifactID)
	dropped := requireRefsKept(t, documentRefs(t, builds, artifactID), written, apart, "after the "+reader.name+"'s rewrite settled", writer.name, reader)
	t.Logf("%d of the %d refs rows the %s wrote survived the %s's rewrite", len(written)-len(dropped), len(written), writer.name, reader.name)
	if writerOnly == "" {
		t.Logf("the %s's tables hold every reference form of the %s's: no body of forms only the %s reads", reader.name, writer.name, writer.name)
		return nil
	}
	requireWriterOnlyReferencesBack(t, builds, writer, reader, rewritten)
	if triggers.versionOwed.id == "" {
		return nil
	}
	return func(t *testing.T) {
		requireEachTriggerOwesTheDocument(t, builds, writer, reader, triggers)
	}
}

func rewriteWriterOnlyReferences(t *testing.T, builds *twoBuilds, writer, reader documentSide, project, markdown string) documentEdgesWritten {
	_, artifactID := createDocument(t, writer.process, project, "Every reference form only the writer reads", markdown)
	written := documentEdgesWritten{id: artifactID, refs: documentRefs(t, builds, artifactID), blocks: documentBlockEdges(t, builds, artifactID)}
	appendParagraph(t, reader.process, artifactID, "Rewritten on the "+reader.name+".")
	if lost, _ := refRowsMoved(documentRefs(t, builds, artifactID), written.refs); len(lost) > 0 {
		t.Logf("after the %s rewrote the body of the forms only the %s reads, it dropped %d of the %d rows the %s wrote:\n%s",
			reader.name, writer.name, len(lost), len(written.refs), writer.name, refRowsText(lost))
	}
	return written
}

func requireWriterOnlyReferencesBack(t *testing.T, builds *twoBuilds, writer, reader documentSide, rewrite documentEdgesWritten) {
	artifactID, written, writtenBlocks := rewrite.id, rewrite.refs, rewrite.blocks
	waitForSettlementOwed(t, builds.database, artifactID, false)
	reading := testwait.ReadingContext(t)
	wakeTwoBuildBlockIndexUntil(t, builds.database, fmt.Sprintf("all %d refs rows and %d block edges the %s wrote of the forms only it reads to be back after the %s's rewrite",
		len(written), len(writtenBlocks), writer.name, reader.name), func() (string, bool) {
		got, err := tryDocumentRefs(reading, builds, artifactID)
		if err != nil {
			return err.Error(), false
		}
		blocks, err := tryDocumentBlockEdges(reading, builds, artifactID)
		if err != nil {
			return err.Error(), false
		}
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

func (written documentEdgesWritten) back(ctx context.Context, builds *twoBuilds) (bool, error) {
	refs, err := tryDocumentRefs(ctx, builds, written.id)
	if err != nil || !slices.Equal(refs, written.refs) {
		return false, err
	}
	blocks, err := tryDocumentBlockEdges(ctx, builds, written.id)
	return err == nil && slices.Equal(blocks, written.blocks), err
}

func formsOwed(t *testing.T, builds *twoBuilds, artifactID string) bool {
	t.Helper()
	owed, err := tryFormsOwed(context.Background(), builds, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

func tryFormsOwed(ctx context.Context, builds *twoBuilds, artifactID string) (bool, error) {
	var owed bool
	if err := builds.database.Pool.QueryRow(ctx, `
		select exists (select 1 from refs_forms_owed where kind = 'artifact' and id = $1::uuid)
	`, artifactID).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether %s is owed: %w", artifactID, err)
	}
	return owed, nil
}

type formsTriggerDocuments struct {
	onlyForms, twice, versionOwed documentEdgesWritten
}

func seedFormsTriggerDocuments(t *testing.T, builds *twoBuilds, writer, reader documentSide, project, key string) formsTriggerDocuments {
	t.Helper()
	_, twin := createDocument(t, writer.process, project, "Forms only the writer reads, written by it", formsOnlyMarkdown(key))
	onlyForms := writtenEdges(t, builds, twin)
	_, issueTwice := createDocument(t, writer.process, project, "The issue twice", issueTwiceMarkdown(key))
	twice := writtenEdges(t, builds, issueTwice)
	_, readerWrote := createDocument(t, reader.process, project, "Forms only the writer reads, written by the reader", formsOnlyMarkdown(key))
	versionOwed := documentEdgesWritten{id: readerWrote, refs: onlyForms.refs, blocks: onlyForms.blocks}
	return formsTriggerDocuments{onlyForms: onlyForms, twice: twice, versionOwed: versionOwed}
}

func requireEachTriggerOwesTheDocument(t *testing.T, builds *twoBuilds, writer, reader documentSide, documents formsTriggerDocuments) {
	reading := testwait.ReadingContext(t)
	onlyForms, twice, versionOwed := documents.onlyForms, documents.twice, documents.versionOwed
	twin, issueTwice := onlyForms.id, twice.id
	testwait.Until(t, "the "+writer.name+" to write its edges of the forms only it reads for the document the "+reader.name+" created holding them, owed by its version alone",
		func() (string, bool) {
			return edgesBack(reading, builds, versionOwed)
		})

	waitForSettlementOwed(t, builds.database, twin, false)
	waitForSettlementOwed(t, builds.database, issueTwice, false)
	testwait.Until(t, "the "+writer.name+"'s documents to owe nothing", func() (string, bool) {
		twinOwed, err := tryFormsOwed(reading, builds, twin)
		if err != nil {
			return err.Error(), false
		}
		twiceOwed, err := tryFormsOwed(reading, builds, issueTwice)
		if err != nil {
			return err.Error(), false
		}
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
	testwait.Until(t, "the "+reader.name+"'s block index to index the document naming its issue twice", func() (string, bool) {
		var version *int
		if err := builds.database.Pool.QueryRow(reading,
			`select version from document_block_versions where artifact_id = $1::uuid`, issueTwice).Scan(&version); err != nil {
			err = fmt.Errorf("read the block index of %s: %w", issueTwice, err)
			failOnAnswer(t, err)
			return err.Error(), false
		}
		if version == nil {
			return "no version indexed", false
		}
		return "version " + strconv.Itoa(*version) + " indexed", true
	})
	if !formsOwed(t, builds, issueTwice) {
		t.Fatalf("after the %s's block index dropped a block's edge of the document naming its issue twice, the document is not owed: its blocks hold %v",
			reader.name, documentBlockEdges(t, builds, issueTwice))
	}

	writer.process = builds.startCurrent(t, referenceEnv())
	testwait.Until(t, "the "+writer.name+" to write back the edges of the documents the "+reader.name+"'s rebuild-refs and block index re-indexed",
		func() (string, bool) {
			return edgesBack(reading, builds, onlyForms, twice)
		})
}

func edgesBack(ctx context.Context, builds *twoBuilds, documents ...documentEdgesWritten) (string, bool) {
	for _, written := range documents {
		back, err := written.back(ctx, builds)
		if err != nil {
			return err.Error(), false
		}
		if !back {
			return "the edges of document " + written.id + " are not back", false
		}
	}
	return "back", true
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

func pageDeleteHeader(capabilities ...string) http.Header {
	header := asUser(dispatchTestLogin)
	header.Set(contracts.DispatchWebBuildHeader, "/assets/index-twobuild-page.js")
	for _, capability := range capabilities {
		header.Add(contracts.DispatchWebCapabilitiesHeader, capability)
	}
	return header
}

// This build's delete writes no mark, so a rollback from a release of the marked delete lands on a
// build that adds no row to artifact_deletions and raises no count that release left there. A
// delete of a written document answers 409 ARTIFACT_NOT_UNTOUCHED and leaves the document as it
// stood: no row of artifact_deletions where it had none, and the count as it stands where a
// release of the marked delete deleted and restored the document before the rollback. The
// delete-mark test hook stands in for that earlier delete and restore, since this build serves no
// delete that marks. Each document is deleted at /api/v1 and /api/v2 by a person who names no
// page, as the CLI does, by a page that names its build and the document-delete capability, and by
// an earlier page, which names its build alone. The deletes run through this build, and through
// the previous build too where it answers a restore of a live document 409
// RESTORE_NOT_AVAILABLE, as a build that serves no restore does: where this build serves the
// marked delete behind a flag that is off, that leg is the only one that judges the build a
// rollback lands on. Beside a release of the marked delete, which answers that restore 200, and
// beside a build before the restore route, whose router answers it 404 NOT_FOUND (no route), they
// run through this build alone; any other answer fails the row, so that leg never drops out unseen.
// The row fails at a build whose delete writes or raises a mark.
func TestTwoBuildsS1WritesNoDeleteMark(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "NMRK")
	current.createProject(t, project, "Documents whose delete writes no mark")
	issue, _ := createDocument(t, current, project, "Written documents a delete leaves standing", "The spec.\n")
	written, _ := uploadVersionedDocument(t, current, issue, "Written.md", "# Written\n\nWords somebody wrote.\n")
	restored, _ := uploadVersionedDocument(t, current, issue, "Written, deleted and restored.md", "# Restored\n\nWords somebody wrote before a delete.\n")
	for _, action := range []string{"mark", "clear"} {
		current.call(t, http.MethodPost, "/api/v1/artifacts/"+restored+"/_test/delete-mark", `{"action":"`+action+`"}`, http.StatusNoContent)
	}
	var count int
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select delete_count from artifact_deletions where artifact_id = $1 and deleted_at is null and deleted_by is null
	`, restored).Scan(&count); err != nil || count != 1 {
		t.Fatalf("after the delete-mark hook's mark and clear, document %s holds an unmarked row of artifact_deletions with delete count %d (%v), want 1", restored, count, err)
	}

	var cases []removalCase
	for _, document := range []struct{ what, id string }{
		{"a written document", written},
		{"a written document deleted and restored before", restored},
	} {
		for _, caller := range []struct {
			what   string
			header http.Header
		}{
			{"a person who names no page", asUser(dispatchTestLogin)},
			{"a page that holds the document-delete capability", pageDeleteHeader(contracts.WebCapabilityDocumentDelete)},
			{"an earlier page", pageDeleteHeader()},
		} {
			cases = append(cases, removalCase{what: caller.what + "'s delete of " + document.what, id: document.id,
				header: caller.header, status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED"})
		}
	}
	servers := []*dispatchProcess{current}
	switch answer := previous.send(t, http.MethodPost, "/api/v1/artifacts/"+written+"/restores", "", asUser(dispatchTestLogin)); {
	case answer.status == http.StatusConflict && answer.code() == "RESTORE_NOT_AVAILABLE":
		servers = append(servers, previous)
	case answer.status == http.StatusOK, answer.status == http.StatusNotFound && answer.code() == "NOT_FOUND":
		t.Logf("the %s answers the restore of a live document with %s: a release of the marked delete, or a build before the restore route, so the deletes run through the %s alone",
			builds.previousName(), answer, builds.currentName())
	default:
		t.Fatalf("the %s answers the restore of a live document with %s, which no build answers that serves no restore (409 RESTORE_NOT_AVAILABLE), serves the marked delete (200) or predates the restore route (404 NOT_FOUND)",
			builds.previousName(), answer)
	}
	for _, server := range servers {
		for _, version := range []string{"v1", "v2"} {
			requireRemovalAnswers(t, builds, server, version, cases)
		}
	}
	requireNoDeletionState(t, builds, "after the deletes of written documents", restored)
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

const corpusSQLQuery = `/* corpus_sql_observer */
select userid::text || ':' || queryid::text || ':' || toplevel::text,
       toplevel, calls, total_exec_time, shared_blks_hit, shared_blks_read,
       left(regexp_replace(query, '\s+', ' ', 'g'), 600)
  from pg_stat_statements
 where dbid = (select oid from pg_database where datname = current_database())
   and query not like '/* corpus_sql_observer */%'
`

type corpusSQLStatement struct {
	query              string
	toplevel           bool
	calls, hits, reads int64
	millis             float64
}

type corpusSQLSample struct {
	statements map[string]corpusSQLStatement
	dealloc    int64
	statsReset string
}

func readCorpusSQL(t *testing.T, builds *twoBuilds) corpusSQLSample {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sample := corpusSQLSample{statements: make(map[string]corpusSQLStatement)}
	if err := builds.database.Pool.QueryRow(ctx, `/* corpus_sql_observer */
		select dealloc, coalesce(stats_reset::text, '') from pg_stat_statements_info`).Scan(&sample.dealloc, &sample.statsReset); err != nil {
		t.Fatalf("read corpus SQL counter state: %v", err)
	}
	rows, err := builds.database.Pool.Query(ctx, corpusSQLQuery)
	if err != nil {
		t.Fatalf("read corpus SQL statements: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var row corpusSQLStatement
		if err := rows.Scan(&key, &row.toplevel, &row.calls, &row.millis, &row.hits, &row.reads, &row.query); err != nil {
			t.Fatalf("scan a corpus SQL statement: %v", err)
		}
		sample.statements[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("finish reading corpus SQL statements: %v", err)
	}
	return sample
}

func reportCorpusSQL(t *testing.T, builds *twoBuilds, phase string, before corpusSQLSample, elapsed time.Duration, documents int) {
	t.Helper()
	after := readCorpusSQL(t, builds)
	if after.dealloc != before.dealloc || after.statsReset != before.statsReset {
		t.Fatalf("corpus SQL phase %s lost or reset statement counters", phase)
	}
	var changed []corpusSQLStatement
	var topCalls int64
	var topMillis float64
	for key, row := range after.statements {
		old := before.statements[key]
		row.calls -= old.calls
		row.millis -= old.millis
		row.hits -= old.hits
		row.reads -= old.reads
		if row.calls == 0 {
			continue
		}
		if row.calls < 0 || row.millis < 0 {
			t.Fatalf("corpus SQL phase %s lost a statement counter for %q", phase, row.query)
		}
		if row.toplevel {
			topCalls += row.calls
			topMillis += row.millis
		}
		changed = append(changed, row)
	}
	if topCalls == 0 {
		t.Fatalf("corpus SQL phase %s has no top-level calls for %d documents", phase, documents)
	}
	t.Logf("CORPUS SQL phase=%s documents=%d wall=%s top_calls=%d top_exec_ms=%.3f", phase, documents, elapsed, topCalls, topMillis)
	slices.SortFunc(changed, func(a, b corpusSQLStatement) int {
		if a.millis > b.millis {
			return -1
		}
		if a.millis < b.millis {
			return 1
		}
		return strings.Compare(a.query, b.query)
	})
	var top, nested int
	for _, row := range changed {
		if row.toplevel {
			top++
			if top > 20 {
				continue
			}
		} else {
			nested++
			if nested > 16 {
				continue
			}
		}
		t.Logf("CORPUS SQL phase=%s top=%t calls=%d exec_ms=%.3f hits=%d reads=%d query=%q", phase, row.toplevel, row.calls, row.millis, row.hits, row.reads, row.query)
	}
}

// Run these batches after the live assertions so their observations cannot change corpus order or timing.
func profileCorpusOperations(t *testing.T, builds *twoBuilds, sides []documentSide, projects [2]string, corpora [2][]corpusDocument) {
	t.Helper()
	const samplesPerDirection = 4
	type documentSample struct {
		corpusDocument
		writer, reader          documentSide
		first, paragraph, scope string
		markdown                string
	}
	fleet := builds.fleet(t)
	var samples []documentSample
	for i, documents := range corpora {
		if len(documents) < samplesPerDirection {
			t.Fatalf("corpus SQL calibration needs %d documents in direction %d, got %d", samplesPerDirection, i, len(documents))
		}
		writer, reader := sides[i], sides[1-i]
		for slot := range samplesPerDirection {
			document := documents[slot*(len(documents)-1)/(samplesPerDirection-1)]
			markdown, err := os.ReadFile(filepath.Join(writer.corpus, document.file))
			if err != nil {
				t.Fatalf("read the corpus SQL sample %s: %v", document.file, err)
			}
			samples = append(samples, documentSample{
				corpusDocument: document, writer: writer, reader: reader,
				paragraph: "Statement profiling appends a paragraph on the " + reader.name + ".",
				scope:     admittedScope(writer, reader, fleet), markdown: string(markdown),
			})
		}
	}
	measure := func(t *testing.T, phase string, work func()) {
		before := readCorpusSQL(t, builds)
		started := time.Now()
		work()
		reportCorpusSQL(t, builds, phase, before, time.Since(started), len(samples))
	}
	measure(t, "read", func() {
		for i := range samples {
			sample := &samples[i]
			sample.first = sample.writer.process.documentText(t, sample.artifactID)
			sample.reader.process.documentText(t, sample.artifactID)
		}
	})
	measure(t, "edit", func() {
		for _, sample := range samples {
			appendParagraph(t, sample.reader.process, sample.artifactID, sample.paragraph)
		}
	})
	measure(t, "read_after_edit", func() {
		for _, sample := range samples {
			if got, want := sample.writer.process.documentText(t, sample.artifactID), withParagraph(sample.first, sample.paragraph); got != want {
				t.Fatalf("corpus SQL sample %s after edit rendered %q, want %q", sample.file, got, want)
			}
		}
	})
	t.Run("corpus SQL socket sample", func(t *testing.T) {
		measure(t, "socket", func() {
			var sockets []*documentSocket
			for _, sample := range samples {
				socket := openDocumentSocket(t, sample.reader.process, sample.artifactID, sample.writer.page)
				if socket.scope != sample.scope {
					t.Fatalf("corpus SQL sample %s socket scope %q, want %q", sample.file, socket.scope, sample.scope)
				}
				socket.askRoomForState(t)
				sockets = append(sockets, socket)
			}
			for _, socket := range sockets {
				socket.awaitRoomAnswer(t)
				if socket.closed() {
					t.Fatalf("corpus SQL sample socket %s closed after sync: %v", socket.artifactID, socket.endErr)
				}
			}
		})
	})
	var artifacts [2]string
	for i, side := range sides {
		holder := createExcerptIssue(t, side.process, projects[i], "Corpus SQL profile uploads")
		artifacts[i] = "/api/v1/issues/" + holder + "/artifacts"
	}
	measure(t, "upload", func() {
		for i, sample := range samples {
			id, version := uploadText(t, sample.writer.process, artifacts[i/samplesPerDirection], fmt.Sprintf("profile-%d.md", i), sample.markdown, nil)
			if id == "" || version != 1 {
				t.Fatalf("corpus SQL sample %s upload created %q at version %d, want a document at version 1", sample.file, id, version)
			}
		}
	})
}
