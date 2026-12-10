package api

// rls_history_reads_test.go holds the rows of a person's history reads: GET /api/v1/me/reviews
// (readMyReviews), and GET /api/v1/me/answers and GET /api/v2/me/answers (readMyAnswers) with
// their project and root filters and each row's project and root issue (historyRoot). Each read
// runs on the request store under the caller's viewer, so a reader reads no review, answer, issue
// key or document of a project it does not see, and a row's root is where the reader's walk up
// the parent links ends: the root as it would be if an ancestor the reader does not see did not
// exist (issue_sight.go). The world is rls_hidden_parent_test.go's, filed by alice while every
// project is public, and then, still while every project is public, three documents - one on
// PRIV-1, one on PUBA-2, PRIV-1's child, and PRIV's project guide - each reviewed by bob and by
// alice, and on each of the three owners an ask for bob and one for alice, each answered by the
// person it waits on. Then PRIV turns private, alice its owner, and bob sees PUBA alone.

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The three places the history world writes on, as historyWorld's maps key them.
const (
	historyOnHidden = "PRIV-1"
	historyOnChild  = "PUBA-2"
	historyOnGuide  = "the guide"
)

// historyPlaces is the three places in the order the world writes on them.
var historyPlaces = []string{historyOnHidden, historyOnChild, historyOnGuide}

// historyWorld is the hidden-parent world with the history above written on it.
type historyWorld struct {
	hiddenParentWorld
	// documents is each document's id by its place.
	documents map[string]string
	// reviews and asks are each person's review and ask ids, by login and then by place.
	reviews, asks map[string]map[string]string
}

