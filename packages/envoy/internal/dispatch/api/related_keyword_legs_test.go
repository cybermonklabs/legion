package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheRelatedChecksKeywordLegMatchesSearchItemsAndNotTheItemsOwnColumn: the check's keyword
// leg matches an item by its row of search_items, the index the search items worker keeps after
// each write commits (relatedKeywordMatches), and never by the item's own search column, which a
// trigger keeps inside the write. Two issues of one project are written and taken by the worker,
// and then each one's row of search_items is rewritten under it, with no queue row left to take
// it back: the first's row holds the text's one rare word, which its own column does not; the
// second's own column holds the word, which its row no longer does. The check of that word offers
// the first alone. A leg that reads the items' own columns offers the second alone.
func TestTheRelatedChecksKeywordLegMatchesSearchItemsAndNotTheItemsOwnColumn(t *testing.T) {
	t.Parallel()
	const word = "Zorblaxian"
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "SITEMS")
	keys := seedRelatedTitles(t, database, "SITEMS", []string{
		"Harbour lantern rota", word + " harbour lantern rota", "Quarry ledger audit", "Orchard crate weights",
	})
	indexed, stale := keys[0], keys[1]
	drainSearchItems(t, t.Context(), database)
	seedExec(t, database, "the first issue's row of search_items, holding the word its own column does not", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, indexed, word+" harbour lantern rota")
	seedExec(t, database, "the second issue's row of search_items, without the word its own column holds", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, stale, "Harbour lantern rota")

	suggestions := awaitRelatedCheck(t, directServer(deps),
		relatedInput{project: "SITEMS", text: word, viewer: fixedRelatedViewer(everyProjectViewer)})
	if got := relatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{indexed}) {
		t.Fatalf("the check of %q offers %v (%+v), want %s alone: its row of search_items holds the word, and %s's own column alone holds it",
			word, got, suggestions, indexed, stale)
	}
}

