//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

func compatBlockCallers(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, row compatSpelling, issue, id string, baseline compatText) {
	t.Helper()
	for _, reader := range []*dispatchProcess{previous, current} {
		read := compatRead(t, reader, id)
		byID := make(map[string]int, len(read.Blocks))
		for index, block := range read.Blocks {
			byID[block.ID] = index
		}
		if len(byID) != len(baseline.Blocks) {
			t.Errorf("kind (c), class=%q block count B=%d %s=%d", row.name, len(baseline.Blocks), builds.buildName(reader), len(byID))
		}
		for _, before := range baseline.Blocks {
			index, held := byID[before.ID]
			if !held {
				t.Errorf("kind (c), class=%q selected block %s disappeared", row.name, before.ID)
				continue
			}
			block := read.Blocks[index]
			if block.Type != before.Type || block.Token != before.Token {
				t.Errorf("kind (c), class=%q selected block changed: B=%s %s=%s", row.name, jsonBody(t, before), builds.buildName(reader), jsonBody(t, block))
			}
			if before.From < 0 || before.To > len(baseline.Markdown) || block.From < 0 || block.To > len(read.Markdown) || before.From > before.To || block.From > block.To {
				t.Fatalf("invalid block ranges: B=%+v H=%+v", before, block)
			}
			t.Logf("BLOCK class=%q build=%s selected=%s type=%s B-range=%d:%d range=%d:%d B-content=%q content=%q", row.name, builds.buildName(reader), block.ID, block.Type, before.From, before.To, block.From, block.To, baseline.Markdown[before.From:before.To], read.Markdown[block.From:block.To])
		}
	}
	waitForSettled(t, builds, id)
	testwait.Eventually(t, "the representative's blocks to be indexed", func() bool {
		var current bool
		if err := builds.database.Pool.QueryRow(context.Background(), `select exists(select 1 from document_block_versions where artifact_id=$1 and version=(select max(number) from artifact_versions where artifact_id=$1))`, id).Scan(&current); err != nil {
			t.Fatal(err)
		}
		return current
	})
	for _, block := range baseline.Blocks {
		if strings.Contains(baseline.Markdown[block.From:block.To], "Zz qq.") {
			continue
		}
		target := refs.BlockRef("dispatch://"+issue+"/spec", block.ID)
		var before json.RawMessage
		for _, reader := range []*dispatchProcess{previous, current} {
			header := asUser(dispatchTestLogin)
			header.Set("Dispatch-Trees", "1")
			answer := reader.send(t, http.MethodGet, "/api/v1/reference-targets?ref="+url.QueryEscape(target), "", header)
			var read displaymodel.ReferenceTargets
			if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || len(read.Targets) != 1 || read.Targets[0].Gone || len(read.Targets[0].TextTree) == 0 {
				t.Fatalf("class=%q block=%s reference target=%s", row.name, block.ID, answer)
			}
			selected := read.Targets[0]
			if selected.Ref != target || selected.Kind != "block" {
				t.Errorf("kind (c), class=%q selected target=%s", row.name, answer.body)
			}
			t.Logf("BLOCK-TARGET class=%q build=%s selected=%s answer=%s", row.name, builds.buildName(reader), target, answer.body)
			if before == nil {
				before = json.RawMessage(selected.TextTree)
			} else {
				compatSameJSON(t, row.name+" nested/footnote selected block "+block.ID, json.RawMessage(selected.TextTree), before)
			}
		}
		var version int
		if err := builds.database.Pool.QueryRow(context.Background(), `select changed_version from document_blocks where artifact_id=$1 and block_id=$2`, id, block.ID).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if version != 1 {
			t.Errorf("kind (c), class=%q block=%s input=%q changed_version=%d, want 1 for spelling alone", row.name, block.ID, row.old, version)
		}
	}
}

func compatResultRead(t *testing.T, p *dispatchProcess, issue string) displaymodel.CheckBlock {
	t.Helper()
	header := asUser(dispatchTestLogin)
	header.Set("Dispatch-Trees", "1")
	answer := p.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/results?at="+strings.Repeat("1", 40), "", header)
	var read struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || len(read.Checks) != 2 {
		t.Fatalf("read comparison for %s: %s", issue, answer)
	}
	for _, check := range read.Checks {
		if check.BlockID == "compat-check" {
			return check
		}
	}
	t.Fatalf("no selected check in comparison: %s", answer.body)
	return displaymodel.CheckBlock{}
}

