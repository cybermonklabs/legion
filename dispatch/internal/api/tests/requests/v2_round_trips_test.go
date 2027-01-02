//go:build testhooks

package requests_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/graph"
	"github.com/cybermonklabs/legion/internal/contracts"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

var mintedBlockID = regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// TestMarkdownRoundTripRefusesWhatAnUploadRefusesForItsText (tests/documents) sends every text of the
// table to /api/v1. The /api/v2 routes run the same check, so each is sent the table's first text of
// each code, and a text that only a new document refuses goes both ways: its two answers differ, so a
// route that does not pass new_document on fails.
// If this test fails because it is brittle, delete it.
func TestTheV2RoundTripsRefuseEachTextAsTheirV1RoutesDo(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	v2Code := v2CodesOfV1()
	roundTripV2 := func(t *testing.T, kind, text string, newDocument bool) *httptest.ResponseRecorder {
		t.Helper()
		pattern, body := "/api/v2/markdown-round-trips", map[string]any{"markdown": text}
		if kind == "file" {
			pattern, body = "/api/v2/markdown-file-round-trips", map[string]any{"file": []byte(text)}
		}
		if newDocument {
			body["new_document"] = true
		}
		return apitest.DispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
	}
	sent, bothWays := map[string]bool{}, map[string]bool{}
	for _, test := range testserver.RoundTripRefusals(t) {
		for _, kind := range test.Sent {
			if sent[kind+" "+test.Code] {
				continue
			}
			sent[kind+" "+test.Code] = true
			ways := []bool{true}
			if test.Scope == apitest.NewDocumentScope {
				ways, bothWays[kind] = []bool{true, false}, true
			}
			for _, newDocument := range ways {
				t.Run(fmt.Sprintf("%s, %s, new_document %v", test.Name, kind, newDocument), func(t *testing.T) {
					t.Parallel()
					v1 := apitest.RoundTripOf(t, handler, kind, test.Text, newDocument)
					v2 := roundTripV2(t, kind, test.Text, newDocument)
					if v1.Code == http.StatusOK {
						minted := func(answered *httptest.ResponseRecorder) string {
							return mintedBlockID.ReplaceAllString(apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, answered).Markdown, "#minted")
						}
						if v2.Code != http.StatusOK || minted(v2) != minted(v1) {
							t.Fatalf("the v2 round trip of the %s, new_document %v: status=%d body=%.300s, want /api/v1's 200 %.300s",
								kind, newDocument, v2.Code, v2.Body.String(), v1.Body.String())
						}
						return
					}
					v1Code, _ := testserver.RefusalOf(t, v1)
					code, _ := testserver.RefusalOf(t, v2)
					want, known := v2Code[fmt.Sprintf("%d %s", v1.Code, v1Code)]
					if !known || v2.Code != v1.Code || code != want {
						t.Fatalf("the v2 round trip of the %s, new_document %v: %d %s, want /api/v1's %d %s as /api/v2 names it",
							kind, newDocument, v2.Code, code, v1.Code, v1Code)
					}
					if mark, v1Mark := v2.Header().Get(contracts.TextRefusalHeader), v1.Header().Get(contracts.TextRefusalHeader); mark != v1Mark {
						t.Fatalf("the v2 round trip's refusal of the %s, new_document %v, carries %s %q, want /api/v1's %q",
							kind, newDocument, contracts.TextRefusalHeader, mark, v1Mark)
					}
				})
			}
		}
	}
	for _, kind := range []string{"inline", "file"} {
		if !bothWays[kind] {
			t.Errorf("no text was sent as %s with and without new_document", kind)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestEachRoundTripIgnoresAU0000InAMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const text = "# Plan\n\nShip the **parser**.\n"
	var first string
	for _, route := range []struct {
		pattern, member string
		text            any
	}{
		{apitest.MarkdownRoundTripPattern, "markdown", text},
		{"/api/v2/markdown-round-trips", "markdown", text},
		{apitest.FileRoundTripPattern, "file", []byte(text)},
		{"/api/v2/markdown-file-round-trips", "file", []byte(text)},
	} {
		answered := apitest.DispatchRequest(t, handler, http.MethodPost, route.pattern,
			map[string]any{route.member: route.text, "note": "a\x00b"}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("POST %s with a U+0000 in an undeclared member answered %d %s, want 200",
				route.pattern, answered.Code, answered.Body.String())
		}
		markdown := apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, answered).Markdown
		if first == "" {
			if markdown == "" {
				t.Fatalf("POST %s answered the empty markdown for %q", route.pattern, text)
			}
			first = markdown
		}
		if markdown != first {
			t.Errorf("POST %s answered the markdown %q, want %q, the answer of POST %s", route.pattern, markdown, first, apitest.MarkdownRoundTripPattern)
		}
	}
}

