package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	commandDocumentBefore      = "Harbour access.\n\nNorth gate opens at eight.\n\nSee the old ferry map.\n\nKeep the tide notice here.\n"
	commandDocumentAfter       = "Harbour access.\n\nSee the current ferry map.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n"
	commandDocumentQuote       = "North gate opens at eight. See the old ferry map."
	commandDocumentReplacement = "See the current ferry map.\n\nNorth gate opens at nine."
	commandDocumentRationale   = "Put the map before the opening time. Give the updated time and map."
	commandDocumentWords       = "Suggest that the current ferry map comes before the north gate opening time, and that the time is nine."
)

type commandDocumentFixture struct {
	commandWitness
	issue, artifact string
}

type commandDocumentState struct {
	markdown              string
	version, versionCount int
}

func newCommandDocument(t *testing.T) commandDocumentFixture {
	t.Helper()
	w := newHeaderCommandWitness(t)
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "Harbour access plan", commandDocumentBefore)
	f := commandDocumentFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID}
	f.requireDocument(t, "seed", commandDocumentState{commandDocumentBefore, 1, 1})
	f.requireSuggestions(t, 0, 0)
	return f
}

func (f commandDocumentFixture) document(t *testing.T) commandDocumentState {
	t.Helper()
	res := dispatchRequest(t, f.alice, http.MethodGet, "/api/v2/artifacts/"+f.artifact+"?include=text", nil, "")
	requireCommandStatus(t, "read live spec and its version history count", res, http.StatusOK)
	got := decodeBody[artifactV2](t, res)
	if got.ID != f.artifact || got.Markdown == nil || got.LatestVersion == nil || got.VersionCount < 1 {
		t.Fatalf("read did not find the seeded versioned spec: %s", res.Body)
	}
	return commandDocumentState{*got.Markdown, *got.LatestVersion, got.VersionCount}
}

func (f commandDocumentFixture) requireDocument(t *testing.T, stage string, want commandDocumentState) {
	t.Helper()
	if got := f.document(t); got != want {
		t.Fatalf("%s: spec markdown = %q, latest version = %d, versions = %d; want %q, %d, %d",
			stage, got.markdown, got.version, got.versionCount, want.markdown, want.version, want.versionCount)
	}
}