func compatResultCallers(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, row compatSpelling) {
	t.Helper()
	issue, _ := createDocument(t, previous, "SCP", "Result "+row.name, "A result comparison.\n")
	check := "::::::check{#compat-check surface=\"api\" run=\"compatibility\"}\n" + row.old + "::::::\n\n:::check{#sibling surface=\"api\" run=\"compatibility\"}\nSibling before change.\n:::\n"
	owner := "/api/v1/issues/" + issue + "/artifacts"
	attempt := previous.send(t, http.MethodPost, owner, jsonBody(t, map[string]string{"name": "verification.md", "content": check}), asUser(dispatchTestLogin))
	if attempt.status != http.StatusCreated {
		other := current.send(t, http.MethodPost, owner, jsonBody(t, map[string]string{"name": "verification.md", "content": check}), asUser(dispatchTestLogin))
		var b, h struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(attempt.body, &b) != nil || json.Unmarshal(other.body, &h) != nil || b.Code != "INVALID_MARKDOWN" || b.Code != h.Code || attempt.status != other.status {
			t.Errorf("kind (c), result schema refusal differs: class=%q input=%q B=%s H=%s", row.name, check, attempt, other)
		}
		t.Logf("RESULT boundary class=%q input=%q B=%s H=%s", row.name, check, attempt, other)
		return
	}
	var upload struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if json.Unmarshal(attempt.body, &upload) != nil || upload.Artifact.ID == "" {
		t.Fatalf("result document: %s", attempt)
	}
	waitForSettled(t, builds, upload.Artifact.ID)
	previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", jsonBody(t, map[string]any{"check": "compat-check", "verdict": "pass", "commit": strings.Repeat("1", 40), "negative_control": "Rewording the selected check changes its comparison."}), http.StatusCreated)
	before := compatResultRead(t, previous, issue)
	if len(before.Results) != 1 || before.Results[0].CheckWordsMoved == nil || *before.Results[0].CheckWordsMoved || before.PassStands.Answer != "yes" {
		t.Fatalf("baseline result comparison=%s", jsonBody(t, before))
	}
	editExcerptDoc(t, current, upload.Artifact.ID, []map[string]any{{"op": "replace", "find": "Sibling before change.", "with": "Sibling after change."}}, "Reword only the sibling")
	for _, reader := range []*dispatchProcess{previous, current} {
		read := compatResultRead(t, reader, issue)
		t.Logf("RESULT class=%q build=%s before=%s after=%s", row.name, builds.buildName(reader), jsonBody(t, before), jsonBody(t, read))
		if len(read.Results) != 1 || read.Results[0].ID != before.Results[0].ID || read.Results[0].CheckWordsMoved == nil || *read.Results[0].CheckWordsMoved || read.PassStands.Answer != before.PassStands.Answer || !reflect.DeepEqual(read.Results[0].CommitStands, before.Results[0].CommitStands) {
			t.Errorf("kind (c), result outcome changed: class=%q B=%s H=%s", row.name, jsonBody(t, before), jsonBody(t, read))
		}
		compatSameJSON(t, "result selected content "+row.name, json.RawMessage(read.TextTree), json.RawMessage(before.TextTree))
	}
	read := compatRead(t, current, upload.Artifact.ID)
	quote := row.nextQuote
	if row.name == "reference to escape" {
		quote = "Plain"
	}
	if !strings.Contains(read.Markdown, quote) {
		t.Fatalf("class=%q selected check has no quote %q in %q", row.name, quote, read.Markdown)
	}
	answer := compatEdit(t, current, upload.Artifact.ID, read.Token, quote, "The selected assertion now says something else.")
	var changed struct {
		Changed bool `json:"changed"`
	}
	if json.Unmarshal(answer, &changed) != nil || !changed.Changed {
		t.Fatalf("class=%q rewording control made no change: %s", row.name, answer)
	}
	for _, reader := range []*dispatchProcess{previous, current} {
		check := compatResultRead(t, reader, issue)
		if len(check.Results) != 1 || check.Results[0].CheckWordsMoved == nil || !*check.Results[0].CheckWordsMoved || check.PassStands.Answer != "no" {
			t.Errorf("result rewording control class=%q build=%s answer=%s", row.name, builds.buildName(reader), jsonBody(t, check))
		}
	}
	t.Logf("RESULT negative-control class=%q reworded-check input=%q", row.name, quote)
}

