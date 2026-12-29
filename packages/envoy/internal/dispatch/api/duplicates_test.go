package api

import (
	"context"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func createIssueRequest(t *testing.T, handler http.Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
}

func createIssueOnTheSide(t *testing.T, handler http.Handler, body map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return startJSONRequest(t, t.Context(), handler, http.MethodPost, "/api/v1/issues", body)
}

func createDuplicateTestProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project %q: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

func requireCreatedIssue(t *testing.T, response *httptest.ResponseRecorder) model.Issue {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

type duplicateRefusal struct {
	Error      string                     `json:"error"`
	Code       string                     `json:"code"`
	Candidates []model.DuplicateCandidate `json:"candidates"`
}

func requireDuplicateRefusal(t *testing.T, response *httptest.ResponseRecorder) duplicateRefusal {
	t.Helper()
	if response.Code != http.StatusConflict {
		t.Fatalf("near copy: status=%d body=%s", response.Code, response.Body.String())
	}
	body := decodeBody[duplicateRefusal](t, response)
	if body.Code != "POSSIBLE_DUPLICATE" {
		t.Fatalf("refusal code = %q, want POSSIBLE_DUPLICATE", body.Code)
	}
	return body
}

func nearCopyVerdictBound(t testing.TB) time.Duration {
	t.Helper()
	return sharedWaitBound(t)
}

func nearCopyVerdictOptions(t *testing.T) testServerOptions {
	t.Helper()
	return testServerOptions{
		clock: clocktest.Held(), settle: pastTheRun, duplicateBound: nearCopyVerdictBound(t),
	}
}

func newDuplicateTestHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, nearCopyVerdictOptions(t))
	return handler, database
}

func requireAnsweredCreate(t *testing.T, response *httptest.ResponseRecorder) model.Issue {
	t.Helper()
	issue := requireCreatedIssue(t, response)
	if check := createdSuggestions(t, response).NearCopyCheck; check != "" {
		t.Fatalf("create %s went in unchecked: near_copy_check=%q", issue.Key, check)
	}
	return issue
}

func createdSuggestions(t *testing.T, response *httptest.ResponseRecorder) displaymodel.Suggestions {
	t.Helper()
	return decodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response).Advice.Suggestions
}

const (
	duplicateSpecAstrolabe = "The astrolabe's calibration drifts whenever the gnomon is reseated, " +
		"so every altitude reading taken after a reseat is wrong by a constant offset. " +
		"Record the offset at each reseat and subtract it from the altitude the dial reports."
	duplicateSpecHarvest = "Orchard pickers cannot log a crate until the weighbridge answers, " +
		"and the weighbridge answers only while the loading dock has power. " +
		"Buffer each crate locally and reconcile the weights when the dock comes back."
)

func TestCreateIssueDuplicateRefusesANearCopyOfAnOpenIssue(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	first := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	second := createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	})
	body := requireDuplicateRefusal(t, second)
	if len(body.Candidates) != 1 {
		t.Fatalf("candidate count = %d, want 1: %#v", len(body.Candidates), body.Candidates)
	}
	candidate := body.Candidates[0]
	if candidate.Key != first.Key || candidate.Title != "Astrolabe calibration drifts after a reseat" ||
		candidate.Status != "triage" || candidate.SharedTerms == 0 ||
		candidate.Href != "/issues/"+first.Key {
		t.Fatalf("candidate = %#v", candidate)
	}
	if !strings.Contains(candidate.Snippet, "<mark>astrolabe</mark>") &&
		!strings.Contains(candidate.Snippet, "<mark>Astrolabe</mark>") {
		t.Fatalf("candidate snippet marks no shared word: %q", candidate.Snippet)
	}
	if body.Error != "possible duplicate of "+first.Key+": "+first.Title {
		t.Fatalf("refusal error = %q", body.Error)
	}

	next := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest,
	}))
	if next.Key != "TEST-2" {
		t.Fatalf("issue created after the refusal = %q, want TEST-2", next.Key)
	}
}

func TestADuplicateCandidatesSnippetIsItsTitleAsWrittenWithTheSharedWordsMarked(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	longTag := `<img alt="` + strings.Repeat("語", 690) + `">`
	long := "Change the return type of the astrolabe reader from Vec<String> to a slice so that callers " +
		"can compute 2*3 offsets without copying every row of the table twice"
	segments := make([]string, 20)
	for index := range segments {
		segments[index] = fmt.Sprintf("seg%d", index+1)
	}
	everyPair := "\uE000\uE003\uE004\uE007\uE008\uE00B\uE00C\uE00F"
	markedWord := regexp.MustCompile(`<mark>([^<]*)</mark>`)
	for _, row := range []struct {
		name, project, title, spec string
		holds                      string
	}{
		{"a tag, scored", "DUPA", "Astrolabe calibration drifts <img src=x> after a reseat", duplicateSpecAstrolabe, ""},
		{"a tag over 2,047 bytes, scored", "DUPE", "Astrolabe calibration drifts " + longTag + " after a reseat", duplicateSpecAstrolabe, ""},
		{"a short tag beside a tag over 2,047 bytes, scored", "DUPG", "Astrolabe <b>calibration</b> drifts " + longTag + " after a reseat", duplicateSpecAstrolabe, ""},
		{"a stored U+E000, scored", "DUPB", "Astrolabe calibration \uE000 drifts after a reseat", duplicateSpecAstrolabe, ""},
		{"29 words that hold Vec<String> and 2*3, scored", "DUPH", long, duplicateSpecAstrolabe, ""},
		{"29 words that hold 2*3 and no tag, scored", "DUPI", strings.Replace(long, "Vec<String>", "a vector", 1), duplicateSpecAstrolabe, ""},
		{"a tag, equal lexemes", "DUPC", "Gyroscope <img src=x> drift", "", ""},
		{"a tag over 2,047 bytes, equal lexemes", "DUPF", "Gyroscope " + longTag + " drift", "", ""},
		{"a stored U+E000, equal lexemes", "DUPD", "Gyroscope \uE000 drift", "", ""},
		{"twenty underscore-joined segments", "DUPJ", "Gyroscope " + strings.Join(segments, "_") + " drift", "", ""},
		{"a character of every sentinel pair", "DUPK", "Gyroscope " + everyPair + " <b>x</b> drift", "", ""},
		{"a hyphenated title, scored", "DUPL", "Fix the near-copy check of the astrolabe calibration for sign-in", duplicateSpecAstrolabe,
			"<mark>near-copy</mark>"},
		{"a title that holds a URL, scored", "DUPM", "Astrolabe calibration drifts at https://x.example/a/b after a reseat", duplicateSpecAstrolabe,
			"https://<mark>x.example/a/b</mark>"},
	} {
		t.Run(row.name, func(t *testing.T) {
			createDuplicateTestProject(t, handler, row.project)
			issue := map[string]any{"project": row.project, "title": row.title}
			if row.spec != "" {
				issue["spec"] = row.spec
			}
			first := requireCreatedIssue(t, createIssueRequest(t, handler, issue))
			refusal := requireDuplicateRefusal(t, createIssueRequest(t, handler, issue))
			if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != first.Key {
				t.Fatalf("candidates = %#v, want %s alone", refusal.Candidates, first.Key)
			}
			snippet := refusal.Candidates[0].Snippet
			if got, want := strings.NewReplacer("<mark>", "", "</mark>", "").Replace(snippet), html.EscapeString(row.title); got != want {
				t.Errorf("snippet %q reads %q without its marks, want the title as written, %q", snippet, got, want)
			}
			marks := strings.Count(snippet, "<mark>")
			if marks == 0 || marks != strings.Count(snippet, "</mark>") {
				t.Errorf("snippet %q holds %d <mark> and %d </mark>, want as many of each and at least one",
					snippet, marks, strings.Count(snippet, "</mark>"))
			}
			if !strings.Contains(snippet, row.holds) {
				t.Errorf("snippet %q holds no %q", snippet, row.holds)
			}
			for _, match := range markedWord.FindAllStringSubmatch(snippet, -1) {
				if word := match[1]; word == "" || strings.ContainsAny(word, " &;") {
					t.Errorf("snippet %q marks %q, which is no word of the title", snippet, word)
				}
			}
		})
	}
}

