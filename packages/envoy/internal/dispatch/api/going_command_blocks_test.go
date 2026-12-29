package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	blocksDocument = "# Export service\n\nExports keep 7 days.\n\n## Limits\n\nA file holds at most 10,000 rows.\n\nKeep the tide notice here.\n"
	blocksBefore   = "Exports keep 7 days."
	blocksAfter    = "Exports keep 30 days."
	blocksSummary  = "I suggest keeping exports for 30 days instead of 7."
	blocksWords    = "in the spec, say exports keep 30 days, not 7"
)

type blocksFixture struct {
	commandWitness
	issue, artifact string
	blocks          []string
}

func seedBlocks(t *testing.T) blocksFixture {
	t.Helper()
	w := newHeaderCommandWitness(t)
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "CSV export keeps files", blocksDocument)
	return blocksFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID,
		blocks: topLevelBlockIDs(t, w.alice, issue.PrimaryArtifactID)}
}

func topLevelBlockIDs(t *testing.T, caller http.Handler, artifact string) []string {
	t.Helper()
	res := dispatchRequest(t, caller, http.MethodGet, "/api/v2/artifacts/"+url.PathEscape(artifact)+"?include=text,blocks", nil, "")
	requireCommandStatus(t, "read the document's blocks", res, http.StatusOK)
	read := decodeBody[artifactV2](t, res)
	if read.Blocks == nil {
		t.Fatalf("the document has no blocks: %s", res.Body)
	}
	var ids []string
	end := 0
	for _, block := range *read.Blocks {
		if block.From >= end {
			ids, end = append(ids, block.ID), block.To
		}
	}
	return ids
}

func (f blocksFixture) text(t *testing.T) string {
	t.Helper()
	res := dispatchRequest(t, f.alice, http.MethodGet, "/api/v2/artifacts/"+f.artifact+"?include=text", nil, "")
	requireCommandStatus(t, "read the document", res, http.StatusOK)
	return *decodeBody[artifactV2](t, res).Markdown
}

func (f blocksFixture) suggest(t *testing.T, before string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]any{
		"issue": f.issue, "artifact": f.artifact, "body": blocksSummary,
		"edits": []map[string]string{{"block": f.blocks[1], "before": before, "after": blocksAfter}},
	})}
}

func (f blocksFixture) suggestions(t *testing.T) []model.Comment {
	t.Helper()
	rows, err := f.db.Pool.Query(t.Context(), `select id::text from comments
		where suggestion is not null and anchor->>'artifact_id' = $1 order by created_at`, f.artifact)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	comments := make([]model.Comment, len(ids))
	for at, id := range ids {
		res := dispatchRequest(t, f.alice, http.MethodGet, "/api/v1/comments/"+id, nil, "")
		requireCommandStatus(t, "read the suggestion", res, http.StatusOK)
		comments[at] = decodeBody[struct{ Comment model.Comment }](t, res).Comment
	}
	return comments
}

func (f blocksFixture) approveAndApply(t *testing.T) (string, goingplan.Plan) {
	t.Helper()
	path, client := f.propose(t, blocksWords, f.suggest(t, blocksBefore))
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	return path, plan
}

func requireBlocksAfter(t *testing.T, row goingplan.Row, before string) {
	t.Helper()
	requireBlocksAfterOn(t, row, before, "Suggest a change to the spec", commandWitnessProject)
}

func requireBlocksAfterOn(t *testing.T, row goingplan.Row, before, title, project string) {
	t.Helper()
	var after goingplan.BlockEditsAfter
	if err := json.Unmarshal(row.After, &after); err != nil || after.Title != title || after.Project != project ||
		after.Summary != blocksSummary || len(after.Edits) != 1 || after.Edits[0].Before != before || after.Edits[0].After != blocksAfter {
		t.Fatalf("want the title, the summary and the one block %q -> %q, got %s (%v)", before, blocksAfter, row.After, err)
	}
}