func TestStoredCompatWrongPreconditionWritesNothing(t *testing.T) {
	storedCompatWrongPreconditionWritesNothing(t, newTwoBuilds(t))
}

func TestHistorical398bStoredCompatWrongPreconditionWritesNothing(t *testing.T) {
	storedCompatWrongPreconditionWritesNothing(t, historical398bBuilds(t))
}

func storedCompatWrongPreconditionWritesNothing(t *testing.T, builds *twoBuilds) {
	t.Helper()
	previous := builds.startPrevious(t, referenceEnv())
	previous.createProject(t, "SCW", "Wrong precondition")
	_, id := createDocument(t, previous, "SCW", "Guard an edit", "Only this paragraph.\n")
	current := builds.startCurrent(t, referenceEnv())
	for _, writer := range []*dispatchProcess{previous, current} {
		before := compatRead(t, writer, id)
		body := map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Only this paragraph.", "with": "This must not be stored."}}, "precondition": map[string]string{"document": "sha256:" + strings.Repeat("0", 64)}}
		answer := writer.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, body), asUser(dispatchTestLogin))
		if answer.status != http.StatusConflict {
			t.Errorf("wrong precondition on %s: %s", builds.buildName(writer), answer)
		}
		after := compatRead(t, writer, id)
		if before.Markdown != after.Markdown || before.Token != after.Token {
			t.Errorf("wrong precondition changed the document: before=%+v after=%+v", before, after)
		}
		t.Logf("WRONG-INPUT build=%s status=%d answer=%s", builds.buildName(writer), answer.status, answer.body)
	}
}