func TestATitlesSnippetMarksEachWordItsHeadlineMarksAtItsOwnPlace(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	long := `<img alt="` + strings.Repeat("語", 690) + `">`
	escaped := html.EscapeString(long)
	underscored := "a_b_c_d_e_f_g_h_i_j_k_l_m_n_o_p_"
	m := func(word string) string { return markStart + word + markEnd }
	for _, row := range []struct{ name, title, headline, want string }{
		{"a word marked", "Gyroscope drift", m("Gyroscope") + " drift", "<mark>Gyroscope</mark> drift"},
		{"a token left out between two marked words", "drifts " + long + " reseat", m("drifts") + "  " + m("reseat"),
			"<mark>drifts</mark> " + escaped + " <mark>reseat</mark>"},
		{"a token left out right after a marked word", "drifts" + long + " after", m("drifts") + " after",
			"<mark>drifts</mark>" + escaped + " after"},
		{"a token left out right before a marked word", "drifts " + long + "reseat", "drifts " + m("reseat"),
			"drifts " + escaped + "<mark>reseat</mark>"},
		{"a token left out at the end", "drift " + long, m("drift") + " ", "<mark>drift</mark> " + escaped},
		{"search_text's space", underscored + "q drift", underscored + " q " + m("drift"), underscored + "q <mark>drift</mark>"},
		{"a stored U+E000", "Gyroscope " + markStart + " drift", m("Gyroscope") + " " + markStart + " drift",
			"<mark>Gyroscope</mark> " + markStart + " drift"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := snippetOfHeadline(t, database, row.title, row.headline); got != row.want {
				t.Errorf("the snippet of %q, sharing what %q marks, = %q, want %q", row.title, row.headline, got, row.want)
			}
		})
	}
}

func TestATitlesSnippetMarksAWordAfterALeftOutWordThatStartsAsItDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	word := strings.Repeat("語", 700)
	m := func(text string) string { return markStart + text + markEnd }
	for _, row := range []struct{ name, title, headline, want string }{
		{"the marked word starts as the left-out word does", "Notes " + word + " 語学 drift",
			"Notes  " + m("語学") + " drift", "Notes " + word + " <mark>語学</mark> drift"},
		{"the marked word is the left-out word's letter", "Notes " + word + " 語 drift",
			"Notes  " + m("語") + " drift", "Notes " + word + " <mark>語</mark> drift"},
		{"the marked word starts otherwise", "Notes " + word + " drift 語学",
			"Notes  " + m("drift") + " 語学", "Notes " + word + " <mark>drift</mark> 語学"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := snippetOfHeadline(t, database, row.title, row.headline); got != row.want {
				t.Errorf("the snippet of %q…, sharing what %q marks, = %q…, want %q…", row.title[:12], row.headline,
					strings.Replace(got, word, "<語×700>", 1), strings.Replace(row.want, word, "<語×700>", 1))
			}
		})
	}
}

func TestATitlesSnippetKeepsItsMarksWhereALeftOutTagStandsBeforeAnotherTag(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	long := `<img alt="` + strings.Repeat("語", 690) + `">`
	m := func(text string) string { return markStart + text + markEnd }
	head := m("Astrolabe") + " " + m("drifts") + "  "
	want := "<mark>Astrolabe</mark> <mark>drifts</mark> " + html.EscapeString(long) + " "
	for _, row := range []struct{ name, after, headline, want string }{
		{"a bold pair after it", " <b>x</b> after reseat", head + "<b>" + m("x") + "</b> after " + m("reseat"),
			want + "&lt;b&gt;<mark>x</mark>&lt;/b&gt; after <mark>reseat</mark>"},
		{"a tag of the same name after it", " <img src=x> reseat", head + "<img src=x> " + m("reseat"),
			want + "&lt;img src=x&gt; <mark>reseat</mark>"},
		{"an HTML comment after it", " <!-- c --> after reseat", head + "<!-- c --> after " + m("reseat"),
			want + "&lt;!-- c --&gt; after <mark>reseat</mark>"},
		{"no tag after it", " after reseat", head + "after " + m("reseat"), want + "after <mark>reseat</mark>"},
	} {
		t.Run(row.name, func(t *testing.T) {
			title := "Astrolabe drifts " + long + row.after
			if got := snippetOfHeadline(t, database, title, row.headline); got != row.want {
				short := func(text string) string {
					return strings.Replace(text, html.EscapeString(long), "<long tag>", 1)
				}
				t.Errorf("the snippet of %q = %q, want %q", strings.Replace(title, long, "<long tag>", 1), short(got), short(row.want))
			}
		})
	}
}

func TestCreateIssueDuplicateCreatesACopyOfADoneIssue(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "TEST")

	first := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	settleDocumentNow(t, deps.Docs.(*docs.Service), database, first.PrimaryArtifactID)
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, map[string]string{
		"status": "done",
	}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	second := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	if second.Key != "TEST-2" {
		t.Fatalf("copy of a done issue = %q, want TEST-2", second.Key)
	}
}

func TestCreateIssueDuplicateCreatesACopyOfAnAncestor(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	grandparent := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	parent := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "parent": grandparent.Key,
		"title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest,
	}))
	grandchild := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "parent": parent.Key,
		"title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe,
	}))
	if grandchild.Key != "TEST-3" {
		t.Fatalf("copy of a grandparent = %q, want TEST-3", grandchild.Key)
	}

	child := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "parent": parent.Key,
		"title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest,
	}))
	if child.Key != "TEST-4" {
		t.Fatalf("copy of a parent = %q, want TEST-4", child.Key)
	}
}

func TestCreateIssueDuplicateCreatesATextSharingOnlyCommonWords(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	second := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate after the dock is down",
		"spec": duplicateSpecHarvest,
	}))
	if second.Key != "TEST-2" {
		t.Fatalf("text sharing only common words = %q, want TEST-2", second.Key)
	}
}

func TestCreateIssueDuplicateIgnoresACitedIssueKey(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	cited := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	second := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate",
		"spec": duplicateSpecHarvest + "\n\nNearest issue ruled out: dispatch://" + cited.Key + ".",
	}))
	if second.Key != "TEST-2" {
		t.Fatalf("create citing %s = %q, want TEST-2", cited.Key, second.Key)
	}
}

