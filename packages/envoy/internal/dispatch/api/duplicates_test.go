package api

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

// duplicateRefusal is the 409 body the gate answers, read as a client reads it.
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

// nearCopyVerdictBound is the near-copy gate's bound on a server whose case reads the gate's
// verdict: the moment the shared wait gives up (testwait.GiveUpAt), read now, and under -timeout 0
// a span past the run, not production's duplicateGateTimeout. Under production's bound a read on
// a loaded machine ran out of it and the create went in unchecked, so a case wanting a refusal
// failed on the machine's speed, and a case wanting a create passed whatever the gate would have
// said. The gate also hands the bound to Postgres as the read's statement_timeout, which no clock
// of the test reaches, so the case passes it rather than only holding the server's clock.
func nearCopyVerdictBound(t *testing.T) time.Duration {
	t.Helper()
	return sharedWaitBound(t)
}

// nearCopyVerdictOptions is the server of a case that reads the gate's verdict: its clock held, so
// no bound on it ends a read or a check on its own; its gate under nearCopyVerdictBound; and a settle
// past the run, so a document settles only when the case starts it (settleDocumentNow).
func nearCopyVerdictOptions(t *testing.T) testServerOptions {
	t.Helper()
	return testServerOptions{
		clock: clocktest.Held(), settle: pastTheRun, duplicateBound: nearCopyVerdictBound(t),
	}
}

// newDuplicateTestHandler is the server a near-copy case drives: its gate runs under
// nearCopyVerdictBound on a clock the case holds, and its documents settle only when a case
// starts it, so no settlement competes with the case's own writes.
func newDuplicateTestHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, nearCopyVerdictOptions(t))
	return handler, database
}

// requireAnsweredCreate is requireCreatedIssue for a create whose 201 is the gate's verdict: the
// gate answered, and refused nothing. A create whose gate did not answer goes in all the same
// and says so in near_copy_check, so a 201 alone would pass a case the gate never judged.
func requireAnsweredCreate(t *testing.T, response *httptest.ResponseRecorder) model.Issue {
	t.Helper()
	issue := requireCreatedIssue(t, response)
	if check := createdSuggestions(t, response).NearCopyCheck; check != "" {
		t.Fatalf("create %s went in unchecked: near_copy_check=%q", issue.Key, check)
	}
	return issue
}

// createdSuggestions is a create's advice.suggestions, as a client reads them.
func createdSuggestions(t *testing.T, response *httptest.ResponseRecorder) displaymodel.Suggestions {
	t.Helper()
	return decodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response).Advice.Suggestions
}

// The texts below are built from words that appear in one fixture and not the other, so a pair
// either shares its whole vocabulary or none of it.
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

	// Nothing was written, so the next create takes the next number.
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
		holds                      string // a marked word the snippet holds, beside the others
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
	// Settle the spec before PATCH so the close does not compete with a scheduled settlement.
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

	// The grandparent is the only near copy in the project, so a gate that leaves out the parent
	// alone refuses the grandchild.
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

	// The parent itself is the other half of the clause.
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
	// Every word these two texts share is an English stop word, which the tokenizer removes, so
	// no term of the new text is one the open issue holds.
	second := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate after the dock is down",
		"spec": duplicateSpecHarvest,
	}))
	if second.Key != "TEST-2" {
		t.Fatalf("text sharing only common words = %q, want TEST-2", second.Key)
	}
}

