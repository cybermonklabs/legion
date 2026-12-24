package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	markdownRoundTripPattern = "/api/v1/markdown/round-trip"
	markdownRoundTripRoute   = http.MethodPost + " " + markdownRoundTripPattern
	fileRoundTripPattern     = "/api/v1/markdown/file-round-trip"
	fileRoundTripRoute       = http.MethodPost + " " + fileRoundTripPattern
)

func markdownCorpus(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil {
		t.Fatalf("read the markdown corpus: %v", err)
	}
	if len(paths) < 100 {
		t.Fatalf("the markdown corpus holds %d documents, too few to compare two renderings over", len(paths))
	}
	return paths
}

func TestMarkdownRoundTripAnswersWhatTheStoreWouldHold(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now())})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	const seedText = "The seed.\n"
	issue := createInteractionIssue(t, handler, "ROUND", "Markdown round trip", seedText)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seed := seedUploadedDocument(t, handler, issue.Key, "corpus.md", seedText)
	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	seedBlocks, err := documentService.Blocks(context.Background(), seed)
	if err != nil {
		t.Fatalf("read the seed's blocks: %v", err)
	}
	var seedIDs []string
	for _, block := range seedBlocks {
		seedIDs = append(append(seedIDs, block.ID), block.DescendantIDs...)
	}
	if len(seedIDs) == 0 {
		t.Fatalf("the seed holds no block id, so none could be seen carried into a write: %#v", seedBlocks)
	}
	precondition, err := replacementPrecondition(context.Background(), documentService, seed)
	if err != nil {
		t.Fatalf("read the seed's precondition: %v", err)
	}

	paths := markdownCorpus(t)
	refused, compared := 0, 0
	for index, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			source := string(raw)
			stored, storeErr := replacementRendering(database, documentService, seed, source, alice, precondition)
			answered := roundTripOf(t, handler, "inline", source, true)
			if answered.Code != http.StatusOK {
				upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
					"name": fmt.Sprintf("refused-%d.md", index), "content": source, "actor": sessionActor(),
				}, "alice")
				if upload.Code < http.StatusBadRequest {
					t.Fatalf("round trip: status=%d body=%.300s, and the upload of the same text answers %d", answered.Code, answered.Body.String(), upload.Code)
				}
				refused++
				t.Logf("both the round trip and the upload refuse this text: %s", answered.Body.String())
				return
			}
			roundTripped := decodeBody[markdownRoundTripResponse](t, answered).Markdown
			if storeErr != nil {
				refused++
				t.Logf("the store refuses this text: %v", storeErr)
				return
			}
			compared++
			for _, id := range seedIDs {
				if strings.Contains(stored, id) {
					t.Fatalf("the store holds %q, which carries the seed's block id %s", stored, id)
				}
			}
			if canonical, held := canonicalMintedIDs(roundTripped, source), canonicalMintedIDs(stored, source); canonical != held {
				t.Fatalf("the round trip answers %q, and the store holds %q (each minted block id renamed in the order it first appears)", canonical, held)
			}
		})
	}
	if compared < len(paths)/2 {
		t.Fatalf("the store refused %d of %d corpus documents, so too few proved the route", refused, compared+refused)
	}
	if held := documentMarkdown(t, handler, seed); held != seedText {
		t.Fatalf("the seed holds %q after the corpus was written over it, want its own %q: a write was not rolled back", held, seedText)
	}
	t.Logf("compared %d corpus documents, %d refused by the store", compared, refused)
}

func replacementRendering(database *store.Store, documentService docs.API, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (string, error) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documentService.Join(ctx, tx)
	defer ledger.Discard()
	stored, err := documentService.ReplaceText(joined, artifactID, markdown, actor, precondition)
	return stored.Markdown, err
}

func canonicalMintedIDs(markdown, source string) string {
	names := map[string]string{}
	return mintedBlockIDs.ReplaceAllStringFunc(markdown, func(id string) string {
		if strings.Contains(source, id) {
			return id
		}
		name, ok := names[id]
		if !ok {
			name = fmt.Sprintf("minted-%d", len(names)+1)
			names[id] = name
		}
		return name
	})
}