func TestCreateIssueDuplicateCreatesATitleThatNamesAnotherIssue(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	reviewed12 := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Review TEST-12 against its verification.md",
		"spec": duplicateSpecAstrolabe,
	}))
	reviewed15 := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Review TEST-15 against its verification.md",
		"spec": duplicateSpecAstrolabe,
	}))
	if reviewed15.Key != "TEST-2" {
		t.Fatalf("create naming TEST-15 = %q, want TEST-2", reviewed15.Key)
	}

	body := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Review TEST-12 against its verification.md",
		"spec": duplicateSpecAstrolabe,
	}))
	if len(body.Candidates) != 1 || body.Candidates[0].Key != reviewed12.Key {
		t.Fatalf("candidates = %#v, want only %s", body.Candidates, reviewed12.Key)
	}

	body = requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Review against its verification.md",
		"spec": duplicateSpecAstrolabe,
	}))
	if len(body.Candidates) != 2 {
		t.Fatalf("candidates = %#v, want %s and %s", body.Candidates, reviewed12.Key, reviewed15.Key)
	}
}

func TestCreateIssueDuplicateRefusesACopyWhoseTitleNamesTheCandidate(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	original := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat under TEST-40",
		"spec": duplicateSpecAstrolabe,
	}))
	body := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat (carries " + original.Key + ")",
		"spec": duplicateSpecAstrolabe,
	}))
	if len(body.Candidates) != 1 || body.Candidates[0].Key != original.Key {
		t.Fatalf("candidates = %#v, want only %s", body.Candidates, original.Key)
	}
}

func TestCreateIssueDuplicateRefusesAKeyedCopyOfATitleThatNamesNoIssue(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	original := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	body := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat (see TEST-40)",
		"spec": duplicateSpecAstrolabe,
	}))
	if len(body.Candidates) != 1 || body.Candidates[0].Key != original.Key {
		t.Fatalf("candidates = %#v, want only %s", body.Candidates, original.Key)
	}
}

func TestCreateIssueDuplicateKeepsACopyThatTemplateIssuesWouldCrowdOut(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	const title = "Review TEST-12 against its verification.md before deployment"
	original := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title,
	}))
	titles := make([]string, duplicateCandidateLimit)
	for i := range titles {
		titles[i] = fmt.Sprintf("Review TEST-%d against its verification.md before deployment", 13+i)
	}
	seedRelatedTitles(t, database, "TEST", titles)
	body := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title,
	}))
	if len(body.Candidates) != 1 || body.Candidates[0].Key != original.Key {
		t.Fatalf("candidates = %#v, want only %s", body.Candidates, original.Key)
	}
}

func TestCreateIssueDuplicateScopesTheGateToTheProjectAndSkipsExternal(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")
	createDuplicateTestProject(t, handler, "OTHER")

	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	other := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "OTHER", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	if other.Key != "OTHER-1" {
		t.Fatalf("cross-project issue key = %q, want OTHER-1", other.Key)
	}
	external := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"external": "owner/repo#41", "project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	if external.Key != "TEST-2" {
		t.Fatalf("external issue key = %q, want TEST-2", external.Key)
	}
}

func TestCreateIssueDuplicateOrdersCandidatesByScore(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "ORDER")

	whole := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "ORDER", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe, "force": true,
	}))
	half := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "ORDER", "title": "Astrolabe calibration drifts after a reseat",
		"spec":  "The astrolabe's calibration drifts whenever the gnomon is reseated.",
		"force": true,
	}))
	sliver := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "ORDER", "title": "Astrolabe calibration", "force": true,
	}))
	duplicate := createIssueRequest(t, handler, map[string]any{
		"project": "ORDER", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	})
	body := requireDuplicateRefusal(t, duplicate)
	keys := make([]string, 0, len(body.Candidates))
	for _, candidate := range body.Candidates {
		keys = append(keys, candidate.Key)
	}
	if len(keys) == 0 || keys[0] != whole.Key {
		t.Fatalf("candidates = %v, want %q first", keys, whole.Key)
	}
	for index := 1; index < len(keys); index++ {
		if keys[index] == whole.Key {
			t.Fatalf("candidates = %v, want %q once and first", keys, whole.Key)
		}
	}
	rank := map[string]int{whole.Key: 0, half.Key: 1, sliver.Key: 2}
	for index := 1; index < len(keys); index++ {
		if rank[keys[index-1]] > rank[keys[index]] {
			t.Fatalf("candidates = %v, want them ordered %q, %q, %q", keys, whole.Key, half.Key, sliver.Key)
		}
	}
}

var barWords = strings.Fields("astrolabe gimbal reseat ledger quokka marimba obsidian zephyr sextant theodolite " +
	"gyroscope pendulum armillary orrery quadrant alidade chronometer vernier plumb bezel sprocket ratchet " +
	"flywheel gudgeon trunnion")

// A share exactly on the refusal bar is at it, so the gate refuses it at every item count of the
// project. The share is of the picked terms' weight, and where the project's kept word counts
// (search_word_counts) hold none of a text's words every word weighs the same, its idf at the
// project's item count N (search_word_projects). Summed and divided in float8, four such weights of
// five come out a bit above 0.80 or a bit below it as the bits of that idf fall: above with no
// statistics yet and at 7 items, below at 2 and at 100,000.
// The case reads the bar's own decimal, the one duplicateScoreQuery compares with, as a fraction
// in lowest terms, and builds a copy holding its numerator of its denominator's words, so it
// holds for any refusal bar the case can score.
func TestCreateIssueDuplicateRefusesAShareOnTheBarAtEveryItemCount(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	bar, ok := new(big.Rat).SetString(strconv.FormatFloat(duplicateRefuseScore, 'f', -1, 64))
	if !ok || !bar.Num().IsInt64() || !bar.Denom().IsInt64() {
		t.Fatalf("read the refusal bar %v as a fraction", duplicateRefuseScore)
	}
	shared, words := int(bar.Num().Int64()), int(bar.Denom().Int64())
	if words <= duplicateMinTerms || words > len(barWords) || words > relatedTermLimit {
		t.Fatalf("the refusal bar %v is %d of %d words, which this case cannot score", duplicateRefuseScore, shared, words)
	}
	for _, c := range []struct {
		name, project string
		items         int
	}{
		{"no statistics yet", "BARZERO", 0},
		{"2 items", "BARTWO", 2},
		{"7 items", "BARSEVEN", 7},
		{"100000 items", "BARLARGE", 100000},
	} {
		t.Run(c.name, func(t *testing.T) {
			createDuplicateTestProject(t, handler, c.project)
			original := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
				"project": c.project, "title": strings.Join(barWords[:shared], " "),
			}))
			awaitBackgroundWrites(t, served)
			ctx := context.Background()
			drainSearchItems(t, ctx, database)
			if _, err := database.Pool.Exec(ctx, `delete from search_word_counts where project_key = $1`, c.project); err != nil {
				t.Fatalf("clear %s's word counts: %v", c.project, err)
			}
			var err error
			if c.items == 0 {
				_, err = database.Pool.Exec(ctx, `delete from search_word_projects where project_key = $1`, c.project)
			} else {
				_, err = database.Pool.Exec(ctx, `insert into search_word_projects (project_key, items) values ($1, $2)
on conflict (project_key) do update set items = excluded.items`, c.project, c.items)
			}
			if err != nil {
				t.Fatalf("set %s's item count to %d: %v", c.project, c.items, err)
			}

			copied := createIssueRequest(t, handler, map[string]any{
				"project": c.project, "title": strings.Join(barWords[:words], " "),
			})

			body := requireDuplicateRefusal(t, copied)
			if len(body.Candidates) != 1 || body.Candidates[0].Key != original.Key {
				t.Fatalf("candidates = %+v, want %s alone", body.Candidates, original.Key)
			}
		})
	}
}

