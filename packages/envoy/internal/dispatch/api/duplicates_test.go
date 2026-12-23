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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// The near-copy gate's tests. Every fixture scores at an extreme - an exact copy of an open
// issue's title and spec holds every picked term, a text sharing nothing holds none - so each
// case holds for any pair of bars with 0 < duplicateNudgeScore < duplicateRefuseScore < 1, and
// the replay that sets those two numbers cannot break them.
//
// A case reads the gate's verdict, so its server runs the gate under a bound the case owns
// (newDuplicateTestHandler), never production's duplicateGateTimeout: a read that outruns that
// bound goes in unchecked, as it must in production, and a case run under it would measure the
// machine. The server's clock is held, so the gate's own context never ends on its own, and the
// bound the case passes is also the read's statement_timeout, which no slowed read reaches.
// TestCreateIssueGoesInUncheckedWhenTheGateRunsPastItsBound proves the bound itself, on a fake
// clock it moves.

=======
// The near-copy gate's tests. Every fixture scores at an extreme - an exact copy of an open
// issue's title and spec holds every picked term, a text sharing nothing holds none - or, in
// TestCreateIssueDuplicateRefusesAShareOnTheBarAtEveryItemCount, exactly on the refusal bar, built
// from the bar itself. So each case holds for any pair of bars with 0 < duplicateNudgeScore <
// duplicateRefuseScore < 1, and the replay that sets those two numbers cannot break them.
//
// A case reads the gate's verdict, so its server runs the gate under a bound the case owns
// (newDuplicateTestHandler), never production's duplicateGateTimeout: a read that outruns that
// bound goes in unchecked, as it must in production, and a case run under it would measure the
// machine. The server's clock is held, so the gate's own context never ends on its own, and the
// bound the case passes is also the read's statement_timeout, which no slowed read reaches.
// TestCreateIssueGoesInUncheckedWhenTheGateRunsPastItsBound proves the bound itself, on a fake
// clock it moves.

>>>>>>> f18118e6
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

