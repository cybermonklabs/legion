package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// requireImported holds the import of input to 201 and answers its receipt.
func requireImported(t *testing.T, handler http.Handler, input fixtureImportInput) fixtureImportReceipt {
	t.Helper()
	response := importFixture(t, handler, input)
	if response.Code != http.StatusCreated {
		t.Fatalf("import %s: status=%d body=%s, want 201 and the receipt", input.Artifact.Slug, response.Code, response.Body.String())
	}
	return decodeBody[fixtureImportReceipt](t, response)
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
	receipt := requireImported(t, handler, input)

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
	receipt := requireImported(t, handler, input)
	if len(receipt.Versions) != 2 || receipt.Versions[0].Body != "absent" || receipt.Versions[0].SourceSHA256 != nil ||
		receipt.Versions[1].Body != "markdown" {
		t.Errorf("the receipt's versions are %+v, want version 1 absent with no digest and version 2 markdown", receipt.Versions)
	}
	if text := documentMarkdown(t, handler, input.Artifact.ID); text != latest {
		t.Errorf("the copy's text reads %q, want the selected version's %q", text, latest)
	}
	requireVersionMarkdown(t, handler, input.Artifact.ID, 2, latest)
	requireVersionRefused(t, handler, input.Artifact.ID, 1, apicode.FileStoreUnconfigured, apicode.FileStoreUnconfigured)
}

// A copy whose latest version is unselected, and which selects no Markdown, has no body: its text
// reads refuse it with DOCUMENT_BODY_ABSENT naming the version, never as empty text, and each
// numbered read refuses its version. A selected empty text and selected empty bytes are bodies, and
// read as the empty text and the empty file they are (the paired case).
// Control: docs/fixture_import.go importedVersionInsert's `if isText { text = &markdown }` (storing "" for every version).
func TestFixtureImportAnUnselectedBodyIsAbsentAndAnEmptyOneIsNot(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)

	absent := fixtureArtifact(issue.Key, "doc", "absent.md", "absent-md",
		unselectedText(1, 12, importTime(2, 0), fixtureAlice),
		unselectedText(2, 12, importTime(3, 0), fixtureAlice))
	requireImported(t, handler, absent)
	for _, read := range []apiRead{
		{api: "/api/v1", path: "/api/v1/artifacts/" + absent.Artifact.ID + "/text"},
		{api: "/api/v2", path: "/api/v2/artifacts/" + absent.Artifact.ID + "?include=text"},
	} {
		requireRefusedAt(t, handler, read, apicode.DocumentBodyAbsent, "body is absent", absent.Artifact.ID, "version 2")
	}
	for _, number := range []int{1, 2} {
		requireVersionRefused(t, handler, absent.Artifact.ID, number, apicode.FileStoreUnconfigured, apicode.FileStoreUnconfigured)
	}

	empty := fixtureArtifact(issue.Key, "doc", "empty.md", "empty-md", selectedText(1, "", importTime(2, 0), fixtureAlice))
	requireImported(t, handler, empty)
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+empty.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || decodeBody[artifactText](t, text).Markdown != "" {
		t.Errorf("the selected empty text: status=%d body=%s, want 200 and the empty document", text.Code, text.Body.String())
	}

	bytes := fixtureArtifact(issue.Key, "file", "empty.bin", "empty-bin", fileVersion(1, []byte{}, importTime(2, 0), true))
	requireImported(t, handler, bytes)
	file := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+bytes.Artifact.ID+"/versions/1", nil, "alice")
	if file.Code != http.StatusOK || file.Body.Len() != 0 {
		t.Errorf("the selected empty bytes: status=%d body=%q, want 200 and the empty file", file.Code, file.Body.String())
	}
}