func TestCreateIssueDuplicateRefusesACopiedTitleWhoseWordsAreCommon(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "COMMON")
	titles := make([]string, 12)
	for i := range titles {
		titles[i] = fmt.Sprintf("Astrolabe gimbal reseat note %d", i)
	}
	seedRelatedTitles(t, database, "COMMON", titles)
	original := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "COMMON", "title": "Astrolabe gimbal reseated", "force": true,
	}))

	copied := createIssueRequest(t, handler, map[string]any{
		"project": "COMMON", "title": "Astrolabe gimbal reseated",
	})

	body := requireDuplicateRefusal(t, copied)
	keys := make([]string, 0, len(body.Candidates))
	for _, candidate := range body.Candidates {
		keys = append(keys, candidate.Key)
	}
	if len(keys) == 0 || keys[0] != original.Key {
		t.Fatalf("candidates = %v, want %q first", keys, original.Key)
	}
}

func TestCreateIssueDuplicateCreatesTwoTitlesThatDifferInTheirOneMeaningWord(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "AGT")

	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "AGT", "title": "Held by a running agent",
		"spec": "The running agent comments here. The stopped agent comments there.",
	}))
	requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "AGT", "title": "Held by a stopped agent",
	}))
}

func TestCreateIssueDuplicateRefusesACopiedSpecWhoseListIsRenumbered(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "LIST")

	first := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "LIST", "title": "Restart the scanner", "spec": "1. Restart\n1. Check\n",
	}))
	copied := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "LIST", "title": "Restart the scanner", "spec": "1. Restart\n1. Check\n",
	}))
	if len(copied.Candidates) != 1 || copied.Candidates[0].Key != first.Key {
		t.Fatalf("candidates for the copy = %#v, want %q alone", copied.Candidates, first.Key)
	}
	renumbered := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "LIST", "title": "Restart the scanner", "spec": "1. Restart\n2. Check\n",
	}))
	if len(renumbered.Candidates) != 1 || renumbered.Candidates[0].Key != first.Key {
		t.Fatalf("candidates for the renumbered copy = %#v, want %q alone", renumbered.Candidates, first.Key)
	}
}

type gateBoundStandIn struct {
	began chan context.Context
}

func (s gateBoundStandIn) read(ctx context.Context) error {
	s.began <- ctx
	<-ctx.Done()
	return ctx.Err()
}

func TestCreateIssueGoesInUncheckedWhenTheGateRunsPastItsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake})
	createDuplicateTestProject(t, handler, "BOUND")
	const title = "Astrolabe calibration drifts after a reseat"
	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "BOUND", "title": title, "spec": duplicateSpecAstrolabe,
	}))
	standIn := gateBoundStandIn{began: make(chan context.Context, 1)}
	served.beforeDuplicateRead = standIn.read

	bound := fake.Now().Add(duplicateGateTimeout)
	answered := createIssueOnTheSide(t, handler, map[string]any{
		"project": "BOUND", "title": title, "spec": duplicateSpecAstrolabe,
	})
	gateCtx := testwait.Receive(t, "the gate's read to begin", standIn.began)
	fake.AwaitArmedAt(t, "the gate's production bound", bound)
	if err := gateCtx.Err(); err != nil {
		t.Fatalf("the gate's read ended before its bound: %v", err)
	}
	fake.Set(bound)
	response := testwait.Receive(t, "the create's answer after the gate's bound", answered)
	created := requireCreatedIssue(t, response)
	if ended := gateCtx.Err(); !errors.Is(ended, context.DeadlineExceeded) {
		t.Fatalf("the gate's read ended with %v, want its bound's %v", ended, context.DeadlineExceeded)
	}
	if check, want := createdSuggestions(t, response).NearCopyCheck, nearCopyCheckNotMade(duplicateGateTimeout); check != want {
		t.Fatalf("near_copy_check = %q, want %q", check, want)
	}
	if _, ok := rawCreatedPayload(t, handler, created.Key)["forced"]; ok {
		t.Fatalf("an unforced create the gate could not check carries a forced record")
	}
}