func TestCreateIssueDuplicateForcePassesTheGate(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")

	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	forced := requireAnsweredCreate(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe, "force": true,
	}))
	if forced.Key != "TEST-2" {
		t.Fatalf("forced issue key = %q, want TEST-2", forced.Key)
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
	// The new text shares nothing with the cited issue but its key, which `skill://using-dispatch`
	// tells a filer to write down. The key is the rarest lexeme in the project, so a gate that
	// scored it would refuse this create.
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

	// Issues filed from one template, one for each issue they concern, share every scored word:
	// the key each title names is the only difference, and the gate scores no key. Without the
	// title rule the second create scores 1.0 against the first and is refused.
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

	// The same issue reviewed twice is still a near copy, and the refusal names only the issue
	// whose title names the same key.
	body := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Review TEST-12 against its verification.md",
		"spec": duplicateSpecAstrolabe,
	}))
	if len(body.Candidates) != 1 || body.Candidates[0].Key != reviewed12.Key {
		t.Fatalf("candidates = %#v, want only %s", body.Candidates, reviewed12.Key)
	}

	// A title that names no issue is scored as before: a copy of the text with the key left out
	// of the title is still a near copy of both.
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

	// The candidate's title cites another issue, and the copy's title names the candidate itself,
	// as a copy whose title ends "(carries ACME-28)" names ACME-28 when ACME-28's own title cites
	// ACME-23. The two titles share no key, but the copy is about the candidate, so it is refused.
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

	// The rule leaves a candidate out only when both titles name a key. A copy that adds a key to
	// the title of an original whose title names none is still about the original, so it is
	// still refused.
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

	// Each newer title-only issue scores as high as the original. Filtering those
	// issues after the limit would leave no room for the original in the answer.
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

	// Three open issues holding progressively more of the new text's words. Each is forced in,
	// because each is a near copy of the one before it.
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
	// Each named candidate is at or above the refusal bar; the order is by score, best first.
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
	// Twelve issues holding the three words of the title below, so each word's document
	// frequency passes relatedCommonFloor and the picker drops it as a common word.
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
	// The copy as the first create wrote it, the numbering the renderer changes.
	copied := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "LIST", "title": "Restart the scanner", "spec": "1. Restart\n1. Check\n",
	}))
	if len(copied.Candidates) != 1 || copied.Candidates[0].Key != first.Key {
		t.Fatalf("candidates for the copy = %#v, want %q alone", copied.Candidates, first.Key)
	}
	// The same copy written with the numbers the renderer gives it: the other ordering of the
	// one spec, and the same near copy.
	renumbered := requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "LIST", "title": "Restart the scanner", "spec": "1. Restart\n2. Check\n",
	}))
	if len(renumbered.Candidates) != 1 || renumbered.Candidates[0].Key != first.Key {
		t.Fatalf("candidates for the renumbered copy = %#v, want %q alone", renumbered.Candidates, first.Key)
	}
}

// gateBoundStandIn reports the gate's context and lets only that context end the read.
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
// exact copy of an open issue goes in rather than being refused, is told that no near-copy check
// was made in that time, and the server logs the bound it ran out of. The test moves the
// server's clock once the read has begun and the production bound is armed.
func TestCreateIssueGoesInUncheckedWhenTheGateRunsPastItsBound(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	logs, logger := serverLog()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake, logger: logger})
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
	// A fake deadline context reports its parent's deadline. Read the actual arm on the
	// fake, which has held the request's start moment since before the create began.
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
	warned := false
	for _, line := range strings.Split(logs.String(), "\n") {
		warned = warned || strings.Contains(line, "level=WARN") &&
			strings.Contains(line, `msg="dispatch: the near-copy check did not answer within its bound"`) &&
			strings.Contains(line, "project=BOUND") && strings.Contains(line, "bound="+duplicateGateTimeout.String())
	}
	if !warned {
		t.Fatalf("no WARN line names the near-copy check's bound %s:\n%s", duplicateGateTimeout, logs.String())
	}
	if _, ok := rawCreatedPayload(t, handler, created.Key)["forced"]; ok {
		t.Fatalf("an unforced create the gate could not check carries a forced record")
	}
}

// searchItemsWorkerState is whether a row of search_items_queue names the issue key or one of its
// documents, and whether search_items holds a row of either.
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

// workStoppedOptions is the server of a case whose search items worker is stopped: it runs as a
// server whose process runs that worker (searchItemsWorkerRuns), so nothing drains
// search_items_queue before a read, and nothing in the case runs the worker between its steps.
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
	var listed bool
	if err := database.Pool.QueryRow(ctx, `select `+store.SearchWordCountsListedSQL, "LISTED").Scan(&listed); err != nil {
		t.Fatalf("read whether LISTED is on the counts' list: %v", err)
	}
	if !listed {
		t.Fatal("LISTED is off the counts' list after the create, so the gate may have read its kept counts rather than count it live")
	}
}

