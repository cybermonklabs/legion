package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandDocumentBefore      = "Harbour access.\n\nNorth gate opens at eight.\n\nSee the old ferry map.\n\nKeep the tide notice here.\n"
	commandDocumentAfter       = "Harbour access.\n\nSee the current ferry map.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n"
	commandDocumentQuote       = "North gate opens at eight. See the old ferry map."
	commandDocumentReplacement = "See the current ferry map.\n\nNorth gate opens at nine."
	commandDocumentRationale   = "Put the map before the opening time. Give the updated time and map."
	commandDocumentWords       = "Revise the spec so the current ferry map is before the north gate opening time, and change the time to nine."
	commandDocumentSummary     = "Place the current map before the new opening time"
	commandSuggestTool         = "dispatch_suggest"
	commandDocumentEditTool    = "dispatch_doc_edit"
)

type commandDocumentFixture struct {
	commandWitness
	issue, artifact string
	blocks          []documentPreconditionBlock
	writes          *commandWrites
}

type commandWrites struct {
	canonical   http.Handler
	replacement atomic.Pointer[http.HandlerFunc]
}

func (c *commandWrites) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if replacement := c.replacement.Load(); replacement != nil {
		replacement.ServeHTTP(w, r)
		return
	}
	c.canonical.ServeHTTP(w, r)
}

func (c *commandWrites) replace(handler http.HandlerFunc) {
	c.replacement.Store(&handler)
}

type commandDocumentState struct {
	markdown              string
	version, versionCount int
}

func newCommandDocument(t *testing.T) commandDocumentFixture {
	t.Helper()
	return seedCommandDocument(t, newHeaderCommandWitness(t))
}

func seedCommandDocument(t *testing.T, w commandWitness) commandDocumentFixture {
	t.Helper()
	return seedCommandText(t, w, commandDocumentBefore)
}

func seedCommandText(t *testing.T, w commandWitness, markdown string) commandDocumentFixture {
	t.Helper()
	writes := &commandWrites{canonical: w.server.goingWrites}
	w.server.goingWrites = http.NewServeMux()
	w.server.goingWrites.Handle("/", writes)
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "Harbour access plan", markdown)
	f := commandDocumentFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID, writes: writes}
	f.requireDocument(t, "seed", commandDocumentState{markdown, 1, 1})
	f.requireSuggestions(t, 0, 0)
	f.blocks = readDocumentPreconditionBlocks(t, w.alice, f.artifact)
	if len(f.blocks) < 4 || f.blocks[1].ID == f.blocks[2].ID || f.blocks[1].Token == f.blocks[2].Token {
		t.Fatalf("seed must expose at least four blocks with two distinct guarded targets: %+v", f.blocks)
	}
	return f
}

