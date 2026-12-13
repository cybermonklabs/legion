package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The fixture import's tests. Each runs, unless it says otherwise, on a server whose document
// service carries its test hooks and which holds no file store (Deps.Files nil), as every proof
// runtime of the import does, and names, in a Control line, the production line whose removal
// makes it fail.

const fixtureImportPath = "/api/v1/artifacts/_test/import"

var (
	fixtureAlice = model.Actor{Kind: "user", ID: "alice"}
	fixtureBob   = model.Actor{Kind: "user", ID: "bob"}
)

// transportQuestion is an ask block's question and options, as the decision tests write it.
const transportQuestion = "Which transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n"

// importTime is a time a source recorded, in whole microseconds, which Postgres keeps exactly.
func importTime(day, second int) time.Time {
	return time.Date(2026, time.March, day, 9, 30, second, 123456000, time.UTC)
}

// fixtureImportServer is a server with both switches on - the hook mounted (Deps.TestHooksEnabled)
// and the document service carrying its test hooks - holding no file store, and settling nothing
// of itself inside the test.
func fixtureImportServer(t *testing.T) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, documentTestHooks: true, settle: time.Hour})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is a %T, want *docs.Service", deps.Docs)
	}
	if deps.Files != nil {
		t.Fatal("the proof server holds a file store; every proof runtime keeps bodies in rows (Deps.Files nil)")
	}
	return handler, database, documents
}

func fixtureDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// storedSource is markdown as this server stores a new document's text (POST
// /api/v1/markdown/round-trip, new_document): the rendering a source Dispatch's version holds.
func storedSource(t *testing.T, handler http.Handler, markdown string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": markdown, "new_document": true,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the round trip of a source text: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[markdownRoundTripResponse](t, response).Markdown
}

// selectedText is a selected Markdown version: its source and the digest its numbered version
// answers for it, with no file hash.
func selectedText(number int, body string, at time.Time, authors ...model.Actor) fixtureImportVersion {
	size := len(body)
	digest := fixtureDigest([]byte(body))
	return fixtureImportVersion{Number: number, Authors: authors, Size: &size, CreatedAt: at, SourceMarkdown: &body, SourceSHA256: &digest}
}

// unselectedText is a Markdown version whose body the import does not select: its metadata alone.
func unselectedText(number, size int, at time.Time, authors ...model.Actor) fixtureImportVersion {
	return fixtureImportVersion{Number: number, Authors: authors, Size: &size, CreatedAt: at}
}

// fileVersion is a file's version holding content's hash; a selected one carries the bytes.
func fileVersion(number int, content []byte, at time.Time, selected bool) fixtureImportVersion {
	size := len(content)
	digest := fixtureDigest(content)
	mime := "application/octet-stream"
	version := fixtureImportVersion{Number: number, Authors: []model.Actor{fixtureAlice}, MIME: &mime, Size: &size, SHA256: &digest, CreatedAt: at}
	if selected {
		version.SourceContent = content
		version.SourceSHA256 = &digest
	}
	return version
}

// fixtureArtifact is an import into issue of one artifact of kind, named name at slug, holding
// versions, under fresh source and copy ids.
func fixtureArtifact(issue, kind, name, slug string, versions ...fixtureImportVersion) fixtureImportInput {
	return fixtureImportInput{
		Issue: &issue,
		Artifact: fixtureImportArtifact{
			SourceID: uuid.NewString(), ID: uuid.NewString(), Slug: slug, Name: name, Kind: kind,
			CreatedBy: fixtureAlice, CreatedAt: importTime(1, 0),
		},
		Versions: versions,
	}
}

func importFixture(t *testing.T, handler http.Handler, input fixtureImportInput) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, fixtureImportPath, input, "alice")
}

// importedArtifactRows is how many artifacts rows hold id.
func importedArtifactRows(t *testing.T, database *store.Store, id string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifacts where id = $1::uuid`, id).Scan(&rows); err != nil {
		t.Fatalf("count the artifacts rows of %s: %v", id, err)
	}
	return rows
}

// importIssueEvents is how many events of eventType the issue holds, of every type for "".
func importIssueEvents(t *testing.T, database *store.Store, issueKey, eventType string) int {
	t.Helper()
	var events int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from events where issue_key = $1 and ($2 = '' or type = $2)
	`, issueKey, eventType).Scan(&events); err != nil {
		t.Fatalf("count the events of %s: %v", issueKey, err)
	}
	return events
}

// requireRefusedImport holds the import of input to status and code, its message naming each of
// naming, and to leaving no row of its artifact and no event on its issue.
func requireRefusedImport(t *testing.T, handler http.Handler, database *store.Store, input fixtureImportInput, status int, code apicode.Code, naming ...string) {
	t.Helper()
	requireRefusedImportBody(t, handler, database, input, input, status, code, naming...)
}

// requireRefusedImportBody is requireRefusedImport for body, the JSON the request sends in place of
// input, whose issue and artifact the refusal must leave untouched.
func requireRefusedImportBody(t *testing.T, handler http.Handler, database *store.Store, input fixtureImportInput, body any, status int, code apicode.Code, naming ...string) {
	t.Helper()
	before := importIssueEvents(t, database, *input.Issue, "")
	response := dispatchRequest(t, handler, http.MethodPost, fixtureImportPath, body, "alice")
	refusal := decodeBody[refusedAnswer](t, response)
	if response.Code != status || refusal.Code != code.Name() {
		t.Fatalf("import %s: status=%d body=%s, want %d %s", input.Artifact.Slug, response.Code, response.Body.String(), status, code.Name())
	}
	for _, words := range naming {
		if !strings.Contains(refusal.Error, words) {
			t.Errorf("import %s: refused %q, want its message to name %q", input.Artifact.Slug, refusal.Error, words)
		}
	}
	if rows := importedArtifactRows(t, database, input.Artifact.ID); rows != 0 {
		t.Errorf("the refused import left %d rows of artifact %s, want none", rows, input.Artifact.ID)
	}
	if after := importIssueEvents(t, database, *input.Issue, ""); after != before {
		t.Errorf("the refused import moved %s's events from %d to %d, want none appended", *input.Issue, before, after)
	}
}

func importedActorNames(actors []model.Actor) []string {
	names := make([]string, 0, len(actors))
	for _, actor := range actors {
		names = append(names, actor.Kind+":"+actor.ID)
	}
	return names
}

// importedOptional is a nullable value as a test failure prints it: "null", or the value.
func importedOptional[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

// requireVersionsAsImported holds the document's versions, read through the API, to want's
// numbers, authors, names, summaries, sizes, types, file hashes and dates exactly.
func requireVersionsAsImported(t *testing.T, handler http.Handler, artifactID string, want []fixtureImportVersion) {
	t.Helper()
	got := documentVersions(t, handler, artifactID)
	if len(got) != len(want) {
		t.Fatalf("artifact %s holds %d versions %+v, want the %d imported", artifactID, len(got), got, len(want))
	}
	for index, version := range got {
		source := want[index]
		authors, wantAuthors := importedActorNames(version.Authors), importedActorNames(source.Authors)
		if version.Number != source.Number || !slices.Equal(authors, wantAuthors) || version.Named != source.Named ||
			importedOptional(version.Summary) != importedOptional(source.Summary) || !version.CreatedAt.Equal(source.CreatedAt) {
			t.Errorf("version %d reads %d by %v named=%t summary=%s at %s; want %d by %v named=%t summary=%s at %s",
				index, version.Number, authors, version.Named, importedOptional(version.Summary), version.CreatedAt,
				source.Number, wantAuthors, source.Named, importedOptional(source.Summary), source.CreatedAt)
		}
		if importedOptional(version.Size) != importedOptional(source.Size) || importedOptional(version.MIME) != importedOptional(source.MIME) ||
			importedOptional(version.SHA256) != importedOptional(source.SHA256) {
			t.Errorf("version %d holds size=%s mime=%s sha256=%s; want size=%s mime=%s sha256=%s", version.Number,
				importedOptional(version.Size), importedOptional(version.MIME), importedOptional(version.SHA256),
				importedOptional(source.Size), importedOptional(source.MIME), importedOptional(source.SHA256))
		}
	}
}

// sourceIssue is a second issue of the TEST project createArtifactIssue made. It stands for the
// source Dispatch: its documents are written, settled and answered through the ordinary routes,
// so the version a test imports is what a source stores and its numbered read answers.
func sourceIssue(t *testing.T, handler http.Handler) model.Issue {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Source issue",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the source issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// answerSourceAsk answers the ask of blockID in the source issue as bob, choosing REST, settles
// the issue, and answers that answer as the source holds it, which the import copies.
func answerSourceAsk(t *testing.T, handler http.Handler, documents *docs.Service, issueKey, blockID string) model.AskAnswer {
	t.Helper()
	askID := blockAskID(t, handler, issueKey, blockID)
	answerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP for now.", nil)
	settleIssue(t, documents, issueKey)
	answer := readBlockAsk(t, handler, askID).Answer
	if answer == nil {
		t.Fatalf("the source's ask %s holds no answer after bob answered it", askID)
	}
	return model.AskAnswer{User: answer.User, Selected: answer.Selected, Text: answer.Text, At: answer.At}
}

// latestSourceVersion is the latest version of the source issue's document name, as an import
// selects it: its metadata, and its Markdown and the digest of it that its numbered version's JSON
// answers (serveArtifactVersion), the fixed digest the import verifies.
func latestSourceVersion(t *testing.T, handler http.Handler, issueKey, name string) fixtureImportVersion {
	t.Helper()
	artifactID := artifactIDNamed(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", name)
	versions := documentVersions(t, handler, artifactID)
	if len(versions) == 0 {
		t.Fatalf("the source's %s holds no version", name)
	}
	path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", artifactID, versions[len(versions)-1].Number)
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	read := decodeBody[artifactVersionText](t, response)
	if read.SHA256 == nil {
		t.Fatalf("GET %s answered no digest of its Markdown: %s", path, response.Body.String())
	}
	markdown, size := read.Markdown, len(read.Markdown)
	return fixtureImportVersion{
		Number: read.Number, Authors: read.Authors, Named: read.Named, Summary: read.Summary, Size: &size,
		CreatedAt: read.CreatedAt, SourceMarkdown: &markdown, SourceSHA256: read.SHA256,
	}
}

// readingSource is a source document whose ask a1 closes with a reading, written as a person
// writes one: the ask uploaded and settled, answered by bob, then the reading added inside it and
// settled. It answers the latest version as an import selects it and the ask's answer.
func readingSource(t *testing.T, handler http.Handler, documents *docs.Service, issueKey string) (fixtureImportVersion, model.AskAnswer) {
	t.Helper()
	uploadAs(t, handler, issueKey, "transport.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+":::\n", "alice")
	settleIssue(t, documents, issueKey)
	answer := answerSourceAsk(t, handler, documents, issueKey, "a1")
	uploadAs(t, handler, issueKey, "transport.md", "::::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+
		"\n:::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n::::\n", "alice")
	settleIssue(t, documents, issueKey)
	return latestSourceVersion(t, handler, issueKey, "transport.md"), answer
}

// Without the global test-hook switch the route is not mounted: an unknown route, never the
// hook's own refusal, and nothing written.
// Control: api/routes_table.go's `case s.deps.TestHooksEnabled:` taken for every server mounts it.
func TestFixtureImportIsUnmountedWithoutTheTestHookSwitch(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentTestHooks: true, settle: time.Hour})
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, "# Notes\n", importTime(2, 0), fixtureAlice))
	response := importFixture(t, handler, input)
	if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), apicode.TestHooksOff.Name()) {
		t.Fatalf("the import without DISPATCH_TEST_HOOKS: status=%d body=%s, want the unknown route's 404", response.Code, response.Body.String())
	}
	if rows := importedArtifactRows(t, database, input.Artifact.ID); rows != 0 {
		t.Errorf("the unmounted import left %d rows of its artifact, want none", rows)
	}
}