func searchItemsWorkerState(t *testing.T, database *store.Store, key string) (queued, indexed bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from search_items_queue q
		                where (q.kind = 'issue' and q.item_id = $1)
		                   or (q.kind = 'document' and q.item_id in (select a.id::text from artifacts a where a.issue_key = $1))),
		       exists (select 1 from search_items s
		                where (s.kind = 'issue' and s.id = $1)
		                   or (s.kind = 'document' and s.id in (select a.id::text from artifacts a where a.issue_key = $1)))
	`, key).Scan(&queued, &indexed); err != nil {
		t.Fatalf("read whether the worker took %s: %v", key, err)
	}
	return queued, indexed
}

func workStoppedOptions(t *testing.T) testServerOptions {
	t.Helper()
	options := nearCopyVerdictOptions(t)
	options.searchItemsWorkerRuns = true
	return options
}

// TestCreateIssueDuplicateRefusesANearCopyWhileTheWorkAfterTheCommitIsStopped: the gate reads
// every issue committed before the create, also one the search items worker has not taken.
// Between the two creates the first issue and its spec are in the queue and not in search_items.
// The second create still gets 409 naming the first. A gate that read only what search_items
// holds lets it in.
func TestCreateIssueDuplicateRefusesANearCopyWhileTheWorkAfterTheCommitIsStopped(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, workStoppedOptions(t))
	createDuplicateTestProject(t, handler, "TEST")
	first := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("TEST")))
	if queued, indexed := searchItemsWorkerState(t, database, first.Key); !queued || indexed {
		t.Fatalf("%s queued=%t, in search_items=%t: want it queued and not taken, the work after the commit stopped", first.Key, queued, indexed)
	}

	refusal := requireDuplicateRefusal(t, createIssueRequest(t, handler, duplicateCopyBody("TEST")))
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != first.Key {
		t.Fatalf("candidates = %#v, want %s alone", refusal.Candidates, first.Key)
	}
}

// TestCreateIssueDuplicateRefusesAnIssueEditedIntoANearCopyWhileTheWorkAfterTheCommitIsStopped:
// an issue the worker took is then retitled and its spec rewritten into a near copy of the create,
// and the worker takes neither edit, so search_items still holds the issue's old words. The create
// gets 409 naming it: the gate reads an issue that a queue row names from the issue's own rows.
// A gate that read any search_items row it found, queued or not, lets the create in.
func TestCreateIssueDuplicateRefusesAnIssueEditedIntoANearCopyWhileTheWorkAfterTheCommitIsStopped(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, workStoppedOptions(t))
	createDuplicateTestProject(t, handler, "EDIT")
	edited := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "EDIT", "title": "Orchard pickers cannot log a crate offline", "spec": duplicateSpecHarvest,
	}))
	drainSearchItems(t, context.Background(), database)
	if queued, indexed := searchItemsWorkerState(t, database, edited.Key); queued || !indexed {
		t.Fatalf("%s queued=%t, in search_items=%t: want it taken by the worker before the edit", edited.Key, queued, indexed)
	}

	if retitled := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+edited.Key,
		map[string]any{"title": duplicateCopyBody("EDIT")["title"]}, "alice"); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", edited.Key, retitled.Code, retitled.Body.String())
	}
	editSpec(t, handler, edited.Key, []map[string]any{{"op": "replace", "find": duplicateSpecHarvest, "with": duplicateSpecAstrolabe}})
	if queued, indexed := searchItemsWorkerState(t, database, edited.Key); !queued || !indexed {
		t.Fatalf("%s queued=%t, in search_items=%t: want the edits queued and its old row still in search_items", edited.Key, queued, indexed)
	}

	refusal := requireDuplicateRefusal(t, createIssueRequest(t, handler, duplicateCopyBody("EDIT")))
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != edited.Key {
		t.Fatalf("candidates = %#v, want %s alone", refusal.Candidates, edited.Key)
	}
}

func TestTheVersionPassWakesNoSearchItemAndTheNewestTextIsReadAfterIt(t *testing.T) {
	t.Parallel()
	options := workStoppedOptions(t)
	options.testHooks = true
	handler, database, _ := newTestServer(t, options)
	createDuplicateTestProject(t, handler, "VPASS")
	issue := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "VPASS", "title": "Orchard pickers cannot log a crate offline", "spec": duplicateSpecHarvest,
	}))
	replaceSpec := func(from, to string) {
		t.Helper()
		editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": from, "with": to}})
	}
	const second, third = "The second text of the spec names a gangway.", "The third text of the spec names a bulkhead."
	replaceSpec(duplicateSpecHarvest, second)
	replaceSpec(second, third)
	notes := uploadVersionsTo(t, handler, issue.Key, "notes.md", "First, a halyard.\n", "Second, a bowsprit.\n", "Third, a capstan.\n", "Fourth, a windlass.\n")

	queued := func() (rows int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_items_queue`).Scan(&rows); err != nil {
			t.Fatalf("count the search items queue: %v", err)
		}
		return rows
	}
	kept := func() (rows string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select string_agg(s.kind || ' ' || s.id || ' ' || s.xmin::text || ' ' || md5(s.text), ', ' order by s.kind, s.id) from search_items s`).Scan(&rows); err != nil {
			t.Fatalf("read the kept search items: %v", err)
		}
		return rows
	}
	repack := func(what string, deltas int) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/version-pass", nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s: the version pass answered %d %s", what, response.Code, response.Body.String())
		}
		var stored, newest int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) filter (where v.markdown is null and f.text_form = 2),
			       count(*) filter (where v.markdown is not null and v.number = (select max(n.number) from artifact_versions n where n.artifact_id = v.artifact_id))
			  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id`).Scan(&stored, &newest); err != nil {
			t.Fatalf("%s: read the stored forms: %v", what, err)
		}
		if stored != deltas || newest != 2 {
			t.Fatalf("%s: %d versions are deltas and %d documents have a whole newest version, want %d and 2", what, stored, newest, deltas)
		}
	}
	holds := func(what, kind, id, word string, want bool) {
		t.Helper()
		var found bool
		if err := database.Pool.QueryRow(t.Context(), `
			select strpos(lower(s.text), $3) > 0 and s.search @@ plainto_tsquery('english', $3) from search_items s where s.kind = $1 and s.id = $2`, kind, id, word).Scan(&found); err != nil {
			t.Fatalf("%s: read the %s %s: %v", what, kind, id, err)
		}
		if found != want {
			t.Errorf("%s: search_items holds %q for the %s: %t, want %t", what, word, kind, found, want)
		}
	}

	drainSearchItems(t, t.Context(), database)
	before := kept()
	if rows := queued(); rows != 0 || before == "" {
		t.Fatalf("control: %d rows are queued and search_items holds %q, want none queued and every item taken", rows, before)
	}
	repack("with nothing queued", 5)
	if rows := queued(); rows != 0 {
		t.Errorf("the version pass queued %d search items, want none", rows)
	}
	if after := kept(); after != before {
		t.Errorf("the version pass changed search_items:\n%s\nbefore:\n%s", after, before)
	}
	holds("after the pass", "issue", issue.Key, "bulkhead", true)
	holds("after the pass", "document", notes, "windlass", true)

	replaceSpec(third, duplicateSpecHarvest)
	waiting := queued()
	if waiting == 0 {
		t.Fatal("control: a new version of the spec queued nothing")
	}
	replaceSpec(duplicateSpecHarvest, duplicateSpecAstrolabe)
	if retitled := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"title": duplicateCopyBody("VPASS")["title"]}, "alice"); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", issue.Key, retitled.Code, retitled.Body.String())
	}
	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "Fifth, a mizzenmast.\n")
	waiting = queued()
	repack("with newer versions queued", 8)
	if rows := queued(); rows != waiting {
		t.Errorf("the version pass left %d rows queued, want the %d from before it", rows, waiting)
	}
	refusal := requireDuplicateRefusal(t, createIssueRequest(t, handler, duplicateCopyBody("VPASS")))
	requireNamesCandidate(t, "a near copy of the newest, still queued text", refusal, issue.Key)
	var newest, older bool
	if err := database.Pool.QueryRow(t.Context(), `
		select vector @@ plainto_tsquery('english', 'astrolabe'), vector @@ plainto_tsquery('english', 'bulkhead')
		  from (select `+duplicateLatestDocumentVectorSQL("$1::uuid")+` as vector) read`, issue.PrimaryArtifactID).Scan(&newest, &older); err != nil {
		t.Fatalf("read the queued spec as the near-copy gate reads it: %v", err)
	}
	if !newest || older {
		t.Errorf("the gate's read of the queued spec holds its newest text: %t, and an older one: %t, want the newest alone", newest, older)
	}
	drainSearchItems(t, t.Context(), database)
	holds("once the worker took the newer versions", "issue", issue.Key, "astrolabe", true)
	holds("once the worker took the newer versions", "issue", issue.Key, "bulkhead", false)
	holds("once the worker took the newer versions", "document", notes, "mizzenmast", true)
	holds("once the worker took the newer versions", "document", notes, "windlass", false)

	before = kept()
	if _, err := database.Pool.Exec(t.Context(), `
		with whole as (select v.id, artifact_version_text(v.artifact_id, v.number) as text from artifact_versions v
		                where v.artifact_id = $1::uuid and v.number < $2 and v.markdown is null),
		restored as (update artifact_versions v set markdown = whole.text from whole where v.id = whole.id returning v.id)
		update artifact_version_forms f set text_form = null, delta_base = null, delta = null, text_sha256 = null, text_length = null
		  from restored where f.version_id = restored.id`, notes, uploaded.Version.Number); err != nil {
		t.Fatalf("write the older versions whole again: %v", err)
	}
	if rows := queued(); rows != 0 || kept() != before {
		t.Errorf("older versions written whole again queued %d search items or changed search_items, want neither", rows)
	}
}