func nearCopyVerdictBound(t *testing.T) time.Duration {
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

// A candidate's snippet is its title as written, with a word marked where its lexemes, or the
// lexemes of one of its parts, are among the terms the check matched against that candidate
// (candidateSnippet): a tag the title holds stands in it, one over 2,047 bytes included, and a
// U+E000 the title holds is text, never a sentinel. Each of the gate's statements is read: the
// score (duplicateScoreQuery) for a title and spec it can score, and the equality
// (duplicateEqualLexemesQuery) for a title of two words with no spec. A title is never cut, so a
// long title keeps its `*`, and a compound the parser also reads in parts writes its text once.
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

// A candidate's snippet marks a word at its own place in the title where its lexemes, or the
// lexemes of one of its parts, are among the terms the check matched against that candidate. Each
// row's headline marks those words (snippetOfHeadline). The first row marks a plain word; each
// other row's title holds a tag over 2,047 bytes beside the marked words, which ts_headline leaves
// out, a run of more than sixteen underscore-joined segments, which search_text breaks with a
// space after the sixteenth underscore, or a U+E000, a sentinel's character.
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

// A candidate's snippet marks a word at its own place after a word over 2,047 bytes that starts
// with its letters. The default parser reads a run of CJK letters as one word, so a title of 700
// such letters holds a word of 2,100 bytes, and a title of 1,000 characters can hold it. Each
// row's headline is as ts_headline wrote the row's own title, searched for its marked word, the
// long word left out: "Notes " + 語×700 + " 語学 drift", searched for 語学, as "Notes  " + start +
// "語学" + stop + " drift" (measured on the pod's PostgreSQL 18).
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

// A candidate's snippet keeps every mark of a title where a tag over 2,047 bytes is followed by
// another tag. Under HighlightAll ts_headline writes "Astrolabe drifts " + a tag over 2,047 bytes
// + " <b>x</b> after reseat" with the long tag left out and the short one kept as written, so the
// headline reads "drifts" then two spaces then "<b>" (measured on the pod's PostgreSQL 18).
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

// barWords are twenty-five words, each one lexeme and no two alike, that
// TestCreateIssueDuplicateRefusesAShareOnTheBarAtEveryItemCount builds its titles from.
var barWords = strings.Fields("astrolabe gimbal reseat ledger quokka marimba obsidian zephyr sextant theodolite " +
	"gyroscope pendulum armillary orrery quadrant alidade chronometer vernier plumb bezel sprocket ratchet " +
	"flywheel gudgeon trunnion")

// A share exactly on the refusal bar is at it, so the gate refuses it at every item count of the
// project. The share is of the picked terms' weight, and where the term statistics hold none of a
// text's words every word weighs the same, its idf at the project's item count N. Summed and
// divided in float8, four such weights of five come out a bit above 0.80 or a bit below it as the
// bits of that idf fall: above with no statistics yet and at 7 items, below at 2 and at 100,000.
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
		// items is the project's item count in its term statistics; 0 is a project whose first
		// refresh has not committed, which has no totals row and which the picker reads as N 0.
		items int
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
			// The original's related-item check started the project's statistics refresh, which
			// the case waits out and then replaces with statistics that hold none of the words.
			awaitBackgroundWrites(t, served)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `delete from search_term_stats where project_key = $1`, c.project); err != nil {
				t.Fatalf("clear %s's term statistics: %v", c.project, err)
			}
			var err error
			if c.items == 0 {
				_, err = database.Pool.Exec(ctx, `delete from search_term_totals where project_key = $1`, c.project)
			} else {
				_, err = database.Pool.Exec(ctx, `insert into search_term_totals (project_key, items, refreshed_at) values ($1, $2, now())
on conflict (project_key) do update set items = excluded.items, refreshed_at = excluded.refreshed_at`, c.project, c.items)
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

// pickRelatedTerms drops a lexeme more than a tenth of the project holds, and never fewer than
// relatedCommonFloor of its items (`commonAbove`). So in a project whose items have made the
// words of a title common, a title yields no picked term at all and there is no share to score.
//
// dispatch://INFRA-1160/artifact/verification-md's check k4 names INFRA-432 against INFRA-431 —
// two open issues with one title and no spec at all — as a pair the rule must refuse. Below
// duplicateMinTerms the gate scores nothing and asks the other question instead: does an open
// issue hold the same lexemes, title and spec alike (duplicateEqualLexemesQuery). A copy does,
// which is this case and that pair, and a title differing in one meaning word does not, which is
// TestCreateIssueDuplicateCreatesTwoTitlesThatDifferInTheirOneMeaningWord.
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
	if _, err := refreshSearchTermStats(context.Background(), database.Pool, "COMMON"); err != nil {
		t.Fatalf("refresh the term statistics: %v", err)
	}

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

// Two short titles that differ in the one word carrying their meaning are different work, and
// R2 says a text sharing only common words is created. pickRelatedTerms now fills its list back
// up to duplicateMinTerms from the words it dropped as common, so in a project of two issues the
// filled list is almost all shared words and the share the candidate holds reaches the refusal
// bar: the second issue is refused as a near copy of the first.
//
// These two titles are the seed of packages/dispatch/e2e/agent-name.e2e.ts, whose ten browser
// tests fail at this head with `POST /api/v1/issues failed: 409` on the second create.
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

// A spec is stored as Dispatch renders it, not as the request wrote it: the seed parses the
// markdown and stores its rendering (docs' SeedText), which renumbers an ordered list, and
// Postgres keeps a list's numbers as lexemes. Below duplicateMinTerms the gate compares the new
// spec's lexemes with the stored row's, so it renders the new spec the same way first
// (storedMarkdown); built from the request's markdown instead, the copy of a spec written
// `1.` `1.` holds no `2` where the row it copies holds one, and the exact copy R2 refuses was
// created.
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

// The gate's bound, production's duplicateGateTimeout, is what ends a read that does not answer.
// A read held until its context ends (gateBoundStandIn) is ended by that bound: the create of an
// exact copy of an open issue goes in rather than being refused, and is told that no near-copy
// check was made in that time. The test moves the server's clock once the read has begun and the
// production bound is armed.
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