// Mounted on a server whose document service carries no test hooks, the hook answers 404
// TEST_HOOKS_OFF, and writes nothing.
// Control: remove both guards, docs/fixture_import.go RequireTestHooks's `if s.hooks == nil { return ErrTestHooksOff }`
// and ImportFixture's `if s.hooks == nil { return FixtureImported{}, ErrTestHooksOff }`: the import then commits its
// artifact before SettleImported refuses. Either guard alone still answers 404 TEST_HOOKS_OFF and writes nothing.
func TestFixtureImportAnswersTestHooksOffWithoutTheDocumentHooks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true, settle: time.Hour})
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, "# Notes\n", importTime(2, 0), fixtureAlice))
	requireRefusedImport(t, handler, database, input, http.StatusNotFound, apicode.TestHooksOff)
}

// On a server that holds a file store, with both test-hook switches on, the hook answers 404
// TEST_HOOKS_OFF saying it keeps bodies in rows, before it reads the body, and writes nothing: such
// a server reads a row without its bytes from the store by its hash. Every other test of this file
// is the paired case, a server with no file store that imports.
// Control: api/fixture_import.go importArtifactFixture's `if s.deps.Files != nil` refusal.
func TestFixtureImportRefusesAServerWithAFileStore(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{
		testHooks: true, documentTestHooks: true, settle: time.Hour, files: filestest.NewMemory(),
	})
	issue := createArtifactIssue(t, handler)
	content := []byte("bytes a file store would also hold")
	input := fixtureArtifact(issue.Key, "file", "shot.bin", "shot-bin", fileVersion(1, content, importTime(2, 0), true))
	requireRefusedImport(t, handler, database, input, http.StatusNotFound, apicode.TestHooksOff, "keeps bodies in rows", "file store")
}

// Both mounted paths use the import's own body bound through the keyed transport: a valid import
// past the ordinary JSON megabyte succeeds, and a byte past fixtureImportBodyMax is refused before
// decoding or writing anything.
// Control: api/request_keys.go routeBody's `case route == fixtureImportRoute` (the valid keyed import gets 413).
// Control: api/fixture_import.go's `fixtureImportBodyMax = 64 << 20` changed to `(64 << 20) + 1` (the oversized request reaches JSON decoding instead of 413).
func TestFixtureImportKeyedTransportUsesTheImportsBodyLimit(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	// Keep the wire contract independent of the implementation's limit for the off-by-one control.
	const bodyLimit = 64 << 20
	content := make([]byte, maxJSONRequestBytes)
	for index, path := range []string{fixtureImportPath, "/api/v2/_test/artifacts/import"} {
		t.Run(path, func(t *testing.T) {
			name := fmt.Sprintf("large-%d.bin", index)
			input := fixtureArtifact(issue.Key, "file", name, fmt.Sprintf("large-%d-bin", index),
				fileVersion(1, content, importTime(2, 0), true))
			wire, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			if int64(len(wire)) <= maxJSONRequestBytes || int64(len(wire)) > bodyLimit {
				t.Fatalf("the valid import is %d bytes, want more than %d and at most %d", len(wire), maxJSONRequestBytes, bodyLimit)
			}
			response := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, uuid.NewString())
			if response.Code != http.StatusCreated {
				t.Fatalf("keyed import at %s: status=%d body=%.300s, want 201", path, response.Code, response.Body.String())
			}
			requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
			read := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+input.Artifact.ID+"/versions/1", nil, "alice")
			if read.Code != http.StatusOK || !slices.Equal(read.Body.Bytes(), content) {
				t.Fatalf("the imported file reads status=%d and %d bytes, want 200 and the %d selected bytes", read.Code, read.Body.Len(), len(content))
			}

			before := importIssueEvents(t, database, issue.Key, "")
			sent := endlessBody(bodyLimit + 1)
			request := httptest.NewRequest(http.MethodPost, path, sent)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			oversized := httptest.NewRecorder()
			handler.ServeHTTP(oversized, request)
			if code, _ := refusalOf(t, oversized); oversized.Code != http.StatusRequestEntityTooLarge || code != apicode.RequestTooLarge.Name() {
				t.Fatalf("keyed import past its limit at %s: status=%d body=%.300s, want 413 REQUEST_TOO_LARGE", path, oversized.Code, oversized.Body.String())
			}
			if read := sent.read.Load(); read != bodyLimit+1 {
				t.Errorf("the keyed import read %d bytes, want exactly the limit plus one, %d", read, bodyLimit+1)
			}
			if after := importIssueEvents(t, database, issue.Key, ""); after != before {
				t.Errorf("the oversized import moved the issue's events from %d to %d, want none appended", before, after)
			}
		})
	}
}

// The copy keeps the artifact's mapped id, slug, name, kind, creator and creation time, and each
// version's number (with the source's gaps), authors, name, summary, size, type, file hash and
// date; a selected text is derived from its source and the map, and the receipt keeps the two
// digests apart.
// Control: docs/new_document.go QueueNewArtifact's `artifact.ID = row.ID` (and importedVersionInsert's created_at argument).
func TestFixtureImportKeepsTheSourcesIdentitiesNumbersAuthorsAndDates(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	sourceComment, copiedComment := uuid.NewString(), uuid.NewString()
	first := storedSource(t, handler, "# Plan\n\nFirst cut, see dispatch://SRC-1/comment/"+sourceComment+" for why.\n")
	latest := storedSource(t, handler, "# Plan\n\nRevised after dispatch://SRC-1/comment/"+sourceComment+" was read.\n")
	if strings.Count(first, sourceComment) != 1 || strings.Count(latest, sourceComment) != 1 {
		t.Fatalf("the stored sources spell the comment's reference other than once:\n%s\n%s", first, latest)
	}
	summary := "First cut"
	named := selectedText(4, first, importTime(4, 0), fixtureBob)
	named.Named, named.Summary = true, &summary
	versions := []fixtureImportVersion{
		unselectedText(2, 40, importTime(2, 0), fixtureAlice),
		named,
		selectedText(7, latest, importTime(7, 0), fixtureAlice, fixtureBob),
	}
	input := fixtureArtifact(issue.Key, "doc", "plan notes.md", "plan-notes-md", versions...)
	input.Artifact.CreatedBy, input.Artifact.CreatedAt = fixtureBob, importTime(1, 5)
	input.IDs = []fixtureImportIdentity{{Kind: "comment", Source: sourceComment, Target: copiedComment}}
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)

	if receipt.Artifact.ID != input.Artifact.ID || receipt.Artifact.SourceID != input.Artifact.SourceID || receipt.Artifact.RefKey != issue.Key+"/plan-notes-md" {
		t.Errorf("the receipt names the copy %+v, want id %s from %s at %s/plan-notes-md", receipt.Artifact, input.Artifact.ID, input.Artifact.SourceID, issue.Key)
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+input.Artifact.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the copy: status=%d body=%s", read.Code, read.Body.String())
	}
	copied := decodeBody[model.Artifact](t, read)
	if copied.ID != input.Artifact.ID || copied.Slug != "plan-notes-md" || copied.Name != "plan notes.md" || copied.Kind != "doc" ||
		!copied.CreatedBy.SameAs(fixtureBob) || !copied.CreatedAt.Equal(input.Artifact.CreatedAt) {
		t.Errorf("the copy reads %s %s %q %s by %s:%s at %s; want %s plan-notes-md %q doc by bob at %s",
			copied.ID, copied.Slug, copied.Name, copied.Kind, copied.CreatedBy.Kind, copied.CreatedBy.ID, copied.CreatedAt,
			input.Artifact.ID, "plan notes.md", input.Artifact.CreatedAt)
	}
	requireVersionsAsImported(t, handler, input.Artifact.ID, versions)
	derivedFirst := strings.Replace(first, sourceComment, copiedComment, 1)
	derivedLatest := strings.Replace(latest, sourceComment, copiedComment, 1)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 4, derivedFirst)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 7, derivedLatest)

	digests := map[int]importedVersionDigest{}
	for _, digest := range receipt.Versions {
		digests[digest.Number] = importedVersionDigest{body: digest.Body, source: deref(digest.SourceSHA256), stored: deref(digest.StoredSHA256)}
	}
	for number, want := range map[int]importedVersionDigest{
		2: {body: "absent"},
		4: {body: "markdown", source: fixtureDigest([]byte(first)), stored: fixtureDigest([]byte(derivedFirst))},
		7: {body: "markdown", source: fixtureDigest([]byte(latest)), stored: fixtureDigest([]byte(derivedLatest))},
	} {
		if digests[number] != want {
			t.Errorf("the receipt's version %d is %+v, want %+v: the verified source's digest and the stored copy's kept apart", number, digests[number], want)
		}
	}
	allocated := []string{input.Artifact.ID, copiedComment}
	slices.Sort(allocated)
	if !slices.Equal(receipt.Allocated, allocated) || !slices.Equal(receipt.Created, []string{input.Artifact.ID}) ||
		!slices.Equal(receipt.AllocatedNotCreated, []string{copiedComment}) {
		t.Errorf("the receipt allocated %v, created %v, left %v; want %v, [%s] and the comment a later step creates, [%s]",
			receipt.Allocated, receipt.Created, receipt.AllocatedNotCreated, allocated, input.Artifact.ID, copiedComment)
	}
}

// importedVersionDigest is a receipt's version digest, compared whole.
type importedVersionDigest struct {
	body, source, stored string
}

// One selected and one unselected version: the selected one is the document's text and reads as
// stored; the unselected one has no body, and its numbered read refuses it, never an empty 200.
// Control: docs/fixture_import.go importedVersionInsert's `if isText { text = &markdown }` (storing "" for every version).
func TestFixtureImportServesTheSelectedVersionAndNotTheUnselectedOne(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	latest := storedSource(t, handler, "# Notes\n\nThe selected version.\n")
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md",
		unselectedText(1, 30, importTime(2, 0), fixtureAlice),
		selectedText(2, latest, importTime(3, 0), fixtureAlice))
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if len(receipt.Versions) != 2 || receipt.Versions[0].Body != "absent" || receipt.Versions[0].SourceSHA256 != nil ||
		receipt.Versions[1].Body != "markdown" {
		t.Errorf("the receipt's versions are %+v, want version 1 absent with no digest and version 2 markdown", receipt.Versions)
	}
	if text := documentMarkdown(t, handler, input.Artifact.ID); text != latest {
		t.Errorf("the copy's text reads %q, want the selected version's %q", text, latest)
	}
	requireVersionMarkdown(t, handler, input.Artifact.ID, 2, latest)
	requireVersionRefused(t, handler, input.Artifact.ID, 1, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
}