func TestCommandBarSuggestsBlockEditsThatOnlyItsPersonApprovesAndUndoes(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.propose(t, blocksWords, f.suggest(t, blocksBefore))
	plan := f.readPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "document" || plan.Rows[0].Item != f.artifact || plan.Rows[0].Issue != f.issue {
		t.Fatalf("want one document row on the spec of %s, got %+v", f.issue, plan.Rows)
	}
	requireBlocksAfter(t, plan.Rows[0], blocksBefore)
	var base goingDocumentBase
	if err := json.Unmarshal(plan.Rows[0].Before, &base); err != nil || base.Token == "" || base.Version != 1 {
		t.Fatalf("the row does not hold the document's version and token: %s (%v)", plan.Rows[0].Before, err)
	}

	review := map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}}}
	refused := dispatchRequest(t, f.bob, http.MethodPut, path+"/plan-review", review, "")
	requireCommandStatus(t, "another person cannot approve", refused, http.StatusNotFound)
	if read := dispatchRequest(t, f.bob, http.MethodGet, path+"/plan", nil, ""); read.Code != http.StatusNotFound ||
		bytes.Contains(read.Body.Bytes(), []byte(blocksBefore)) || bytes.Contains(refused.Body.Bytes(), []byte(blocksBefore)) {
		t.Fatalf("another person read the plan: HTTP %d %s", read.Code, read.Body)
	}
	if again := f.readPlan(t, path); again.State != agentwire.StateWaiting || again.Version != plan.Version {
		t.Fatalf("another person's approval changed the plan: %+v", again)
	}

	requireCommandStatus(t, "Alice approves her plan", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("an approved suggestion wrote the document: %q", got)
	}
	posted := f.suggestions(t)
	if len(posted) != 1 || posted[0].Anchor == nil || posted[0].Anchor.Quote != blocksBefore || posted[0].Suggestion == nil ||
		posted[0].Suggestion.ReplaceWith != blocksAfter || posted[0].Body != blocksSummary || posted[0].Resolved ||
		posted[0].Author.ID != commandWitnessAlice || posted[0].Author.Act == nil || posted[0].Author.Act.Run != plan.Run {
		t.Fatalf("want one open suggestion by Alice's run on the chosen block, got %+v", posted)
	}

	requireCommandStatus(t, "another person cannot undo", reverseCommand(f.bob, path), http.StatusNotFound)
	if open := f.suggestions(t); open[0].Resolved {
		t.Fatal("another person's Undo rejected the suggestion")
	}
	res := reverseCommand(f.alice, path)
	requireCommandStatus(t, "Alice undoes the run", res, http.StatusOK)
	undo := decodeBody[goingplan.Undo](t, res)
	if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || !undo.Lines[0].Fields[0].OK || undo.Lines[0].Fields[0].Field != "suggestion" {
		t.Fatalf("Undo did not take back the open suggestion: %s", res.Body)
	}
	if rejected := f.suggestions(t); len(rejected) != 1 || !rejected[0].Resolved || rejected[0].Suggestion.Accepted == nil || *rejected[0].Suggestion.Accepted {
		t.Fatalf("Undo did not reject the suggestion: %+v", rejected)
	}
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("Undo changed the document: %q", got)
	}
	if read := f.readPlan(t, path); read.Rows[0].Result != "undone" || read.Rows[0].Reason != "" {
		t.Fatalf("the plan does not show the row as undone: %+v", read.Rows[0])
	}
}

func TestCommandBarKeepsAnAcceptedBlockSuggestionAndSaysWhy(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, _ := f.approveAndApply(t)
	posted := f.suggestions(t)
	requireCommandStatus(t, "Alice accepts the suggestion", dispatchRequest(t, f.alice, http.MethodPut,
		"/api/v2/comments/"+posted[0].ID+"/state", map[string]string{"state": "accepted"}, ""), http.StatusOK)
	accepted := strings.Replace(blocksDocument, blocksBefore, blocksAfter, 1)
	if got := f.text(t); got != accepted {
		t.Fatalf("Accept did not write the chosen block: %q", got)
	}
	res := reverseCommand(f.alice, path)
	requireCommandStatus(t, "Undo after Accept", res, http.StatusOK)
	const kept = "kept; the suggestion was accepted"
	undo := decodeBody[goingplan.Undo](t, res)
	if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 || undo.Lines[0].Fields[0].OK || undo.Lines[0].Fields[0].Message != kept {
		t.Fatalf("Undo must keep the accepted suggestion and say why: %s", res.Body)
	}
	if got := f.text(t); got != accepted {
		t.Fatalf("Undo changed the accepted document: %q", got)
	}
	if read := f.readPlan(t, path); read.Rows[0].Result != "" || read.Rows[0].Reason != kept {
		t.Fatalf("the plan row does not say why the suggestion was kept: %+v", read.Rows[0])
	}
}