// duplicateCopyBody is an exact copy of the astrolabe issue in project.
func duplicateCopyBody(project string) map[string]any {
	return map[string]any{
		"project": project, "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe,
	}
}

// requireNamesCandidate fails unless the refusal names key among its candidates.
func requireNamesCandidate(t *testing.T, what string, refusal duplicateRefusal, key string) {
	t.Helper()
	if !slices.ContainsFunc(refusal.Candidates, func(candidate model.DuplicateCandidate) bool { return candidate.Key == key }) {
		t.Fatalf("%s: candidates = %#v, want %s among them", what, refusal.Candidates, key)
	}
}

// requireNoNearCopyNamed fails unless a create the gate answered names no near copy: no candidate it
// forced past and no likely duplicate, and no related item that is hidden.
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
	// readsOf is send's answer and how many near-copy reads it began.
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

// TestTheNearCopyGateLeavesOutANearCopyReservedForAnotherPerson: the gate scores only the issues
// its creator may see (refs.VisibleKind over the creator). bob copies alice's issue while every
// reader of the project may read it, and the copy is refused naming it. Once the issue and its
// primary document are reserved for alice, bob's copy goes in, the gate having answered, and names
// nothing, while alice's own copy is still refused naming it. Visibility is per node, so the
// document is reserved too: a document of a reserved issue is otherwise one every reader of the
// project reads, which the related-item check would offer.
func TestTheNearCopyGateLeavesOutANearCopyReservedForAnotherPerson(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "KEPT")
	seedMember(t, database, deps, "bob", "full", "")
	original := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("KEPT")))
	copyAsBob := func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", duplicateCopyBody("KEPT"), "bob")
	}
	requireNamesCandidate(t, "bob's copy while every reader reads the issue", requireDuplicateRefusal(t, copyAsBob()), original.Key)

	reserveForItsAuthor(t, database, graphstore.KindIssue, original.Key)
	var spec string
	if err := database.Pool.QueryRow(context.Background(),
		`select ref_key from artifacts where issue_key = $1 and is_primary`, original.Key).Scan(&spec); err != nil {
		t.Fatalf("read %s's primary document: %v", original.Key, err)
	}
	reserveForItsAuthor(t, database, graphstore.KindArtifact, spec)
	requireNoNearCopyNamed(t, "bob's copy once the issue is alice's alone", copyAsBob(), original.Key)
	requireNamesCandidate(t, "alice's copy of her own reserved issue",
		requireDuplicateRefusal(t, createIssueRequest(t, handler, duplicateCopyBody("KEPT"))), original.Key)
}

// primaryDocumentProject is a primary document as the near-copy gate's document lookup reads it:
// its issue and that issue's project, its artifact's project, and the project its row of
// search_items carries, "" where search_items holds no row of it.
type primaryDocumentProject struct {
	issue, issueProject, artifactProject, rowProject string
}

// primaryDocumentProjects reads every primary document of database, in the order of its issue's key.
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

// outsideTheirIssuesProject answers each of documents whose artifact, or whose row of
// search_items, is in a project other than its issue's.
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
// on it, and marks a step that did not run: a create the gate refuses ends before its check
// (related_check_step=refused), and an import of a GitHub issue skips the gate
// (near_copy_step=external). A step that did not run names no time.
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
		[]string{"near_copy_step=ran ", "near_copy_ms=", "related_check_step=ran ", "related_check_ms="}, nil)

	refused := lineOf("a refused copy", create, func(response *httptest.ResponseRecorder) { requireDuplicateRefusal(t, response) })
	requireFields("a refused copy", refused,
		[]string{"near_copy_step=ran ", "near_copy_ms=", "related_check_step=refused"}, []string{"related_check_ms="})

	imported := lineOf("an import", func() *httptest.ResponseRecorder {
		body := duplicateCopyBody("STEPS")
		body["external"] = "owner/repo#41"
		return createIssueRequest(t, handler, body)
	}, func(response *httptest.ResponseRecorder) { requireCreatedIssue(t, response) })
	requireFields("an import", imported,
		[]string{"near_copy_step=external ", "related_check_step=ran ", "related_check_ms="}, []string{"near_copy_ms="})
}