// A copy whose latest version is unselected has no current body even beside selected historical
// Markdown: its text reads refuse it with DOCUMENT_BODY_ABSENT naming the version, never as empty
// text, and its omitted numbered read refuses it. A selected empty text and selected empty bytes
// are bodies, and read as the empty text and the empty file they are (the paired case).
// Control: docs/fixture_import.go importedVersionInsert's `if isText { text = &markdown }` (storing "" for every version).
func TestFixtureImportAnUnselectedBodyIsAbsentAndAnEmptyOneIsNot(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)

	first := storedSource(t, handler, "The selected historical version.\n")
	absent := fixtureArtifact(issue.Key, "doc", "absent.md", "absent-md",
		selectedText(1, first, importTime(2, 0), fixtureAlice),
		unselectedText(2, 12, importTime(3, 0), fixtureAlice))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, absent)
	for _, read := range []apiRead{
		{api: "/api/v1", path: "/api/v1/artifacts/" + absent.Artifact.ID + "/text"},
		{api: "/api/v2", path: "/api/v2/artifacts/" + absent.Artifact.ID + "?include=text"},
	} {
		requireRefusedAt(t, handler, read, apicode.DocumentBodyAbsent, "body is absent", absent.Artifact.ID, "version 2")
	}
	requireVersionMarkdown(t, handler, absent.Artifact.ID, 1, first)
	requireVersionRefused(t, handler, absent.Artifact.ID, 2, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)

	empty := fixtureArtifact(issue.Key, "doc", "empty.md", "empty-md", selectedText(1, "", importTime(2, 0), fixtureAlice))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, empty)
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+empty.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || decodeBody[artifactText](t, text).Markdown != "" {
		t.Errorf("the selected empty text: status=%d body=%s, want 200 and the empty document", text.Code, text.Body.String())
	}

	bytes := fixtureArtifact(issue.Key, "file", "empty.bin", "empty-bin", fileVersion(1, []byte{}, importTime(2, 0), true))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, bytes)
	file := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+bytes.Artifact.ID+"/versions/1", nil, "alice")
	if file.Code != http.StatusOK || file.Body.Len() != 0 {
		t.Errorf("the selected empty bytes: status=%d body=%q, want 200 and the empty file", file.Code, file.Body.String())
	}
}

// Historical selected Markdown stays readable while the latest body stays NULL and refuses current
// reads. The hook indexes and windows the newest selected text under the import event. Later
// re-index, forms, window and excerpt passes preserve that history without seeding a current body
// or adding a version, in either index/excerpt order.
// Control: remove ImportFixture's `if !seeds && storedText != nil` indexing branch (the selected historical document stays owed).
// Control: remove that branch's refs.WriteDocumentWindows call (windows_owed_at stays set).
// Control: restore versionEventID's version-1-only artifact.created clause (version 5's facts lose their import-event cause).
// Control: replace either absent-body VersionRenderingBlocks arm with nil blocks (historical blocks or windows disappear).
// Control: remove reconcileReferenceExcerpts' typed-absence arm (the stale document stays backed off).
// Control: cut current excerpts from blocks when latestAbsentBodyVersion is set (new mention rows expose historical text).
func TestFixtureImportKeepsSelectedHistoryWithoutMakingTheLatestBodyReadable(t *testing.T) {
	t.Parallel()
	handler, database, documents := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	first := storedSource(t, handler, "The first selected historical paragraph.\n")
	newest := storedSource(t, handler, "The newest selected historical paragraph cites dispatch://"+issue.Key+".\n")
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md",
		selectedText(1, first, importTime(2, 0), fixtureAlice),
		selectedText(5, newest, importTime(3, 0), fixtureBob),
		unselectedText(8, 30, importTime(4, 0), fixtureAlice))
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if len(receipt.Versions) != 3 || receipt.Versions[2].Body != "absent" ||
		receipt.Versions[2].SourceSHA256 != nil || receipt.Versions[2].StoredSHA256 != nil {
		t.Fatalf("the receipt's versions are %+v, want two selected versions and version 8 absent with no digest", receipt.Versions)
	}
	requireVersionMarkdown(t, handler, input.Artifact.ID, 1, first)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 5, newest)
	requireVersionRefused(t, handler, input.Artifact.ID, 8, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
	for _, read := range []apiRead{
		{api: "/api/v1", path: "/api/v1/artifacts/" + input.Artifact.ID + "/text"},
		{api: "/api/v2", path: "/api/v2/artifacts/" + input.Artifact.ID + "?include=text"},
	} {
		requireRefusedAt(t, handler, read, apicode.DocumentBodyAbsent, "body is absent", input.Artifact.ID, "version 8")
	}
	var absent, unmarked bool
	if err := database.Pool.QueryRow(t.Context(), `
		select v.markdown is null and v.content is null, b.windows_owed_at is null
		from artifact_versions v join document_block_versions b on b.artifact_id = v.artifact_id
		where v.artifact_id = $1 and v.number = 8
	`, input.Artifact.ID).Scan(&absent, &unmarked); err != nil || !absent || !unmarked {
		t.Fatalf("the latest body is NULL=%t and its windows unmarked=%t (%v), want both true", absent, unmarked, err)
	}
	requireIndexedAt(t, database, input.Artifact.ID, 5)
	var windows string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(text_snapshot, E'\n' order by id), '') from embeddings
		where kind = $1 and split_part(id, '#', 1) = $2
	`, refs.DocumentWindowKind, input.Artifact.ID).Scan(&windows); err != nil {
		t.Fatalf("read the historical version's windows: %v", err)
	}
	if !strings.Contains(windows, "The newest selected historical paragraph") || strings.Contains(windows, "The first selected historical paragraph") {
		t.Errorf("the windows hold %q, want only the newest selected text", windows)
	}
	var tuples, caused int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where t.source_event = e.id)
		from block_refs b join graph_tuples t
		  on t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind
		 and t.to_kind = b.to_kind and t.to_id = b.to_id
		join events e on e.type = 'artifact.created' and e.payload->'artifact'->>'id' = b.artifact_id::text
		where b.artifact_id = $1 and b.to_kind = 'issue' and b.to_id = $2
	`, input.Artifact.ID, issue.Key).Scan(&tuples, &caused); err != nil || tuples == 0 || caused != tuples {
		t.Fatalf("historical reference tuples=%d, caused by the import=%d (%v), want a nonempty set all caused by it", tuples, caused, err)
	}
	// Compare the historical projections, not the current artifact-level excerpt rows. A
	// re-index may recreate those rows, but must keep every historical block/ref/window fact.
	snapshot := func(t *testing.T) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(t.Context(), `
			select jsonb_build_array(
				(select jsonb_agg(to_jsonb(b) order by b.block_id) from document_blocks b where artifact_id = $1),
				(select jsonb_agg(to_jsonb(b) order by b.block_id, b.version) from document_block_texts b where artifact_id = $1),
				(select jsonb_agg(to_jsonb(b) order by b.block_id, b.kind, b.to_kind, b.to_id) from block_refs b where artifact_id = $1),
				(select jsonb_agg(to_jsonb(e) order by e.id) from embeddings e where kind = $2 and split_part(id, '#', 1) = $1::text),
				(select to_jsonb(w) - 'written_at' from embedding_window_states w where kind = $2 and owner_key = $1::text)
			)::text
		`, input.Artifact.ID, refs.DocumentWindowKind).Scan(&held); err != nil {
			t.Fatalf("read historical blocks, references and windows: %v", err)
		}
		return held
	}
	historical := snapshot(t)
	requireNameOnly := func(t *testing.T) {
		t.Helper()
		rows := readArtifactRefRows(t, database, input.Artifact.ID)
		row, found := rows[refs.Target{Kind: "issue", ID: issue.Key}]
		if !found || len(rows) != 1 || row.Version == nil || *row.Version != 8 || row.BlockID != nil || row.Text != nil {
			t.Fatalf("current mention rows=%+v, want one name-only mention stamped at observed version 8", rows)
		}
		if freshness := readExcerptFreshness(t, database, input.Artifact.ID); freshness == nil || *freshness != 8 {
			t.Fatalf("current excerpt freshness=%v, want observed version 8", freshness)
		}
	}
	requireNameOnly(t)
	for pass := range 2 {
		tick, err := documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
		if err != nil || tick.OwedDocuments != 0 {
			t.Fatalf("block-index pass %d: tick=%+v error=%v, want no document left owed", pass+1, tick, err)
		}
		if owed, err := refs.DocumentsOwedWindows(t.Context(), database.Pool, "", 1000); err != nil || slices.Contains(owed, input.Artifact.ID) {
			t.Fatalf("window pass %d: owed=%v error=%v, want the imported document absent", pass+1, owed, err)
		}
	}
	for _, excerptsFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("excerpts-first=%t", excerptsFirst), func(t *testing.T) {
			// Reproduce a pre-correction historical cut. Marking must owe it, and the
			// reconciliation must replace it with known absence, not defer it forever.
			seedExec(t, database, "a stale historical excerpt", `
				update refs set excerpt_version = 5, excerpt_text = $2,
				       excerpt_block_id = (select block_id from document_blocks where artifact_id = $1::uuid order by block_id limit 1)
				where from_kind = 'artifact' and from_id = $1::text
			`, input.Artifact.ID, newest)
			seedExec(t, database, "stale excerpt freshness", `
				update reference_excerpt_freshness set version = 5 where artifact_id = $1
			`, input.Artifact.ID)
			if _, err := refs.MarkStaleExcerpts(t.Context(), database.Pool); err != nil {
				t.Fatalf("mark historical excerpts stale: %v", err)
			}
			if row := readArtifactRefRows(t, database, input.Artifact.ID)[refs.Target{Kind: "issue", ID: issue.Key}]; row.Version != nil {
				t.Fatalf("stale marking left the historical cut stamped: %+v", row)
			}
			seedExec(t, database, "the current version owed its excerpts whole", `
				insert into reference_excerpt_owed (artifact_id, version) values ($1, 8)
				on conflict (artifact_id) do update set version = excluded.version
			`, input.Artifact.ID)
			past := time.Unix(0, 0)
			if err := refs.DeferExcerptsAt(t.Context(), database.Pool, input.Artifact.ID, 8, time.Second, time.Hour, &past); err != nil {
				t.Fatalf("record an already-due excerpt retry: %v", err)
			}
			reconcileExcerpts := func(want int) {
				t.Helper()
				count, full, err := documents.ReconcileReferenceExcerpts(t.Context())
				if err != nil || full || count != want {
					t.Fatalf("excerpt reconciliation=(%d, %t, %v), want (%d, false, nil)", count, full, err, want)
				}
				requireNameOnly(t)
			}
			if excerptsFirst {
				reconcileExcerpts(1)
				// A rebuild can remove the document-level mention without removing its
				// historical block references. The index must insert it name-only again.
				seedExec(t, database, "a mention a re-index must recreate", `
					delete from refs where from_kind = 'artifact' and from_id = $1
				`, input.Artifact.ID)
			}
			seedExec(t, database, "the whole-grammar document re-index queue", `
				insert into refs_grammar_owed (kind, id) values ('artifact', $1::uuid)
				on conflict (kind, id) do update set enqueued_at = now()
			`, input.Artifact.ID)
			for pass := range 2 {
				tick, err := documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
				if err != nil || tick.OwedTexts != 0 || pass == 1 && tick.OwedDocuments != 0 {
					t.Fatalf("re-owed index pass %d: %+v (%v), want the grammar and document debts drained", pass+1, tick, err)
				}
			}
			if !excerptsFirst {
				// The index can pay the excerpt debt first; the later reconciliation must
				// not read historical text as the current version's cut.
				reconcileExcerpts(0)
			}
			requireNameOnly(t)
			for _, queue := range []refs.OwedQueue{
				refs.RefsFormsOwed, refs.RefsDecisionsFormsOwed, refs.RefsDecisionsFormsSeedOwed,
				refs.RefsStoreFormsOwed, refs.RefsResultFormsOwed,
			} {
				seedExec(t, database, "a document owed to "+queue.Table(), `
					insert into `+queue.Table()+` (kind, id) values ('artifact', $1::uuid)
					on conflict (kind, id) do update set enqueued_at = now()
				`, input.Artifact.ID)
				tick, err := documents.ReconcileRefsForms(t.Context(), queue, refs.Owed{}, zeroFormsMemo(documents.ReconcileRefsForms))
				if err != nil || tick.Documents < 1 {
					t.Fatalf("%s drain=%+v (%v), want the historical document indexed", queue.Table(), tick, err)
				}
				var owed bool
				if err := database.Pool.QueryRow(t.Context(), `
					select exists (select 1 from `+queue.Table()+` where kind = 'artifact' and id = $1::uuid)
				`, input.Artifact.ID).Scan(&owed); err != nil || owed {
					t.Fatalf("%s leaves the document owed=%t (%v), want false", queue.Table(), owed, err)
				}
				requireNameOnly(t)
			}
			// Force the windows-only arm, after the index is already current.
			seedExec(t, database, "historical windows owed again", `
				update document_block_versions set windows_owed_at = now() where artifact_id = $1
			`, input.Artifact.ID)
			tick, err := documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
			if err != nil || tick.OwedDocuments != 0 || tick.Windows < 1 {
				t.Fatalf("windows-only pass=%+v (%v), want historical windows refreshed with no index debt", tick, err)
			}
			requireIndexedAt(t, database, input.Artifact.ID, 5)
			if owed, err := refs.DocumentsOwedWindows(t.Context(), database.Pool, "", 1000); err != nil || slices.Contains(owed, input.Artifact.ID) {
				t.Fatalf("re-owed windows=%v (%v), want the imported document absent", owed, err)
			}
			if marked, err := refs.MarkStaleExcerpts(t.Context(), database.Pool); err != nil || marked != 0 {
				t.Fatalf("second stale marking=%d (%v), want a no-op", marked, err)
			}
			reconcileExcerpts(0)
			// The loop's retry read also removes a backoff whose debt the index paid.
			if next, err := refs.NextExcerptRetry(t.Context(), database.Pool); err != nil || !next.IsZero() {
				t.Fatalf("next excerpt retry=%v (%v), want no retry or settled backoff", next, err)
			}
			if drift, err := refs.DriftedExcerptsAt(t.Context(), database.Pool, 20, nil); err != nil || len(drift) != 0 {
				t.Fatalf("excerpt drift after the passes=%+v (%v), want none", drift, err)
			}
			var owed, backedOff bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select 1 from reference_excerpt_owed where artifact_id = $1),
				       exists (select 1 from reference_excerpt_backoff where artifact_id = $1)
			`, input.Artifact.ID).Scan(&owed, &backedOff); err != nil || owed || backedOff {
				t.Fatalf("excerpt debt=%t backoff=%t (%v), want neither", owed, backedOff, err)
			}
			if after := snapshot(t); after != historical {
				t.Fatalf("background passes changed historical projections:\nbefore %s\nafter  %s", historical, after)
			}
		})
	}
	settleIssue(t, documents, issue.Key)
	requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 5, newest)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 1, first)
	requireVersionRefused(t, handler, input.Artifact.ID, 8, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
	for _, read := range []apiRead{
		{api: "/api/v1", path: "/api/v1/artifacts/" + input.Artifact.ID + "/text"},
		{api: "/api/v2", path: "/api/v2/artifacts/" + input.Artifact.ID + "?include=text"},
	} {
		requireRefusedAt(t, handler, read, apicode.DocumentBodyAbsent, "body is absent", input.Artifact.ID, "version 8")
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select v.markdown is null and v.content is null, b.windows_owed_at is null
		from artifact_versions v join document_block_versions b on b.artifact_id = v.artifact_id
		where v.artifact_id = $1 and v.number = 8
	`, input.Artifact.ID).Scan(&absent, &unmarked); err != nil || !absent || !unmarked {
		t.Fatalf("after all passes latest body NULL=%t and windows unmarked=%t (%v), want both true", absent, unmarked, err)
	}
	var versions, versionEvents int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from artifact_versions where artifact_id = $1::uuid),
		       (select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1::text)
	`, input.Artifact.ID).Scan(&versions, &versionEvents); err != nil || versions != 3 || versionEvents != 0 {
		t.Fatalf("after all passes versions=%d artifact.version events=%d (%v), want 3 and 0", versions, versionEvents, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where t.source_event = e.id)
		from block_refs b join graph_tuples t
		  on t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind
		 and t.to_kind = b.to_kind and t.to_id = b.to_id
		join events e on e.type = 'artifact.created' and e.payload->'artifact'->>'id' = b.artifact_id::text
		where b.artifact_id = $1 and b.to_kind = 'issue' and b.to_id = $2
	`, input.Artifact.ID, issue.Key).Scan(&tuples, &caused); err != nil || tuples == 0 || caused != tuples {
		t.Fatalf("after all passes historical reference tuples=%d, import-caused=%d (%v), want all caused by the import", tuples, caused, err)
	}
}