// TestTheRelatedChecksKeywordMatchReadsAStatusCommentAsItsReaderReadsIt: the check's keyword match
// matches a status comment by the words of its reader's projection of it, not by its stored words,
// as search does (relatedKeywordCoordination, searchBM25ReadSQL). The comment, on a BRK issue,
// names a PRIV issue on a line that alone holds one rare word, and a BRK issue on a line that alone
// holds another. For a reader of BRK who may not read PRIV, the match offers the comment for the
// BRK line's word and not for the PRIV line's. The control is the same match with the exclusion
// of the stored words removed: it offers the comment for the PRIV line's word, so the exclusion is
// what keeps that word from matching.
func TestTheRelatedChecksKeywordMatchReadsAStatusCommentAsItsReaderReadsIt(t *testing.T) {
	t.Parallel()
	const privateWord, visibleWord = "quillfrond", "zarvex"
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	visible := rig.issue(t, brokerTestProject, "Child in the same project", nil)
	comment := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done` (`include_children`)\n"+
		"- "+visible+" moved from `"+visibleWord+"` to `done` (`include_children`)")
	rig.makePrivate(t)
	drainSearchItems(t, t.Context(), rig.database)
	viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}
	terms := func(word string) relatedTerms {
		return relatedTerms{TSQuery: "'" + word + "'", Terms: []relatedTerm{{Lexeme: word, IDF: 1}}}
	}
	offered := func(matches relatedMatches) bool {
		for index, id := range matches.ids {
			if matches.kinds[index] == "comment" && id == comment {
				return true
			}
		}
		return false
	}
	match := func(word string) relatedMatches {
		t.Helper()
		matches, err := relatedMatchKeywords(t.Context(), rig.database.Pool, brokerTestProject, viewer, terms(word), nil)
		if err != nil {
			t.Fatalf("match %q: %v", word, err)
		}
		return matches
	}
	if !offered(match(visibleWord)) {
		t.Errorf("the match of %q does not offer the status comment %s, whose projection holds it", visibleWord, comment)
	}
	if offered(match(privateWord)) {
		t.Errorf("the match of %q offers the status comment %s by a word of the line that names %s, which the reader may not read", privateWord, comment, hidden)
	}

	unexcluded := strings.Replace(relatedKeywordMatchesQuery, relatedRawStatusCommentExclusion, "", 1)
	if unexcluded == relatedKeywordMatchesQuery {
		t.Fatal("the match holds no exclusion of a status comment's stored words to remove")
	}
	rows, err := rig.database.Pool.Query(t.Context(), unexcluded, relatedMatchArguments(brokerTestProject, viewer, terms(privateWord))...)
	if err != nil {
		t.Fatalf("match %q with the exclusion removed: %v", privateWord, err)
	}
	defer rows.Close()
	var control relatedMatches
	for rows.Next() {
		var (
			kind, id string
			issueKey *string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &issueKey, &written, &rank); err != nil {
			t.Fatal(err)
		}
		control.kinds, control.ids = append(control.kinds, kind), append(control.ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !offered(control) {
		t.Errorf("with the exclusion removed the match of %q does not offer the status comment %s: the fixture does not reach the exclusion", privateWord, comment)
	}
}

// TestTheRelatedCheckOffersAStatusCommentInItsReadersText: the snippet of an offered status comment
// is cut from its reader's projection of it, as search's is (searchPresentTexts), where the check
// has a route of its own and where a create runs it. The comment names an issue of PRIV on the line
// below the one that holds the check's word. A token of BRK alone is offered the comment with
// neither that issue's key nor the status that its line gives. The control is the owner of PRIV,
// whose snippet of the same comment holds both.
func TestTheRelatedCheckOffersAStatusCommentInItsReadersText(t *testing.T) {
	t.Parallel()
	const privateWord, visibleWord = "quillfrond", "zarvex"
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	visible := rig.issue(t, brokerTestProject, "Child in the same project", nil)
	comment := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+visible+" moved from `"+visibleWord+"` to `done`\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done`")
	rig.makePrivate(t)
	drainSearchItems(t, t.Context(), rig.database)
	withoutHighlight := strings.NewReplacer("<mark>", "", "</mark>", "")
	for _, reader := range []struct {
		name string
		send func(path string, body any) *httptest.ResponseRecorder
		sees bool
	}{
		{"the owner of PRIV", func(path string, body any) *httptest.ResponseRecorder {
			return rig.asPerson(t, http.MethodPost, path, body)
		}, true},
		{"a token of BRK alone", func(path string, body any) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodPost, path, body)
		}, false},
	} {
		checked := decodeBody[displaymodel.Suggestions](t, wantStatus(t, reader.name+" checks a text", reader.send(
			"/api/v1/projects/"+brokerTestProject+"/related", map[string]any{"text": visibleWord, "keywords_only": true}), http.StatusOK))
		created := createdSuggestions(t, wantStatus(t, reader.name+" files an issue", reader.send(
			"/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "Notes on " + visibleWord, "force": true}), http.StatusCreated))
		for way, suggestions := range map[string]displaymodel.Suggestions{"the check's route": checked, "a create": created} {
			at := slices.IndexFunc(suggestions.Related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == comment })
			if at < 0 {
				t.Errorf("%s, %s: the check of %q offers %+v, not the status comment %s", reader.name, way, visibleWord, suggestions.Related, comment)
				continue
			}
			snippet := withoutHighlight.Replace(suggestions.Related[at].Snippet)
			if !strings.Contains(snippet, visibleWord) {
				t.Errorf("%s, %s: the snippet %q lacks the word that matched", reader.name, way, snippet)
			}
			for _, private := range []string{hidden, privateWord} {
				if strings.Contains(snippet, private) != reader.sees {
					t.Errorf("%s, %s: the snippet %q holds %q: %t, want %t", reader.name, way, snippet, private, !reader.sees, reader.sees)
				}
			}
		}
	}
}

// TestARelatedCheckOffersNothingDeletedAfterItsMatch: a comment, a message or a document that is
// deleted between the check's match and its meaning stage is in no offer. The same check before the
// delete offers it, the control. The clock is held, so the meaning stage's answer is the check's.
func TestARelatedCheckOffersNothingDeletedAfterItsMatch(t *testing.T) {
	t.Parallel()
	const text = "The quillowbrook ledger drifted."
	for _, kind := range []struct {
		name   string
		write  func(t *testing.T, handler http.Handler, issue string) string
		remove string
	}{
		{"comment", func(t *testing.T, handler http.Handler, issue string) string {
			return createThreadComment(t, handler, issue, map[string]any{"body": text}, "alice").ID
		}, `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`},
		{"message", func(t *testing.T, handler http.Handler, issue string) string {
			return createIssueMessage(t, handler, issue, map[string]any{"body": text}, "alice").ID
		}, `update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`},
		{"document", func(t *testing.T, handler http.Handler, issue string) string {
			return uploadIssueDocument(t, handler, issue, "drift.md", text+"\n").ID
		}, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			hook := &betweenTheStagesReads{acted: make(chan struct{})}
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
				tracer: hook, embedder: &fakeEmbedder{}, clock: clocktest.Held(),
			})
			issue := createInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
			id := kind.write(t, handler, issue.Key)
			offered := func(what string) bool {
				t.Helper()
				made := decodeBody[displaymodel.Suggestions](t, wantStatus(t, what, dispatchRequest(t, handler, http.MethodPost,
					"/api/v1/projects/HOME/related", map[string]any{"title": "Quillowbrook ledger"}, "alice"), http.StatusOK))
				if made.Search != relatedMeaningAndKeywords {
					t.Fatalf("%s searched by %q, want %q: the meaning stage reads after the match", what, made.Search, relatedMeaningAndKeywords)
				}
				return slices.ContainsFunc(made.Related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == id })
			}
			if !offered("control: the check before the delete") {
				t.Fatalf("control: the check does not offer the %s %s", kind.name, id)
			}
			var removeErr error
			hook.act = func() { _, removeErr = database.Pool.Exec(context.Background(), kind.remove, id) }
			awaitQuietDatabase(t, database, false)
			hook.armed.Store(true)
			still := offered("the check during which the " + kind.name + " is deleted")
			select {
			case <-hook.acted:
			default:
				t.Fatalf("the check sent no match, so the %s was not deleted after it", kind.name)
			}
			if removeErr != nil {
				t.Fatalf("delete the %s: %v", kind.name, removeErr)
			}
			if still {
				t.Errorf("the check offers the %s %s, deleted after its match", kind.name, id)
			}
		})
	}
}

