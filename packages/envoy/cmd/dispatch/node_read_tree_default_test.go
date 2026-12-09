//go:build basebuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	keepTreeFixture(t, builds, "default-ru1-selection-candidates-fixture", struct {
		Fixture           apitest.TreeFixture
		Child, ChildCheck string
		OwnResult         model.CheckResult
		ChildResult       model.CheckResult
		Constraint        string
	}{f, child, childCheck, ownResult, childResult, constraint})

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
			// Only these RU2 additions may be absent from RU1. A retained field is never
			// removed from the comparison, and no node, tuple or ordering is normalized.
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
		})
	}
	t.Run("kind-result-keeps-real-results-under-checks", func(t *testing.T) {
		read := apitest.TreeJSON(t, head(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=result", nil, ""))
		ownCheck := apitest.TreeRefKey(t, conn, f.Verification) + "#same"
		apitest.TreeSelection(t, read, "tree", []string{"result:" + ownResult.ID, "result:" + childResult.ID},
			[]string{"issue:" + f.Issue, "block:" + ownCheck, "issue:" + child, "block:" + childCheck, "comment:" + f.TextComment})
		for _, node := range read.Nodes {
			parent := ""
			switch node.ID {
			case ownResult.ID:
				parent = ownCheck
			case childResult.ID:
				parent = childCheck
			default:
				continue
			}
			if node.Result == nil || node.Result.ID != node.ID || node.Parent == nil || node.Parent.Kind != "block" || node.Parent.ID != parent {
				t.Errorf("T03 kind=result keeps each real result under its check: %+v, want parent %s", node, parent)
			}
		}
	})
	t.Run("kind-constraint-keeps-standing-candidate", func(t *testing.T) {
		read := apitest.TreeJSON(t, head(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=constraint", nil, ""))
		apitest.TreeSelection(t, read, "tree", []string{"constraint:" + constraint}, []string{"issue:" + f.Issue})
	})
}