// TestCreateIssueDuplicateLetsInACopyOfAnIssueClosedWhileTheWorkAfterTheCommitIsStopped: an
// issue the worker took as a near copy of the create is then closed as done. A close writes no
// search text, so no queue row names the issue and the gate reads its words from search_items;
// its status it reads from issues, so the create is let in and names nothing. A gate that dropped
// its exclusion of a done issue refuses it.
func TestCreateIssueDuplicateLetsInACopyOfAnIssueClosedWhileTheWorkAfterTheCommitIsStopped(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, workStoppedOptions(t))
	createDuplicateTestProject(t, handler, "CLOSE")
	closed := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("CLOSE")))
	drainSearchItems(t, context.Background(), database)
	if queued, indexed := searchItemsWorkerState(t, database, closed.Key); queued || !indexed {
		t.Fatalf("%s queued=%t, in search_items=%t: want it taken by the worker before the close", closed.Key, queued, indexed)
	}

	if done := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed.Key,
		map[string]any{"status": "done"}, "alice"); done.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed.Key, done.Code, done.Body.String())
	}
	if queued, indexed := searchItemsWorkerState(t, database, closed.Key); queued || !indexed {
		t.Fatalf("%s queued=%t, in search_items=%t after its close: want no queue row, so the gate reads it from search_items",
			closed.Key, queued, indexed)
	}

	response := createIssueRequest(t, handler, duplicateCopyBody("CLOSE"))
	requireAnsweredCreate(t, response)
	suggestions := createdSuggestions(t, response)
	if slices.ContainsFunc(suggestions.TitleMatches, func(candidate model.DuplicateCandidate) bool { return candidate.Key == closed.Key }) ||
		(suggestions.LikelyDuplicate != nil && suggestions.LikelyDuplicate.Key == closed.Key) {
		t.Fatalf("title_matches = %#v, likely_duplicate = %#v, want neither to name the done %s",
			suggestions.TitleMatches, suggestions.LikelyDuplicate, closed.Key)
	}
}

// TestANearCopyInAListedProjectWithinTheBoundIsRefused: the kept counts of a project back on the
// counts' list (store.RecountSearchWordCounts) do not answer for it, so the gate's pick counts the
// project's rows of search_items live (relatedTermCountsSQL). The project holds one issue and its
// spec, a count that ends far inside production's duplicateGateTimeout, and a near copy of that
// issue gets 409 naming it. The server's process runs the search items worker as production's does
// (searchItemsWorkerRuns), the worker runs beside the case (startSearchItemsWorker), and the copy
// is sent once the worker has taken the issue, so the live count reads the issue's row. Nothing
// walks the list in the case, and the case reads the project still on it after the create. A pick
// that gave up on a listed project without counting, as one past the bound does, lets the copy in
// unchecked.
func TestANearCopyInAListedProjectWithinTheBoundIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	options := nearCopyVerdictOptions(t)
	options.searchItemsWorkerRuns = true
	handler, database, _ := newTestServer(t, options)
	startSearchItemsWorker(t, database)
	createDuplicateTestProject(t, handler, "LISTED")
	original := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("LISTED")))
	testwait.Until(t, "the search items worker to take "+original.Key, func() (string, bool) {
		queued, indexed := searchItemsWorkerState(t, database, original.Key)
		return fmt.Sprintf("queued=%t, in search_items=%t", queued, indexed), !queued && indexed
	})
	if err := database.RecountSearchWordCounts(ctx, "LISTED"); err != nil {
		t.Fatalf("put LISTED back on the counts' list: %v", err)
	}

	refusal := requireDuplicateRefusal(t, createIssueRequest(t, handler, duplicateCopyBody("LISTED")))
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != original.Key {
		t.Fatalf("candidates = %#v, want %s alone", refusal.Candidates, original.Key)
	}
	if !searchWordsListed(t, database, "LISTED") {
		t.Fatal("LISTED is off the counts' list after the create, so the gate may have read its kept counts rather than count it live")
	}
}

func duplicateCopyBody(project string) map[string]any {
	return map[string]any{
		"project": project, "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe,
	}
}

func requireNamesCandidate(t *testing.T, what string, refusal duplicateRefusal, key string) {
	t.Helper()
	if !slices.ContainsFunc(refusal.Candidates, func(candidate model.DuplicateCandidate) bool { return candidate.Key == key }) {
		t.Fatalf("%s: candidates = %#v, want %s among them", what, refusal.Candidates, key)
	}
}

func requireNoNearCopyNamed(t *testing.T, what string, response *httptest.ResponseRecorder, hidden string) {
	t.Helper()
	requireAnsweredCreate(t, response)
	suggestions := createdSuggestions(t, response)
	if len(suggestions.TitleMatches) != 0 || suggestions.LikelyDuplicate != nil {
		t.Fatalf("%s: title_matches = %#v, likely_duplicate = %#v, want neither", what, suggestions.TitleMatches, suggestions.LikelyDuplicate)
	}
	if slices.Contains(relatedOwnerKeys(suggestions.Related), hidden) {
		t.Fatalf("%s: the related items %#v offer %s", what, suggestions.Related, hidden)
	}
}

// TestACopyIntoAProjectItsCreatorMayNotReadNamesNoNearCopy: no answer to a create tells its creator
// of an issue of a project it may not read. bob, a full member, copies an issue of VAULT while VAULT
// is public, and the copy is refused naming it, which shows the fixture meets the near-copy gate.
// Once VAULT is alice's and private, the create holds the project its body names to bob's viewer
// and answers 404 NOT_FOUND before the gate runs, naming nothing.
func TestACopyIntoAProjectItsCreatorMayNotReadNamesNoNearCopy(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "VAULT")
	seedMember(t, database, deps, "bob", "full", "")
	original := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("VAULT")))
	copyAsBob := func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", duplicateCopyBody("VAULT"), "bob")
	}
	requireNamesCandidate(t, "bob's copy while VAULT is public", requireDuplicateRefusal(t, copyAsBob()), original.Key)

	ctx := context.Background()
	accessWrite(t, database, "give VAULT to alice and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	refused := copyAsBob()
	if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), `"NOT_FOUND"`) ||
		strings.Contains(refused.Body.String(), original.Key) {
		t.Fatalf("bob's copy once VAULT is private: status=%d body=%s, want 404 NOT_FOUND naming nothing",
			refused.Code, refused.Body.String())
	}
}