func TestMarkdownRoundTripNamesWhatTheStoreChanges(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, test := range []struct {
		name     string
		markdown string
		want     string
	}{
		{"a rendered document is unchanged", "# Design\n\nThe first paragraph.\n", "# Design\n\nThe first paragraph.\n"},
		{"a star list is stored with dashes", "* one\n* two\n", "- one\n- two\n"},
		{"an ordered list is renumbered", "1. one\n1. two\n", "1. one\n2. two\n"},
		{"a carriage return joins the lines it ends", "one\r\ntwo\n", "one two\n"},
		{"a last line with no line feed takes one", "one", "one\n"},
		{"text of whitespace alone is stored empty", "   \n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
				"markdown": test.markdown,
			}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%.300s", response.Code, response.Body.String())
			}
			if answered := decodeBody[markdownRoundTripResponse](t, response).Markdown; answered != test.want {
				t.Fatalf("the round trip of %q answers %q, want %q", test.markdown, answered, test.want)
			}
		})
	}
}

func TestMarkdownRoundTripTakesTheLargestTextAnInlineUploadStores(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	words := strings.Repeat("word ", maxDocumentMarkdownBytes/len("word "))
	largest := words[:len(words)-1] + "s\n"
	if len(largest) != maxDocumentMarkdownBytes {
		t.Fatalf("the text is %d bytes, want a document at the cap of %d", len(largest), maxDocumentMarkdownBytes)
	}

	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": largest,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("the round trip of the largest text an inline upload stores: status=%d body=%.300s",
			answered.Code, answered.Body.String())
	}
	if stored := decodeBody[markdownRoundTripResponse](t, answered).Markdown; stored != largest {
		t.Fatalf("the round trip answers %d bytes, want the %d it was given unchanged", len(stored), len(largest))
	}

	issue := createArtifactIssue(t, handler)
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "largest.md", "content": largest,
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("the inline upload of that text: status=%d body=%.300s", uploaded.Code, uploaded.Body.String())
	}

	overDocument := "* " + strings.Repeat("one ", maxDocumentMarkdownBytes/len("one ")) + "two\n"
	if len(overDocument) <= maxDocumentMarkdownBytes {
		t.Fatalf("the text is %d bytes, want more than a document's %d", len(overDocument), maxDocumentMarkdownBytes)
	}
	over := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": overDocument,
	}, "alice")
	if code, message := refusalOf(t, over); over.Code != http.StatusRequestEntityTooLarge || code != "CAP_EXCEEDED" ||
		message != contracts.MarkdownDocumentTooLarge {
		t.Fatalf("the round trip of text past a document's bound: status=%d body=%.300s, want 413 CAP_EXCEEDED %q",
			over.Code, over.Body.String(), contracts.MarkdownDocumentTooLarge)
	}

	past := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": strings.Repeat("a", markdownRoundTripLimit),
	}, "alice")
	code, message := refusalOf(t, past)
	if past.Code != http.StatusRequestEntityTooLarge || code != "CAP_EXCEEDED" {
		t.Fatalf("a body past the route's own limit: status=%d body=%.300s, want 413 CAP_EXCEEDED",
			past.Code, past.Body.String())
	}
	if want := fmt.Sprintf("request body exceeds %d bytes", markdownRoundTripLimit); message != want {
		t.Fatalf("the refusal reads %q, want %q: a refusal states the bound its own code applies", message, want)
	}
}

const askAfterOptions = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich database?\n\n" +
	"- Postgres\n- SQLite\n\nPick one by Friday.\n:::\n"

const misreadRendering = "2. [^N]:\n       12. *\n       --\n"

var (
	repeatedCheckID = ciCheckBlock("c1", renderedCheck) + "\n" + ciCheckBlock("c1", renderedCheck)
	mintedCheckID   = ciCheckBlock("c1", renderedCheck) + "\n" + ciCheckBlock("minted", renderedCheck)
)

const renderedCheck = `when="before_merge" ` + ciCheckOrdinary