// A selected body whose bytes are not the fixed digest its source answered is refused before
// anything parses or writes it; the same request naming the right digest imports (the paired case).
// Control: docs/fixture_import.go verifyImportedSources's `if got := sha256Hex([]byte(source)); got != version.SourceSHA256`.
func TestFixtureImportRefusesAWrongSourceDigestBeforeWritingAnything(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	source := "# Notes\n\nWhat the source holds.\n"
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, source, importTime(2, 0), fixtureAlice))
	wrong := fixtureDigest([]byte("# Notes\n\nAnother text.\n"))
	input.Versions[0].SourceSHA256 = &wrong
	requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput, "SHA-256", wrong)

	right := fixtureDigest([]byte(source))
	input.Versions[0].SourceSHA256 = &right
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
}

// A selection the request's versions do not hold is refused, writing nothing: a source digest on
// an unselected version, an ask named where the import selects no text, and an ask named for a
// block the selected text does not hold. The open asks name no author, which an open ask needs none
// of, so each refusal is the selection's own.
// Control: docs/fixture_import.go importedAskBlocks's `if _, readable := blocks[entry.BlockID]; !readable`.
func TestFixtureImportRefusesASelectionOutsideItsVersions(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)

	digest := fixtureDigest([]byte("# Not selected\n"))
	unselected := unselectedText(1, 15, importTime(2, 0), fixtureAlice)
	unselected.SourceSHA256 = &digest
	requireRefusedImport(t, handler, database, fixtureArtifact(issue.Key, "doc", "a.md", "a-md", unselected),
		http.StatusBadRequest, apicode.ArtifactInput, "no body")

	noText := fixtureArtifact(issue.Key, "doc", "b.md", "b-md", unselectedText(1, 15, importTime(2, 0), fixtureAlice))
	noText.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: uuid.NewString(), State: "open", CreatedAt: importTime(1, 0)}}
	requireRefusedImport(t, handler, database, noText, http.StatusBadRequest, apicode.ArtifactInput, "selects no text")

	elsewhere := fixtureArtifact(issue.Key, "doc", "c.md", "c-md", selectedText(1, "# Plain\n\nNo ask here.\n", importTime(2, 0), fixtureAlice))
	elsewhere.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: uuid.NewString(), State: "open", CreatedAt: importTime(1, 0)}}
	requireRefusedImport(t, handler, database, elsewhere, http.StatusBadRequest, apicode.ArtifactInput, `block "q1"`)
}

