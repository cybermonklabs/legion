package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandDocEditTool = "dispatch_doc_edit"
	editSummary        = "Exports keep 30 days."
)

func (f blocksFixture) edit(t *testing.T, block int, before, after string) agentwire.PlanChange {
	t.Helper()
	return f.edits(t, map[string]string{"block": f.blocks[block], "before": before, "after": after})
}

func (f blocksFixture) edits(t *testing.T, edits ...map[string]string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: commandDocEditTool, Arguments: commandJSON(t, map[string]any{
		"issue": f.issue, "artifact": f.artifact, "summary": editSummary, "edits": edits,
	})}
}

func (f blocksFixture) versions(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1`, f.artifact).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f blocksFixture) upload(t *testing.T, content string) {
	t.Helper()
	requireCommandStatus(t, "Alice writes the spec", dispatchRequest(t, f.alice, http.MethodPost, "/api/v2/issues/"+f.issue+"/artifacts",
		map[string]string{"name": "spec.md", "content": content}, ""), http.StatusCreated)
}

func requireEditRow(t *testing.T, row goingplan.Row, title string, voids *goingplan.VoidedApproval) {
	t.Helper()
	var after goingplan.BlockEditsAfter
	if err := json.Unmarshal(row.After, &after); err != nil || after.Title != title || after.Summary != editSummary ||
		after.Project != commandWitnessProject || len(after.Edits) != 1 || after.Edits[0].Before != blocksBefore || after.Edits[0].After != blocksAfter {
		t.Fatalf("want an edit row %q with the summary and the one block %q -> %q, got %s (%v)", title, blocksBefore, blocksAfter, row.After, err)
	}
	if (after.VoidsApproval == nil) != (voids == nil) || voids != nil && *after.VoidsApproval != *voids {
		t.Fatalf("the row says it ends the approval %+v, want %+v: %s", after.VoidsApproval, voids, row.After)
	}
}

func requireOneUndoField(t *testing.T, res []byte, ok bool, message string) {
	t.Helper()
	var undo goingplan.Undo
	if err := json.Unmarshal(res, &undo); err != nil || len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 ||
		undo.Lines[0].Fields[0].Field != "document" || undo.Lines[0].Fields[0].OK != ok || !ok && undo.Lines[0].Fields[0].Message != message {
		t.Fatalf("want one document line, ok %t, saying %q; got %s (%v)", ok, message, res, err)
	}
}

func TestCommandBarEditsADocumentThatOnlyItsPersonUndoes(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.propose(t, "edit the spec directly: exports keep 30 days, not 7", f.edit(t, 1, blocksBefore, blocksAfter))
	plan := f.readPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != f.artifact || plan.Rows[0].Issue != f.issue {
		t.Fatalf("want one edit row on the spec of %s, got %+v", f.issue, plan.Rows)
	}
	requireEditRow(t, plan.Rows[0], "Edit the spec", nil)
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("a plan wrote the document before approval: %q", got)
	}
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	edited := strings.Replace(blocksDocument, blocksBefore, blocksAfter, 1)
	if got := f.text(t); got != edited {
		t.Fatalf("the approved edit did not write the chosen block alone: %q", got)
	}
	if posted := f.suggestions(t); len(posted) != 0 {
		t.Fatalf("a direct edit posted a suggestion: %+v", posted)
	}
	requireCommandStatus(t, "another person cannot undo", reverseCommand(f.bob, path), http.StatusNotFound)
	if got := f.text(t); got != edited {
		t.Fatalf("another person's Undo changed the document: %q", got)
	}
	res := reverseCommand(f.alice, path)
	requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), true, "")
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("Undo did not put the old text back: %q", got)
	}
	if read := f.readPlan(t, path); read.Rows[0].Result != "undone" {
		t.Fatalf("the plan does not show the row as undone: %+v", read.Rows[0])
	}
}

func TestCommandBarEditsAProjectDocumentThatOnlyItsPersonUndoes(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	createInteractionIssue(t, w.alice, commandWitnessProject, "Exports", "# Exports\n")
	uploaded := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/projects/"+commandWitnessProject+"/artifacts",
		map[string]string{"name": "export-runbook.md", "content": blocksDocument}, "")
	requireCommandStatus(t, "Alice writes a project document", uploaded, http.StatusCreated)
	id := decodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	f := blocksFixture{commandWitness: w, artifact: id, blocks: topLevelBlockIDs(t, w.alice, id)}
	path, client := f.propose(t, "edit the export runbook directly: exports keep 30 days, not 7", agentwire.PlanChange{Tool: commandDocEditTool,
		Arguments: commandJSON(t, map[string]any{"artifact": id, "summary": editSummary,
			"edits": []map[string]string{{"block": f.blocks[1], "before": blocksBefore, "after": blocksAfter}}})})
	plan := f.readPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != id || plan.Rows[0].Issue != "" {
		t.Fatalf("want one edit row on the project's document, got %+v", plan.Rows)
	}
	requireEditRow(t, plan.Rows[0], "Edit export-runbook.md", nil)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	edited := strings.Replace(blocksDocument, blocksBefore, blocksAfter, 1)
	if got := f.text(t); got != edited {
		t.Fatalf("the approved edit did not write the chosen block of the project's document alone: %q", got)
	}
	requireCommandStatus(t, "another person cannot undo", reverseCommand(f.bob, path), http.StatusNotFound)
	res := reverseCommand(f.alice, path)
	requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), true, "")
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("Undo did not put the old text of the project's document back: %q", got)
	}
}

func TestCommandBarUndoesAnEditOnlyWhileItsTextStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		later, after string
		ok           bool
	}{
		"someone changed the edited block": {later: blocksAfter, after: "Exports keep 60 days."},
		"someone changed another block":    {later: "A file holds at most 10,000 rows.", after: "A file holds at most 5,000 rows.", ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			path, client := f.propose(t, "edit the spec directly: exports keep 30 days, not 7", f.edit(t, 1, blocksBefore, blocksAfter))
			plan := f.readPlan(t, path)
			requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			edited := strings.Replace(blocksDocument, blocksBefore, blocksAfter, 1)
			changed := strings.Replace(edited, tc.later, tc.after, 1)
			f.upload(t, changed)
			res := reverseCommand(f.alice, path)
			requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireOneUndoField(t, res.Body.Bytes(), tc.ok, goingEditChanged)
			want := changed
			if tc.ok {
				want = strings.Replace(changed, blocksAfter, blocksBefore, 1)
			}
			if got := f.text(t); got != want {
				t.Fatalf("after Undo the document reads %q, want %q", got, want)
			}
		})
	}
}

func TestCommandBarSaysWhoseApprovalAnEditEnds(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	approved := reviewDocument(t, f.bob, f.artifact, "", "approved", "")
	voids := &goingplan.VoidedApproval{By: commandWitnessBob, Version: approved.Version}
	path, client := f.propose(t, "edit the spec directly: exports keep 30 days, not 7", f.edit(t, 1, blocksBefore, blocksAfter))
	plan := f.readPlan(t, path)
	requireEditRow(t, plan.Rows[0], "Edit the spec", voids)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	if got := f.text(t); got != strings.Replace(blocksDocument, blocksBefore, blocksAfter, 1) {
		t.Fatalf("the approved edit did not write the document: %q", got)
	}
}

func TestCommandBarStopsAnEditWhenTheDocumentIsApprovedAfterThePlan(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.propose(t, "edit the spec directly: exports keep 30 days, not 7", f.edit(t, 1, blocksBefore, blocksAfter))
	plan := f.readPlan(t, path)
	requireEditRow(t, plan.Rows[0], "Edit the spec", nil)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	approved := reviewDocument(t, f.bob, f.artifact, "", "approved", "")
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	requireAgentCode(t, err, agentwire.CodeRowWaits)
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("an edit wrote over an approval given after the plan: %q", got)
	}
	again := f.readPlan(t, path)
	if again.State != agentwire.StateWaiting || again.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want the plan and its row waiting for Alice again, got %+v", again)
	}
	requireEditRow(t, again.Rows[0], "Edit the spec", &goingplan.VoidedApproval{By: commandWitnessBob, Version: approved.Version})
}

func TestCommandBarStopsAnEditWhenTheDocumentIsApprovedWhileItsUploadWaits(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{testHooks: true, documentTestHooks: true})
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "CSV export keeps files", blocksDocument)
	f := blocksFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID, blocks: topLevelBlockIDs(t, w.alice, issue.PrimaryArtifactID)}
	path, client := f.propose(t, "edit the spec directly: exports keep 30 days, not 7", f.edit(t, 1, blocksBefore, blocksAfter))
	plan := f.readPlan(t, path)
	requireEditRow(t, plan.Rows[0], "Edit the spec", nil)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	pause := "/api/v1/artifacts/" + f.artifact + "/_test/write-pauses/after-read"
	requireCommandStatus(t, "arm the upload's pause", dispatchRequest(t, f.alice, http.MethodPut, pause, nil, ""), http.StatusNoContent)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	called := make(chan error, 1)
	go func() {
		_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		called <- err
	}()
	if parked := dispatchRequest(t, f.alice, http.MethodGet, pause+"?wait=20s", nil, ""); parked.Code != http.StatusOK || !decodeBody[writePauseState](t, parked).Parked {
		t.Fatalf("the edit's upload did not park: %d %s", parked.Code, parked.Body)
	}
	approved := reviewDocument(t, f.bob, f.artifact, "", "approved", "")
	requireCommandStatus(t, "release the upload", dispatchRequest(t, f.alice, http.MethodDelete, pause, nil, ""), http.StatusOK)
	requireAgentCode(t, testwait.Receive(t, "the edit's call", called), agentwire.CodeRowWaits)
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("an edit wrote over an approval given while its upload waited: %q", got)
	}
	again := f.readPlan(t, path)
	if again.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want the row waiting for Alice again, got %+v", again.Rows[0])
	}
	requireEditRow(t, again.Rows[0], "Edit the spec", &goingplan.VoidedApproval{By: commandWitnessBob, Version: approved.Version})
}

func TestCommandBarKeepsAListItEditedThatSomeoneChangedToOtherItems(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	const listed = "# Export service\n\n- Keep exports 7 days.\n- Keep one file.\n"
	f.upload(t, listed)
	f.blocks = topLevelBlockIDs(t, f.alice, f.artifact)
	path, client := f.propose(t, "edit the spec directly", f.edit(t, 1, "- Keep exports 7 days.\n- Keep one file.", "- Keep exports 30 days."))
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	f.upload(t, "# Export service\n\n- Keep exports 60 days.\n")
	later := f.text(t)
	res := reverseCommand(f.alice, path)
	requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), false, goingEditChanged)
	if got := f.text(t); got != later {
		t.Fatalf("Undo wrote over the list someone else changed: %q, want %q", got, later)
	}
}

func TestCommandBarUndoesTheBlocksItEditedAndNoOthers(t *testing.T) {
	t.Parallel()
	edited := strings.Replace(blocksDocument, blocksBefore, blocksAfter, 1)
	removed := strings.Replace(blocksDocument, blocksBefore+"\n\n", "", 1)
	for name, tc := range map[string]struct {
		after, later, want string
		ok                 bool
	}{
		"someone added a line to the edited block": {after: blocksAfter,
			later: strings.Replace(blocksDocument, blocksBefore, blocksAfter+"\nBob adds a condition.", 1)},
		"the edited block changed and another block says what it said": {after: blocksAfter,
			later: strings.Replace(blocksDocument, blocksBefore, "Exports keep 60 days.", 1) + "\n## Another service\n\n" + blocksAfter + "\n"},
		"another block says the same and the edited block stands": {after: blocksAfter, later: edited + "\n" + blocksAfter + "\n",
			want: blocksDocument + "\n" + blocksAfter + "\n", ok: true},
		"a removed block comes back":                  {later: removed, want: blocksDocument, ok: true},
		"someone wrote where the removed block stood": {later: strings.Replace(removed, "## Limits", "Exports keep 14 days.\n\n## Limits", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			path, client := f.propose(t, "edit the spec directly", f.edit(t, 1, blocksBefore, tc.after))
			plan := f.readPlan(t, path)
			requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			f.upload(t, tc.later)
			later := f.text(t)
			res := reverseCommand(f.alice, path)
			requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireOneUndoField(t, res.Body.Bytes(), tc.ok, goingEditChanged)
			want := later
			if tc.ok {
				want = tc.want
			}
			if got := f.text(t); got != want {
				t.Fatalf("after Undo the document reads %q, want %q", got, want)
			}
		})
	}
}

func TestCommandBarEditsSeveralPlacesOfADocumentInOneRowAndOneVersion(t *testing.T) {
	t.Parallel()
	const (
		tide   = "Keep the tide notice here."
		noted  = "Keep the tide notice in this spec."
		closed = "## Limits and holds"
	)
	for name, tc := range map[string]struct {
		later, want string
		ok          bool
	}{
		"both places stand":           {later: "", ok: true},
		"someone changed one of them": {later: "# Export service\n\n" + blocksAfter + "\n\n" + closed + "\n\nA file holds at most 10,000 rows.\n\nKeep no tide notice.\n"},
		"someone changed the other":   {later: "# Export service\n\nExports keep 60 days.\n\n" + closed + "\n\nA file holds at most 10,000 rows.\n\n" + noted + "\n"},
		"someone changed the text between": {later: "# Export service\n\n" + blocksAfter + "\n\n" + closed + "\n\nA file holds at most 50,000 rows.\n\n" + noted + "\n", ok: true,
			want: "# Export service\n\n" + blocksBefore + "\n\n## Limits\n\nA file holds at most 50,000 rows.\n\n" + tide + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			versions := f.versions(t)
			path, client := f.propose(t, "edit the spec directly", f.edits(t,
				map[string]string{"block": f.blocks[1], "before": blocksBefore, "after": blocksAfter},
				map[string]string{"block": f.blocks[2], "before": "## Limits", "after": closed},
				map[string]string{"block": f.blocks[4], "before": tide, "after": noted}))
			plan := f.readPlan(t, path)
			requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			edited := "# Export service\n\n" + blocksAfter + "\n\n" + closed + "\n\nA file holds at most 10,000 rows.\n\n" + noted + "\n"
			if got := f.text(t); got != edited {
				t.Fatalf("the edit of three places wrote %q, want %q", got, edited)
			}
			if wrote := f.versions(t) - versions; wrote != 1 {
				t.Fatalf("the edit of three places wrote %d versions, want one", wrote)
			}
			if tc.later != "" {
				f.upload(t, tc.later)
			}
			later := f.text(t)
			res := reverseCommand(f.alice, path)
			requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
			requireOneUndoField(t, res.Body.Bytes(), tc.ok, goingEditChanged)
			want := later
			switch {
			case tc.want != "":
				want = tc.want
			case tc.ok:
				want = blocksDocument
			}
			if got := f.text(t); got != want {
				t.Fatalf("after Undo the document reads %q, want %q", got, want)
			}
		})
	}
}

func TestCommandBarUndoesTwoRemovalsBesideOneBlock(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.propose(t, "edit the spec directly", f.edits(t,
		map[string]string{"block": f.blocks[0], "before": "# Export service", "after": ""},
		map[string]string{"block": f.blocks[2], "before": "## Limits", "after": ""}))
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	if got, want := f.text(t), "Exports keep 7 days.\n\nA file holds at most 10,000 rows.\n\nKeep the tide notice here.\n"; got != want {
		t.Fatalf("the edit wrote %q, want %q", got, want)
	}
	res := reverseCommand(f.alice, path)
	requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	requireOneUndoField(t, res.Body.Bytes(), true, "")
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("after Undo the document reads %q, want %q", got, blocksDocument)
	}
}

func TestCommandBarSaysWhyItWritesNoAskBlockIntoADocument(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "CSV export keeps files", blocksDocument)
	blocks := topLevelBlockIDs(t, w.alice, issue.PrimaryArtifactID)
	written := commandJSON(t, map[string]any{"parts": []map[string]any{{"id": "1", "summary": editSummary,
		"blocks": []map[string]string{{"id": blocks[1], "markdown": ":::ask{#q1 urgency=\"med\"}\nWhich one?\n\n- A\n- B\n:::"}}}}})
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:document", "direct"},
		picks: map[string]string{"document": issue.PrimaryArtifactID, "do:1": "change"}}, string(written))
	path := w.ask(t, goingRunInput{Words: "edit the spec directly: ask which one", Line: "do",
		Context: &goingContextInput{Path: "/issues/" + issue.Key + "/spec", Issue: issue.Key, Project: commandWitnessProject}})
	if run := w.reaches(t, path, "done"); run.Plan != nil {
		t.Fatalf("a direct edit holding an ask block made a plan: %+v", run.Plan)
	}
	if got, want := w.replies(t, path), "I write no ask block into a document, because an ask block there opens an ask to people."; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
}

func TestCommandBarRefusesADirectEditThatLeavesNoText(t *testing.T) {
	t.Parallel()
	const (
		tookText = "After that edit, spec.md would have no text, because the edit takes all its text out. A direct edit leaves some text in a document. Say what it should hold instead."
		noText   = "After that edit, spec.md would have no text. A direct edit leaves some text in a document. Say what it should hold instead."
		picture  = "![Export flow](https://example.com/export-flow.png)"
	)
	for name, tc := range map[string]struct{ document, left, want string }{
		"no block":                     {blocksDocument, "", tookText},
		"an empty heading":             {blocksDocument, "#", tookText},
		"an empty quote":               {blocksDocument, ">", tookText},
		"an empty code block":          {blocksDocument, "```\n```", tookText},
		"a picture moved, and no text": {picture + "\n", "![Export flow](https://example.com/export-flow-2.png)", noText},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createInteractionIssue(t, w.alice, commandWitnessProject, "CSV export keeps files", tc.document)
			f := blocksFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID}
			before := f.text(t)
			blocks := topLevelBlockIDs(t, w.alice, issue.PrimaryArtifactID)
			picks := map[string]string{"document": issue.PrimaryArtifactID}
			for index := range blocks {
				picks["do:"+strconv.Itoa(index)] = "remove"
			}
			kept := []map[string]string{}
			if tc.left != "" {
				picks["do:0"], kept = "change", []map[string]string{{"id": blocks[0], "markdown": tc.left}}
			}
			written := commandJSON(t, map[string]any{"parts": []map[string]any{{"id": "1", "summary": "This leaves no text.", "blocks": kept}}})
			startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:document", "direct"}, picks: picks}, string(written))
			path := w.ask(t, goingRunInput{Words: "edit the spec directly: take everything out", Line: "do",
				Context: &goingContextInput{Path: "/issues/" + issue.Key + "/spec", Issue: issue.Key, Project: commandWitnessProject}})
			run := testwait.Until(t, "the run to plan or answer", func() (goingRunWithPlan, bool) {
				run := decodeBody[goingRunWithPlan](t, dispatchRequest(t, w.alice, http.MethodGet, path, nil, ""))
				return run, run.State == "waiting" || run.State == "done" || run.State == "failed"
			})
			if run.State != "done" || run.Plan != nil {
				t.Fatalf("a direct edit that leaves %s ended %q with the plan %+v", name, run.State, run.Plan)
			}
			if got := w.replies(t, path); got != tc.want {
				t.Fatalf("reply = %q, want %q; the reply says the edit takes text out only when the document had text", got, tc.want)
			}
			if got := f.text(t); got != before {
				t.Fatalf("the refused edit changed the document from %q to %q", before, got)
			}
		})
	}
}