var mintedBlockIDs = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`)

type roundTripRefusal struct {
	name, text         string
	sent               []string
	status             int
	code, words, scope string
	replaced           roundTripReplaced
}

const (
	uploadScope      = "upload"
	newDocumentScope = "new-document"
)

type roundTripReplaced struct {
	status      int
	code, words string
	rendering   string
}

const textRefusalsFile = "testdata/text-refusals.json"

type textRefusalRow struct {
	Name     string            `json:"name"`
	Text     []textRefusalPart `json:"text"`
	Sent     []string          `json:"sent"`
	Command  []string          `json:"command"`
	Status   int               `json:"status"`
	Code     string            `json:"code"`
	Words    string            `json:"words"`
	Scope    string            `json:"scope"`
	Replaced struct {
		Status    int    `json:"status"`
		Code      string `json:"code"`
		Words     string `json:"words"`
		Rendering string `json:"rendering"`
	} `json:"replaced"`
}

type textRefusalPart struct {
	Text   *string `json:"text"`
	Base64 *string `json:"base64"`
	Repeat string  `json:"repeat"`
	Times  int     `json:"times"`
	Bytes  int     `json:"bytes"`
}

func textRefusalText(parts []textRefusalPart) (string, error) {
	var text strings.Builder
	for index, part := range parts {
		literal, encoded, repeated := part.Text != nil, part.Base64 != nil, part.Repeat != ""
		switch {
		case literal && !encoded && !repeated && part.Times == 0 && part.Bytes == 0:
			text.WriteString(*part.Text)
		case encoded && !literal && !repeated && part.Times == 0 && part.Bytes == 0:
			decoded, err := base64.StdEncoding.DecodeString(*part.Base64)
			if err != nil {
				return "", fmt.Errorf("part %d: %w", index, err)
			}
			text.Write(decoded)
		case repeated && !literal && !encoded && part.Times > 0 && part.Bytes == 0:
			text.WriteString(strings.Repeat(part.Repeat, part.Times))
		case repeated && !literal && !encoded && part.Bytes > 0 && part.Times == 0:
			text.WriteString(strings.Repeat(part.Repeat, part.Bytes/len(part.Repeat)+1)[:part.Bytes])
		default:
			return "", fmt.Errorf(`part %d is none of {"text": s}, {"base64": s}, {"repeat": s, "times": n} and {"repeat": s, "bytes": n}, s not empty and n above 0`, index)
		}
	}
	return text.String(), nil
}

func roundTripRefusals(t *testing.T) []roundTripRefusal {
	t.Helper()
	raw, err := os.ReadFile(textRefusalsFile)
	if err != nil {
		t.Fatalf("read the text refusals: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var rows []textRefusalRow
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("decode %s: %v", textRefusalsFile, err)
	}
	refusals := make([]roundTripRefusal, 0, len(rows))
	named := make(map[string]roundTripRefusal, len(rows))
	for _, row := range rows {
		text, err := textRefusalText(row.Text)
		if err != nil {
			t.Fatalf("%s: the text of %q: %v", textRefusalsFile, row.Name, err)
		}
		if _, ok := named[row.Name]; ok {
			t.Fatalf("%s names two rows %q", textRefusalsFile, row.Name)
		}
		for _, way := range row.Sent {
			if way != "inline" && way != "file" {
				t.Fatalf(`%s gives %q the way %q in sent, want "inline" or "file"`, textRefusalsFile, row.Name, way)
			}
		}
		for _, way := range row.Command {
			if way != "inline" {
				t.Fatalf(`%s gives %q the way %q in command, want "inline"`, textRefusalsFile, row.Name, way)
			}
		}
		if row.Scope != uploadScope && row.Scope != newDocumentScope {
			t.Fatalf(`%s gives %q the scope %q, want %q or %q`, textRefusalsFile, row.Name, row.Scope, uploadScope, newDocumentScope)
		}
		refusal := roundTripRefusal{
			name: row.Name, text: text, sent: row.Sent, status: row.Status, code: row.Code, words: row.Words, scope: row.Scope,
			replaced: roundTripReplaced{
				status: row.Replaced.Status, code: row.Replaced.Code, words: row.Replaced.Words, rendering: row.Replaced.Rendering,
			},
		}
		refusals = append(refusals, refusal)
		named[row.Name] = refusal
	}
	rowNamed := func(name string) roundTripRefusal {
		t.Helper()
		refusal, ok := named[name]
		if !ok {
			t.Fatalf("%s holds no row named %q", textRefusalsFile, name)
		}
		return refusal
	}

	pastBytesRows := []string{"text past the bytes one document holds", "a file past the bytes one document holds holding a byte that is not UTF-8"}
	for _, name := range pastBytesRows {
		if pastBytes := rowNamed(name).text; len(pastBytes) <= maxDocumentMarkdownBytes {
			t.Fatalf("%q is %d bytes, want more than a document's %d", name, len(pastBytes), maxDocumentMarkdownBytes)
		}
	}
	unended := rowNamed("text at the bytes whose rendering adds a final line feed").text
	if len(unended) != maxDocumentMarkdownBytes || strings.HasSuffix(unended, "\n") {
		t.Fatalf("the text is %d bytes, want a document's %d with no final line feed", len(unended), maxDocumentMarkdownBytes)
	}
	if escaped := rowNamed("text whose rendering escapes 1,100 backticks past the bytes").text; len(escaped) != maxDocumentMarkdownBytes-1_000 {
		t.Fatalf("the text is %d bytes, want a thousand short of a document's %d", len(escaped), maxDocumentMarkdownBytes)
	}
	if blank := rowNamed("text strings.TrimSpace empties, past the elements one write may make").text; strings.TrimSpace(blank) != "" {
		t.Fatal("the no-break space paragraphs are not blank to strings.TrimSpace")
	}

	constants := map[string]string{}
	for _, name := range pastBytesRows {
		constants[name] = contracts.MarkdownDocumentTooLarge
	}
	for _, rule := range ciCheckBreaks {
		constants["a check proved by CI with "+rule.name] = ciCheckRefusal("c2", rule.rule)
	}
	for name, words := range constants {
		if got := rowNamed(name).words; got != words {
			t.Fatalf("%s gives %q the words %q, want %q", textRefusalsFile, name, got, words)
		}
	}
	texts := map[string]string{
		"an ask block that breaks its content rule":                                            askAfterOptions,
		"markdown whose rendering no reader reads back":                                        misreadRendering,
		"an ask that breaks its content rule in markdown whose rendering no reader reads back": askAfterOptions + "\n" + misreadRendering,
		"a block id named on two blocks":                                                       repeatedCheckID,
		"a block id named on two blocks beside a list the store respells":                      "* a\n\n" + repeatedCheckID,
		"a block id named on two blocks in markdown whose rendering no reader reads back":      repeatedCheckID + "\n" + misreadRendering,
	}
	for _, rule := range ciCheckBreaks {
		texts["a check proved by CI with "+rule.name] = "Intro.\n\n" + ciCheckBlock("c2", rule.markdown)
	}
	for name, text := range texts {
		if got := rowNamed(name).text; got != text {
			t.Fatalf("%s gives %q the text %q, want %q", textRefusalsFile, name, got, text)
		}
	}
	renderings := map[string]string{
		"a block id named on two blocks":                                  mintedCheckID,
		"a block id named on two blocks beside a list the store respells": "- a\n\n" + mintedCheckID,
	}
	for name, rendering := range renderings {
		if got := rowNamed(name).replaced.rendering; got != rendering {
			t.Fatalf("%s gives %q the replaced rendering %q, want %q", textRefusalsFile, name, got, rendering)
		}
	}
	return refusals
}

func roundTripOf(t *testing.T, handler http.Handler, kind, text string, newDocument bool) *httptest.ResponseRecorder {
	t.Helper()
	pattern, body := markdownRoundTripPattern, map[string]any{"markdown": text}
	if kind == "file" {
		pattern, body = fileRoundTripPattern, map[string]any{"file": []byte(text)}
	}
	if newDocument {
		body["new_document"] = true
	}
	return dispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
}

func TestMarkdownRoundTripRefusesWhatAnUploadRefusesForItsText(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	uploads := "/api/v1/issues/" + issue.Key + "/artifacts"
	for index, test := range roundTripRefusals(t) {
		t.Run(test.name, func(t *testing.T) {
			stored := sync.OnceValue(func() string { return storedMarkdown(test.text) })
			for _, kind := range test.sent {
				t.Run(kind, func(t *testing.T) {
					roundTrip := roundTripOf(t, handler, kind, test.text, true)
					var uploaded *httptest.ResponseRecorder
					if kind == "file" {
						uploaded = multipartRequest(t, handler, uploads, map[string]string{"name": fmt.Sprintf("file-%d.md", index)},
							"file.md", "text/markdown", []byte(test.text), "alice")
					} else {
						uploaded = dispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{
							"name": fmt.Sprintf("inline-%d.md", index), "content": test.text,
						}, "alice")
					}
					code, message := refusalOf(t, roundTrip)
					if roundTrip.Code != test.status || code != test.code || !strings.Contains(message, test.words) {
						t.Fatalf("the round trip of the %s: status=%d body=%.300s, want %d %s naming %q",
							kind, roundTrip.Code, roundTrip.Body.String(), test.status, test.code, test.words)
					}
					if mark := roundTrip.Header().Get(contracts.TextRefusalHeader); mark != textRefusalMark {
						t.Fatalf("the round trip's refusal of the %s carries %s %q, want %q", kind, contracts.TextRefusalHeader, mark, textRefusalMark)
					}
					uploadCode, uploadMessage := refusalOf(t, uploaded)
					if uploaded.Code != roundTrip.Code || uploadCode != code || uploadMessage != message {
						t.Fatalf("the %s upload answers %d %s %.200q, want the round trip's %d %s %.200q",
							kind, uploaded.Code, uploadCode, uploadMessage, roundTrip.Code, code, message)
					}
					requireReplacementAnswer(t, kind, test, stored, roundTrip, roundTripOf(t, handler, kind, test.text, false))
				})
			}
		})
	}

	t.Run("a body naming no text", func(t *testing.T) {
		for _, pattern := range []string{markdownRoundTripPattern, fileRoundTripPattern} {
			for _, body := range []map[string]any{{}, {"new_document": true}} {
				empty := dispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
				if stored := decodeBody[markdownRoundTripResponse](t, empty).Markdown; empty.Code != http.StatusOK || stored != "" ||
					empty.Header().Get(contracts.TextRefusalHeader) != "" {
					t.Fatalf("%s with %v: status=%d headers=%v body=%.300s, want 200, the empty markdown and no %s",
						pattern, body, empty.Code, empty.Header(), empty.Body.String(), contracts.TextRefusalHeader)
				}
			}
		}
	})

	t.Run("text of whitespace alone", func(t *testing.T) {
		for _, space := range []string{"   \n", "\u00a0\n"} {
			for _, newDocument := range []bool{false, true} {
				answered := roundTripOf(t, handler, "inline", space, newDocument)
				if stored := decodeBody[markdownRoundTripResponse](t, answered).Markdown; answered.Code != http.StatusOK || stored != "" {
					t.Fatalf("the round trip of %q, new_document %v: status=%d body=%.300s, want 200 and the empty markdown",
						space, newDocument, answered.Code, answered.Body.String())
				}
			}
		}
	})

	within := strings.Repeat("* a\n", 9_000)
	want := strings.Repeat("- a\n", 9_000)
	t.Run("text within both limits", func(t *testing.T) {
		t.Run("round trips", func(t *testing.T) {
			for _, newDocument := range []bool{false, true} {
				answered := roundTripOf(t, handler, "inline", within, newDocument)
				if answered.Code != http.StatusOK {
					t.Fatalf("the round trip of text within both limits, new_document %v: status=%d body=%.300s",
						newDocument, answered.Code, answered.Body.String())
				}
				if stored := decodeBody[markdownRoundTripResponse](t, answered).Markdown; stored != want {
					t.Fatalf("the round trip, new_document %v, answers %.40q, want the store's spelling %.40q", newDocument, stored, want)
				}
			}
		})
		t.Run("upload", func(t *testing.T) {
			uploaded := dispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{
				"name": "within.md", "content": within,
			}, "alice")
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("the upload of text within both limits: status=%d body=%.300s", uploaded.Code, uploaded.Body.String())
			}
			artifact := decodeBody[artifactUploadResponse](t, uploaded).Artifact
			if markdown := documentMarkdown(t, handler, artifact.ID); markdown != want {
				t.Fatalf("the upload stored %.40q, want the round trip's answer %.40q", markdown, want)
			}
		})
	})
}

func requireReplacementAnswer(t *testing.T, kind string, test roundTripRefusal, stored func() string, asked, unasked *httptest.ResponseRecorder) {
	t.Helper()
	mark := unasked.Header().Get(contracts.TextRefusalHeader)
	code, message := refusalOf(t, unasked)
	switch {
	case test.scope == uploadScope:
		askedCode, askedMessage := refusalOf(t, asked)
		if unasked.Code != asked.Code || code != askedCode || message != askedMessage || mark != textRefusalMark {
			t.Fatalf("the round trip of the %s without new_document: status=%d %s=%q body=%.300s, want the refusal with it, %d %s %.200q, marked %q",
				kind, unasked.Code, contracts.TextRefusalHeader, mark, unasked.Body.String(), asked.Code, askedCode, askedMessage, textRefusalMark)
		}
	case test.replaced.status != 0:
		if unasked.Code != test.replaced.status || code != test.replaced.code || !strings.Contains(message, test.replaced.words) ||
			mark != textRefusalMark {
			t.Fatalf("the round trip of the %s without new_document: status=%d %s=%q body=%.300s, want %d %s naming %q, marked %q",
				kind, unasked.Code, contracts.TextRefusalHeader, mark, unasked.Body.String(),
				test.replaced.status, test.replaced.code, test.replaced.words, textRefusalMark)
		}
	default:
		if unasked.Code != http.StatusOK || mark != "" {
			t.Fatalf("the round trip of the %s without new_document: status=%d %s=%q body=%.300s, want 200 and no mark",
				kind, unasked.Code, contracts.TextRefusalHeader, mark, unasked.Body.String())
		}
		answered, want := decodeBody[markdownRoundTripResponse](t, unasked).Markdown, test.replaced.rendering
		if want != "" {
			answered = mintedBlockIDs.ReplaceAllString(answered, "minted")
		} else {
			want = stored()
		}
		if answered != want {
			t.Fatalf("the round trip of the %s without new_document answers %d bytes %.200q, want %d bytes %.200q",
				kind, len(answered), answered, len(want), want)
		}
	}
}

func TestMarkdownRoundTripWithoutNewDocumentAnswersAReplacementTheUploadStores(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "A replacement over a browser's ask", "The spec.\n")
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "Intro.\n")
	writeBrowserDocument(t, documentService, artifactID, "Intro.\n\n"+askAfterOptions)
	clientText := func() string {
		t.Helper()
		read := textRead(t, handler, "/api/v1/artifacts/"+artifactID+"/text", true)
		if read.Code != http.StatusOK {
			t.Fatalf("read document text: status=%d body=%s", read.Code, read.Body.String())
		}
		return decodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, read).Markdown
	}
	held := clientText()
	if !strings.Contains(held, "- SQLite\n\nPick one by Friday.\n") {
		t.Fatalf("the document holds %q, want the browser's ask with a paragraph after its options", held)
	}
	replacement := strings.Replace(held, "Intro.", "Intro, revised.", 1)

	asked := roundTripOf(t, handler, "inline", replacement, true)
	code, message := refusalOf(t, asked)
	if asked.Code != http.StatusBadRequest || code != "INVALID_ASK_BLOCK" || !strings.Contains(message, "holds a paragraph after its options") ||
		asked.Header().Get(contracts.TextRefusalHeader) != textRefusalMark {
		t.Fatalf("the round trip of the replacement with new_document: status=%d %s=%q body=%.300s, want 400 INVALID_ASK_BLOCK marked %q",
			asked.Code, contracts.TextRefusalHeader, asked.Header().Get(contracts.TextRefusalHeader), asked.Body.String(), textRefusalMark)
	}
	asNew := postUpload(t, handler, issue.Key, map[string]any{"name": "other.md", "content": replacement})
	if newCode, newMessage := refusalOf(t, asNew); asNew.Code != asked.Code || newCode != code || newMessage != message {
		t.Fatalf("the upload of the replacement as a new document answers %d %s %q, want the round trip's %d %s %q",
			asNew.Code, newCode, newMessage, asked.Code, code, message)
	}

	unasked := roundTripOf(t, handler, "inline", replacement, false)
	if unasked.Code != http.StatusOK || unasked.Header().Get(contracts.TextRefusalHeader) != "" {
		t.Fatalf("the round trip of the replacement without new_document: status=%d headers=%v body=%.300s, want 200 and no mark",
			unasked.Code, unasked.Header(), unasked.Body.String())
	}
	if answered := decodeBody[markdownRoundTripResponse](t, unasked).Markdown; answered != replacement {
		t.Fatalf("the round trip without new_document answers %q, want its rendering, the text it was given, %q", answered, replacement)
	}

	uploaded := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": replacement, "precondition": uploadBase(t, handler, artifactID),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("the replacement naming the document's token: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	if stored := clientText(); stored != replacement {
		t.Fatalf("the store holds %q after the replacement, want %q", stored, replacement)
	}
}

func TestMarkdownRoundTripWithoutNewDocumentAnswersAReplacementOverARepeatedBlockID(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "A replacement over a repeated block id", "The spec.\n")
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "Intro.\n")
	repeated, err := pmdoc.Parse(ciCheckBlock("c1", renderedCheck) + "\n" + ciCheckBlock("c2", renderedCheck))
	if err != nil {
		t.Fatalf("parse the browser's document: %v", err)
	}
	repeated.Children[1].Attrs.BlockID = pmdoc.Some("c1")
	peer := connectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = repeated.Children
		return nil
	})
	waitForLiveText(t, documentService, artifactID, repeatedCheckID)
	replace := func(text string) *httptest.ResponseRecorder {
		return postUpload(t, handler, issue.Key, map[string]any{
			"name": "notes.md", "content": text, "precondition": uploadBase(t, handler, artifactID),
		})
	}

	misread := repeatedCheckID + "\n" + misreadRendering
	unasked := roundTripOf(t, handler, "inline", misread, false)
	code, message := refusalOf(t, unasked)
	if unasked.Code != http.StatusBadRequest || code != "INVALID_MARKDOWN" || !strings.Contains(message, "cannot be read back") ||
		unasked.Header().Get(contracts.TextRefusalHeader) != textRefusalMark {
		t.Fatalf("the round trip of the repeat beside a rendering no reader reads back, without new_document: status=%d %s=%q body=%.300s, want 400 INVALID_MARKDOWN naming the read-back, marked %q",
			unasked.Code, contracts.TextRefusalHeader, unasked.Header().Get(contracts.TextRefusalHeader), unasked.Body.String(), textRefusalMark)
	}
	refused := replace(misread)
	if replacedCode, replacedMessage := refusalOf(t, refused); refused.Code != unasked.Code || replacedCode != code ||
		replacedMessage != message {
		t.Fatalf("the replacement over the repeat answers %d %s %q, want the round trip's %d %s %q",
			refused.Code, replacedCode, replacedMessage, unasked.Code, code, message)
	}

	unasked = roundTripOf(t, handler, "inline", repeatedCheckID, false)
	if unasked.Code != http.StatusOK || unasked.Header().Get(contracts.TextRefusalHeader) != "" {
		t.Fatalf("the round trip of the repeat without new_document: status=%d headers=%v body=%.300s, want 200 and no mark",
			unasked.Code, unasked.Header(), unasked.Body.String())
	}
	answered := decodeBody[markdownRoundTripResponse](t, unasked).Markdown
	if answered == repeatedCheckID || mintedBlockIDs.ReplaceAllString(answered, "minted") != mintedCheckID {
		t.Fatalf("the round trip of the repeat without new_document answers %q, want its rendering, the second block's id minted: %q", answered, mintedCheckID)
	}
	if stored := replace(repeatedCheckID); stored.Code != http.StatusCreated {
		t.Fatalf("the replacement over the repeat: status=%d body=%s", stored.Code, stored.Body.String())
	}
	if held := documentMarkdown(t, handler, artifactID); mintedBlockIDs.ReplaceAllString(held, "minted") != mintedCheckID {
		t.Fatalf("the store holds %q after the replacement, want the round trip's rendering, the second block's id minted: %q", held, mintedCheckID)
	}
}

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestMarkdownRoundTripWithoutNewDocumentAnswersTheRenderingOfAnElementThisBuildCannotCreate(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("staged", false)
	if err != nil {
		t.Fatalf("stage a typed block this build reads and may not create: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, database, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	const kept = "before\n\n:::staged{#staged-1}\nBody.\n:::\n"
	artifactID := seedUploadedDocument(t, handler, issue.Key, "staged.md", "before\n")
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, kept); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
	broken.failNextLoad(artifactID)
	if rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/rebuild", map[string]any{}, "alice"); rebuilt.Code != http.StatusOK {
		t.Fatalf("rebuild from the version holding the staged block: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	if held := documentMarkdown(t, handler, artifactID); held != kept {
		t.Fatalf("the rebuilt document holds %q, want %q", held, kept)
	}

	for index, test := range []struct{ name, text, rendering string }{
		{"a text the store keeps as written", kept, kept},
		{"a text the store respells", strings.Replace(kept, "Body.", "* a", 1), strings.Replace(kept, "Body.", "- a", 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			asked := roundTripOf(t, handler, "inline", test.text, true)
			code, message := refusalOf(t, asked)
			if asked.Code != http.StatusBadRequest || code != "INVALID_MARKDOWN" || !strings.Contains(message, "cannot write it yet") ||
				asked.Header().Get(contracts.TextRefusalHeader) != textRefusalMark {
				t.Fatalf("the round trip with new_document: status=%d %s=%q body=%.300s, want 400 INVALID_MARKDOWN naming the staged block, marked %q",
					asked.Code, contracts.TextRefusalHeader, asked.Header().Get(contracts.TextRefusalHeader), asked.Body.String(), textRefusalMark)
			}
			asNew := postUpload(t, handler, issue.Key, map[string]any{"name": fmt.Sprintf("new-%d.md", index), "content": test.text})
			if newCode, newMessage := refusalOf(t, asNew); asNew.Code != asked.Code || newCode != code || newMessage != message {
				t.Fatalf("the upload as a new document answers %d %s %q, want the round trip's %d %s %q",
					asNew.Code, newCode, newMessage, asked.Code, code, message)
			}

			unasked := roundTripOf(t, handler, "inline", test.text, false)
			if unasked.Code != http.StatusOK || unasked.Header().Get(contracts.TextRefusalHeader) != "" {
				t.Fatalf("the round trip without new_document: status=%d headers=%v body=%.300s, want 200 and no mark",
					unasked.Code, unasked.Header(), unasked.Body.String())
			}
			if answered := decodeBody[markdownRoundTripResponse](t, unasked).Markdown; answered != test.rendering {
				t.Fatalf("the round trip without new_document answers %q, want its rendering %q", answered, test.rendering)
			}
			replaced := postUpload(t, handler, issue.Key, map[string]any{
				"name": "staged.md", "content": test.text, "precondition": uploadBase(t, handler, artifactID),
			})
			if replaced.Code != http.StatusCreated {
				t.Fatalf("the replacement over the staged block: status=%d body=%s", replaced.Code, replaced.Body.String())
			}
			if held := documentMarkdown(t, handler, artifactID); held != test.rendering {
				t.Fatalf("the store holds %q after the replacement, want the round trip's answer %q", held, test.rendering)
			}
		})
	}
}