// Answered and resolved block asks name their author before any row or event is written. The same
// source state imports with that author present.
// Control: api/fixture_import.go fixtureImportBlockAsk.imported's non-open missing-author refusal.
func TestFixtureImportRefusesADecidedBlockAskWithoutItsAuthor(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"answered", "resolved"} {
		t.Run(state, func(t *testing.T) {
			handler, database, documents := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			source := sourceIssue(t, handler)
			uploadAs(t, handler, source.Key, "choices.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+":::\n", "alice")
			settleIssue(t, documents, source.Key)
			sourceAskID := blockAskID(t, handler, source.Key, "a1")
			if state == "answered" {
				answerSourceAsk(t, handler, documents, source.Key, "a1")
			} else {
				resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+sourceAskID+"/resolve", map[string]any{
					"kind": "resolved", "reason": "The transport was chosen elsewhere.",
				}, "bob")
				if resolved.Code != http.StatusOK {
					t.Fatalf("resolve the source ask: status=%d body=%s", resolved.Code, resolved.Body.String())
				}
				settleIssue(t, documents, source.Key)
			}
			sourceAsk := readBlockAsk(t, handler, sourceAskID)
			input := fixtureArtifact(issue.Key, "doc", "choices.md", "choices-md",
				latestSourceVersion(t, handler, source.Key, "choices.md"))
			askID := uuid.NewString()
			input.BlockAsks = []fixtureImportBlockAsk{{
				BlockID: "a1", ID: askID, State: state, CreatedAt: sourceAsk.CreatedAt, Answer: fixtureAnswerOf(sourceAsk.Answer), Resolution: fixtureResolutionOf(sourceAsk.Resolution),
			}}
			if resolution := input.BlockAsks[0].Resolution; resolution != nil {
				// Resolution JSON can retain the source clock's nanoseconds; the fixture
				// contract represents source timestamps in whole microseconds.
				resolution.At = resolution.At.Truncate(time.Microsecond)
			}
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(encoded, &body); err != nil {
				t.Fatal(err)
			}
			delete(body["block_asks"].([]any)[0].(map[string]any), "author")
			requireRefusedImportBody(t, handler, database, input, body, http.StatusBadRequest, apicode.ArtifactInput, state, "names its author")
			var rows int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks where id = $1`, askID).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("the refused %s ask left %d ask rows (%v), want none", state, rows, err)
			}
			input.BlockAsks[0].Author = fixtureAlice
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			if got := readBlockAsk(t, handler, askID); got.State != state || !got.Author.SameAs(fixtureAlice) {
				t.Errorf("the valid %s ask reads %+v, want that state authored by alice", state, got)
			}
			requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
		})
	}
}

// With no file store, a file's selected version and its unselected version holding the same hash
// stay apart: the selected bytes read from their own row, and the unselected version is refused
// before a matching If-None-Match could answer it 304. Both versions keep their recorded size, type
// and file hash.
// Control: api/artifact_files.go's `if content == nil && (s.deps.Files == nil || sha == nil)` ahead of the conditional read;
// for the metadata, docs/fixture_import.go importedVersionInsert's `version.MIME, version.Size, version.SHA256` arguments.
func TestFixtureImportKeepsAnUnselectedFileAbsentBesideASelectedOneOfTheSameHash(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	content := []byte("the same bytes in both versions")
	input := fixtureArtifact(issue.Key, "file", "shot.bin", "shot-bin",
		fileVersion(1, content, importTime(2, 0), true),
		fileVersion(2, content, importTime(3, 0), false))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
	requireVersionBytes(t, handler, input.Artifact.ID, 1, "application/octet-stream", content)
	requireVersionRefused(t, handler, input.Artifact.ID, 2, apicode.FileStoreUnconfigured, apicode.FileStoreUnconfigured)
	base := "/api/v2/artifacts/" + input.Artifact.ID + "/versions/"
	served := dispatchRequest(t, handler, http.MethodGet, base+"1", nil, "alice")
	if served.Code != http.StatusOK || served.Body.String() != string(content) || served.Header().Get("ETag") == "" {
		t.Fatalf("read the selected bytes: %d %q headers=%v, want 200, the bytes and their ETag", served.Code, served.Body.String(), served.Header())
	}
	for _, tag := range []string{served.Header().Get("ETag"), "*"} {
		for _, download := range []string{"", "?download=true"} {
			request := newDispatchRequest(t, http.MethodGet, base+"2"+download, nil, "alice")
			request.Header.Set("If-None-Match", tag)
			refused := httptest.NewRecorder()
			handler.ServeHTTP(refused, request)
			if refused.Code != http.StatusServiceUnavailable || responseCode(t, refused) != apicode.FileStoreUnconfigured.Name() {
				t.Errorf("read the unselected version (If-None-Match %q, download %q): %d %s, want 503 FILE_STORE_UNCONFIGURED, never 304",
					tag, download, refused.Code, refused.Body.String())
			}
			requireHeaders(t, "the refused unselected version", refused.Header(), map[string]string{"ETag": "", "Cache-Control": "", "Content-Disposition": ""})
		}
	}
}

// An ordinary upload after the import continues at the highest imported number plus one - past
// the source's gaps - and leaves the imported versions' dates as the source recorded them.
// Control: docs/mutation.go latestStoredVersion's `coalesce(max(number), 0)` (a count of the rows numbers the upload 3).
func TestFixtureImportALaterUploadContinuesAfterTheLastImportedVersion(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	versions := []fixtureImportVersion{
		unselectedText(2, 20, importTime(2, 0), fixtureAlice),
		selectedText(5, storedSource(t, handler, "# Notes\n\nImported.\n"), importTime(5, 0), fixtureBob),
	}
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", versions...)
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	requireVersionsAsImported(t, handler, input.Artifact.ID, versions)
	imported := documentVersions(t, handler, input.Artifact.ID)
	started := time.Now()
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nUploaded after the import.\n",
		"precondition": uploadBase(t, handler, input.Artifact.ID),
	}, "alice")
	finished := time.Now()
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload after the import: status=%d body=%s", upload.Code, upload.Body.String())
	}
	if written := decodeBody[uploaded](t, upload); written.Artifact.ID != input.Artifact.ID || written.Version.Number != 6 {
		t.Fatalf("the upload wrote version %d of %s, want version 6 of the copy %s", written.Version.Number, written.Artifact.ID, input.Artifact.ID)
	}
	got := documentVersions(t, handler, input.Artifact.ID)
	if len(got) != 3 {
		t.Fatalf("the copy holds %d versions after the upload, want the two imported and the upload's", len(got))
	}
	if !reflect.DeepEqual(got[:2], imported) {
		t.Errorf("the imported prefix changed after the upload: got %+v, want %+v", got[:2], imported)
	}
	upload6 := got[2]
	if upload6.Number != 6 || !slices.Equal(importedActorNames(upload6.Authors), importedActorNames([]model.Actor{fixtureAlice})) ||
		upload6.Named || upload6.Summary != nil {
		t.Errorf("the ordinary upload's version is %+v, want unnamed version 6 by alice with no summary", upload6)
	}
	if upload6.CreatedAt.Before(started.Add(-time.Second)) || upload6.CreatedAt.After(finished.Add(time.Second)) {
		t.Errorf("the upload's version is dated %s, want its actual write's time between %s and %s", upload6.CreatedAt, started, finished)
	}
}

// The import writes its latest version at the head its own text write left, so settlement adds
// no version: the import's own settlement opens the open ask under its chosen id and finds the
// answered ask it stored before the text, and a later pass leaves the count as imported.
// Control: together set ImportFixture's `cursor = head` to `cursor = 0` and settlement_version.go's
// `versioning := contentChanged && !st.latest.holds(markdown)` to `versioning := contentChanged`.
// Either suppression alone keeps the identical version from being written; removing both adds one.
func TestFixtureImportSettlementAddsNoVersion(t *testing.T) {
	t.Parallel()
	handler, database, documents := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	source := sourceIssue(t, handler)
	uploadAs(t, handler, source.Key, "choices.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+":::\n\n"+
		":::ask{#q1 urgency=\"high\" multiple=\"false\"}\nWhich region goes first?\n\n- EU: Closer\n- US: Larger\n:::\n", "alice")
	settleIssue(t, documents, source.Key)
	answer := answerSourceAsk(t, handler, documents, source.Key, "a1")
	version := latestSourceVersion(t, handler, source.Key, "choices.md")

	input := fixtureArtifact(issue.Key, "doc", "choices.md", "choices-md", version)
	answered, open := uuid.NewString(), uuid.NewString()
	input.BlockAsks = []fixtureImportBlockAsk{
		{BlockID: "a1", ID: answered, State: "answered", Author: fixtureAlice, CreatedAt: importTime(1, 0), Answer: fixtureAnswerOf(&answer)},
		{BlockID: "q1", ID: open, State: "open", CreatedAt: importTime(1, 0)},
	}
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	opened := map[string]docs.ImportedBlockAskState{}
	for _, ask := range receipt.OpenedBlockAsks {
		opened[ask.BlockID] = ask
	}
	if opened["a1"] != (docs.ImportedBlockAskState{BlockID: "a1", ID: answered, State: "answered"}) ||
		opened["q1"] != (docs.ImportedBlockAskState{BlockID: "q1", ID: open, State: "open"}) {
		t.Fatalf("the receipt's block asks are %+v, want a1 answered as %s and q1 opened as %s", receipt.OpenedBlockAsks, answered, open)
	}
	imported := documentVersions(t, handler, input.Artifact.ID)
	if len(imported) != 1 || imported[0].Number != version.Number {
		t.Fatalf("the copy holds versions %+v after its import and its settlement, want the one imported, %d", imported, version.Number)
	}
	settleIssue(t, documents, issue.Key)
	if after := documentVersions(t, handler, input.Artifact.ID); len(after) != 1 {
		t.Errorf("a settlement pass moved the copy's versions from 1 to %d, want none added", len(after))
	}
	requireVersionMarkdown(t, handler, input.Artifact.ID, version.Number, *version.SourceMarkdown)
	if ask := readBlockAsk(t, handler, open); ask.State != "open" || ask.BlockID == nil || *ask.BlockID != "q1" {
		t.Errorf("the open ask %s reads %+v, want q1's ask, open", open, ask)
	}
	if invalid := importIssueEvents(t, database, issue.Key, "block.invalid"); invalid != 0 {
		t.Errorf("settlement appended %d block.invalid events, want none", invalid)
	}
}

// v71: a reading inside an ask the import stored answered before the text seeds and settles: no
// block.invalid, the ask's row answered as the source's is, and no version added.
// Control: docs/fixture_import.go preImportBlockAsks's `s.decideImportedAsks(...)` (the ask stays open, and the seed refuses the reading).
func TestFixtureImportSeedsAReadingInsideAPreImportedAnsweredAsk(t *testing.T) {
	t.Parallel()
	handler, database, documents := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	version, answer := readingSource(t, handler, documents, sourceIssue(t, handler).Key)
	input := fixtureArtifact(issue.Key, "doc", "transport.md", "transport-md", version)
	askID := uuid.NewString()
	input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "a1", ID: askID, State: "answered", Author: fixtureAlice, CreatedAt: importTime(1, 0), Answer: fixtureAnswerOf(&answer)}}
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if !slices.Contains(receipt.Created, askID) {
		t.Errorf("the receipt created %v, want the answered ask %s among them", receipt.Created, askID)
	}
	settleIssue(t, documents, issue.Key)
	if versions := documentVersions(t, handler, input.Artifact.ID); len(versions) != 1 {
		t.Errorf("the copy holds %d versions after its settlement, want the one imported", len(versions))
	}
	if invalid := importIssueEvents(t, database, issue.Key, "block.invalid"); invalid != 0 {
		t.Errorf("settlement appended %d block.invalid events, want none: the reading stands in an answered ask", invalid)
	}
	ask := readBlockAsk(t, handler, askID)
	if ask.State != "answered" || ask.Answer == nil || ask.Answer.User != answer.User || !slices.Equal(ask.Answer.Selected, answer.Selected) ||
		!ask.Answer.At.Equal(answer.At) || ask.BlockID == nil || *ask.BlockID != "a1" {
		t.Errorf("the imported ask reads %+v, want a1's ask answered as the source's: %+v", ask, answer)
	}
}

// v71: the case above with the ask not stored answered - the same verified text, its ask open - is
// refused by the seed's reading check, and writes nothing.
// Control: docs/mutation.go SeedText's `refuseReadingsWithoutAnswers(ctx, tx, artifactID, seeded.tree, nil)`.
func TestFixtureImportStillRefusesAReadingWithoutAnAnsweredAsk(t *testing.T) {
	t.Parallel()
	handler, database, documents := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	version, _ := readingSource(t, handler, documents, sourceIssue(t, handler).Key)
	input := fixtureArtifact(issue.Key, "doc", "transport.md", "transport-md", version)
	input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "a1", ID: uuid.NewString(), State: "open", CreatedAt: importTime(1, 0)}}
	requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.InvalidAskBlock, "has no answer yet")
}

// v71: an ordinary write still refuses a block pointer at a block no document holds, while the
// import of the same text, its digest verified, keeps the pointer and lists it unresolved.
// Control: docs/mutation.go SeedText's `if imported != nil { … notePointers … } else if err := refuseBlockPointers(…)` (without the branch the import is refused as the upload is).
func TestFixtureImportKeepsAPointerOrdinarySeedTextRefuses(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	ref := "dispatch://" + issue.Key + "/spec#b-nowhere"
	text := ":::plan_task{#t1 serves=\"" + ref + "\"}\nServe it.\n:::\n"
	ordinary := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "tasks.md", "content": text,
	}, "alice")
	expectRefusal(t, "an ordinary upload pointing at a block no document holds", ordinary, http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, ref, "no document holds")

	input := fixtureArtifact(issue.Key, "doc", "tasks.md", "tasks-md", selectedText(1, text, importTime(2, 0), fixtureAlice))
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	want := []docs.ImportedPointer{{Version: 1, Block: "t1", Attribute: "serves", Ref: ref}}
	if !slices.Equal(receipt.UnresolvedPointers, want) {
		t.Errorf("the receipt's unresolved pointers are %+v, want %+v", receipt.UnresolvedPointers, want)
	}
	requireVersionMarkdown(t, handler, input.Artifact.ID, 1, text)
	if rows := importedArtifactRows(t, database, input.Artifact.ID); rows != 1 {
		t.Errorf("the import left %d rows of its artifact, want one", rows)
	}
}

// A wrong digest wins over both an unresolved pointer and a parse refusal: the exception for a
// verified import's pointers cannot be used before the source digest has been checked.
// Control: docs/fixture_import.go verifyImportedSources's Markdown digest comparison (without it the pointer import succeeds or the parse supplies a different refusal).
func TestFixtureImportRefusesAWrongDigestBeforeUsingThePointerException(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	ref := "dispatch://" + issue.Key + "/spec#b-nowhere"
	pointer := ":::plan_task{#t1 serves=\"" + ref + "\"}\nServe it.\n:::\n"
	for index, source := range []string{pointer, pointer + "\n:::unknown\nBody.\n:::\n"} {
		input := fixtureArtifact(issue.Key, "doc", fmt.Sprintf("wrong-pointer-%d.md", index), fmt.Sprintf("wrong-pointer-%d-md", index),
			selectedText(1, source, importTime(2, 0), fixtureAlice))
		wrong := strings.Repeat("0", sha256.Size*2)
		input.Versions[0].SourceSHA256 = &wrong
		requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput, "version 1", "source", "digest")
	}
}

// The import's pointer exception does not bypass the recorded-CI-result refusal. A result fixture
// already names c1 on the empty scaffold; importing ci_check on c1 refuses before committing any
// text, version or event. The same verified text with a fresh check id imports.
// Control: docs/mutation.go applyLive's `refuseCICheckBlocks(ctx, op.tx, artifactID, introduced)` call
// skipped when s.importedTextOf(ctx) != nil (the import reaches settlement instead of INVALID_CI_CHECK).
func TestFixtureImportStillRefusesACICheckWithARecordedResult(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	scaffold := readDocument(t, handler, issue.PrimaryArtifactID)
	seedExec(t, database, "a result already naming the imported scaffold's check", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		                           check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, 'c1', 1, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
		        '{"kind":"user","id":"alice"}')
	`, issue.Key, scaffold.ID)
	pointer := ":::plan_task{#t1 serves=\"dispatch://" + issue.Key + "/spec#b-nowhere\"}\nServe it.\n:::\n\n"
	text := storedSource(t, handler, pointer+ciCheckBlock("c1", ciCheckKept))
	input := fixtureArtifact(issue.Key, "doc", scaffold.Name, scaffold.Slug, selectedText(3, text, importTime(2, 0), fixtureAlice))
	input.Artifact.ID, input.Artifact.Primary = scaffold.ID, true
	input.Artifact.CreatedBy, input.Artifact.CreatedAt = scaffold.CreatedBy, scaffold.CreatedAt
	before := importIssueEvents(t, database, issue.Key, "")
	response := importFixture(t, handler, input)
	expectRefusal(t, "an import giving a recorded check to CI", response, http.StatusBadRequest, "INVALID_CI_CHECK",
		ciCheckRefusal("c1", ciCheckRecordedRule))
	if after := readDocument(t, handler, scaffold.ID); !reflect.DeepEqual(after.Versions, scaffold.Versions) {
		t.Errorf("the refused CI import changed the scaffold's versions: got %+v, want %+v", after.Versions, scaffold.Versions)
	}
	if text := documentMarkdown(t, handler, scaffold.ID); text != "" {
		t.Errorf("the refused CI import left text %q, want the scaffold unchanged", text)
	}
	if after := importIssueEvents(t, database, issue.Key, ""); after != before {
		t.Errorf("the refused CI import moved the issue's events from %d to %d, want none appended", before, after)
	}
	input.Versions[0] = selectedText(3, storedSource(t, handler, pointer+ciCheckBlock("c2", ciCheckKept)), importTime(2, 0), fixtureAlice)
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if len(receipt.UnresolvedPointers) != 1 {
		t.Errorf("the valid import reports pointers %+v, want the unresolved pointer retained", receipt.UnresolvedPointers)
	}
	requireVersionsAsImported(t, handler, scaffold.ID, input.Versions)
}

// A reference whose target the map names no copy of keeps the source's words and is listed
// unresolved; one inside an ask block keeps its words whatever the map holds and is listed
// protected; a mapped one outside the ask takes the copy's id (the paired case).
// Control: docs/fixture_import.go deriveImportedMarkdown's `if !mapped || at < 0 || len(target) != len(ref.ID)` (unresolved) and `if inAsk != ""` (protected).
func TestFixtureImportListsAReferenceOutsideTheMapUnresolved(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	mapped, unmapped, copied := uuid.NewString(), uuid.NewString(), uuid.NewString()
	source := "See dispatch://SRC-9/comment/" + mapped + " and dispatch://SRC-9/comment/" + unmapped + " first.\n\n" +
		":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nShould dispatch://SRC-9/comment/" + mapped + " ship?\n:::\n"
	input := fixtureArtifact(issue.Key, "doc", "refs.md", "refs-md", selectedText(1, source, importTime(2, 0), fixtureAlice))
	input.IDs = []fixtureImportIdentity{{Kind: "comment", Source: mapped, Target: copied}}
	askID := uuid.NewString()
	input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: askID, State: "open", CreatedAt: importTime(1, 0)}}
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)

	derived := strings.Replace(source, mapped, copied, 1)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 1, derived)
	if len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != unmapped || receipt.Unresolved[0].Kind != "comment" ||
		receipt.Unresolved[0].Offset != strings.Index(source, unmapped) {
		t.Errorf("the receipt's unresolved references are %+v, want the unmapped comment %s at %d", receipt.Unresolved, unmapped, strings.Index(source, unmapped))
	}
	if len(receipt.Protected) != 1 || receipt.Protected[0].Source != mapped || receipt.Protected[0].Block != "q1" ||
		receipt.Protected[0].Offset != strings.LastIndex(source, mapped) {
		t.Errorf("the receipt's protected references are %+v, want the mapped comment inside ask q1 at %d", receipt.Protected, strings.LastIndex(source, mapped))
	}
	if ask := readBlockAsk(t, handler, askID); !strings.Contains(ask.Question, mapped) || strings.Contains(ask.Question, copied) {
		t.Errorf("the ask's question reads %q, want the source's words with %s unchanged", ask.Question, mapped)
	}
}