// TestAScopedTokenWhosePersonCannotReadAProjectReachesNoNearCopyGateThere: a broker token that
// names a private project and acts for a person who cannot read it begins no near-copy read in that
// project on any route that creates an issue, so the gate's test of what its creator reads
// (access.ProjectClause in duplicateCandidateSQL) never meets such a creator. Both create routes
// hold the project their body names to the person's own viewer, since the sight gate leaves no
// write whose project is in its body to the token's list (holdsEveryCaller): the unlisted person's
// copy of a private issue begins no read, writes nothing, and is answered byte for byte as a create
// into a project that does not exist, 404 NOT_FOUND, so it names none of the project's issues. The
// listed person's token's copy begins one read on each route and is refused naming the private
// issue, which shows the copy meets the gate. The Legion outage's join, whose path names the
// project, creates by the token's list, and its create runs no gate: the project's daemon token,
// acting for the unlisted person, opens the outage's issue in the private project, begins no read,
// and is answered the outage record alone.
func TestAScopedTokenWhosePersonCannotReadAProjectReachesNoNearCopyGateThere(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, nearCopyVerdictOptions(t))
	original := requireCreatedIssue(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues", duplicateCopyBody(privateTestProject)))
	var gateReads atomic.Int64
	rig.served.beforeDuplicateRead = func(context.Context) error {
		gateReads.Add(1)
		return nil
	}
	readsOf := func(send func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, int64) {
		before := gateReads.Load()
		response := send()
		return response, gateReads.Load() - before
	}
	listed, unlisted := rig.namingTokenOf(listedPerson), rig.namingTokenOf(unlistedPerson)
	for _, route := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run("POST "+route, func(t *testing.T) {
			copyAs := func(token, project string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.send(t, token, http.MethodPost, route, duplicateCopyBody(project))
				}
			}
			refused, began := readsOf(copyAs(listed, privateTestProject))
			requireNamesCandidate(t, "the listed person's token's copy", requireDuplicateRefusal(t, refused), original.Key)
			if began != 1 {
				t.Fatalf("the listed person's token's copy began %d near-copy reads, want 1", began)
			}
			rig.refusedAsMissing(t, []string{original.Key}, http.StatusNotFound, "NOT_FOUND", privateTestProject, missingProject,
				func() *httptest.ResponseRecorder {
					response, began := readsOf(copyAs(unlisted, privateTestProject))
					if began != 0 {
						t.Errorf("the unlisted person's token's copy began %d near-copy reads, want none", began)
					}
					return response
				}, copyAs(unlisted, missingProject))
		})
	}

	const daemon = "the private project's daemon's token, acting for the unlisted person"
	answer := liveDaemonTokenOf(rig.caller.jkt, privateTestProject)
	answer.Person = unlistedPerson
	rig.broker.Says(daemon, answer)
	joined, began := readsOf(func() *httptest.ResponseRecorder {
		return rig.send(t, daemon, http.MethodPost, "/api/v2/projects/"+privateTestProject+"/legion-outages",
			outageJoin(1, 1, privateTestProject+"-1/task", "launch refused"))
	})
	requireTaken(t, "the daemon's join of the private project's outage", joined, http.StatusOK)
	opened := decodeBody[legionOutageRecord](t, joined).Issue
	if countRows(t, rig.database, "select count(*) from issues where key = $1 and project_key = $2", opened, privateTestProject) != 1 {
		t.Fatalf("the daemon's join answered %s, want the issue it opened in %s", joined.Body.String(), privateTestProject)
	}
	if began != 0 {
		t.Errorf("the daemon's join, which opened %s, began %d near-copy reads, want none", opened, began)
	}
	if body, want := strings.TrimSpace(joined.Body.String()), fmt.Sprintf(`{"project":%q,"item":1,"issue":%q,"ended":false}`, privateTestProject, opened); body != want {
		t.Errorf("the daemon's join answered %s, want the outage record alone, %s", body, want)
	}
}

// TestTheNearCopyGateLeavesOutANearCopyInAProjectItsCreatorMayNotRead: a near copy in a private
// project neither refuses a create in another project nor is named to its creator. alice's second
// copy into VAULT is refused naming the issue there, which shows that the gate can find it. bob, who
// is not on VAULT's list, copies it into OPEN: the gate answers, and the create goes in and names
// nothing.
func TestTheNearCopyGateLeavesOutANearCopyInAProjectItsCreatorMayNotRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "VAULT")
	createDuplicateTestProject(t, handler, "OPEN")
	seedMember(t, database, deps, "bob", "full", "")
	original := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("VAULT")))
	makeProjectPrivate(t, database, deps, "VAULT")
	requireNamesCandidate(t, "alice's copy into VAULT",
		requireDuplicateRefusal(t, createIssueRequest(t, handler, duplicateCopyBody("VAULT"))), original.Key)
	requireNoNearCopyNamed(t, "bob's copy into OPEN",
		dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", duplicateCopyBody("OPEN"), "bob"), original.Key)
}

// TestTheNearCopyGateHoldsWhatItNamesToTheGrantsOfItsOwnSnapshot: the creator loses PRIV after his
// create was admitted and before the gate's read, and the answer names no issue of PRIV. His same
// create before that is refused naming the issue there, the control that the gate would name it.
func TestTheNearCopyGateHoldsWhatItNamesToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	options := nearCopyVerdictOptions(t)
	options.tracer = hook
	rig := newPrivateProjectRig(t, options)
	seedSnapshotReader(t, rig.database)
	original := requireCreatedIssue(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues", duplicateCopyBody(privateTestProject)))
	send := func() *httptest.ResponseRecorder {
		return rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v1/issues", duplicateCopyBody(privateTestProject), "", ""), snapshotReader))
	}
	requireNamesCandidate(t, "control: the copy by "+snapshotReader+", who reads "+privateTestProject,
		requireDuplicateRefusal(t, send()), original.Key)

	var takeErr error
	hook.act = func() { takeErr = takeProject(rig.database, rig.deps.Events, privateTestProject) }
	awaitQuietDatabase(t, rig.database, false)
	hook.armed.Store(true)
	response := send()
	if !hook.ran.Load() || takeErr != nil {
		t.Fatalf("%s was not taken from %s after the create was admitted (ran %t): %v", privateTestProject, snapshotReader, hook.ran.Load(), takeErr)
	}
	if response.Code == http.StatusConflict || strings.Contains(response.Body.String(), original.Key) {
		t.Errorf("the copy by %s, who lost %s before the gate's read, names %s: %d %s",
			snapshotReader, privateTestProject, original.Key, response.Code, response.Body.String())
	}
}

type primaryDocumentProject struct {
	issue, issueProject, artifactProject, rowProject string
}