func (f commandDocumentFixture) requireSuggestions(t *testing.T, wantTotal, wantOpen int) {
	t.Helper()
	var total, open int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where not resolved and suggestion->>'accepted' is null and deleted_at is null)
		from comments where suggestion is not null and
		(issue_key = $1 or artifact_id::text = $2 or anchor->>'artifact_id' = $2)`, f.issue, f.artifact).
		Scan(&total, &open); err != nil {
		t.Fatalf("count stored suggestions: %v", err)
	}
	if total != wantTotal || open != wantOpen {
		t.Fatalf("spec has %d stored suggestions (%d open), want %d (%d open)", total, open, wantTotal, wantOpen)
	}
}

func (f commandDocumentFixture) readSuggestion(t *testing.T, id string) model.Comment {
	t.Helper()
	res := dispatchRequest(t, f.alice, http.MethodGet, "/api/v1/comments/"+id, nil, "")
	requireCommandStatus(t, "read stored suggestion", res, http.StatusOK)
	return decodeBody[struct{ Comment model.Comment }](t, res).Comment
}

func (f commandDocumentFixture) requireOpenRevision(t *testing.T) string {
	t.Helper()
	var id string
	if err := f.db.Pool.QueryRow(t.Context(), `select id::text from comments
		where anchor->>'artifact_id' = $1 and anchor->>'quote' = $2 and suggestion is not null and deleted_at is null`,
		f.artifact, commandDocumentQuote).Scan(&id); err != nil {
		t.Fatalf("find the suggestion on both target blocks: %v", err)
	}
	got := f.readSuggestion(t, id)
	if got.ID != id || got.Anchor == nil || got.Anchor.ArtifactID != f.artifact || got.Anchor.Orphaned ||
		got.Suggestion == nil || got.Suggestion.ReplaceWith != commandDocumentReplacement || got.Resolved || got.Suggestion.Accepted != nil {
		t.Fatalf("want a live, open replacement on the seeded spec, got %+v", got)
	}
	return id
}

func (f commandDocumentFixture) accept(t *testing.T, id string) {
	t.Helper()
	res := dispatchRequest(t, f.alice, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]string{"state": "accepted"}, "")
	requireCommandStatus(t, "Accept the open suggestion", res, http.StatusOK)
	got := f.readSuggestion(t, id)
	if got.Suggestion == nil || got.Suggestion.Accepted == nil || !*got.Suggestion.Accepted || !got.Resolved {
		t.Fatalf("Accept did not settle the suggestion: %+v", got)
	}
}

func (f commandDocumentFixture) suggestion(quote, replacement string) map[string]any {
	return map[string]any{
		"body":       commandDocumentRationale,
		"anchor":     map[string]string{"artifact": f.artifact, "quote": quote},
		"suggestion": map[string]string{"replace_with": replacement},
	}
}

func (f commandDocumentFixture) approveSuggestion(t *testing.T, openBefore int) goingplan.Plan {
	t.Helper()
	before := f.document(t)
	change := commandCall(t, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", f.suggestion(commandDocumentQuote, commandDocumentReplacement))
	path, client := f.propose(t, commandDocumentWords, change)
	plan := f.readPlan(t, path)
	if plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 || plan.Rows[0].Class != "call" || !plan.Rows[0].Undoable ||
		plan.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want one waiting undoable call row, got %+v", plan)
	}
	f.requireDocument(t, "before Approve", before)
	f.requireSuggestions(t, openBefore, openBefore)
	requireCommandStatus(t, "approve the suggestion row", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	f.requireDocument(t, "after Approve, before the leased worker runs", before)
	f.requireSuggestions(t, openBefore, openBefore)
	applyCommandRows(t, client, plan.Run, []int{0})
	return plan
}

func TestACommandBarSuggestionLeavesTheDocumentUntilAccept(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.document(t)
	f.approveSuggestion(t, 0)
	f.requireDocument(t, "after the approved row, before Accept", before)
	f.requireSuggestions(t, 1, 1)
	f.accept(t, f.requireOpenRevision(t))
	f.requireDocument(t, "after Accept (map, gate, then untouched tide notice)", commandDocumentState{commandDocumentAfter, 2, 2})
	f.requireSuggestions(t, 1, 0)
}

func TestACommandBarSuggestionsUndoTakesOutItsSuggestionAlone(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.document(t)
	posted := dispatchRequest(t, f.alice, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments",
		f.suggestion("Keep the tide notice here.", "Keep the tide notice at the end."), "")
	requireCommandStatus(t, "post a suggestion outside the bar", posted, http.StatusCreated)
	unrelated := decodeBody[model.Comment](t, posted).ID
	plan := f.approveSuggestion(t, 1)
	f.requireDocument(t, "after the approved suggestion, before Undo", before)
	f.requireSuggestions(t, 2, 2)
	id := f.requireOpenRevision(t)
	if made := f.readSuggestion(t, id); made.Author.ID != commandWitnessAlice ||
		made.Author.Act == nil || made.Author.Act.Agent != model.ActAgentCommandBar || made.Author.Act.Run != plan.Run {
		t.Fatalf("the suggestion did not record person %q and command run %q: author=%q act=%+v",
			commandWitnessAlice, plan.Run, made.Author.ID, made.Author.Act)
	}
	changed := dispatchRequest(t, f.bob, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	requireCommandStatus(t, "write a later version through the ordinary edit route", changed, http.StatusOK)
	later := commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), 2, 2}
	f.requireDocument(t, "after a later edit, before Undo", later)
	res := reverseCommand(f.alice, commandBarRuns+"/"+plan.Run)
	requireCommandStatus(t, "Undo the run with an open suggestion", res, http.StatusOK)
	undo := decodeBody[goingplan.Undo](t, res)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 || len(undo.Lines[0].Fields) == 0 {
		t.Fatalf("Undo did not account for the run's suggestion row: %s", res.Body)
	}
	for _, field := range undo.Lines[0].Fields {
		if !field.OK {
			t.Fatalf("Undo did not take out the run's suggestion: %s", res.Body)
		}
	}
	f.requireDocument(t, "after Undo (later text and version survive)", later)
	f.requireSuggestions(t, 2, 1)
	var deleted bool
	if err := f.db.Pool.QueryRow(t.Context(), `select deleted_at is not null from comments where id = $1::uuid`, id).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("Undo left the run's suggestion in place (deleted %t, %v)", deleted, err)
	}
	if other := f.readSuggestion(t, unrelated); other.Suggestion == nil || other.Suggestion.Accepted != nil || other.Resolved || other.DeletedAt != nil {
		t.Fatalf("Undo changed a suggestion the run did not make: %+v", other)
	}
}