// A project's own document imports as an issue's does: owned by the project alone, at the
// project's reference key, keeping its id, versions and dates, its text the selected version's.
// Control: api/fixture_import.go fixtureImportInput.target's `case input.Project != nil && input.Issue == nil && *input.Project != "":`.
func TestFixtureImportCopiesAProjectsOwnDocument(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	createArtifactIssue(t, handler)
	project := "TEST"
	text := storedSource(t, handler, "# Runbook\n\nThe project's own document.\n")
	versions := []fixtureImportVersion{
		unselectedText(1, 20, importTime(2, 0), fixtureBob),
		selectedText(2, text, importTime(3, 0), fixtureAlice),
	}
	input := fixtureArtifact(project, "doc", "runbook.md", "runbook-md", versions...)
	input.Issue, input.Project = nil, &project
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if receipt.Artifact.ID != input.Artifact.ID || receipt.Artifact.RefKey != project+"/runbook-md" {
		t.Errorf("the receipt names the copy %+v, want id %s at %s/runbook-md", receipt.Artifact, input.Artifact.ID, project)
	}
	copied := readDocument(t, handler, input.Artifact.ID)
	if copied.IssueKey != nil || copied.Project != project || copied.Slug != "runbook-md" || !copied.CreatedAt.Equal(input.Artifact.CreatedAt) {
		t.Errorf("the copy reads issue %s project %q slug %s at %s; want no issue, project %s, runbook-md at %s",
			importedOptional(copied.IssueKey), copied.Project, copied.Slug, copied.CreatedAt, project, input.Artifact.CreatedAt)
	}
	requireVersionsAsImported(t, handler, input.Artifact.ID, versions)
	if markdown := documentMarkdown(t, handler, input.Artifact.ID); markdown != text {
		t.Errorf("the copy's text reads %q, want the selected version's %q", markdown, text)
	}
}

// A creation time that is not after every statement the store holds about the copy's address -
// here a document of the same slug, made before and removed as a release before this one removed
// an untouched document (removeAsAnEarlierBuild), which takes its row and leaves its node's
// statements, whose creation time the import names - is refused 400 ARTIFACT_INPUT naming the
// address, and nothing is written. This build's delete keeps the row, and so the slug, so only
// that removal frees the slug while the address keeps its statements. The same import at a slug
// no statement names takes that time (the paired case).
// Control: docs/new_document.go creationTime's `if !orders { return time.Time{}, importRefusal(...) }`.
func TestFixtureImportRefusesACreationTimeTheStoreCannotOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	earlier := readDocument(t, handler, emptyDocument(t, handler, issue.Key, "notes.md").ID)
	removeAsAnEarlierBuild(t, database, earlier.ID)
	text := storedSource(t, handler, "# Notes\n\nImported over a removed address.\n")
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, text, importTime(2, 0), fixtureAlice))
	input.Artifact.CreatedAt = earlier.CreatedAt
	requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput,
		"is not after every statement", issue.Key+"/notes-md")

	input.Artifact.Slug, input.Artifact.Name = "other-md", "other.md"
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if copied := readDocument(t, handler, input.Artifact.ID); !copied.CreatedAt.Equal(earlier.CreatedAt) {
		t.Errorf("the copy at a fresh address is dated %s, want the named %s", copied.CreatedAt, earlier.CreatedAt)
	}
}

// The hook reads its body strictly at every depth: a member a version does not declare is refused
// 400 INVALID_JSON naming it, and nothing is written. The same body without it imports (the paired
// case).
// Control: api/fixture_import.go decodeFixtureJSON's `strict.DisallowUnknownFields()`.
func TestFixtureImportRefusesAnUndeclaredNestedMember(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	text := storedSource(t, handler, "# Notes\n\nRead strictly.\n")
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, text, importTime(2, 0), fixtureAlice))
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encode the import: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("decode the import: %v", err)
	}
	versions, ok := body["versions"].([]any)
	if !ok || len(versions) != 1 {
		t.Fatalf("the encoded import holds versions %#v, want one", body["versions"])
	}
	versions[0].(map[string]any)["bogus"] = true
	requireRefusedImportBody(t, handler, database, input, body, http.StatusBadRequest, apicode.InvalidJSON, "the hook does not take", `"bogus"`)

	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
}

// A valid CI check survives the import's settlement and an explicitly owed later pass beside an
// ordinary check. Neither pass writes block.invalid or adds to the copied version history.
// Control: import a result against c1 without the CI guard; the forced pass then invalidates c1
// and versions its repair. For the import itself, the cursor/head and identical-text guards of
// TestFixtureImportSettlementAddsNoVersion keep settlement from adding an identical version.
func TestFixtureImportCICheckSettlementAddsNoVersion(t *testing.T) {
	t.Parallel()
	handler, database, documents := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureVerification(t, handler, issue.Key)
	requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
	before := documentVersions(t, handler, input.Artifact.ID)
	if len(before) != len(input.Versions) {
		t.Fatalf("CI fixture has %d versions after its own settlement, want %d imported", len(before), len(input.Versions))
	}
	for range 2 {
		forceFixtureSettlement(t, database, documents, issue.Key, input.Artifact.ID)
		if after := documentVersions(t, handler, input.Artifact.ID); !reflect.DeepEqual(after, before) {
			t.Fatalf("CI settlement changed versions from %+v to %+v, want zero added", before, after)
		}
		if invalid := importIssueEvents(t, database, issue.Key, "block.invalid"); invalid != 0 {
			t.Fatalf("CI settlement wrote %d block.invalid events, want zero", invalid)
		}
	}
	if check := checkOf(t, readResults(t, handler, issue.Key), "c1"); check.CICheck != ciCheckRun {
		t.Fatalf("imported CI check = %+v, want its ci_check retained", check)
	}
}

// Control: remove readPreassignedMap's repeated-target check. Distinct sources must not allocate
// the same target, even across kinds or with a different UUID spelling.
func TestFixtureImportRefusesDuplicateMappedTargets(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "ask", "message", "result"} {
		t.Run(kind, func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			body := storedSource(t, handler, "# Notes\n\nNo shared target identities.\n")
			input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, body, importTime(2, 0), fixtureAlice))
			target := uuid.NewString()
			input.IDs = []fixtureImportIdentity{
				{Kind: "comment", Source: uuid.NewString(), Target: target},
				{Kind: kind, Source: uuid.NewString(), Target: strings.ToUpper(target)},
			}
			requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput, "target", target, "twice")
			input.IDs[1].Target = uuid.NewString()
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
		})
	}
}