func TestCommandBarRefusesBlockEditsThatDoNotMatchTheDocument(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	for _, test := range []struct {
		name  string
		edits []map[string]string
		says  string
	}{
		{"a before that is not the block", []map[string]string{{"block": f.blocks[1], "before": "Exports keep 9 days.", "after": blocksAfter}},
			"is not as the plan read it"},
		{"blocks apart", []map[string]string{
			{"block": f.blocks[1], "before": blocksBefore, "after": blocksAfter},
			{"block": f.blocks[3], "before": "A file holds at most 10,000 rows.", "after": "A file holds 5 rows."},
		}, "adjacent"},
		{"an unknown block", []map[string]string{{"block": "not-a-block", "before": blocksBefore, "after": blocksAfter}},
			"not a top-level block"},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			created := dispatchRequest(t, f.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: blocksWords}, "")
			requireCommandStatus(t, "start a run", created, http.StatusCreated)
			client, request := e4Lease(t, f.server, decodeBody[struct{ ID string }](t, created).ID)
			request.Proposal = &agentwire.PlanProposal{Summary: blocksWords, Changes: []agentwire.PlanChange{{
				Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]any{"issue": f.issue, "artifact": f.artifact, "edits": test.edits}),
			}}}
			_, err := client.Call(t.Context(), request)
			requireAgentCode(t, err, agentwire.CodeCallRefused)
			if !strings.Contains(err.Error(), test.says) {
				t.Fatalf("refusal %q does not say %q", err, test.says)
			}
		})
	}
	if posted := f.suggestions(t); len(posted) != 0 || f.text(t) != blocksDocument {
		t.Fatalf("a refused plan wrote: %+v", posted)
	}
}

func TestCommandBarMakesEverySuggestionOfOnePlanOnOneDocument(t *testing.T) {
	t.Parallel()
	const limitBefore, limitAfter = "A file holds at most 10,000 rows.", "A file holds at most 5,000 rows."
	for _, test := range []struct {
		name    string
		between func(t *testing.T, f blocksFixture)
		posted  int
	}{
		{"nobody_else_writes", func(*testing.T, blocksFixture) {}, 2},
		{"Bob_writes_between_them", func(t *testing.T, f blocksFixture) {
			requireCommandStatus(t, "Bob edits another block", dispatchRequest(t, f.bob, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Keep the tide notice here.", "with": "Keep the tide notice there."}}}, ""),
				http.StatusOK)
		}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			second := agentwire.PlanChange{Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]any{
				"issue": f.issue, "artifact": f.artifact, "body": "I suggest files of at most 5,000 rows.",
				"edits": []map[string]string{{"block": f.blocks[3], "before": limitBefore, "after": limitAfter}},
			})}
			path, client := f.propose(t, "keep exports 30 days and limit files to 5,000 rows", f.suggest(t, blocksBefore), second)
			plan := f.readPlan(t, path)
			requireCommandStatus(t, "Alice approves both rows", f.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}),
				http.StatusOK)
			run, step := claimCommandRows(t, client, plan.Run, []int{0, 1})
			call := func(at int) error {
				row := run.Rows[at]
				result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
					Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
				if err != nil {
					return err
				}
				body := commandJSON(t, map[string]any{
					"call":   map[string]any{"tool": row.Tool, "arguments": row.Arguments},
					"result": fmt.Sprintf("step %d, call 1: status %d\n%s", step, result.Status, result.Body),
				})
				if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Kind: agentwire.StepTool, Body: body}); err != nil {
					t.Fatalf("save the result of row %d: %v", at, err)
				}
				step++
				return nil
			}
			if err := call(0); err != nil {
				t.Fatalf("the first suggestion: %v", err)
			}
			test.between(t, f)
			err := call(1)
			switch {
			case test.posted == 2 && err != nil:
				t.Fatalf("the second suggestion stopped after the first one of the same plan: %v", err)
			case test.posted == 1:
				requireAgentCode(t, err, agentwire.CodeRowWaits)
			}
			if got := len(f.suggestions(t)); got != test.posted {
				t.Fatalf("the document holds %d suggestions, want %d", got, test.posted)
			}
		})
	}
}