// The table holds /api/v2/markdown-round-trips to the address that answered each body before it took a
// file: a text to /api/v1, and a file to /markdown-file-round-trips, byte for byte. Its bound of a body
// is the one of a text, so a file past that bound stands beside a text past it.
func TestAMarkdownRoundTripAnswersATextAndAFileAsTheirOwnRoutesDo(t *testing.T) {
	t.Parallel()
	const textRoute, fileRoute = apitest.MarkdownRoundTripPattern, "/api/v2/markdown-file-round-trips"
	type sent struct {
		name   string
		old    string
		body   any
		status int
		code   string
	}
	const ok, refused, tooLarge = http.StatusOK, http.StatusBadRequest, http.StatusRequestEntityTooLarge
	member := func(name, value string) json.RawMessage { return json.RawMessage(`{"` + name + `":"` + value + `"}`) }
	largest := []byte(strings.Repeat("a", core.MaxDocumentMarkdownBytesForTest-1) + "\n")
	rows := []sent{
		{"a text", textRoute, map[string]any{"markdown": "1. one\n1. two\n"}, ok, ""},
		{"the empty markdown", textRoute, map[string]any{"markdown": ""}, ok, ""},
		{"the empty markdown of a new document", textRoute, map[string]any{"markdown": "", "new_document": true}, ok, ""},
		{"a text beside a null file", textRoute, map[string]any{"markdown": "1. one\n1. two\n", "file": nil}, ok, ""},
		{"a text past the bound of a body", textRoute, member("markdown", strings.Repeat("a", graph.MarkdownRoundTripLimit)), tooLarge, "REQUEST_TOO_LARGE"},

		{"a file", fileRoute, map[string]any{"file": []byte("1. one\n1. two\n")}, ok, ""},
		{"a file of a new document", fileRoute, map[string]any{"file": []byte("1. one\n1. two\n"), "new_document": true}, ok, ""},
		{"an empty file", fileRoute, map[string]any{"file": []byte{}}, ok, ""},
		{"an empty file of a new document", fileRoute, map[string]any{"file": []byte{}, "new_document": true}, ok, ""},
		{"a file beside a null markdown", fileRoute, map[string]any{"markdown": nil, "file": []byte("1. one\n1. two\n")}, ok, ""},
		{"the largest file", fileRoute, map[string]any{"file": largest}, ok, ""},
		{"a file one byte larger", fileRoute, map[string]any{"file": append([]byte("a"), largest...)}, tooLarge, "REQUEST_TOO_LARGE"},
		{"a file that is no base64", fileRoute, member("file", "aGVsbG8!"), refused, "INVALID_JSON"},
		{"a file of the wrong kind", fileRoute, map[string]any{"file": 1234}, refused, "INVALID_JSON"},
		{"a file past the bound of a body", textRoute, member("file", strings.Repeat("a", graph.MarkdownRoundTripLimit)), tooLarge, "REQUEST_TOO_LARGE"},
	}
	seen := map[string]bool{}
	for _, refusal := range testserver.RoundTripRefusals(t) {
		for _, kind := range refusal.Sent {
			at := kind + refusal.Code + refusal.Scope
			if seen[at] {
				continue
			}
			seen[at] = true
			old, body := textRoute, map[string]any{"markdown": refusal.Text}
			if kind == "file" {
				old, body = fileRoute, map[string]any{"file": []byte(refusal.Text)}
			}
			ofNew := maps.Clone(body)
			ofNew["new_document"] = true
			rows = append(rows, sent{refusal.Name + ", " + kind, old, body, 0, ""}, sent{refusal.Name + ", " + kind + ", of a new document", old, ofNew, refusal.Status, ""})
		}
	}
	for _, needed := range []string{"inlineNUL_CHARACTER", "fileNUL_CHARACTER", "fileINVALID_UTF8"} {
		if !seen[needed+apitest.UploadScope] {
			t.Errorf("the table of refusals gives no row %s", needed)
		}
	}

	rig := testserver.NewDelegationAPIRig(t)
	v2Code := v2CodesOfV1()
	for caller, send := range map[string]func(*testing.T, string, any) *httptest.ResponseRecorder{
		"a person": func(t *testing.T, pattern string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, pattern, body, "alice")
		},
		"a token that only computes": func(t *testing.T, pattern string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, http.MethodPost, pattern, body, "")
		},
	} {
		for _, row := range rows {
			t.Run(caller+", "+row.name, func(t *testing.T) {
				old, answered := send(t, row.old, row.body), send(t, "/api/v2/markdown-round-trips", row.body)
				want, got := roundTripAnswerOf(t, old), roundTripAnswerOf(t, answered)
				if row.old == textRoute && want.Code != "" {
					want.Code = v2Code[fmt.Sprintf("%d %s", want.Status, want.Code)]
				}
				if got != want {
					t.Errorf("/markdown-round-trips answers %.400s, want %.400s, the answer of %s", fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want), row.old)
				}
				if row.old == fileRoute && (withMintedBlocks(answered) != withMintedBlocks(old) || !reflect.DeepEqual(answered.Header(), old.Header())) {
					t.Errorf("/markdown-round-trips answers %v %.400s, want %v %.400s, as %s does",
						answered.Header(), answered.Body.String(), old.Header(), old.Body.String(), row.old)
				}
				if row.status != 0 && got.Status != row.status || row.code != "" && got.Code != row.code {
					t.Errorf("/markdown-round-trips answers %.400s, want %d %s", fmt.Sprintf("%+v", got), row.status, row.code)
				}
			})
		}
	}
}