// An import that selects an earlier version's Markdown and leaves the latest version unselected is
// refused 400 ARTIFACT_INPUT naming the latest version, and writes nothing: the document's block
// index reads the latest version's text, which it would find absent on every pass. The same import
// with its latest version selected too imports (the paired case).
// Control: docs/fixture_import.go ImportFixture's `if !seeds && len(derived) > 0` refusal.
func TestFixtureImportRefusesAnUnselectedLatestVersionBesideASelectedText(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	first := storedSource(t, handler, "# Notes\n\nThe first version.\n")
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md",
		selectedText(1, first, importTime(2, 0), fixtureAlice),
		unselectedText(2, 30, importTime(3, 0), fixtureAlice))
	requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput, "latest version 2 is not selected")

	latest := storedSource(t, handler, "# Notes\n\nThe second version.\n")
	input.Versions[1] = selectedText(2, latest, importTime(3, 0), fixtureAlice)
	requireImported(t, handler, input)
	requireVersionMarkdown(t, handler, input.Artifact.ID, 2, latest)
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
	requireImported(t, handler, input)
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
	noText.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: uuid.NewString(), State: "open"}}
	requireRefusedImport(t, handler, database, noText, http.StatusBadRequest, apicode.ArtifactInput, "selects no text")

	elsewhere := fixtureArtifact(issue.Key, "doc", "c.md", "c-md", selectedText(1, "# Plain\n\nNo ask here.\n", importTime(2, 0), fixtureAlice))
	elsewhere.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: uuid.NewString(), State: "open"}}
	requireRefusedImport(t, handler, database, elsewhere, http.StatusBadRequest, apicode.ArtifactInput, `block "q1"`)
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
	requireImported(t, handler, input)
	requireVersionsAsImported(t, handler, input.Artifact.ID, input.Versions)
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
	requireImported(t, handler, input)
	started := time.Now()
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nUploaded after the import.\n",
		"precondition": uploadBase(t, handler, input.Artifact.ID),
	}, "alice")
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
	upload6 := got[2]
	requireVersionsAsImported(t, handler, input.Artifact.ID, append(slices.Clone(versions), fixtureImportVersion{
		Number: 6, Authors: []model.Actor{fixtureAlice}, Size: upload6.Size, MIME: upload6.MIME, SHA256: upload6.SHA256,
		CreatedAt: upload6.CreatedAt,
	}))
	if got[2].CreatedAt.Before(started.Add(-time.Minute)) {
		t.Errorf("the upload's version is dated %s, want its own write's time, after the imported %s", got[2].CreatedAt, got[1].CreatedAt)
	}
}

// The import writes its latest version at the head its own text write left, so settlement adds
// no version: the import's own settlement opens the open ask under its chosen id and finds the
// answered ask it stored before the text, and a later pass leaves the count as imported.
// Control: docs/fixture_import.go ImportFixture's `cursor = head` (a cursor of 0 lets settlement version the seed again).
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
		{BlockID: "a1", ID: answered, State: "answered", Author: fixtureAlice, Answer: &answer},
		{BlockID: "q1", ID: open, State: "open"},
	}
	receipt := requireImported(t, handler, input)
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
	input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "a1", ID: askID, State: "answered", Author: fixtureAlice, Answer: &answer}}
	receipt := requireImported(t, handler, input)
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
	input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "a1", ID: uuid.NewString(), State: "open"}}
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
	receipt := requireImported(t, handler, input)
	want := []docs.ImportedPointer{{Version: 1, Block: "t1", Attribute: "serves", Ref: ref}}
	if !slices.Equal(receipt.UnresolvedPointers, want) {
		t.Errorf("the receipt's unresolved pointers are %+v, want %+v", receipt.UnresolvedPointers, want)
	}
	requireVersionMarkdown(t, handler, input.Artifact.ID, 1, text)
	if rows := importedArtifactRows(t, database, input.Artifact.ID); rows != 1 {
		t.Errorf("the import left %d rows of its artifact, want one", rows)
	}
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
	input.BlockAsks = []fixtureImportBlockAsk{{BlockID: "q1", ID: askID, State: "open"}}
	receipt := requireImported(t, handler, input)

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
	receipt := requireImported(t, handler, input)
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
// here a document of the same slug, made and removed before, whose creation time the import names -
// is refused 400 ARTIFACT_INPUT naming the address, and nothing is written. The same import at a
// slug no statement names takes that time (the paired case).
// Control: docs/new_document.go creationTime's `if !orders { return time.Time{}, importRefusal(...) }`.
func TestFixtureImportRefusesACreationTimeTheStoreCannotOrder(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	earlier := readDocument(t, handler, emptyDocument(t, handler, issue.Key, "notes.md").ID)
	removedDocument(t, handler, earlier.ID)
	text := storedSource(t, handler, "# Notes\n\nImported over a removed address.\n")
	input := fixtureArtifact(issue.Key, "doc", "notes.md", "notes-md", selectedText(1, text, importTime(2, 0), fixtureAlice))
	input.Artifact.CreatedAt = earlier.CreatedAt
	requireRefusedImport(t, handler, database, input, http.StatusBadRequest, apicode.ArtifactInput,
		"is not after every statement", issue.Key+"/notes-md")

	input.Artifact.Slug, input.Artifact.Name = "other-md", "other.md"
	requireImported(t, handler, input)
	if copied := readDocument(t, handler, input.Artifact.ID); !copied.CreatedAt.Equal(earlier.CreatedAt) {
		t.Errorf("the copy at a fresh address is dated %s, want the named %s", copied.CreatedAt, earlier.CreatedAt)
	}
}

// The hook reads its body strictly at every depth: a member a version does not declare is refused
// 400 INVALID_JSON naming it, and nothing is written. The same body without it imports (the paired
// case).
// Control: api/fixture_import.go decodeFixtureImport's `strict.DisallowUnknownFields()`.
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

	requireImported(t, handler, input)
}
