//go:build testhooks

package apitest

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	ListedPerson     = "carol@example.com"
	UnlistedPerson   = "bob"
	MissingDocument  = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	MissingComment   = "3c1b2a90-8f7e-4d6c-9b5a-4e3f2d1c0b9a"
	HandbookQuestion = "handbookq"
)

type DocumentCaller struct {
	Name      string
	Present   func(*http.Request)
	Anonymous bool
	Body      string
	Session   string
	Refuses   map[string]apicode.Code
	// person on such a write alone (withinProjectScope). On a write that names the document by
	WritesByIDAlone bool
}

func HiddenAnswerFault(hidden, missing, notFound *httptest.ResponseRecorder, asMissing, asNotFound *strings.Replacer, byID bool) (fault string, residual bool) {
	toMissing := AnswerDifferences(hidden, missing, asMissing)
	if len(toMissing) == 0 {
		return "", false
	}
	if byID {
		return strings.Join(toMissing, "; "), false
	}
	strip := func(answer *httptest.ResponseRecorder) string {
		return ReadTimeField.ReplaceAllString(answer.Body.String(), "")
	}
	if missing.Code == notFound.Code && asMissing.Replace(strip(missing)) == asNotFound.Replace(strip(notFound)) {
		return strings.Join(toMissing, "; "), false
	}
	var toNotFound []string
	if hidden.Code != notFound.Code || strip(hidden) != asNotFound.Replace(strip(notFound)) {
		toNotFound = append(toNotFound, fmt.Sprintf("answers %d %s, and a missing one %d %s for a request the route takes",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), notFound.Code, strings.TrimSpace(notFound.Body.String())))
	}
	toNotFound = append(toNotFound, headerDifferences(hidden, missing, asMissing)...)
	if len(toNotFound) == 0 {
		return "", true
	}
	return fmt.Sprintf("%s; and as a missing target refused for its input: %s", strings.Join(toMissing, "; "), strings.Join(toNotFound, "; ")), false
}

var DocumentIDSpellings = []struct {
	Name  string
	Spell func(string) string
}{
	{"its canonical spelling", func(id string) string { return id }},
	{"upper case", strings.ToUpper},
	{"a hyphen after every four digits", HyphenatedEveryFour},
	{"braces", func(id string) string { return "{" + id + "}" }},
	{"32 hex digits", func(id string) string { return strings.ReplaceAll(id, "-", "") }},
	{"a urn:uuid: prefix", func(id string) string { return "urn:uuid:" + id }},
}

var ValidBodies = map[string]string{
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":           `{"text_sha256":"0000"}`,
	"POST /api/v1/artifacts/{id}/versions":                         `{"summary":"A named version"}`,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": `{"prevented_by":[],"dry_run":true}`,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":          `{"summary":"A named version"}`,
	"PUT /api/v1/me/documents/{id}/read":                           `{"version":1}`,
	"POST /api/v1/projects/{key}/artifacts":                        `{"name":"notes.md","content":"# Notes\n"}`,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":        `{"summary":"A named version"}`,
}

func AnswerDifferences(hidden, missing *httptest.ResponseRecorder, private *strings.Replacer) []string {
	var differences []string
	hiddenBody, missingBody := ReadTimeField.ReplaceAllString(hidden.Body.String(), ""), ReadTimeField.ReplaceAllString(missing.Body.String(), "")
	if hidden.Code != missing.Code || hiddenBody != private.Replace(missingBody) {
		differences = append(differences, fmt.Sprintf("answers %d %s, and a missing one %d %s, want one answer",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String())))
	}
	return append(differences, headerDifferences(hidden, missing, private)...)
}

func headerDifferences(hidden, missing *httptest.ResponseRecorder, private *strings.Replacer) []string {
	var differences []string
	sameBody := hidden.Body.String() == missing.Body.String()
	keys := map[string]bool{}
	for key := range hidden.Header() {
		keys[key] = true
	}
	for key := range missing.Header() {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if key == "Etag" && !sameBody {
			continue
		}
		got, want := strings.Join(hidden.Header().Values(key), ", "), private.Replace(strings.Join(missing.Header().Values(key), ", "))
		if key == contracts.DispatchAsOfHeader && got != "" && want != "" {
			continue
		}
		if got != want {
			differences = append(differences, fmt.Sprintf("answers the header %s %q, and a missing one %q, want one answer", key, got, want))
		}
	}
	return differences
}

var ReadTimeField = regexp.MustCompile(`"as_of":"[^"]*"`)

type DefinitionStreamRecorder struct {
	*httptest.ResponseRecorder
	OnFirstFrame func()
}

func (w *DefinitionStreamRecorder) Flush() {
	w.ResponseRecorder.Flush()
	if w.OnFirstFrame != nil && w.Body.Len() > 0 {
		after := w.OnFirstFrame
		w.OnFirstFrame = nil
		after()
	}
}