func compatDecisionRead(t *testing.T, p *dispatchProcess, issue string) displaymodel.Decision {
	t.Helper()
	header := asUser(dispatchTestLogin)
	header.Set("Dispatch-Trees", "1")
	answer := p.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/decisions", "", header)
	var read struct {
		Decisions []displaymodel.Decision `json:"decisions"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil {
		t.Fatalf("read kept decision of %s: %s", issue, answer)
	}
	for _, decision := range read.Decisions {
		if decision.BlockID == "compat-decision" {
			return decision
		}
	}
	t.Fatalf("no kept decision in %s: %s", issue, answer.body)
	return displaymodel.Decision{}
}

func compatDecisionKeep(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, row compatSpelling) {
	t.Helper()
	issue, _ := createDocument(t, previous, "SCP", "Kept decision "+row.name, "A kept decision.\n")
	body, definitions := row.old, ""
	if before, after, held := strings.Cut(body, "\n\n[^"); held {
		body, definitions = before+"\n", "[^"+after+"\n"
	}
	markdown := "::::::::decision{#compat-decision}\n" + strings.TrimRight(body, "\n") + "\n\nKept content before change.[^keep]\n::::::::\n\n" + definitions + "[^keep]: Note.\n\nAn unrelated paragraph.\n"
	answer := previous.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, map[string]any{
		"name": "choices.md", "content": markdown, "actor": typedNodesActor(),
	}), agentBearer())
	var upload struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &upload) != nil || upload.Artifact.ID == "" {
		t.Fatalf("upload agent decision for class %q: %s", row.name, answer)
	}
	before := compatDecisionRead(t, previous, issue)
	if before.Kept != nil || !before.WaitingReview || before.TextSHA256 == "" {
		t.Fatalf("class=%q agent decision before Keep: %+v", row.name, before)
	}
	path := "/api/v1/artifacts/" + upload.Artifact.ID + "/blocks/compat-decision/keep"
	previous.call(t, http.MethodPost, path, jsonBody(t, map[string]string{"text_sha256": before.TextSHA256}), http.StatusOK)
	kept := compatDecisionRead(t, previous, issue)
	if kept.Kept == nil || kept.WaitingReview {
		t.Fatalf("class=%q B did not keep its decision: %+v", row.name, kept)
	}
	assertStoredSum := func(phase string) {
		t.Helper()
		var sum string
		if err := builds.database.Pool.QueryRow(context.Background(), `select text_sha256 from decision_keeps where artifact_id=$1 and block_id='compat-decision'`, upload.Artifact.ID).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		t.Logf("KEEP-STORED class=%q phase=%s sum=%s", row.name, phase, sum)
		if sum != before.TextSHA256 {
			t.Errorf("class=%q phase=%s stored Keep sum changed: B=%s H=%s", row.name, phase, before.TextSHA256, sum)
		}
	}
	var tree struct {
		Content []struct {
			Type    string            `json:"type"`
			Content []json.RawMessage `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(kept.TextTree, &tree); err != nil {
		t.Fatalf("class=%q kept decision tree=%s: %v", row.name, kept.TextTree, err)
	}
	var paragraph json.RawMessage
	for _, block := range tree.Content {
		if block.Type == "decision" && len(block.Content) > 0 {
			paragraph = block.Content[len(block.Content)-1]
		}
	}
	if paragraph == nil {
		t.Fatalf("class=%q no decision body in tree=%s", row.name, kept.TextTree)
	}
	compatSameJSON(t, row.name+" decision footnote defined outside its block", paragraph,
		json.RawMessage(`{"type":"paragraph","content":[{"type":"text","text":"Kept content before change."},{"type":"footnote_reference","attrs":{"label":"keep"}}]}`))
	assertKept := func(phase string) {
		t.Helper()
		for _, reader := range []*dispatchProcess{previous, current} {
			got := compatDecisionRead(t, reader, issue)
			t.Logf("KEEP class=%q phase=%s build=%s input=%q B=%s answer=%s", row.name, phase, builds.buildName(reader), row.old, jsonBody(t, kept), jsonBody(t, got))
			if got.Kept == nil || got.WaitingReview || !reflect.DeepEqual(got.Kept, kept.Kept) || got.ChangedVersion != kept.ChangedVersion {
				t.Errorf("kind (c), class=%q phase=%s build=%s spelling changed the kept decision: B=%s H=%s", row.name, phase, builds.buildName(reader), jsonBody(t, kept), jsonBody(t, got))
			}
			compatSameJSON(t, row.name+" kept decision content "+phase, json.RawMessage(got.TextTree), json.RawMessage(kept.TextTree))
		}
		assertStoredSum(phase)
	}
	assertKept("after-switch")
	read := compatRead(t, current, upload.Artifact.ID)
	compatEdit(t, current, upload.Artifact.ID, read.Token, "An unrelated paragraph.", "An unrelated paragraph after the switch.")
	waitForSettled(t, builds, upload.Artifact.ID)
	assertKept("after-H-write")
	read = compatRead(t, current, upload.Artifact.ID)
	compatEdit(t, current, upload.Artifact.ID, read.Token, "Kept content before change.", "Kept content after change.")
	waitForSettled(t, builds, upload.Artifact.ID)
	reworded := compatDecisionRead(t, current, issue)
	t.Logf("KEEP-REWORDED class=%q B=%s H=%s", row.name, jsonBody(t, kept), jsonBody(t, reworded))
	if reworded.Kept == nil || !reworded.WaitingReview || reworded.TextSHA256 == kept.TextSHA256 || !reflect.DeepEqual(reworded.Kept, kept.Kept) {
		t.Errorf("class=%q reworded decision did not need review with its original Keep: B=%s H=%s", row.name, jsonBody(t, kept), jsonBody(t, reworded))
	}
	assertStoredSum("after-reword")
}

func compatQuoteBoundary(t *testing.T, writer *dispatchProcess, id, quote string) {
	t.Helper()
	before := compatRead(t, writer, id)
	answer := writer.send(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", jsonBody(t, map[string]any{
		"ops":          []map[string]string{{"op": "replace", "find": quote, "with": quote}},
		"precondition": map[string]string{"document": before.Token},
		"actor":        map[string]string{"kind": "session", "id": "stored-compat-agent"},
	}), agentBearer())
	var refusal struct {
		Code string `json:"code"`
	}
	if answer.status != http.StatusNotFound || json.Unmarshal(answer.body, &refusal) != nil || refusal.Code != "TARGET_NOT_FOUND" {
		t.Errorf("reference-to-escape quote boundary changed: input=%q response=%s", quote, answer)
	}
	after := compatRead(t, writer, id)
	if before.Token != after.Token || before.Markdown != after.Markdown {
		t.Errorf("refused quote changed its document: input=%q before=%s after=%s", quote, jsonBody(t, before), jsonBody(t, after))
	}
	t.Logf("QUOTE-BOUNDARY input=%q response=%s", quote, answer)
}