func TestCommandBarShowsAChangedBlockAgainBeforeItSuggests(t *testing.T) {
	t.Parallel()
	f := seedBlocks(t)
	path, client := f.propose(t, blocksWords, f.suggest(t, blocksBefore))
	plan := f.readPlan(t, path)
	requireCommandStatus(t, "Alice approves", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	const bobs = "Exports keep 14 days."
	edited := dispatchRequest(t, f.bob, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": blocksBefore, "with": bobs}},
	}, "")
	requireCommandStatus(t, "Bob edits the chosen block", edited, http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	requireAgentCode(t, err, agentwire.CodeRowWaits)
	if posted := f.suggestions(t); len(posted) != 0 {
		t.Fatalf("a row approved on the old text posted: %+v", posted)
	}
	fresh := f.readPlan(t, path)
	if fresh.State != agentwire.StateWaiting || fresh.Version == plan.Version || fresh.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want the plan back with the person, got %+v", fresh)
	}
	requireBlocksAfter(t, fresh.Rows[0], bobs)
	requireCommandStatus(t, "the old approval no longer holds", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusConflict)
	requireCommandStatus(t, "Alice approves the updated plan", f.review(t, path, fresh, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, run.ID, []int{0})
	posted := f.suggestions(t)
	if len(posted) != 1 || posted[0].Anchor == nil || posted[0].Anchor.Quote != bobs || posted[0].Suggestion.ReplaceWith != blocksAfter {
		t.Fatalf("want the suggestion on Bob's words, got %+v", posted)
	}
}

func TestCommandBarGivesNoDocumentTextToAPersonWhoCannotSeeIt(t *testing.T) {
	t.Parallel()
	const (
		project = "VAULT"
		secret  = "Vault exports keep 7 days."
	)
	w := newHeaderCommandWitness(t)
	issue := createInteractionIssue(t, w.bob, project, "Vault export", "# Vault\n\n"+secret+"\n")
	seedExec(t, w.db, "make the project private", `update projects set owner=$1, visibility='private' where key=$2`, commandWitnessBob, project)
	block := topLevelBlockIDs(t, w.bob, issue.PrimaryArtifactID)[1]
	reads := func(t *testing.T) []*httptest.ResponseRecorder {
		t.Helper()
		return []*httptest.ResponseRecorder{
			dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text,blocks", nil, ""),
			dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+issue.Key+"/artifacts?include=text", nil, ""),
			dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/search-results?kind=document&q=Vault+exports", nil, ""),
		}
	}
	propose := func(t *testing.T) (json.RawMessage, error) {
		t.Helper()
		created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "say vault exports keep 30 days"}, "")
		requireCommandStatus(t, "start a run", created, http.StatusCreated)
		client, request := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
		request.Proposal = &agentwire.PlanProposal{Summary: "Vault", Changes: []agentwire.PlanChange{{
			Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]any{"issue": issue.Key, "artifact": issue.PrimaryArtifactID,
				"edits": []map[string]string{{"block": block, "before": secret, "after": "Vault exports keep 30 days."}}}),
		}}}
		answer, err := client.Call(t.Context(), request)
		return answer.Body, err
	}
	for _, res := range reads(t) {
		if bytes.Contains(res.Body.Bytes(), []byte(secret)) {
			t.Errorf("a read gave Alice the private document: HTTP %d %s", res.Code, res.Body)
		}
	}
	answer, err := propose(t)
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	if bytes.Contains(answer, []byte(secret)) || strings.Contains(err.Error(), secret) {
		t.Errorf("the refusal holds the document's words: %s (%v)", answer, err)
	}
	var posted int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&posted); err != nil || posted != 0 {
		t.Fatalf("a refused plan posted on the private issue: %d (%v)", posted, err)
	}

	t.Run("the same reads show the text once Alice may see it", func(t *testing.T) {
		seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", project)
		shown := 0
		for _, res := range reads(t) {
			if bytes.Contains(res.Body.Bytes(), []byte(secret)) {
				shown++
			}
		}
		if shown < 2 {
			t.Fatalf("the control read the text %d times, want the document and its list", shown)
		}
		answer, err := propose(t)
		if err != nil || !bytes.Contains(answer, []byte(secret)) {
			t.Fatalf("with access the plan is made and shows the block: %s (%v)", answer, err)
		}
	})
}