// Control: remove ImportFixture's block-ask collision refusal. Open asks otherwise collide only
// after the artifact commits; decided asks could consume a target allocated to another record.
func TestFixtureImportRefusesBlockAskIdentityCollisionsBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "answered"} {
		for _, collision := range []string{"artifact", "comment", "message", "result"} {
			t.Run(state+"/"+collision, func(t *testing.T) {
				handler, database, documents := fixtureImportServer(t)
				issue := createArtifactIssue(t, handler)
				source := sourceIssue(t, handler)
				uploadAs(t, handler, source.Key, "choices.md", ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+":::\n", "bob")
				settleIssue(t, documents, source.Key)
				var answer *model.AskAnswer
				if state == "answered" {
					recorded := answerSourceAsk(t, handler, documents, source.Key, "q1")
					answer = &recorded
				}
				version := latestSourceVersion(t, handler, source.Key, "choices.md")
				input := fixtureArtifact(issue.Key, "doc", "choices.md", "choices-md", version)
				askID := uuid.NewString()
				input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: askID, State: state, CreatedAt: importTime(1, 0)}}
				if state == "answered" {
					input.BlockAsks[0].Author = fixtureBob
					input.BlockAsks[0].Answer = fixtureAnswerOf(answer)
				}
				if collision == "artifact" {
					input.Artifact.ID = askID
				} else {
					input.IDs = []fixtureImportIdentity{{Kind: collision, Source: uuid.NewString(), Target: strings.ToUpper(askID)}}
				}
				requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput, "block ask", askID, "collides")
				var rows int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks where id = $1::uuid`, askID).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("refused block ask left %d rows (%v), want none", rows, err)
				}
				// With the collision removed, the same source and chosen ask id import.
				// With the collision removed (and even with an ask-kind map entry naming the
				// block ask's own target id so citations rewrite to it), the import succeeds.
				if collision == "artifact" {
					input.Artifact.ID = uuid.NewString()
				} else {
					input.IDs[0] = fixtureImportIdentity{Kind: "ask", Source: uuid.NewString(), Target: strings.ToUpper(askID)}
				}
				requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
				if ask := readBlockAsk(t, handler, askID); ask.State != state {
					t.Fatalf("noncolliding ask = %+v, want %s under its chosen id", ask, state)
				}
			})
		}
	}
}

// Control: leave result out of importedReferenceKinds; the source UUID then survives derivation.
func TestFixtureImportRewritesMappedResultReferences(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	source, target := uuid.NewString(), uuid.NewString()
	body := storedSource(t, handler, "# Notes\n\nRecorded by dispatch://result/"+source+".\n")
	input := fixtureArtifact(issue.Key, "doc", "results.md", "results-md", selectedText(1, body, importTime(2, 0), fixtureAlice))
	input.IDs = []fixtureImportIdentity{{Kind: "result", Source: source, Target: target}}
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 1, strings.ReplaceAll(body, source, target))
	if !slices.Equal(receipt.AllocatedNotCreated, []string{target}) || len(receipt.Unresolved) != 0 {
		t.Fatalf("result reference receipt = %+v, want the target allocated but not consumed", receipt)
	}
}

func fixtureBlockDocument(t *testing.T, handler http.Handler, issue, state string) fixtureImportInput {
	t.Helper()
	body := storedSource(t, handler, "# Choices\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\n"+transportQuestion+":::\n")
	input := fixtureArtifact(issue, "doc", "choices.md", "choices-md", selectedText(1, body, importTime(2, 0), fixtureAlice))
	entry := fixtureImportBlockAsk{BlockID: "q1", ID: uuid.NewString(), State: state, Author: fixtureBob, CreatedAt: importTime(1, 1)}
	switch state {
	case asks.StateAnswered:
		entry.Answer = &fixtureAskAnswer{User: "alice", Selected: []string{"REST"}, At: importTime(3, 0)}
	case asks.StateResolved:
		reason := "The source chose the transport elsewhere."
		entry.Resolution = &fixtureAskResolution{Kind: "resolved", Actor: fixtureAlice, At: importTime(3, 0), SourceReason: reason, SourceSHA256: new(fixtureDigest([]byte(reason)))}
	}
	input.BlockAsks = []fixtureImportBlockAsk{entry}
	return input
}

// Control: disable the historical batch policy. Inspect every new event row, including ownerless
// reference events.
func TestFixtureArtifactImportExcludesEveryHistoricalEventFromTheOutbox(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureBlockDocument(t, handler, issue.Key, asks.StateAnswered)
	body := *input.Versions[0].SourceMarkdown + "\n:::ask{#open urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n\n:::ask{#resolved urgency=\"med\" multiple=\"false\"}\nWhich runtime?\n:::\n"
	input.Versions[0] = selectedText(1, body, importTime(2, 0), fixtureAlice)
	reason := "The source resolved it."
	input.BlockAsks = append(input.BlockAsks,
		fixtureImportBlockAsk{BlockID: "open", ID: uuid.NewString(), State: asks.StateOpen, CreatedAt: importTime(1, 2)},
		fixtureImportBlockAsk{BlockID: "resolved", ID: uuid.NewString(), State: asks.StateResolved, Author: fixtureBob, CreatedAt: importTime(1, 3),
			Resolution: &fixtureAskResolution{Kind: "resolved", Actor: fixtureAlice, At: importTime(3, 1), SourceReason: reason, SourceSHA256: new(fixtureDigest([]byte(reason)))}})
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	for _, sourceAsk := range input.BlockAsks {
		if got := readBlockAsk(t, handler, sourceAsk.ID); !got.CreatedAt.Equal(sourceAsk.CreatedAt) {
			t.Fatalf("block %s created_at = %s, want source %s", sourceAsk.BlockID, got.CreatedAt, sourceAsk.CreatedAt)
		}
	}
	// Exercise artifact.version for a primary and references.published for historical-only text.
	primary := readDocument(t, handler, issue.PrimaryArtifactID)
	primaryInput := fixtureArtifact(issue.Key, "doc", primary.Name, primary.Slug, selectedText(3, "# Imported spec\n", importTime(2, 0), fixtureAlice))
	primaryInput.Artifact.ID, primaryInput.Artifact.Primary = primary.ID, true
	primaryInput.Artifact.CreatedBy, primaryInput.Artifact.CreatedAt = primary.CreatedBy, primary.CreatedAt
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, primaryInput)
	history := "# History\n\nSee dispatch://" + issue.Key + ".\n"
	historical := fixtureArtifact(issue.Key, "doc", "history.md", "history-md",
		selectedText(1, history, importTime(2, 0), fixtureAlice), unselectedText(2, 100, importTime(3, 0), fixtureBob))
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, historical)
	rows, err := database.Pool.Query(t.Context(), `select type, published_at is not null from events where id > $1 order by id`, before)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int{}
	for rows.Next() {
		var kind string
		var published bool
		if err := rows.Scan(&kind, &published); err != nil {
			t.Fatal(err)
		}
		seen[kind]++
		if !published {
			t.Errorf("historical %s event remains owed to the outbox", kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"artifact.created", "artifact.version", "ask.opened", "ask.answered", "ask.resolved", "references.published"} {
		if seen[kind] == 0 {
			t.Errorf("event control did not exercise %s: %v", kind, seen)
		}
	}
}

// Controls: bypass answer/reason digest derivation, keep target text unchecked, omit unresolved
// references, accept selections the parsed block does not offer, or accept a resolved block ask
// that names a current answer.
func TestFixtureBlockAskDecisionsVerifyAndMapTheirSourceText(t *testing.T) {
	t.Parallel()
	for _, state := range []string{asks.StateAnswered, asks.StateResolved} {
		t.Run(state, func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			input := fixtureBlockDocument(t, handler, issue.Key, state)
			from, copied, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
			text := "See dispatch://SRC-1/comment/" + from + " and dispatch://SRC-1/message/" + outside + "."
			digest := fixtureDigest([]byte(text))
			input.IDs = []fixtureImportIdentity{{Kind: "comment", Source: from, Target: copied}}
			if state == asks.StateAnswered {
				input.BlockAsks[0].Answer.SourceText, input.BlockAsks[0].Answer.SourceSHA256 = &text, &digest
			} else {
				input.BlockAsks[0].Resolution.SourceReason, input.BlockAsks[0].Resolution.SourceSHA256 = text, &digest
			}
			goodDigest := digest
			digest = strings.Repeat("0", 64)
			requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
			digest = goodDigest
			if state == asks.StateAnswered {
				input.BlockAsks[0].Answer.Selected = []string{"not-an-option"}
				requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
				input.BlockAsks[0].Answer.Selected = []string{"REST"}
			} else {
				input.BlockAsks[0].Resolution.Actor.Kind = "invented"
				requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
				input.BlockAsks[0].Resolution.Actor = fixtureAlice
				input.BlockAsks[0].Answer = &fixtureAskAnswer{User: "alice", Selected: []string{"REST"}, At: importTime(2, 30)}
				requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
				input.BlockAsks[0].Answer = nil
			}
			receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			ask := readBlockAsk(t, handler, input.BlockAsks[0].ID)
			got := ""
			if ask.Answer != nil {
				got = deref(ask.Answer.Text)
			}
			if ask.Resolution != nil {
				got = ask.Resolution.Reason
			}
			if want := strings.ReplaceAll(text, from, copied); got != want {
				t.Fatalf("decision text = %q, want verified mapped source %q", got, want)
			}
			if len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != outside || receipt.Unresolved[0].Kind != "message" {
				t.Fatalf("decision unresolved references = %+v, want the out-of-scope message", receipt.Unresolved)
			}
		})
	}
}

// Controls: require an ask for a copied
// block, accept a requested ask on a copy, or fail to seed copied_from and its kept source state.
// Reparse the prepared rendering through SeedText/ReplaceText as an additional failing control:
// their upload parse strips its server-owned attributes and settlement then adds a fresh version.
func TestFixtureArtifactImportKeepsCopiedAskBlocksWithoutInventingAsks(t *testing.T) {
	t.Parallel()
	for _, state := range []string{asks.StateOpen, asks.StateAnswered, asks.StateResolved} {
		t.Run(state, func(t *testing.T) {
			handler, database, documents := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			source := fixtureBlockDocument(t, handler, issue.Key, state)
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, source)
			requireVersionsAsImported(t, handler, source.Artifact.ID, source.Versions)
			version := latestSourceVersion(t, handler, issue.Key, source.Artifact.Name)
			for _, primary := range []bool{false, true} {
				t.Run(fmt.Sprintf("primary=%t", primary), func(t *testing.T) {
					copyInput := fixtureArtifact(issue.Key, "doc", "copy.md", "copy-md", version)
					if primary {
						scaffold := readDocument(t, handler, issue.PrimaryArtifactID)
						copyInput.Artifact.ID, copyInput.Artifact.Primary = scaffold.ID, true
						copyInput.Artifact.Name, copyInput.Artifact.Slug = scaffold.Name, scaffold.Slug
						copyInput.Artifact.CreatedBy, copyInput.Artifact.CreatedAt = scaffold.CreatedBy, scaffold.CreatedAt
					}
					receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, copyInput)
					if len(receipt.OpenedBlockAsks) != 0 || !slices.Equal(receipt.Created, []string{copyInput.Artifact.ID}) {
						t.Fatalf("copied ask receipt = %+v, want no new ask", receipt)
					}
					var asksOnCopy int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from asks where block_artifact_id = $1::uuid`, copyInput.Artifact.ID).Scan(&asksOnCopy); err != nil || asksOnCopy != 0 {
						t.Fatalf("copy invented %d asks (%v)", asksOnCopy, err)
					}
					requireVersionsAsImported(t, handler, copyInput.Artifact.ID, copyInput.Versions)
					requireVersionMarkdown(t, handler, copyInput.Artifact.ID, version.Number, *version.SourceMarkdown)
					if text := documentMarkdown(t, handler, copyInput.Artifact.ID); !strings.Contains(text, `copied_from="`+source.BlockAsks[0].ID+`"`) {
						t.Fatalf("copy does not show its source ask: %s", text)
					}
					forceFixtureSettlement(t, database, documents, issue.Key, copyInput.Artifact.ID)
					requireVersionsAsImported(t, handler, copyInput.Artifact.ID, copyInput.Versions)
					requireVersionMarkdown(t, handler, copyInput.Artifact.ID, version.Number, *version.SourceMarkdown)
				})
			}
			bad := fixtureArtifact(issue.Key, "doc", "bad-copy.md", "bad-copy-md", version)
			bad.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: uuid.NewString(), State: asks.StateOpen, CreatedAt: importTime(1, 0)}}
			requireFixtureRefusal(t, handler, database, fixtureImportPath, bad, http.StatusBadRequest, apicode.ArtifactInput)
		})
	}
}