func (f commandDocumentFixture) document(t *testing.T) commandDocumentState {
	t.Helper()
	path := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact)
	res := dispatchRequest(t, f.alice, http.MethodGet, path+"?include=text", nil, "")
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
		where anchor->>'artifact_id' = $1 and anchor->>'quote' = $2 and suggestion is not null`,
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

func (f commandDocumentFixture) directEdit() map[string]any {
	return map[string]any{
		"ops": []map[string]string{
			{"op": "move", "block": f.blocks[2].ID, "before": "block:" + f.blocks[1].ID},
			{"op": "replace", "find": "See the old ferry map.", "with": "See the current ferry map."},
			{"op": "replace", "find": "North gate opens at eight.", "with": "North gate opens at nine."},
		},
		"precondition": map[string][]documentPreconditionBlock{"blocks": f.blocks[1:3]},
		"summary":      commandDocumentSummary,
	}
}

func (f commandDocumentFixture) suggestChange(t *testing.T) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]string{
		"issue": f.issue, "artifact": f.artifact, "quote": commandDocumentQuote,
		"replace_with": commandDocumentReplacement, "body": commandDocumentRationale,
	})}
}

func (f commandDocumentFixture) approveDocument(t *testing.T, words string, change agentwire.PlanChange, openBefore int) goingplan.Plan {
	t.Helper()
	before := f.document(t)
	path, client := f.propose(t, words, change)
	plan := f.readPlan(t, path)
	if plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 || plan.Rows[0].Tool != change.Tool || plan.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want one waiting %s row, got %+v", change.Tool, plan)
	}
	var preview struct {
		Diff string `json:"diff"`
	}
	if err := json.Unmarshal(plan.Rows[0].After, &preview); err != nil ||
		!strings.Contains(preview.Diff, "+See the current ferry map.\n") ||
		!strings.Contains(preview.Diff, "+North gate opens at nine.\n") ||
		strings.Index(preview.Diff, "+See the current ferry map.\n") > strings.Index(preview.Diff, "+North gate opens at nine.\n") {
		t.Fatalf("review must show the actual reordered document diff: %q (%v)", preview.Diff, err)
	}
	f.requireDocument(t, "before Approve", before)
	f.requireSuggestions(t, openBefore, openBefore)
	requireCommandStatus(t, "approve only the displayed doc row", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	f.requireDocument(t, "after Approve, before the leased worker runs", before)
	f.requireSuggestions(t, openBefore, openBefore)
	applyCommandRows(t, client, plan.Run, []int{0})
	return plan
}

func requireCommandDocumentEditResult(t *testing.T, result editArtifactResponse) {
	t.Helper()
	if result.Applied != 3 || !result.Changed || len(result.LostOps) != 0 || result.Version == nil || result.Version.Number != 2 ||
		!result.Version.Named || result.Version.Summary == nil || *result.Version.Summary != commandDocumentSummary {
		t.Fatalf("want one named version for the move and both replacements, got %+v", result)
	}
}

func (f commandDocumentFixture) postSuggestion(t *testing.T, quote, replacement string) string {
	t.Helper()
	tool, ok := goingtools.Lookup(commandSuggestTool)
	if !ok {
		t.Fatalf("%s is absent from the route inventory", commandSuggestTool)
	}
	for _, route := range tool.Routes {
		if route.Path["key"] != "issue" {
			continue
		}
		path := strings.ReplaceAll(route.Pattern, "{key}", f.issue)
		res := dispatchRequest(t, f.alice, route.Method, path, map[string]any{
			"body":       commandDocumentRationale,
			"anchor":     map[string]string{"artifact": f.artifact, "quote": quote},
			"suggestion": map[string]string{"replace_with": replacement},
		}, "")
		requireCommandStatus(t, "post a standard suggestion", res, http.StatusCreated)
		return decodeBody[model.Comment](t, res).ID
	}
	t.Fatalf("%s has no registered issue route", commandSuggestTool)
	return ""
}

// The two ordinary routes are independent positive controls for the fixture and
// targets. Running the direct edit in place of posting the suggestion produces
// the same final markdown but must break the before-Accept document equality.
func TestCommandDocumentRegisteredRouteControls(t *testing.T) {
	t.Parallel()
	t.Run("suggestion_and_accept", func(t *testing.T) {
		f := newCommandDocument(t)
		before := f.document(t)
		id := f.postSuggestion(t, commandDocumentQuote, commandDocumentReplacement)
		f.requireDocument(t, "standard suggestion before Accept", before)
		f.requireSuggestions(t, 1, 1)
		if got := f.requireOpenRevision(t); got != id {
			t.Fatalf("stored standard suggestion = %q, want %q", got, id)
		}
		f.accept(t, id)
		f.requireDocument(t, "standard suggestion after Accept", commandDocumentState{commandDocumentAfter, 2, 2})
		f.requireSuggestions(t, 1, 0)
	})
	t.Run("direct_edit_breaks_before_accept_equality", func(t *testing.T) {
		f := newCommandDocument(t)
		before := f.document(t)
		tool, ok := goingtools.Lookup(commandDocumentEditTool)
		if !ok || len(tool.Routes) != 1 {
			t.Fatalf("%s has no unique versioned document route: %+v", commandDocumentEditTool, tool.Routes)
		}
		route := tool.Routes[0]
		path := strings.ReplaceAll(route.Pattern, "{id}", f.artifact)
		res := dispatchRequest(t, f.alice, route.Method, path, f.directEdit(), "")
		requireCommandStatus(t, "apply direct versioned edit", res, http.StatusOK)
		requireCommandDocumentEditResult(t, decodeBody[editArtifactResponse](t, res))
		if got := f.document(t); got == before {
			t.Fatal("direct-edit control failed to break before-Accept equality")
		}
		f.requireDocument(t, "standard direct edit, without Accept", commandDocumentState{commandDocumentAfter, 2, 2})
		f.requireSuggestions(t, 0, 0)
	})
}

func TestCommandDocumentRevisionWaitsForAccept(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.document(t)
	f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	f.requireDocument(t, "after approved row, before Accept", before)
	f.requireSuggestions(t, 1, 1)
	f.accept(t, f.requireOpenRevision(t))
	f.requireDocument(t, "after Accept (map, gate, then untouched tide notice)", commandDocumentState{commandDocumentAfter, 2, 2})
	f.requireSuggestions(t, 1, 0)
}

func TestCommandDocumentExplicitDirectEditCreatesVersion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	args := f.directEdit()
	args["artifact"] = f.artifact
	plan := f.approveDocument(t, "Edit the spec directly. "+commandDocumentWords, agentwire.PlanChange{
		Tool: commandDocumentEditTool, Arguments: commandJSON(t, args),
	}, 0)
	f.requireDocument(t, "after approved direct edit, without Accept", commandDocumentState{commandDocumentAfter, 2, 2})
	f.requireSuggestions(t, 0, 0)
	landings, err := goingplan.Landings(t.Context(), f.db.Pool, plan.Run)
	if err != nil || len(landings) != 1 || landings[0].Row != 0 || landings[0].Answer.Status != http.StatusOK {
		t.Fatalf("want one successful direct-edit landing: %+v (%v)", landings, err)
	}
	var result editArtifactResponse
	if err := json.Unmarshal(landings[0].Answer.Body, &result); err != nil {
		t.Fatalf("decode the versioned edit response: %v", err)
	}
	requireCommandDocumentEditResult(t, result)
}

func TestCommandDocumentUndoRejectsOnlyItsOpenSuggestion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	before := f.document(t)
	unrelated := f.postSuggestion(t, "Keep the tide notice here.", "Keep the tide notice at the end.")
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 1)
	f.requireDocument(t, "after approved suggestion, before Undo", before)
	f.requireSuggestions(t, 2, 2)
	id := f.requireOpenRevision(t)
	if posted := f.readSuggestion(t, id); posted.Author.ID != commandWitnessAlice ||
		posted.Author.Act == nil || posted.Author.Act.Agent != model.ActAgentCommandBar || posted.Author.Act.Run != plan.Run {
		t.Fatalf("suggestion did not record person %q and command run %q: author=%q act=%+v",
			commandWitnessAlice, plan.Run, posted.Author.ID, posted.Author.Act)
	}
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	changed := dispatchRequest(t, f.bob, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	requireCommandStatus(t, "write a later version through the ordinary edit route", changed, http.StatusOK)
	later := commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), 2, 2}
	f.requireDocument(t, "after a later edit, before Undo", later)
	res := reverseCommand(f.alice, commandBarRuns+"/"+plan.Run)
	requireCommandStatus(t, "Undo the run with an open suggestion", res, http.StatusOK)
	if undo := decodeBody[goingplan.Undo](t, res); undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 {
		t.Fatalf("Undo did not account for the run's suggestion row: %s", res.Body)
	}
	f.requireDocument(t, "after Undo (later text and version survive)", later)
	f.requireSuggestions(t, 2, 1)
	if rejected := f.readSuggestion(t, id); rejected.Suggestion == nil || rejected.Suggestion.Accepted == nil ||
		*rejected.Suggestion.Accepted || !rejected.Resolved || rejected.ResolvedBy == nil ||
		rejected.ResolvedBy.ID != commandWitnessAlice || rejected.ResolvedBy.Act == nil ||
		rejected.ResolvedBy.Act.Agent != model.ActAgentCommandBar || rejected.ResolvedBy.Act.Run != plan.Run {
		t.Fatalf("Undo did not reject the run's open suggestion: %+v", rejected)
	}
	if other := f.readSuggestion(t, unrelated); other.Suggestion == nil || other.Suggestion.Accepted != nil || other.Resolved {
		t.Fatalf("Undo changed a suggestion not made by the run: %+v", other)
	}
}

func TestKeyedReversalChecksTheArtifactOfItsHeldSuggestion(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	path := commandBarRuns + "/" + plan.Run + "/reversal"
	send := func(key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, nil)
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		res := httptest.NewRecorder()
		f.alice.ServeHTTP(res, req)
		return res
	}
	const key = "reverse-visible-suggestion"
	first := send(key)
	requireCommandStatus(t, "Undo with the document still live", first, http.StatusOK)
	undo := decodeBody[goingplan.Undo](t, first)
	if undo.Run != plan.Run || len(undo.Lines) != 1 || undo.Lines[0].Row != 0 ||
		len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].Field != "suggestion" || !undo.Lines[0].Fields[0].OK {
		t.Fatalf("Undo did not return a successful suggestion reversal: %s", first.Body)
	}
	visibleReplay := send(key)
	requireCommandStatus(t, "replay while the document is live", visibleReplay, http.StatusOK)
	if !replayed(visibleReplay) || visibleReplay.Body.String() != first.Body.String() {
		t.Fatalf("same-key Undo did not replay the visible receipt: %s", visibleReplay.Body)
	}

	retireTestDocument(t, f.db, f.artifact)
	requireCommandStatus(t, "the containing issue is still visible",
		dispatchRequest(t, f.alice, http.MethodGet, "/api/v2/issues/"+f.issue, nil, ""), http.StatusOK)
	hiddenReplay := send(key)
	requireCommandStatus(t, "do not replay a receipt for a retired document", hiddenReplay, http.StatusNotFound)
	if replayed(hiddenReplay) {
		t.Fatalf("the refusal was marked as a successful replay: %s", hiddenReplay.Body)
	}
	fresh := send("reverse-retired-suggestion")
	requireCommandStatus(t, "omit a retired document from a fresh Undo receipt", fresh, http.StatusOK)
	if undo := decodeBody[goingplan.Undo](t, fresh); undo.Run != plan.Run || len(undo.Lines) != 0 {
		t.Fatalf("fresh Undo returned an effect for the retired document: %s", fresh.Body)
	}
}

func TestCommandDocumentChangedAfterApprovalDoesNotPost(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	path, client := f.propose(t, commandDocumentWords, f.suggestChange(t))
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "approve the original document plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	edited := dispatchRequest(t, f.alice, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."}},
	}, "")
	requireCommandStatus(t, "change the document before the worker starts", edited, http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	requireAgentCode(t, err, agentwire.CodeRowWaits)
	f.requireDocument(t, "after the stale worker's refusal", commandDocumentState{
		strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1), 2, 2,
	})
	f.requireSuggestions(t, 0, 0)
	next := f.readPlan(t, path)
	if next.State != agentwire.StateWaiting || next.Version == plan.Version {
		t.Fatalf("the changed document needs a fresh approval: %+v", next)
	}
}

func TestCommandDocumentWriteRaceRequiresFreshApproval(t *testing.T) {
	t.Parallel()
	f := seedCommandDocument(t, newCommandWitness(t))
	ctx := testwait.Context(t)

	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	var first sync.Once
	f.writes.replace(func(w http.ResponseWriter, r *http.Request) {
		first.Do(func() {
			close(entered)
			<-release
		})
		f.writes.canonical.ServeHTTP(w, r)
	})

	path, client := f.propose(t, commandDocumentWords, f.suggestChange(t))
	plan := f.readPlan(t, path)
	tick := commandTick{Row: 0, Tick: true}
	requireCommandStatus(t, "approve the original document plan", f.review(t, path, plan, tick), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	type callResult struct {
		answer agentwire.CallAnswer
		err    error
	}
	done := make(chan callResult, 1)
	go func() {
		answer, err := client.Call(ctx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		done <- callResult{answer, err}
	}()
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("worker answered before reaching the canonical write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	case <-ctx.Done():
		t.Fatalf("worker did not reach the canonical write: %v", ctx.Err())
	}

	const bobText = "Harbour access notice."
	editPath := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	edited := dispatchRequest(t, f.bob, http.MethodPost, editPath, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": bobText}},
	}, "")
	requireCommandStatus(t, "Bob edits outside the quote while the worker is held", edited, http.StatusOK)
	bobEdit := decodeBody[editArtifactResponse](t, edited)
	if bobEdit.Version == nil || bobEdit.Version.Number != 2 || len(bobEdit.Version.Authors) != 1 ||
		bobEdit.Version.Authors[0].ID != commandWitnessBob {
		t.Fatalf("want version 2 authored by Bob: %s", edited.Body)
	}
	documents := f.server.deps.Docs.(contentWriteRecorder).Service
	if token, err := documents.DocumentToken(ctx, f.artifact); err != nil || token == "" || token != bobEdit.Token {
		t.Fatalf("the token-only read did not detect Bob's actual edit: %q, want %q (%v)", token, bobEdit.Token, err)
	}
	resume()

	got := testwait.Receive(t, "the worker to answer after Bob's edit", done)
	later := commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", bobText, 1), 2, 2}
	f.requireDocument(t, "after the stale write attempt, only Bob's edit remains", later)
	f.requireSuggestions(t, 0, 0)
	landings, err := goingplan.Landings(t.Context(), f.db.Pool, plan.Run)
	if err != nil {
		t.Fatalf("read the stale row's landings: %v", err)
	}
	var refusal *agentwire.Error
	if !errors.As(got.err, &refusal) || refusal.Code != agentwire.CodeRowWaits || len(landings) != 0 {
		t.Fatalf("stale suggestion: want %s and no landing; got HTTP %d %s (%v), with %d landings",
			agentwire.CodeRowWaits, got.answer.Status, got.answer.Body, got.err, len(landings))
	}

	fresh := f.readPlan(t, path)
	if fresh.Run != plan.Run || fresh.Number != plan.Number || fresh.State != agentwire.StateWaiting ||
		fresh.Version == plan.Version || len(fresh.Rows) != 1 || fresh.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want a refreshed waiting version of the same plan: %+v", fresh)
	}
	var base goingDocumentBase
	if err := json.Unmarshal(fresh.Rows[0].Before, &base); err != nil ||
		base.Version != 2 || base.Token == "" || base.Token != bobEdit.Token {
		t.Fatalf("refreshed row did not show Bob's document version and token: %s (%v)", fresh.Rows[0].Before, err)
	}
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "command-document-race"})
	if err != nil || claim.Run != nil {
		t.Fatalf("worker claimed the run before fresh approval: %+v (%v)", claim.Run, err)
	}
	requireCommandStatus(t, "reject approval of the old plan version", f.review(t, path, plan, tick), http.StatusConflict)
	requireCommandStatus(t, "approve the refreshed plan", f.review(t, path, fresh, tick), http.StatusOK)
	applyCommandRows(t, client, run.ID, []int{0})
	f.requireDocument(t, "after fresh approval, before accepting the suggestion", later)
	f.requireSuggestions(t, 1, 1)
	f.accept(t, f.requireOpenRevision(t))
	f.requireDocument(t, "accepting the still-usable suggestion preserves Bob's edit", commandDocumentState{
		strings.Replace(commandDocumentAfter, "Harbour access.", bobText, 1), 3, 3,
	})
}

func TestCommandDocumentAcceptsSettlementOfTheReviewedText(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{commandSuggestTool, commandDocumentEditTool} {
		t.Run(tool, func(t *testing.T) {
			f := seedCommandDocument(t, newHeaderCommandWitnessWithOptions(t, testServerOptions{
				documentSocket: true, settle: pastTheRun,
			}))
			documents := f.server.deps.Docs.(contentWriteRecorder).Service
			peer := connectPeerAs(t, documents, f.artifact, commandWitnessBob)
			stored := storedUpdateCount(t, f.db, f.artifact)
			peer.edit(t, replaceFirstParagraph("Harbour access.", "Harbour access notice."))
			peer.barrier(t)
			awaitStoredUpdates(t, f.db, f.artifact, stored+1)
			live := strings.Replace(commandDocumentBefore, "Harbour access.", "Harbour access notice.", 1)
			f.requireDocument(t, "before review with Bob's edit still unsettled", commandDocumentState{live, 1, 1})

			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			f.writes.replace(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-release
				f.writes.canonical.ServeHTTP(w, r)
			})
			change := f.suggestChange(t)
			if tool == commandDocumentEditTool {
				args := f.directEdit()
				args["artifact"] = f.artifact
				change = agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, args)}
			}
			path, client := f.propose(t, commandDocumentWords, change)
			plan := f.readPlan(t, path)
			var reviewed goingDocumentBase
			if len(plan.Rows) != 1 || json.Unmarshal(plan.Rows[0].Before, &reviewed) != nil || reviewed.Version != 1 || reviewed.Token == "" {
				t.Fatalf("want a review of live text while version 1 is still latest: %+v", plan)
			}
			requireCommandStatus(t, "approve the live document", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := claimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			ctx := testwait.Context(t)
			type callResult struct {
				answer agentwire.CallAnswer
				err    error
			}
			done := make(chan callResult, 1)
			go func() {
				answer, err := client.Call(ctx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				done <- callResult{answer, err}
			}()
			select {
			case <-entered:
			case got := <-done:
				t.Fatalf("worker did not reach the write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
			case <-ctx.Done():
				t.Fatalf("worker did not reach the write: %v", ctx.Err())
			}
			settledVersion(t, f.alice, documents, f.artifact, 2)
			f.requireDocument(t, "settlement stores the same live text", commandDocumentState{live, 2, 2})
			_, _, token, err := documents.PreviewSuggestion(t.Context(), f.artifact, commandDocumentQuote, commandDocumentReplacement, nil)
			if err != nil || token != reviewed.Token {
				t.Fatalf("settlement changed the reviewed content token: %q, want %q (%v)", token, reviewed.Token, err)
			}
			resume()
			got := testwait.Receive(t, "the reviewed write after document settlement", done)
			if got.err != nil || got.answer.Status < 200 || got.answer.Status >= 300 {
				t.Fatalf("settlement alone refused the approved write: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
			}
			if tool == commandSuggestTool {
				f.requireSuggestions(t, 1, 1)
				f.requireDocument(t, "the suggestion leaves the reviewed text intact", commandDocumentState{live, 2, 2})
			} else {
				after := strings.Replace(commandDocumentAfter, "Harbour access.", "Harbour access notice.", 1)
				f.requireSuggestions(t, 0, 0)
				f.requireDocument(t, "the direct edit preserves Bob's edit", commandDocumentState{after, 3, 3})
			}
		})
	}
}

type commandStage string

const (
	commandProposal  commandStage = "proposal"
	commandReview    commandStage = "review"
	commandExecution commandStage = "execution"
)

type commandDocumentCall struct {
	commandDocumentFixture
	stage   commandStage
	run     string
	path    string
	plan    goingplan.Plan
	ticks   []commandTick
	client  agentwire.Client
	request agentwire.CallRequest
}

type commandDocumentAnswer struct {
	answer agentwire.CallAnswer
	err    error
	review *httptest.ResponseRecorder
}

func (f commandDocumentFixture) prepare(t *testing.T, stage commandStage, changes ...agentwire.PlanChange) commandDocumentCall {
	t.Helper()
	call := commandDocumentCall{commandDocumentFixture: f, stage: stage}
	if stage == commandProposal {
		created := dispatchRequest(t, f.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: commandDocumentWords}, "")
		requireCommandStatus(t, "start the document run", created, http.StatusCreated)
		call.run = decodeBody[struct{ ID string }](t, created).ID
		call.path = commandBarRuns + "/" + call.run
		call.client, call.request = e4Lease(t, f.server, call.run)
		call.request.Proposal = &agentwire.PlanProposal{Summary: commandDocumentWords, Changes: changes}
		return call
	}
	call.path, call.client = f.propose(t, commandDocumentWords, changes...)
	call.plan = f.readPlan(t, call.path)
	call.run = call.plan.Run
	rows := make([]int, len(changes))
	for i := range changes {
		rows[i] = i
		call.ticks = append(call.ticks, commandTick{Row: i, Tick: true})
	}
	if stage == commandReview {
		return call
	}
	requireCommandStatus(t, "approve the document plan", f.review(t, call.path, call.plan, call.ticks...), http.StatusOK)
	run, step := claimCommandRows(t, call.client, call.run, rows)
	row := run.Rows[0]
	call.request = agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	return call
}

func (c commandDocumentCall) send(t *testing.T, ctx context.Context) commandDocumentAnswer {
	if c.stage == commandReview {
		return commandDocumentAnswer{review: c.review(t, c.path, c.plan, c.ticks...)}
	}
	answer, err := c.client.Call(ctx, c.request)
	return commandDocumentAnswer{answer: answer, err: err}
}

func (c commandDocumentCall) start(t *testing.T, ctx context.Context) <-chan commandDocumentAnswer {
	done := make(chan commandDocumentAnswer, 1)
	go func() { done <- c.send(t, ctx) }()
	return done
}

func (c commandDocumentCall) landings(t *testing.T) []goingplan.Landing {
	t.Helper()
	landings, err := goingplan.Landings(t.Context(), c.db.Pool, c.run)
	if err != nil {
		t.Fatalf("read the run's landings: %v", err)
	}
	return landings
}

func (c commandDocumentCall) stop(t *testing.T) {
	t.Helper()
	requireCommandStatus(t, "Stop the run", dispatchRequest(t, c.alice, http.MethodPut, c.path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
}

func (c commandDocumentCall) replacePlanVersion(t *testing.T) {
	t.Helper()
	seedExec(t, c.db, "replace the plan's version", `update going_plans set version = 'changed-while-spelling' where run_id = $1::uuid`, c.run)
}

func (f commandDocumentFixture) documents() *docs.Service {
	return f.server.deps.Docs.(contentWriteRecorder).Service
}

func (f commandDocumentFixture) awaitSpellingWaiters(t *testing.T, count int, answered <-chan commandDocumentAnswer) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("%d document call(s) to queue for the occupied spelling place (the count waiting)", count), "a call", answered, func() (int, bool) {
		waiting := f.documents().SpellPlacesWaitingForTest()
		return waiting, waiting == count
	})
}

func (f commandDocumentFixture) editAsBob(t *testing.T, ops ...map[string]string) editArtifactResponse {
	t.Helper()
	path := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	edited := dispatchRequest(t, f.bob, http.MethodPost, path, map[string]any{"ops": ops}, "")
	requireCommandStatus(t, "Bob edits the document", edited, http.StatusOK)
	return decodeBody[editArtifactResponse](t, edited)
}

func (f commandDocumentFixture) directEditChange(t *testing.T) agentwire.PlanChange {
	t.Helper()
	args := f.directEdit()
	args["artifact"] = f.artifact
	return agentwire.PlanChange{Tool: commandDocumentEditTool, Arguments: commandJSON(t, args)}
}

func TestCommandDocumentSpellingWaitReleasesCommandLocks(t *testing.T) {
	t.Parallel()
	const crafted = "\n" + pmdoctest.RespelledTitledParagraph + "\n"
	for _, test := range []struct {
		name            string
		stage           commandStage
		directEdit      bool
		cookies         bool
		changedApproved bool
		during          func(commandDocumentCall, *testing.T)
		wantCode        string
	}{
		{name: "proposal", stage: commandProposal},
		{name: "review", stage: commandReview},
		{name: "execution", stage: commandExecution},
		{name: "execution_edit", stage: commandExecution, directEdit: true},
		{name: "proposal_stop", stage: commandProposal, during: commandDocumentCall.stop, wantCode: agentwire.CodeStaleLease},
		{name: "review_plan", stage: commandReview, during: commandDocumentCall.replacePlanVersion},
		{name: "execution_stop", stage: commandExecution, during: commandDocumentCall.stop, wantCode: agentwire.CodeStaleLease},
		{name: "execution_lease", stage: commandExecution, wantCode: agentwire.CodeStaleLease, during: func(c commandDocumentCall, t *testing.T) {
			seedExec(t, c.db, "expire the queued call's lease", `update going_runs set lease_ends_at = '-infinity' where id = $1::uuid`, c.run)
		}},
		{name: "execution_sign-in", stage: commandExecution, cookies: true, wantCode: agentwire.CodeGrantEnded, during: func(c commandDocumentCall, t *testing.T) {
			seedExec(t, c.db, "revoke the approver's sign-in", `update user_sessions set generation = generation + 1 where login = $1`, commandWitnessAlice)
		}},
		{name: "execution_plan", stage: commandExecution, wantCode: agentwire.CodeWriteNotApproved, during: func(c commandDocumentCall, t *testing.T) {
			seedExec(t, c.db, "withdraw the queued row's approval", `update going_plans set state = 'rejected', version = 'changed-while-spelling' where run_id = $1::uuid`, c.run)
		}},
		{name: "execution_hidden", stage: commandExecution, changedApproved: true, wantCode: agentwire.CodeRowWaits, during: func(c commandDocumentCall, t *testing.T) {
			retireTestDocument(t, c.db, c.artifact)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := testServerOptions{settle: pastTheRun}
			var w commandWitness
			if test.cookies {
				options.store = storetest.Open(t)
				w = newCookieCommandWitness(t, options)
			} else {
				w = newHeaderCommandWitnessWithOptions(t, options)
			}
			f := seedCommandText(t, w, commandDocumentBefore+crafted)
			ctx := testwait.Context(t)
			change := f.suggestChange(t)
			if test.directEdit {
				change = f.directEditChange(t)
			}
			call := f.prepare(t, test.stage, change)
			if test.changedApproved {
				f.editAsBob(t, map[string]string{"op": "replace", "find": "Harbour access.", "with": "Harbour access notice."})
			}
			before := f.document(t)
			testwait.Until(t, "all fixture statements to release their connections", func() (int32, bool) {
				acquired := f.db.Pool.Stat().AcquiredConns()
				return acquired, acquired == 0
			})
			_, _, previewToken, err := f.documents().PreviewSuggestion(ctx, f.artifact, commandDocumentQuote, commandDocumentReplacement, nil)
			if err != nil || previewToken == "" {
				t.Fatalf("read the document's preview token: %q (%v)", previewToken, err)
			}
			resume := f.holdSpellingPlace(t, ctx)
			defer resume()
			if token, err := f.documents().DocumentToken(ctx, f.artifact); err != nil || token != previewToken {
				t.Fatalf("read the unchanged token while all spelling places are occupied: %q, want %q (%v)", token, previewToken, err)
			}
			done := call.start(t, ctx)
			f.awaitSpellingWaiters(t, 1, done)
			if acquired := f.db.Pool.Stat().AcquiredConns(); acquired != 0 {
				t.Errorf("%s holds %d pooled connections while waiting for spelling, want none", test.stage, acquired)
			}
			probe, err := f.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if err := probe.QueryRow(ctx, `select id::text from going_runs where id = $1::uuid for no key update nowait`, call.run).Scan(&id); err != nil {
				t.Errorf("%s retains the run lock while waiting for spelling: %v", test.stage, err)
			}
			_ = probe.Rollback(ctx)
			var unlocked bool
			if err := f.db.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, call.run).Scan(&unlocked); err != nil || !unlocked {
				t.Errorf("%s retains the command-write lock while waiting for spelling: free=%t (%v)", test.stage, unlocked, err)
			}
			if test.during != nil {
				test.during(call, t)
			}
			resume()
			got := testwait.Receive(t, "the document request to finish after spelling is available", done)
			switch {
			case test.during != nil:
				if test.stage == commandReview {
					requireCommandStatus(t, "reject the changed plan after the spelling wait", got.review, http.StatusConflict)
				} else {
					requireAgentCode(t, got.err, test.wantCode)
				}
				if landings := call.landings(t); len(landings) != 0 {
					t.Fatalf("a stale queued request recorded a landing: %+v", landings)
				}
			case test.stage == commandReview:
				requireCommandStatus(t, "review after the spelling wait", got.review, http.StatusOK)
			case got.err != nil || got.answer.Status < 200 || got.answer.Status >= 300:
				t.Fatalf("%s after spelling wait: HTTP %d %s (%v)", test.stage, got.answer.Status, got.answer.Body, got.err)
			}
			if test.directEdit {
				f.requireSuggestions(t, 0, 0)
				f.requireDocument(t, "the approved direct edit stores one new version", commandDocumentState{commandDocumentAfter + crafted, 2, 2})
				return
			}
			if !test.changedApproved {
				reader := f
				if test.cookies {
					reader.alice = f.bob
				}
				reader.requireDocument(t, "a proposal, approval or unaccepted suggestion leaves the document intact", before)
			}
			open := 0
			if test.stage == commandExecution && test.during == nil {
				open = 1
			}
			f.requireSuggestions(t, open, open)
		})
	}
}

func (f commandDocumentFixture) holdSpellingPlace(t *testing.T, ctx context.Context) func() {
	t.Helper()
	documents := f.documents()
	documents.SetSpellPlacesForTest(1, time.Hour)
	held, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	done := make(chan error, 1)
	var previewErr error
	go func() {
		done <- documents.SpellingTries(ctx, func(ctx context.Context) {
			_, _, _, previewErr = documents.PreviewSuggestion(ctx, f.artifact, "Harbour access", "Harbour entry", nil)
		}, func(context.Context) {
			close(held)
			<-release
		})
	}()
	testwait.Receive(t, "the synthetic request to hold the only spelling place", held)
	if previewErr != nil {
		t.Fatalf("the synthetic request took no spelling place: %v", previewErr)
	}
	return sync.OnceFunc(func() {
		resume()
		if err := testwait.Receive(t, "the synthetic spelling holder to finish", done); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCommandDocumentUnchangedApprovedRowRunsWithoutASpellingPlace(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	call := f.prepare(t, commandExecution, f.suggestChange(t))
	ctx := testwait.Context(t)
	resume := f.holdSpellingPlace(t, ctx)
	defer resume()
	got := call.send(t, ctx)
	if got.err != nil || got.answer.Status != http.StatusCreated {
		t.Fatalf("the approved suggestion on an unchanged plain document needed the occupied place: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	f.requireSuggestions(t, 1, 1)
}

func TestCommandDocumentRefusedPreviewYieldsToTheRunsState(t *testing.T) {
	t.Parallel()
	const notice = "Keep the tide notice here."
	for _, test := range []struct {
		name       string
		stage      commandStage
		during     func(commandDocumentCall, *testing.T)
		wantCode   string
		wantStatus int
	}{
		{name: "proposal", stage: commandProposal, wantCode: agentwire.CodeCallRefused},
		{name: "proposal_stopped", stage: commandProposal, during: commandDocumentCall.stop, wantCode: agentwire.CodeStaleLease},
		{name: "proposal_saved", stage: commandProposal, wantStatus: http.StatusOK, during: func(c commandDocumentCall, t *testing.T) {
			if saved := c.send(t, t.Context()); saved.err != nil || saved.answer.Status != http.StatusOK {
				t.Fatalf("an identical call did not save the plan: HTTP %d %s (%v)", saved.answer.Status, saved.answer.Body, saved.err)
			}
		}},
		{name: "review", stage: commandReview, wantStatus: http.StatusBadRequest},
		{name: "review_replaced", stage: commandReview, during: commandDocumentCall.replacePlanVersion, wantStatus: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newCommandDocument(t)
			call := f.prepare(t, test.stage, f.suggestChange(t), agentwire.PlanChange{Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]string{
				"issue": f.issue, "artifact": f.artifact, "quote": notice, "replace_with": "Keep the tide notice at the gate.", "body": commandDocumentRationale,
			})})
			ctx := testwait.Context(t)
			resume := f.holdSpellingPlace(t, ctx)
			defer resume()
			done := call.start(t, ctx)
			f.awaitSpellingWaiters(t, 1, done)
			f.documents().SetSpellPlacesForTest(1, time.Hour)
			if test.during != nil {
				test.during(call, t)
			}
			f.editAsBob(t, map[string]string{"op": "replace", "find": notice, "with": "The tide notice moved."})
			resume()
			got := testwait.Receive(t, "the call whose second preview is refused", done)
			switch {
			case test.stage == commandReview:
				requireCommandStatus(t, "review whose second preview is refused", got.review, test.wantStatus)
			case test.wantCode != "":
				requireAgentCode(t, got.err, test.wantCode)
			default:
				replay := call.send(t, ctx)
				if got.err != nil || got.answer.Status != test.wantStatus || replay.err != nil || string(got.answer.Body) != string(replay.answer.Body) {
					t.Fatalf("the refused preview hid the saved plan: HTTP %d %s (%v), want %s (%v)",
						got.answer.Status, got.answer.Body, got.err, replay.answer.Body, replay.err)
				}
			}
		})
	}
}

func TestConcurrentCommandDocumentCallsReplayOneLanding(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{settle: pastTheRun})
	f := seedCommandText(t, w, commandDocumentBefore+"\n"+pmdoctest.RespelledTitledParagraph+"\n")
	before := f.document(t)
	call := f.prepare(t, commandExecution, f.suggestChange(t))
	ctx := testwait.Context(t)
	resume := f.holdSpellingPlace(t, ctx)
	defer resume()
	one, other := call.start(t, ctx), call.start(t, ctx)
	f.awaitSpellingWaiters(t, 2, one)
	resume()
	first := testwait.Receive(t, "one copy's answer", one)
	second := testwait.Receive(t, "the other copy's answer", other)
	if first.err != nil || second.err != nil || first.answer.Status != http.StatusCreated ||
		second.answer.Status != first.answer.Status || string(second.answer.Body) != string(first.answer.Body) {
		t.Fatalf("concurrent copies did not replay one successful answer: %+v (%v), %+v (%v)", first.answer, first.err, second.answer, second.err)
	}
	landings := call.landings(t)
	if len(landings) != 1 || landings[0].Step != call.request.Step || landings[0].Call != call.request.Call {
		t.Fatalf("concurrent copies recorded more than their exact call: %+v", landings)
	}
	call.request.Call++
	requireAgentCode(t, call.send(t, ctx).err, agentwire.CodeWriteNotApproved)
	f.requireSuggestions(t, 1, 1)
	f.requireDocument(t, "duplicate and mismatched-key calls leave the document intact", before)
}

func TestConcurrentCommandDocumentCallChecksVisibilityOfTheSavedAnswer(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	call := f.prepare(t, commandExecution, f.directEditChange(t))
	ctx := testwait.Context(t)
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	hold := make(chan struct{}, 1)
	hold <- struct{}{}
	f.writes.replace(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hold:
			close(entered)
			<-release
		default:
		}
		f.writes.canonical.ServeHTTP(w, r)
	})
	held := call.start(t, ctx)
	testwait.Receive(t, "one copy to reach the write route", entered)
	if landed := call.send(t, ctx); landed.err != nil || landed.answer.Status != http.StatusOK {
		t.Fatalf("the other copy did not land the edit: HTTP %d %s (%v)", landed.answer.Status, landed.answer.Body, landed.err)
	}
	retireTestDocument(t, f.db, f.artifact)
	resume()
	got := testwait.Receive(t, "the held copy after its document was retired", held)
	if got.err == nil {
		t.Fatalf("the held copy returned the saved answer of a retired document: HTTP %d %s", got.answer.Status, got.answer.Body)
	}
	requireAgentCode(t, got.err, agentwire.CodeWriteNotApproved)
	if landings := call.landings(t); len(landings) != 1 || landings[0].Answer.Status != http.StatusOK {
		t.Fatalf("the held copy changed the one landing: %+v", landings)
	}
}

func TestConcurrentCommandDocumentCallLeavesARowItsEditQueueRefuses(t *testing.T) {
	t.Parallel()
	const beyondTheQueue = 64
	f := newCommandDocument(t)
	call := f.prepare(t, commandExecution, f.directEditChange(t))
	ctx := testwait.Context(t)
	letTurnGo, err := f.documents().AcquireConditionalEdit(ctx, f.artifact)
	if err != nil {
		t.Fatalf("hold the document's edit turn: %v", err)
	}
	letTurnGo = sync.OnceFunc(letTurnGo)
	defer letTurnGo()
	queued := call.start(t, ctx)
	testwait.UntilPolling(t, 5*time.Millisecond, "one copy to queue behind the held turn (the edits queued)", func() (int, bool) {
		var edits int
		if err := f.db.Pool.QueryRow(ctx, `select coalesce(sum(queued), 0)::int from doc_conditional_edit_queue where artifact_id = $1`, f.artifact).Scan(&edits); err != nil {
			t.Fatalf("read the document's edit queue: %v", err)
		}
		return edits, edits == 2
	})
	filling, cancel := context.WithCancel(ctx)
	defer cancel()
	left := make(chan error, beyondTheQueue)
	for range beyondTheQueue {
		go func() {
			release, err := f.documents().AcquireConditionalEdit(filling, f.artifact)
			if err == nil {
				release()
			}
			left <- err
		}()
	}
	if err := testwait.Receive(t, "an edit refused by the full queue", left); !errors.Is(err, docs.ErrPreconditionBusy) {
		t.Fatalf("the first edit to leave the queue = %v, want the queue full", err)
	}
	refused := call.send(t, ctx)
	if refused.err == nil {
		t.Errorf("the refused copy answered HTTP %d %s, want no outcome while the row can still run", refused.answer.Status, refused.answer.Body)
	} else {
		requireAgentCode(t, refused.err, agentwire.CodeCallFailed)
	}
	if landings := call.landings(t); len(landings) != 0 {
		t.Errorf("the full queue ended the row: %+v", landings)
	}
	cancel()
	for range beyondTheQueue - 1 {
		testwait.Receive(t, "the other edits to leave the queue", left)
	}
	letTurnGo()
	if got := testwait.Receive(t, "the queued copy after its turn came", queued); got.err != nil || got.answer.Status != http.StatusOK {
		t.Fatalf("the queued copy did not land the approved edit: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	f.requireDocument(t, "the queued copy stores one new version", commandDocumentState{commandDocumentAfter, 2, 2})
}

func TestCommandRowKeepsItsApprovalWhenTheRouteAsksForARetry(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	call := f.prepare(t, commandExecution, f.suggestChange(t))
	ctx := testwait.Context(t)
	refusals := make(chan apicode.Code, 1)
	f.writes.replace(func(w http.ResponseWriter, r *http.Request) {
		select {
		case code := <-refusals:
			writeError(w, r, code, "nothing was written; try again")
		default:
			f.writes.canonical.ServeHTTP(w, r)
		}
	})
	for _, code := range []apicode.Code{
		apicode.ClaimContended, apicode.DocNewerContent, apicode.EditQueueFull,
		apicode.ParentContended, apicode.RankContended, apicode.RouteChanged,
	} {
		refusals <- code
		got := call.send(t, ctx)
		if landings := call.landings(t); got.err == nil || len(landings) != 0 {
			t.Fatalf("%s ended the row: HTTP %d %s (%v), landings %+v", code.Name(), got.answer.Status, got.answer.Body, got.err, landings)
		}
		requireAgentCode(t, got.err, agentwire.CodeCallFailed)
	}
	if got := call.send(t, ctx); got.err != nil || got.answer.Status != http.StatusCreated {
		t.Fatalf("the same call did not land once the route took it: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	f.requireSuggestions(t, 1, 1)
}

func TestCommandDocumentPreviewRevalidatesAfterTakingRunLock(t *testing.T) {
	t.Parallel()
	const (
		notice    = "Keep the tide notice here."
		equal     = "Harbour access.\n\n" + notice + "\n\nNorth gate opens at eight.\n\n" + notice + "\n"
		addition  = "Ask the harbour office."
		newAccess = "Harbour access notice."
	)
	for _, test := range []struct {
		name, seed string
		change     func(commandDocumentFixture, *testing.T) agentwire.PlanChange
		land       func(commandDocumentFixture, *testing.T) editArtifactResponse
		sameToken  bool
		want       commandDocumentState
		proposed   string
	}{
		{
			name: "text", seed: commandDocumentBefore, change: commandDocumentFixture.suggestChange,
			land: func(f commandDocumentFixture, t *testing.T) editArtifactResponse {
				return f.editAsBob(t, map[string]string{"op": "replace", "find": "Harbour access.", "with": newAccess})
			},
			want:     commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", newAccess, 1), 2, 2},
			proposed: strings.Replace(commandDocumentAfter, "Harbour access.", newAccess, 1),
		},
		{
			name: "equal_blocks", seed: equal,
			change: func(f commandDocumentFixture, t *testing.T) agentwire.PlanChange {
				return agentwire.PlanChange{Tool: commandDocumentEditTool, Arguments: commandJSON(t, map[string]any{
					"artifact": f.artifact, "summary": commandDocumentSummary,
					"ops":          []map[string]string{{"op": "insert", "after": "block:" + f.blocks[1].ID, "markdown": addition}},
					"precondition": map[string][]documentPreconditionBlock{"blocks": f.blocks[1:2]},
				})}
			},
			land: func(f commandDocumentFixture, t *testing.T) editArtifactResponse {
				f.editAsBob(t, map[string]string{"op": "move", "block": f.blocks[3].ID, "before": "block:" + f.blocks[1].ID})
				return f.editAsBob(t, map[string]string{"op": "move", "block": f.blocks[1].ID, "after": "block:" + f.blocks[2].ID})
			},
			sameToken: true,
			want:      commandDocumentState{equal, 3, 3},
			proposed:  equal + "\n" + addition + "\n",
		},
	} {
		for _, stage := range []commandStage{commandProposal, commandReview} {
			t.Run(test.name+"_"+string(stage), func(t *testing.T) {
				f := seedCommandText(t, newHeaderCommandWitness(t), test.seed)
				ctx := testwait.Context(t)
				call := f.prepare(t, stage, test.change(f, t))
				token, err := f.documents().DocumentToken(ctx, f.artifact)
				if err != nil {
					t.Fatal(err)
				}
				resume := f.holdSpellingPlace(t, ctx)
				defer resume()
				done := call.start(t, ctx)
				f.awaitSpellingWaiters(t, 1, done)
				releaseRun := holdLock(t, f.db, `select 1 from going_runs where id = $1::uuid for no key update`, call.run)
				defer releaseRun()
				resume()
				awaitLockWaiters(t, f.db, 1)
				landed := test.land(f, t)
				if (landed.Token == token) != test.sameToken {
					t.Fatalf("the document's token went from %q to %q; want it kept: %t", token, landed.Token, test.sameToken)
				}
				releaseRun()
				got := testwait.Receive(t, "the request to recompute after the document changed", done)
				if stage == commandReview {
					requireCommandStatus(t, "refresh rather than approve the stale document", got.review, http.StatusOK)
				} else if got.err != nil || got.answer.Status != http.StatusOK {
					t.Fatalf("proposal after a single document change: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
				}
				current := f.readPlan(t, call.path)
				var base goingDocumentBase
				var shown struct {
					Diff string `json:"diff"`
				}
				if current.State != agentwire.StateWaiting || len(current.Rows) != 1 ||
					json.Unmarshal(current.Rows[0].Before, &base) != nil || json.Unmarshal(current.Rows[0].After, &shown) != nil ||
					base.Version != test.want.version || base.Token != landed.Token {
					t.Fatalf("the saved plan reused the stale preview: %+v", current)
				}
				if want := text.UnifiedDiff(test.want.markdown, test.proposed); shown.Diff != want {
					t.Fatalf("the plan pairs version %d with the diff\n%s\nwant\n%s", base.Version, shown.Diff, want)
				}
				f.requireSuggestions(t, 0, 0)
				f.requireDocument(t, "only Bob's actual edits are stored", test.want)
			})
		}
	}
}