type roundTripAnswer struct {
	Status                      int
	Code, Words, Mark, Markdown string
}

func roundTripAnswerOf(t *testing.T, answered *httptest.ResponseRecorder) roundTripAnswer {
	t.Helper()
	answer := roundTripAnswer{Status: answered.Code, Mark: answered.Header().Get(contracts.TextRefusalHeader)}
	if answered.Code != http.StatusOK {
		answer.Code, answer.Words = testserver.RefusalOf(t, answered)
		return answer
	}
	answer.Markdown = mintedBlockID.ReplaceAllString(apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, answered).Markdown, "#minted")
	return answer
}

func withMintedBlocks(answered *httptest.ResponseRecorder) string {
	return mintedBlockID.ReplaceAllString(answered.Body.String(), "#minted")
}

func v2CodesOfV1() map[string]string {
	codes := map[string]string{}
	for _, code := range apicode.All() {
		if code.InV1() && code.InV2() {
			codes[fmt.Sprintf("%d %s", code.V1Status(), code.V1Name())] = code.Name()
		}
	}
	return codes
}

func TestAMarkdownRoundTripTakesExactlyOneOfMarkdownAndAFile(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	ask := func(pattern string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
	}
	for _, body := range []map[string]any{
		{"markdown": "# Notes\n", "file": []byte("# Notes\n")},
		{"markdown": "", "file": []byte{}},
		{},
		{"new_document": true},
		{"text": "# Notes\n"},
		{"markdown": nil},
		{"file": nil},
		{"markdown": nil, "file": nil},
	} {
		refused := ask("/api/v2/markdown-round-trips", body)
		t.Run(fmt.Sprintf("the body %v", body), func(t *testing.T) {
			apitest.RequireRefused(t, refused, http.StatusBadRequest, "INVALID_INPUT", "markdown", "file")
		})
		if mark := refused.Header().Get(contracts.TextRefusalHeader); mark != "" {
			t.Errorf("the refusal of %v carries %s %q, which marks a refusal of the text", body, contracts.TextRefusalHeader, mark)
		}
	}
	for _, old := range []string{apitest.MarkdownRoundTripPattern, apitest.FileRoundTripPattern, "/api/v2/markdown-file-round-trips"} {
		if answer := roundTripAnswerOf(t, ask(old, map[string]any{})); answer != (roundTripAnswer{Status: http.StatusOK}) {
			t.Errorf("%s answers %+v for a body that names no text, want 200 with the empty markdown, as before", old, answer)
		}
	}
}

func TestAFileOfOneDocumentRoundTripsAndOneByteMoreIsRefusedForItsText(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	askAt := func(pattern string, body any) roundTripAnswer {
		return roundTripAnswerOf(t, apitest.DispatchRequest(t, handler, http.MethodPost, pattern, body, "alice"))
	}
	ask := func(body any) roundTripAnswer { return askAt("/api/v2/markdown-round-trips", body) }
	file := func(bytes int) map[string]any {
		return map[string]any{"file": []byte(strings.Repeat("a", bytes-1) + "\n")}
	}
	const largest = core.MaxDocumentMarkdownBytesForTest
	if answer := ask(file(largest)); answer.Status != http.StatusOK || len(answer.Markdown) != largest {
		t.Errorf("the largest file answers %.300s with %d bytes of markdown, want 200 with its %d bytes", fmt.Sprintf("%+v", answer), len(answer.Markdown), largest)
	}
	refused := roundTripAnswer{Status: http.StatusRequestEntityTooLarge, Code: "REQUEST_TOO_LARGE", Words: contracts.MarkdownDocumentTooLarge, Mark: graph.TextRefusalMarkForTest}
	for _, bytes := range []int{largest + 1, 2 * largest} {
		if answer := ask(file(bytes)); answer != refused {
			t.Errorf("a file of %d bytes answers %.300s, want %+v", bytes, fmt.Sprintf("%+v", answer), refused)
		}
	}
	beside := json.RawMessage(`{"file":"YQ==","note":"` + strings.Repeat("a", graph.FileRoundTripLimit) + `"}`)
	if answer := ask(beside); answer != (roundTripAnswer{Status: http.StatusOK, Markdown: "a\n"}) {
		t.Errorf("a small file with %d bytes beside it answers %.300s, want 200 with its markdown", graph.FileRoundTripLimit, fmt.Sprintf("%+v", answer))
	}
	if answer := askAt("/api/v2/markdown-file-round-trips", beside); answer.Status != http.StatusRequestEntityTooLarge || answer.Mark != "" {
		t.Errorf("/markdown-file-round-trips answers that body %.300s, want 413 for the size of the body, with no mark", fmt.Sprintf("%+v", answer))
	}
}