// TestARelatedCheckOffersNoStatusCommentByALineHiddenAfterItsMatch: the check of a word that only
// the PRIV line of a status comment holds matches the comment, and the reader loses PRIV before the
// meaning stage, which then offers the comment by no word that the reader may not read. The same
// check before that offers it, the control.
func TestARelatedCheckOffersNoStatusCommentByALineHiddenAfterItsMatch(t *testing.T) {
	t.Parallel()
	const privateWord = "quillfrond"
	hook := &betweenTheStagesReads{acted: make(chan struct{})}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook, embedder: &fakeEmbedder{}, clock: clocktest.Held()})
	seedSnapshotReader(t, rig.database)
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	comment := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done` (`include_children`)")
	offered := func(what string) bool {
		t.Helper()
		response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v2/projects/"+brokerTestProject+"/related-searches",
			map[string]any{"title": privateWord}, "", ""), snapshotReader))
		made := decodeBody[displaymodel.Suggestions](t, wantStatus(t, what, response, http.StatusOK))
		if made.Search != relatedMeaningAndKeywords {
			t.Fatalf("%s searched by %q, want %q: the meaning stage reads after the match", what, made.Search, relatedMeaningAndKeywords)
		}
		return slices.ContainsFunc(made.Related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == comment })
	}
	if !offered("control: the check while " + snapshotReader + " reads " + privateTestProject) {
		t.Fatalf("control: the check of %q does not offer the status comment %s", privateWord, comment)
	}
	var takeErr error
	hook.act = func() { takeErr = takeProject(rig.database, rig.deps.Events, privateTestProject) }
	awaitQuietDatabase(t, rig.database, false)
	hook.armed.Store(true)
	still := offered("the check during which " + snapshotReader + " loses " + privateTestProject)
	hook.requireActed(t, "the check of "+privateWord, &takeErr)
	if still {
		t.Errorf("the check offers the status comment %s by %q, a word of the line that names %s, which the reader may no longer read", comment, privateWord, hidden)
	}
}