func primaryDocumentProjects(t *testing.T, database *store.Store) []primaryDocumentProject {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select i.key, i.project_key, a.project_key, coalesce(s.project_key, '')
		  from artifacts a
		  join issues i on i.key = a.issue_key
		  left join search_items s on s.kind = 'document' and s.id = a.id::text
		 where a.is_primary
		 order by i.key`)
	if err != nil {
		t.Fatalf("read the primary documents: %v", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (primaryDocumentProject, error) {
		var document primaryDocumentProject
		return document, row.Scan(&document.issue, &document.issueProject, &document.artifactProject, &document.rowProject)
	})
	if err != nil {
		t.Fatalf("read the primary documents: %v", err)
	}
	return documents
}

func outsideTheirIssuesProject(documents []primaryDocumentProject) []primaryDocumentProject {
	var outside []primaryDocumentProject
	for _, document := range documents {
		if document.artifactProject != document.issueProject ||
			(document.rowProject != "" && document.rowProject != document.issueProject) {
			outside = append(outside, document)
		}
	}
	return outside
}

// TestEveryPrimaryDocumentIsInItsIssuesProjectAfterEachWrite: the near-copy gate's document lookup
// (duplicateScoreQuery) tests the project of a primary document's row of search_items, which is its
// artifact's project, where the issue's project is what decides, so the two read alike only while
// every primary document's artifact is in its issue's project. The case runs each write that sets
// an issue's project or an artifact's project, issue or primacy: the create, the one write of a
// primary document's row (createIssueFrom), through /api/v1/issues with a spec, with none and under
// a parent of another project, and through /api/v2/issues as an import; an upload of a document
// onto an issue and onto a project; and the spec's edit and its upload under its name, the writes
// of a primary document after its create. No route moves an issue or an artifact to another
// project or issue (project_scope.go), and the spec's title takes no correction
// (renameArtifactTo). After each write, once the search items worker has taken it, every issue has
// one primary document, and each one's artifact and row of search_items are in its issue's
// project. The control is the move no route makes: an issue's project changed on its row alone, to
// a project with no issues, its spec left where it was, which the check must find.
func TestEveryPrimaryDocumentIsInItsIssuesProjectAfterEachWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "ALPHA")
	createDuplicateTestProject(t, handler, "BETA")
	createDuplicateTestProject(t, handler, "GAMMA")

	var astrolabe, weighbridge, orchard model.Issue
	created := 0
	create := func(t *testing.T, path string, body map[string]any) model.Issue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s %v: status=%d body=%s", path, body, response.Code, response.Body.String())
		}
		created++
		return decodeBody[model.Issue](t, response)
	}
	for _, write := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"an issue created with a spec", func(t *testing.T) {
			astrolabe = create(t, "/api/v1/issues", map[string]any{
				"project": "ALPHA", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe,
			})
		}},
		{"an issue created with no spec", func(t *testing.T) {
			weighbridge = create(t, "/api/v1/issues", map[string]any{"project": "BETA", "title": "Weighbridge sensor reads damp"})
		}},
		{"an issue created under a parent of another project", func(t *testing.T) {
			orchard = create(t, "/api/v1/issues", map[string]any{
				"project": "BETA", "title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest, "parent": astrolabe.Key,
			})
		}},
		{"an issue imported through /api/v2/issues", func(t *testing.T) {
			create(t, "/api/v2/issues", map[string]any{
				"project": "BETA", "external": "owner/repo#41", "title": "Quarry sluice gate sticks in frost",
			})
		}},
		{"a document uploaded onto an issue", func(t *testing.T) {
			uploadIssueDocument(t, handler, weighbridge.Key, "notes.md", "Damp readings start after the dock floods.\n")
		}},
		{"a document uploaded onto a project", func(t *testing.T) {
			createProjectDocument(t, handler, "ALPHA", "handbook.md", "Log every reseat of the gnomon.\n")
		}},
		{"the spec edited", func(t *testing.T) {
			editSpec(t, handler, astrolabe.Key, []map[string]any{{"op": "replace", "find": "constant offset", "with": "fixed offset"}})
		}},
		{"the spec uploaded under its name", func(t *testing.T) {
			uploaded := uploadIssueDocument(t, handler, orchard.Key, "spec.md", duplicateSpecHarvest+"\n\nWeigh the crates twice.\n")
			if uploaded.ID != orchard.PrimaryArtifactID {
				t.Fatalf("the upload of spec.md onto %s wrote document %s, want its spec %s", orchard.Key, uploaded.ID, orchard.PrimaryArtifactID)
			}
		}},
	} {
		write.run(t)
		drainSearchItems(t, ctx, database)
		documents := primaryDocumentProjects(t, database)
		if len(documents) != created {
			t.Fatalf("after %s: %d primary documents %v, want one for each of the %d issues created", write.name, len(documents), documents, created)
		}
		if outside := outsideTheirIssuesProject(documents); len(outside) > 0 {
			t.Errorf("after %s: primary documents outside their issue's project: %+v", write.name, outside)
		}
	}

	seedExec(t, database, "turn off the key-prefix guard, which refuses the move of an issue's project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
	seedExec(t, database, "the control, a move of "+astrolabe.Key+" to GAMMA that leaves its spec in ALPHA",
		`update issues set project_key = 'GAMMA' where key = $1`, astrolabe.Key)
	drainSearchItems(t, ctx, database)
	outside := outsideTheirIssuesProject(primaryDocumentProjects(t, database))
	if !slices.ContainsFunc(outside, func(document primaryDocumentProject) bool { return document.issue == astrolabe.Key }) {
		t.Fatalf("the control, %s moved to GAMMA with its spec left in ALPHA, leaves %+v outside their issue's project, "+
			"so the check cannot tell a primary document left in another project", astrolabe.Key, outside)
	}
	t.Logf("the control, %s moved to GAMMA with its spec left in ALPHA, fails the check, as it must: %+v", astrolabe.Key, outside)
}

// TestACreatesLineNamesTheTimeOfItsNearCopyGateAndItsRelatedCheck: an issue create's access-log
// line names its near-copy gate and its related-item check, each with how long the create waited
// on it, and the check's time from its choice of answer to its answer, and marks a step that did
// not run: a create the gate refuses ends before its check (related_check_step=refused), and an
// import of a GitHub issue skips the gate (near_copy_step=external). A step that did not run names
// no time.
func TestACreatesLineNamesTheTimeOfItsNearCopyGateAndItsRelatedCheck(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	options := nearCopyVerdictOptions(t)
	options.logger = logger
	handler, _, _ := newTestServer(t, options)
	createDuplicateTestProject(t, handler, "STEPS")
	lineOf := func(what string, request func() *httptest.ResponseRecorder, check func(*httptest.ResponseRecorder)) string {
		t.Helper()
		before := len(accessLines(t, logged))
		check(request())
		line := oneAccessLogLine(t, logged, before)
		if !strings.Contains(line, "route=/api/v1/issues ") {
			t.Fatalf("%s: the line %q is no create's", what, line)
		}
		return line
	}
	requireFields := func(what, line string, carried, absent []string) {
		t.Helper()
		for _, want := range carried {
			if !strings.Contains(line, " "+want) {
				t.Errorf("%s: the line %q carries no %q", what, line, want)
			}
		}
		for _, forbidden := range absent {
			if strings.Contains(line, " "+forbidden) {
				t.Errorf("%s: the line %q carries %q", what, line, forbidden)
			}
		}
	}
	create := func() *httptest.ResponseRecorder { return createIssueRequest(t, handler, duplicateCopyBody("STEPS")) }

	ran := lineOf("a create", create, func(response *httptest.ResponseRecorder) { requireAnsweredCreate(t, response) })
	requireFields("a create", ran,
		[]string{"near_copy_step=ran ", "near_copy_ms=", "related_check_step=ran ", "related_check_ms=", "related_answer_ms="}, nil)

	refused := lineOf("a refused copy", create, func(response *httptest.ResponseRecorder) { requireDuplicateRefusal(t, response) })
	requireFields("a refused copy", refused,
		[]string{"near_copy_step=ran ", "near_copy_ms=", "related_check_step=refused"}, []string{"related_check_ms=", "related_answer_ms="})

	imported := lineOf("an import", func() *httptest.ResponseRecorder {
		body := duplicateCopyBody("STEPS")
		body["external"] = "owner/repo#41"
		return createIssueRequest(t, handler, body)
	}, func(response *httptest.ResponseRecorder) { requireCreatedIssue(t, response) })
	requireFields("an import", imported,
		[]string{"near_copy_step=external ", "related_check_step=ran ", "related_check_ms=", "related_answer_ms="}, []string{"near_copy_ms="})
}
