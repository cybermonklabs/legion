//go:build basebuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestNodeReadTreeDefaultMatchesRU1 compares the retained default tree with RU1 on one owned
// database. The ordinary tree and rollout tests keep their independently supplied main baseline.
func TestNodeReadTreeDefaultMatchesRU1(t *testing.T) {
	builds := prepareNamedBuilds(t)
	const ru1 = "47c4815299d1bc7a5828dbde03ce914e2ce0fe32"
	if baseline := builds.build(t, baselineBuild).Commit; baseline != ru1 {
		couldNotRun(t, "BASELINE_SHA must name RU1 "+ru1+", got "+baseline)
	}
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required")
	}
	databaseURL := storetest.Empty(t)
	builds.start(t, baselineBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	baseline := treeBuildSender(t, builds, baselineBuild, false)
	head := treeBuildSender(t, builds, headBuild, false)
	f := apitest.SeedTreeFixture(t, conn, baseline)
	ownResult := apitest.TreeRecordResult(t, baseline, f.Issue, "same", "pass", strings.Repeat("a", 40))
	created := apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RUONE", "title": "Descendant selection evidence", "parent": f.Issue,
		"spec": ":::callout{#memo}\nThe child's own spec.\n:::\n", "force": true,
	}, "", http.StatusCreated)
	child, _ := apitest.TreeCreatedIssue(t, created)
	childDocument := apitest.TreeUploadedDocument(t, baseline, child, "verification.md", ":::check{#deep serves=\"dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./child\"}\nThe child's check.\n:::\n")
	childCheck := apitest.TreeRefKey(t, conn, childDocument) + "#deep"
	childResult := apitest.TreeRecordResult(t, baseline, child, "deep", "fail", strings.Repeat("b", 40))
	constraint := apitest.TreeWriteID(t, apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/issues/"+f.Issue+"/constraints", map[string]any{
		"standard": "Keep the original default skeleton.", "reference": "https://example.com/tree",
	}, "", http.StatusCreated))
	// A decision nested in a callout of a document that is none of the issue's role documents,
	// which the Decisions read names: RU1 enters the decision alone, under the issue, and no
	// block that holds it.
	nested, _ := apitest.TreeCreatedIssue(t, apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RUONE", "title": "A decision nested in notes", "spec": ":::callout{#memo}\nThe notes hold a decision.\n:::\n", "force": true,
	}, "", http.StatusCreated))
	apitest.TreeUploadedDocument(t, baseline, nested, "notes.md", "::::callout{#holder}\nThe words that hold it.\n\n:::decision{#held}\nA decision inside a callout.\n:::\n::::\n")
	// A tree holding no question ask and no decision.
	plain, _ := apitest.TreeCreatedIssue(t, apitest.TreeRequire(t, baseline, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RUONE", "title": "Requirements alone", "force": true,
		"spec": ":::callout{#memo}\nRequirements alone.\n:::\n\n:::requirement{#r1}\nThe first requirement.\n:::\n\n:::requirement{#r2}\nThe second requirement.\n:::\n",
	}, "", http.StatusCreated))
	keepTreeFixture(t, builds, "default-ru1-selection-candidates-fixture", struct {
		Fixture           apitest.TreeFixture
		Child, ChildCheck string
		OwnResult         displaymodel.CheckResult
		ChildResult       displaymodel.CheckResult
		Constraint        string
		Nested, Plain     string
	}{f, child, childCheck, ownResult, childResult, constraint, nested, plain})

	for _, mode := range []struct {
		name  string
		trees bool
	}{{"default", false}, {"display-trees", true}} {
		t.Run(mode.name, func(t *testing.T) {
			oldSend := treeBuildSender(t, builds, baselineBuild, mode.trees)
			nowSend := treeBuildSender(t, builds, headBuild, mode.trees)
			path := "/api/v1/issues/" + f.Issue + "/tree"
			old := oldSend(http.MethodGet, path, nil, "")
			now := nowSend(http.MethodGet, path, nil, "")
			apitest.CheckTreeFixture(t, f, old)
			apitest.CheckTreeFixture(t, f, now)
			compareRU1Default(t, old, now)
			nestedPath := "/api/v1/issues/" + nested + "/tree"
			compareRU1Default(t, oldSend(http.MethodGet, nestedPath, nil, ""), nowSend(http.MethodGet, nestedPath, nil, ""))
		})
	}
	t.Run("kind-result-keeps-real-results-under-checks", func(t *testing.T) {
		read := apitest.TreeJSON(t, head(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=result", nil, ""))
		ownCheck := apitest.TreeRefKey(t, conn, f.Verification) + "#same"
		apitest.TreeSelection(t, read, "tree", []string{"result:" + ownResult.ID, "result:" + childResult.ID},
			[]string{"issue:" + f.Issue, "block:" + ownCheck, "issue:" + child, "block:" + childCheck, "comment:" + f.TextComment})
		apitest.CheckTreeResultsUnderChecks(t, read, map[string]string{ownResult.ID: ownCheck, childResult.ID: childCheck})
	})
	t.Run("kind-constraint-keeps-standing-candidate", func(t *testing.T) {
		read := apitest.TreeJSON(t, head(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=constraint", nil, ""))
		apitest.TreeSelection(t, read, "tree", []string{"constraint:" + constraint}, []string{"issue:" + f.Issue})
	})
	t.Run("ru1-cursors-on-head", func(t *testing.T) {
		// A cursor binds a digest of every node its walk encodes, and the head encodes decided_by
		// on every decision and resolution and declined_note on every question ask, which RU1
		// encodes on none. So the head refuses RU1's cursor of a tree holding either, as a changed
		// source the reader reads again from its first page, and answers RU1's cursor of a tree
		// holding neither. These processes take both builds' places for the rest of the run, so
		// this case runs last.
		paged := dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "2"}}
		builds.start(t, baselineBuild, databaseURL, paged)
		builds.start(t, headBuild, databaseURL, paged)
		oldPaged := treeBuildSender(t, builds, baselineBuild, false)
		nowPaged := treeBuildSender(t, builds, headBuild, false)
		// secondPage checks whether the head's whole read of issue holds a decision or a question
		// ask, as decided says, then sends the cursor of RU1's first page of it to the head.
		secondPage := func(t *testing.T, issue string, decided bool) apitest.TreeAnswer {
			t.Helper()
			path := "/api/v1/issues/" + issue + "/tree"
			held := false
			for _, node := range apitest.TreeJSON(t, head(http.MethodGet, path, nil, "")).Nodes {
				held = held || node.Decision != nil || node.Ask != nil
			}
			if held != decided {
				t.Fatalf("the tree of %s holds a decision or a question ask: %t, want %t", issue, held, decided)
			}
			first := apitest.TreeJSON(t, oldPaged(http.MethodGet, path, nil, ""))
			if first.Cursor == nil {
				t.Fatalf("RU1's first page of %s at two nodes answers no cursor: %+v", issue, first)
			}
			return nowPaged(http.MethodGet, path+"?"+url.Values{"cursor": {*first.Cursor}}.Encode(), nil, "")
		}
		t.Run("decision-refused", func(t *testing.T) {
			answer := secondPage(t, nested, true)
			var refusal struct{ Code, Error string }
			if err := json.Unmarshal(answer.Body, &refusal); err != nil || answer.Status != http.StatusBadRequest ||
				refusal.Code != "INVALID_QUERY" || !strings.Contains(refusal.Error, "read the first page again") {
				t.Errorf("RU1's cursor of a tree holding a decision, sent to the head: %d %s (%v), want 400 INVALID_QUERY asking to read the first page again", answer.Status, answer.Body, err)
			}
		})
		t.Run("no-question-ask-or-decision-answered", func(t *testing.T) {
			if read := apitest.TreeJSON(t, secondPage(t, plain, false)); len(read.Nodes) == 0 {
				t.Errorf("the head's page after RU1's cursor of a tree holding no question ask and no decision answers no node: %+v", read)
			}
		})
	})
}

// compareRU1Default fails unless now, the head's answer of a read with no view and no kind, is
// old, RU1's answer of it, but for the optional fields RU2 adds: the same content type, and the
// same retained fields, membership and order.
func compareRU1Default(t *testing.T, old, now apitest.TreeAnswer) {
	t.Helper()
	if old.Header.Get("Content-Type") != now.Header.Get("Content-Type") {
		t.Errorf("RU1 default content type differs: baseline %q; head %q", old.Header.Get("Content-Type"), now.Header.Get("Content-Type"))
	}
	var answers [2]map[string]any
	for index, answer := range []apitest.TreeAnswer{old, now} {
		decoder := json.NewDecoder(bytes.NewReader(answer.Body))
		decoder.UseNumber()
		if err := decoder.Decode(&answers[index]); err != nil {
			t.Fatal(err)
		}
	}
	oldNodes, oldOK := answers[0]["nodes"].([]any)
	nowNodes, nowOK := answers[1]["nodes"].([]any)
	if !oldOK || !nowOK || len(oldNodes) != len(nowNodes) {
		t.Fatalf("RU1 default membership differs: baseline %s; head %s", old.Body, now.Body)
	}
	// Only these RU2 additions may be absent from RU1. A retained field is never removed from
	// the comparison, and no node, tuple or ordering is normalized.
	allowAdditions := func(before, after map[string]any, names ...string) {
		for _, name := range names {
			if _, retained := before[name]; !retained {
				delete(after, name)
			}
		}
	}
	for index := range oldNodes {
		before, beforeOK := oldNodes[index].(map[string]any)
		after, afterOK := nowNodes[index].(map[string]any)
		if !beforeOK || !afterOK {
			t.Fatal("RU1 default node must be a JSON object")
		}
		allowAdditions(before, after, "checks", "check", "result", "issue", "read_only")
		oldDecision, oldDecisionHeld := before["decision"].(map[string]any)
		nowDecision, nowDecisionHeld := after["decision"].(map[string]any)
		if oldDecisionHeld && nowDecisionHeld {
			allowAdditions(oldDecision, nowDecision, "decided_by")
		}
		oldAsk, oldAskHeld := before["ask"].(map[string]any)
		nowAsk, nowAskHeld := after["ask"].(map[string]any)
		if oldAskHeld && nowAskHeld {
			allowAdditions(oldAsk, nowAsk, "resolution", "declined_note")
		}
	}
	if !reflect.DeepEqual(answers[0], answers[1]) {
		t.Errorf("RU1 default retained fields, membership and order differ: baseline %s; head %s", old.Body, now.Body)
	}
}