// Control: resolve only whole UUID map keys, or choose the first
// matching prefix instead of requiring exactly one same-kind match.
func TestFixtureArtifactImportMapsOnlyUnambiguousShortItemReferences(t *testing.T) {
	t.Parallel()
	for _, ambiguous := range []bool{false, true} {
		t.Run(fmt.Sprint(ambiguous), func(t *testing.T) {
			handler, _, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			source, target := "2a7f1c90-1111-4111-8111-111111111111", "9b6e2d80-2222-4222-8222-222222222222"
			body := "See dispatch://SRC-1/comment/2a7f1c90.\n"
			input := fixtureArtifact(issue.Key, "doc", "prefix.md", "prefix-md", selectedText(1, body, importTime(2, 0), fixtureAlice))
			input.IDs = []fixtureImportIdentity{{Kind: "comment", Source: source, Target: target}, {Kind: "message", Source: "2a7f1c90-3333-4333-8333-333333333333", Target: uuid.NewString()}}
			if ambiguous {
				input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "comment", Source: "2a7f1c90-4444-4444-8444-444444444444", Target: uuid.NewString()})
			}
			receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			want := strings.ReplaceAll(body, source[:8], target[:8])
			if ambiguous {
				want = body
			}
			requireVersionMarkdown(t, handler, input.Artifact.ID, 1, want)
			if !ambiguous && len(receipt.Unresolved) != 0 || ambiguous && (len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != source[:8]) {
				t.Fatalf("short-id receipt = %+v, ambiguous=%t", receipt.Unresolved, ambiguous)
			}
		})
	}
}

// Control: omit the pre-write freshness check for an open block ask and commit before opening it.
func TestFixtureArtifactImportRefusesOccupiedBlockAskIdentitiesAtomically(t *testing.T) {
	t.Parallel()
	for _, retainedNodeOnly := range []bool{false, true} {
		t.Run(fmt.Sprint(retainedNodeOnly), func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			occupied := fixtureAskBody(issue.Key, "Already allocated standalone ask?")
			requireFixtureItem[fixtureAskReceipt](t, handler, fixtureAskPaths[0], occupied)
			if retainedNodeOnly {
				seedExec(t, database, "retain the graph identity without its ask row", `delete from asks where id = $1::uuid`, occupied.Ask.ID)
			}
			input := fixtureBlockDocument(t, handler, issue.Key, asks.StateOpen)
			input.BlockAsks[0].ID = occupied.Ask.ID
			input.IDs = occupied.IDs
			requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
			if got := importedArtifactRows(t, database, input.Artifact.ID); got != 0 {
				t.Fatalf("occupied block ask left %d artifact rows, want zero", got)
			}
		})
	}
}

// Control: discard importedUUID's parsed source id and lowercase the
// caller's spelling. UUID URNs and braced inputs must still produce canonical receipts.
func TestFixtureArtifactReceiptCanonicalizesItsSourceIdentity(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "canonical.md", "canonical-md", selectedText(1, "# Canonical\n", importTime(2, 0), fixtureAlice))
	canonical := input.Artifact.SourceID
	input.Artifact.SourceID = "urn:uuid:" + strings.ToUpper(canonical)
	receipt := requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
	if receipt.Artifact.SourceID != canonical {
		t.Fatalf("source identity = %q, want canonical %s", receipt.Artifact.SourceID, canonical)
	}
	wire, err := json.Marshal(receipt)
	if err != nil || strings.Contains(string(wire), "urn:uuid:") {
		t.Fatalf("noncanonical receipt %s (%v)", wire, err)
	}
}

// Control: accept repeated canonical sources in the ids map, letting a target overwrite another.
func TestFixtureArtifactImportRefusesRepeatedCanonicalMapSources(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureArtifact(issue.Key, "doc", "map.md", "map-md", selectedText(1, "# Map\n", importTime(2, 0), fixtureAlice))
	source := uuid.NewString()
	input.IDs = []fixtureImportIdentity{
		{Kind: "comment", Source: source, Target: uuid.NewString()},
		{Kind: "comment", Source: "urn:uuid:" + strings.ToUpper(source), Target: uuid.NewString()},
	}
	requireFixtureRefusal(t, handler, database, fixtureImportPath, input, http.StatusBadRequest, apicode.ArtifactInput)
	input.IDs[1].Source = uuid.NewString()
	requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
}

// Control: defer open block asks until post-commit settlement. A cancelled request must leave
// ordinary settlement with the chosen ask already durable and no historical outbox obligation.
func TestFixtureImportKeepsOpenBlockAsksWhenPostCommitSettlementIsCancelled(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{
		testHooks: true, documentTestHooks: true, settle: time.Hour,
	})
	documents := deps.Docs.(*docs.Service)
	issue := createArtifactIssue(t, handler)
	input := fixtureBlockDocument(t, handler, issue.Key, asks.StateOpen)
	input.BlockAsks[0].Author = model.Actor{}
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	requestCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := store.WithHistoricalEvents(requestCtx)
	srv := directServer(deps)
	tx, err := srv.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	target, err := input.target()
	if err != nil {
		t.Fatal(err)
	}
	project, err := srv.lockFixtureImportOwner(ctx, tx, target)
	if err != nil {
		t.Fatal(err)
	}
	request, err := input.request(target, project, deps.Origins)
	if err != nil {
		t.Fatal(err)
	}
	imported, err := documents.ImportFixture(joined, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := documents.SettleImported(ctx, imported.Artifact.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("settlement after cancellation = %v, want context cancellation", err)
	}
	var pending bool
	if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from doc_settlements_pending where artifact_id = $1::uuid)`, input.Artifact.ID).Scan(&pending); err != nil || !pending {
		t.Fatalf("import's settlement debt = %t (%v), want durable pending work", pending, err)
	}
	if err := documents.ResumeOwedSettlementsForTest(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	settleIssue(t, documents, issue.Key)
	var asks, otherIDs, unpublished int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from asks where block_artifact_id = $1::uuid),
		       (select count(*) from asks where block_artifact_id = $1::uuid and id <> $2::uuid),
		       (select count(*) from events where id > $3 and published_at is null),
		       exists(select 1 from doc_settlements_pending where artifact_id = $1::uuid)
	`, input.Artifact.ID, input.BlockAsks[0].ID, before).Scan(&asks, &otherIDs, &unpublished, &pending); err != nil {
		t.Fatal(err)
	}
	if asks != 1 || otherIDs != 0 || unpublished != 0 || pending {
		t.Fatalf("ordinary recovery left asks=%d other ids=%d unpublished=%d pending=%t; want 1, 0, 0, false", asks, otherIDs, unpublished, pending)
	}
	got := readBlockAsk(t, handler, input.BlockAsks[0].ID)
	if !got.CreatedAt.Equal(input.BlockAsks[0].CreatedAt) || !got.Author.SameAs(fixtureAlice) {
		t.Fatalf("recovered ask provenance = %+v at %s, want source time and seed author", got.Author, got.CreatedAt)
	}
	requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
}

// Control: accept a hash on an unselected doc version with NULL or text/markdown MIME.
func TestFixtureImportRefusesUnselectedMarkdownWithAFileHash(t *testing.T) {
	t.Parallel()
	for _, mime := range []*string{nil, new("text/markdown")} {
		t.Run(importedOptional(mime), func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			version := unselectedText(1, 80, importTime(2, 0), fixtureAlice)
			version.MIME, version.SHA256 = mime, new(strings.Repeat("a", 64))
			input := fixtureArtifact(issue.Key, "doc", "absent.md", "absent-md", version)
			requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput, "sha256", "mime")
			input.Versions[0].SHA256 = nil
			requireFixtureItem[fixtureImportReceipt](t, handler, fixtureImportPath, input)
			requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
			var storedMIME *string
			if err := database.Pool.QueryRow(t.Context(), `select mime from artifact_versions where artifact_id = $1::uuid and number = 1`, input.Artifact.ID).Scan(&storedMIME); err != nil || importedOptional(storedMIME) != importedOptional(mime) {
				t.Fatalf("sparse Markdown MIME = %v (%v), want source %v", storedMIME, err, mime)
			}
		})
	}
}

// Control: reject every hash on a doc's unselected version, including its non-Markdown file era.
func TestFixtureImportKeepsAnUnselectedFileEraVersionOfADocument(t *testing.T) {
	t.Parallel()
	for _, path := range []string{fixtureImportPath, "/api/v2/_test/artifacts/import"} {
		t.Run(path, func(t *testing.T) {
			handler, _, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			markdown := storedSource(t, handler, "# Converted notes\n")
			input := fixtureArtifact(issue.Key, "doc", "converted.md", "converted-md",
				fileVersion(1, []byte("the source's file-era bytes"), importTime(2, 0), false),
				selectedText(2, markdown, importTime(3, 0), fixtureAlice))
			requireFixtureItem[fixtureImportReceipt](t, handler, path, input)
			requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
			requireVersionRefused(t, handler, input.Artifact.ID, 1, apicode.FileStoreUnconfigured, apicode.FileStoreUnconfigured)
			requireVersionMarkdown(t, handler, input.Artifact.ID, 2, markdown)
		})
	}
}

// Control: substitute text/markdown for a source NULL MIME before importedVersionInsert stores it.
func TestFixtureImportPreservesNullMIMEInVersionAndReferenceMetadata(t *testing.T) {
	t.Parallel()
	for _, path := range []string{fixtureImportPath, "/api/v2/_test/artifacts/import"} {
		t.Run(path, func(t *testing.T) {
			handler, _, _ := fixtureImportServer(t)
			issue := createArtifactIssue(t, handler)
			input := fixtureArtifact(issue.Key, "doc", "null-mime.md", "null-mime-md",
				unselectedText(1, 80, importTime(2, 0), fixtureAlice),
				selectedText(2, storedSource(t, handler, "# Selected notes\n"), importTime(3, 0), fixtureAlice))
			requireFixtureItem[fixtureImportReceipt](t, handler, path, input)
			requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)

			type versionMetadata struct {
				Number int             `json:"number"`
				Size   *int            `json:"size"`
				MIME   json.RawMessage `json:"mime"`
			}
			requireMetadata := func(what string, versions []versionMetadata) {
				t.Helper()
				if len(versions) != len(input.Versions) {
					t.Fatalf("%s lists %d versions, want %d", what, len(versions), len(input.Versions))
				}
				for index, version := range versions {
					source := input.Versions[index]
					if version.Number != source.Number || importedOptional(version.Size) != importedOptional(source.Size) || version.MIME != nil {
						t.Errorf("%s version %d: number=%d size=%v mime=%s, want source number/size and no MIME member",
							what, index, version.Number, version.Size, version.MIME)
					}
				}
			}
			for _, target := range []string{
				"/api/v1/artifacts/" + input.Artifact.ID,
				"/api/v2/artifacts/" + input.Artifact.ID + "/versions",
			} {
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
				}
				if strings.HasPrefix(target, "/api/v1/") {
					requireMetadata(target, decodeBody[struct {
						Versions []versionMetadata `json:"versions"`
					}](t, response).Versions)
				} else {
					requireMetadata(target, decodeBody[struct {
						Items []versionMetadata `json:"items"`
					}](t, response).Items)
				}
			}

			citer := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "citer.md",
				"See dispatch://"+issue.Key+"/artifact/"+input.Artifact.Slug+".\n").Artifact
			target := "/api/v1/artifacts/" + citer.ID + "/references"
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
			}
			references := decodeBody[struct {
				Outgoing []struct {
					Artifact *struct {
						ID       string            `json:"id"`
						Versions []versionMetadata `json:"versions"`
					} `json:"artifact"`
				} `json:"outgoing"`
			}](t, response)
			if len(references.Outgoing) != 1 || references.Outgoing[0].Artifact == nil || references.Outgoing[0].Artifact.ID != input.Artifact.ID {
				t.Fatalf("reference metadata = %+v, want the cited imported document", references)
			}
			requireMetadata(target, references.Outgoing[0].Artifact.Versions)
			requireVersionRefused(t, handler, input.Artifact.ID, 1, apicode.DocumentBodyAbsent, apicode.DocumentBodyAbsent)
		})
	}
}