// newHistoryWorld files the world and its history, and makes PRIV private where private is set.
func newHistoryWorld(t *testing.T, private bool) historyWorld {
	t.Helper()
	h := historyWorld{documents: map[string]string{}, reviews: map[string]map[string]string{}, asks: map[string]map[string]string{}}
	h.hiddenParentWorld = newHiddenParentWorldThen(t, private, func(w hiddenParentWorld) {
		h.documents[historyOnHidden] = uploadDocument(t, w.handler, "/api/v1/issues/PRIV-1", "notes.md", "# Notes\n\nThe parent's notes.\n").Artifact.ID
		h.documents[historyOnChild] = uploadDocument(t, w.handler, "/api/v1/issues/PUBA-2", "notes.md", "# Notes\n\nThe child's notes.\n").Artifact.ID
		h.documents[historyOnGuide] = createProjectDocument(t, w.handler, "PRIV", "Guide", "# Guide\n\nThe project's guide.\n").ID
		askOwners := map[string]string{
			historyOnHidden: "/api/v1/issues/PRIV-1/asks",
			historyOnChild:  "/api/v1/issues/PUBA-2/asks",
			historyOnGuide:  "/api/v1/artifacts/" + h.documents[historyOnGuide] + "/asks",
		}
		for _, login := range []string{"bob", "alice"} {
			h.reviews[login], h.asks[login] = map[string]string{}, map[string]string{}
			for index, place := range historyPlaces {
				review := w.ok(t, login, http.MethodPost, "/api/v1/artifacts/"+h.documents[place]+"/reviews",
					map[string]any{"state": "changes_requested", "reason": "Keep the reason"}, http.StatusCreated)
				h.reviews[login][place] = decodeBody[model.ArtifactReview](t, review).ID
				asked := w.ok(t, "alice", http.MethodPost, askOwners[place],
					map[string]any{"question": "Is answer " + string(rune('A'+index)) + " right, " + login + "?"}, http.StatusCreated)
				ask := decodeBody[model.Ask](t, asked).ID
				w.ok(t, "alice", http.MethodPut, "/api/v1/asks/"+ask+"/asked-of", map[string]any{"asked_of": login}, http.StatusOK)
				w.ok(t, login, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Yes."}, http.StatusOK)
				h.asks[login][place] = ask
			}
		}
	})
	return h
}

// hiddenMarks is what an answer naming an object of PRIV carries: PRIV itself, in its issues'
// keys and as a project, and the id of each document, review and ask of PRIV's.
func (h historyWorld) hiddenMarks() []string {
	marks := []string{"PRIV", h.documents[historyOnHidden], h.documents[historyOnGuide]}
	for _, login := range []string{"bob", "alice"} {
		for _, place := range []string{historyOnHidden, historyOnGuide} {
			marks = append(marks, h.reviews[login][place], h.asks[login][place])
		}
	}
	return marks
}

// historyRow is what these rows read of one row of a history: a review's id, or an answer's ask,
// and the row's project and root issue.
type historyRow struct {
	ID      string `json:"id"`
	AskID   string `json:"ask_id"`
	Project string `json:"project"`
	Root    string `json:"root"`
}

// history is login's GET of target, a page of /api/v1/me/reviews (keyed by review) or of
// /api/v1/me/answers or /api/v2/me/answers (keyed by ask), with its body; it fails t unless the
// page's total counts its rows.
func (h historyWorld) history(t *testing.T, login, target string) (map[string]historyRow, string) {
	t.Helper()
	body := h.ok(t, login, http.MethodGet, target, nil, http.StatusOK).Body.String()
	var page struct {
		Rows  []historyRow `json:"rows"`
		Items []historyRow `json:"items"`
		Total int          `json:"total"`
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode %s's GET %s: %v: %s", login, target, err, cutBody(body))
	}
	rows := append(page.Rows, page.Items...)
	if page.Total != len(rows) {
		t.Fatalf("%s's GET %s holds %d rows and totals %d: %s", login, target, len(rows), page.Total, cutBody(body))
	}
	byKey := map[string]historyRow{}
	for _, row := range rows {
		key := row.ID
		if !strings.HasPrefix(target, "/api/v1/me/reviews") {
			key = row.AskID
		}
		byKey[key] = row
	}
	return byKey, body
}

// historyKeys is the reviews (reviews set) or asks of login's at places, sorted.
func (h historyWorld) historyKeys(login string, reviews bool, places ...string) []string {
	ids := h.asks[login]
	if reviews {
		ids = h.reviews[login]
	}
	keys := make([]string, 0, len(places))
	for _, place := range places {
		keys = append(keys, ids[place])
	}
	slices.Sort(keys)
	return keys
}

// requireHistory fails t unless login's GET of target holds exactly the rows of login's reviews
// (reviews set) or asks at places, and its row at PUBA-2 names the project PUBA and the root root.
func (h historyWorld) requireHistory(t *testing.T, login, target string, reviews bool, root string, places ...string) {
	t.Helper()
	rows, body := h.history(t, login, target)
	if got, want := slices.Sorted(maps.Keys(rows)), h.historyKeys(login, reviews, places...); !slices.Equal(got, want) {
		t.Errorf("%s's GET %s lists %v, want %v, those of %v: %s", login, target, got, want, places, cutBody(body))
		return
	}
	if !slices.Contains(places, historyOnChild) || strings.HasPrefix(target, "/api/v2/") {
		return
	}
	key := h.asks[login][historyOnChild]
	if reviews {
		key = h.reviews[login][historyOnChild]
	}
	if row := rows[key]; row.Project != "PUBA" || row.Root != root {
		t.Errorf("%s's GET %s gives the row of PUBA-2 the project %q and the root %q, want PUBA and %s", login, target, row.Project, row.Root, root)
	}
}

// requireAnsweredAsMissing fails t unless login's GET of hidden, which names PRIV or PRIV-1,
// answers what the GET of missing, which names a project or an issue nobody holds, answers.
func (h historyWorld) requireAnsweredAsMissing(t *testing.T, login, hidden, missing string) {
	t.Helper()
	got := h.ok(t, login, http.MethodGet, hidden, nil, http.StatusOK).Body.String()
	want := h.ok(t, login, http.MethodGet, missing, nil, http.StatusOK).Body.String()
	if got != want {
		t.Errorf("%s's GET %s answers %s, want what GET %s answers: %s", login, hidden, cutBody(got), missing, cutBody(want))
	}
}

// TestAPersonsHistoryNamesNoReviewAnswerOrIssueOfAProjectTheyDoNotSee: bob, who sees PUBA alone,
// reads in GET /api/v1/me/reviews, /api/v1/me/answers and /api/v2/me/answers no review, answer,
// issue key, document or project of PRIV's, though he wrote one of each there while PRIV was
// public: each lists his row of PUBA-2 alone, whose root is PUBA-2, where his walk up its parent
// links ends, since he does not see PRIV-1; and a project filter of PRIV and a root filter of PRIV-1
// answer what a filter of a project and an issue nobody holds answers. alice, who sees PRIV, reads
// every row of hers, PUBA-2's root PRIV-1, and both filters' rows.
//
// Red on a build whose readMyReviews or readMyAnswers reads on the system store (as the owner,
// which no policy holds): bob's answer names PRIV, lists his rows of PRIV, and answers the
// filters with them. Red on a build whose historyRoot answers only an ancestor with no parent:
// bob's row of PUBA-2 has no root.
func TestAPersonsHistoryNamesNoReviewAnswerOrIssueOfAProjectTheyDoNotSee(t *testing.T) {
	t.Parallel()
	h := newHistoryWorld(t, true)
	h.ok(t, "bob", http.MethodGet, "/api/v1/issues/PRIV-1", nil, http.StatusNotFound)
	marks := h.hiddenMarks()
	for _, target := range []string{"/api/v1/me/reviews", "/api/v1/me/answers", "/api/v2/me/answers"} {
		body := h.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String()
		for _, mark := range marks {
			if strings.Contains(body, mark) {
				t.Errorf("bob's GET %s names %q, PRIV's or an object of PRIV's, which he does not see: %s", target, mark, cutBody(body))
				break
			}
		}
	}
	for _, reviews := range []bool{true, false} {
		route := "/api/v1/me/answers"
		if reviews {
			route = "/api/v1/me/reviews"
		}
		h.requireHistory(t, "bob", route, reviews, "PUBA-2", historyOnChild)
		h.requireHistory(t, "bob", route+"?root=PUBA-2", reviews, "PUBA-2", historyOnChild)
		h.requireAnsweredAsMissing(t, "bob", route+"?project=PRIV", route+"?project=NOPE")
		h.requireAnsweredAsMissing(t, "bob", route+"?root=PRIV-1", route+"?root=NOPE-1")

		h.requireHistory(t, "alice", route, reviews, "PRIV-1", historyPlaces...)
		h.requireHistory(t, "alice", route+"?root=PRIV-1", reviews, "PRIV-1", historyOnHidden, historyOnChild)
		h.requireHistory(t, "alice", route+"?project=PRIV", reviews, "", historyOnHidden, historyOnGuide)
	}
	h.requireHistory(t, "bob", "/api/v2/me/answers", false, "", historyOnChild)
	h.requireHistory(t, "alice", "/api/v2/me/answers", false, "", historyPlaces...)
}

// TestWithEveryProjectPublicAPersonsHistoryReadsEveryProject is the all-public control of
// TestAPersonsHistoryNamesNoReviewAnswerOrIssueOfAProjectTheyDoNotSee: with every project public
// bob reads every row of his, as on main: PUBA-2's root is PRIV-1, a root filter of PRIV-1 lists
// his rows of PRIV-1 and PUBA-2, and a project filter of PRIV his rows of PRIV-1 and the guide.
func TestWithEveryProjectPublicAPersonsHistoryReadsEveryProject(t *testing.T) {
	t.Parallel()
	h := newHistoryWorld(t, false)
	for _, reviews := range []bool{true, false} {
		route := "/api/v1/me/answers"
		if reviews {
			route = "/api/v1/me/reviews"
		}
		h.requireHistory(t, "bob", route, reviews, "PRIV-1", historyPlaces...)
		h.requireHistory(t, "bob", route+"?root=PRIV-1", reviews, "PRIV-1", historyOnHidden, historyOnChild)
		h.requireHistory(t, "bob", route+"?project=PRIV", reviews, "", historyOnHidden, historyOnGuide)
		h.requireHistory(t, "bob", route+"?root=PUBA-2", reviews, "PRIV-1", historyOnChild)
	}
	h.requireHistory(t, "bob", "/api/v2/me/answers", false, "", historyPlaces...)
}