func TestCommandBarTurnsAPersonsWordsIntoABlockSuggestion(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "CSV export keeps files", blocksDocument)
	blocks := topLevelBlockIDs(t, w.alice, issue.PrimaryArtifactID)
	written := commandJSON(t, map[string]any{"parts": []map[string]any{{"id": "1", "summary": blocksSummary,
		"blocks": []map[string]string{{"id": blocks[1], "markdown": blocksAfter}, {"id": blocks[3], "markdown": "A file holds 5 rows."}}}}})
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:document"},
		picks: map[string]string{"document": issue.PrimaryArtifactID, "do:1": "change"}}, string(written))
	path := w.ask(t, goingRunInput{Words: blocksWords, Line: "do",
		Context: &goingContextInput{Path: "/issues/" + issue.Key + "/spec", Issue: issue.Key, Project: commandWitnessProject}})
	plan := testwait.Until(t, "the run to plan or answer", func() (*goingplan.Plan, bool) {
		run := decodeBody[goingRunWithPlan](t, dispatchRequest(t, w.alice, http.MethodGet, path, nil, ""))
		return run.Plan, run.State == "waiting" || run.State == "done" || run.State == "failed"
	})
	if plan == nil || len(plan.Rows) != 1 || plan.Rows[0].Tool != commandSuggestTool || plan.Rows[0].Item != issue.PrimaryArtifactID {
		t.Fatalf("want one suggestion on the spec, got %+v; replies %q", plan, w.replies(t, path))
	}
	requireBlocksAfter(t, plan.Rows[0], blocksBefore)
	w.approve(t, path)
	w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
	f := blocksFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID, blocks: blocks}
	if posted := f.suggestions(t); len(posted) != 1 || posted[0].Anchor.Quote != blocksBefore || posted[0].Suggestion.ReplaceWith != blocksAfter {
		t.Fatalf("want the one suggestion on the chosen block, got %+v", posted)
	}
	if got := f.text(t); got != blocksDocument {
		t.Fatalf("the suggestion wrote the document: %q", got)
	}
}

func TestCommandBarSendsNoReportOfASuggestionItsPersonUnticked(t *testing.T) {
	t.Parallel()
	const report = "I suggested in the spec that exports keep 30 days."
	for name, tc := range map[string]struct {
		ticked      bool
		state       string
		suggestions int
		messages    int
	}{
		"the person unticks the suggestion": {state: "skipped"},
		"the person keeps both":             {ticked: true, state: "done", suggestions: 1, messages: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := seedBlocks(t)
			message := agentwire.PlanChange{Tool: "dispatch_send_to_agent", Needs: []int{0}, Arguments: commandJSON(t, map[string]string{
				"issue": f.issue, "session": "session-architect-01", "delivery": "aside", "body": report,
			})}
			path, client := f.propose(t, "in the spec, say exports keep 30 days, and tell the architect", f.suggest(t, blocksBefore), message)
			plan := f.readPlan(t, path)
			requireCommandStatus(t, "Alice approves her plan",
				f.review(t, path, plan, commandTick{Row: 0, Tick: tc.ticked}, commandTick{Row: 1, Tick: true}), http.StatusOK)
			if tc.ticked {
				applyCommandRows(t, client, plan.Run, []int{0, 1})
			}
			if row := f.readPlan(t, path).Rows[1]; row.State != tc.state {
				t.Fatalf("the message row is %s, want %s", row.State, tc.state)
			}
			var sent int
			if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from messages where issue_key = $1 and body = $2`, f.issue, report).Scan(&sent); err != nil {
				t.Fatal(err)
			}
			if suggestions := len(f.suggestions(t)); sent != tc.messages || suggestions != tc.suggestions {
				t.Fatalf("sent %d reports and made %d suggestions, want %d and %d", sent, suggestions, tc.messages, tc.suggestions)
			}
		})
	}
}
