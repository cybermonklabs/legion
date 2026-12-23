//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	famLegacyProject = "FLG0"

	famLegacyLabelL = "LGLBLLEFT"
	famLegacyLabelR = "LGLBLRIGHT"
	famLegacyLabel  = famLegacyLabelL + "\r" + famLegacyLabelR

	famLegacyLinkL = "LGLNKLEFT"
	famLegacyLinkR = "LGLNKRIGHT"
	famLegacyLink  = "https://example.test/lg/" + famLegacyLinkL + "-" + famLegacyLinkR + "\r"

	famLegacyStepL = "LGSTPLFT"
	famLegacyStepR = "LGSTPRGT"
	famLegacyStep  = famLegacyStepL + "\r" + famLegacyStepR

	famLegacyIssueDocL = "LGIDOCL"
	famLegacyIssueDocR = "LGIDOCR"
	famLegacyIssueDoc  = famLegacyIssueDocL + "\r" + famLegacyIssueDocR + ".md"

	famLegacyProjDocL = "LGPDOCL"
	famLegacyProjDocR = "LGPDOCR"
	famLegacyProjDoc  = famLegacyProjDocL + "\r" + famLegacyProjDocR + ".md"

	famLegacyAgentFileL = "LGAGFL"
	famLegacyAgentFileR = "LGAGFR"
	famLegacyAgentFile  = famLegacyAgentFileL + "\r" + famLegacyAgentFileR + ".bin"

	famLegacyGrpNameL = "LGGRPNL"
	famLegacyGrpNameR = "LGGRPNR"
	famLegacyGrpName  = famLegacyGrpNameL + "\r" + famLegacyGrpNameR

	famLegacyGrpMemL = "LGGRPML"
	famLegacyGrpMemR = "LGGRPMR"
	famLegacyGrpMem  = famLegacyGrpMemL + "\r" + famLegacyGrpMemR

	famLegacyDeployURLL = "LGDEPUL"
	famLegacyDeployURLR = "LGDEPUR"
	famLegacyDeployURL  = "https://deploys.example.test/" + famLegacyDeployURLL + "\r" + famLegacyDeployURLR

	famLegacyDeployFPL = "LGDEPFPL"
	famLegacyDeployFPR = "LGDEPFPR"
	famLegacyDeployFP  = famLegacyDeployFPL + "\r" + famLegacyDeployFPR

	famLegacyDismL = "LGDISML"
	famLegacyDismR = "LGDISMR"
	famLegacyDism  = famLegacyDismL + "\r" + famLegacyDismR

	famLegacyGateL = "LGGATEL"
	famLegacyGateR = "LGGATER"
	famLegacyGate  = famLegacyGateL + "\r" + famLegacyGateR

	famLegacyCtrlL = "LGCTRLL"
	famLegacyCtrlR = "LGCTRLR"
	famLegacyCtrl  = famLegacyCtrlL + "\r" + famLegacyCtrlR

	famLegacyFollL = "LGFOLLL"
	famLegacyFollR = "LGFOLLR"
	famLegacyFoll  = famLegacyFollL + "\r" + famLegacyFollR

	famLegacyShotL = "LGSHOTL"
	famLegacyShotR = "LGSHOTR"
)

type famLegacySeeded struct {
	seeded         bool
	labelIssue     string
	linkIssue      string
	stepIssue      string
	stepID         string
	docIssue       string
	issueDocID     string
	issueDocSlug   string
	projDocID      string
	projDocSlug    string
	agentSessionID string
	agentFileID    string
	agentFileSlug  string
	groupID        string
	deployProgram  string
	dismIssue      string
	gateIssue      string
	ctrlProject    string
	askID          string
	commentID      string
	resultIssue    string
	resultID       string
	resultShot     string
	preBootImage   r4NotRemovableKeyImage
}

var famLegacyState = &famLegacySeeded{}

var famLegacyStateMu sync.Mutex

// famLegacyFamily is the legacy family's name.
const famLegacyFamily = "legacy"

// famLegacyReferences is, by harness, the copy of W's seeded database that legacy's B upgrades and
// reads, taken where ensureUpgradedFromWarning takes it, before H boots on that database.
var famLegacyReferences sync.Map

func famLegacyKeepReference(h *identifierRefusalsHarness, databaseURL string) {
	famLegacyReferences.Store(h, databaseURL)
}

func famLegacyReference(h *identifierRefusalsHarness) string {
	databaseURL, _ := famLegacyReferences.Load(h)
	reference, _ := databaseURL.(string)
	return reference
}

func init() {
	// Its deploy write reads its commit from GitHub through the App (POST /api/v1/deploys).
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "famLegacySeed", App: true, Seed: famLegacySeedOnWarning})
	registerIdentifierFamily(identifierFamilyHook{
		Name:            famLegacyFamily,
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famLegacyRun,
	})
}

// famLegacyReadImage is every row of the stack's database each legacy read names, whole, by the
// read's name: each column of each row its query answers, in the query's order, as
// "<table>[<index>].<column>" with its JSON value, and the migrations the database has applied, so
// a column the head's migrations add or rewrite is judged by the migration that writes it
// (r4NotRemovableMigrationEffects).
func famLegacyReadImage(t *testing.T, stack *identifierRoleStack, st *famLegacySeeded) r4NotRemovableKeyImage {
	t.Helper()
	ctx := context.Background()
	image := r4NotRemovableKeyImage{rows: map[string]map[string]string{}}
	read := func(name, table, where string, args ...any) {
		rows, err := stack.Pool.Query(ctx, `SELECT to_jsonb(r)::text FROM `+table+` r WHERE `+where, args...)
		if err != nil {
			t.Fatalf("%s legacy read %s (%s): %v", stack.Role, name, table, err)
		}
		defer rows.Close()
		if image.rows[name] == nil {
			image.rows[name] = map[string]string{}
		}
		index := 0
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatalf("%s scan legacy read %s: %v", stack.Role, name, err)
			}
			var columns map[string]json.RawMessage
			if err := json.Unmarshal([]byte(row), &columns); err != nil {
				t.Fatalf("%s decode legacy read %s: %v", stack.Role, name, err)
			}
			for column, value := range columns {
				image.rows[name][fmt.Sprintf("%s[%d].%s", table, index, column)] = string(value)
			}
			index++
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s iterate legacy read %s: %v", stack.Role, name, err)
		}
		if index == 0 {
			t.Fatalf("%s legacy read %s returned no %s row", stack.Role, name, table)
		}
	}
	read("labels", "issues", "key = $1", st.labelIssue)
	read("external-links", "issue_external_links", "issue_key = $1 ORDER BY url", st.linkIssue)
	read("fix-check", "workflow_nodes", "id = $1", st.stepID)
	read("issue-artifact", "artifacts", "id = $1::uuid", st.issueDocID)
	read("project-artifact", "artifacts", "id = $1::uuid", st.projDocID)
	read("agent-artifact", "artifacts", "id = $1::uuid", st.agentFileID)
	read("session-group", "delivery_session_groups", "id = $1::uuid", st.groupID)
	read("session-group", "delivery_session_group_members", "group_id = $1::uuid ORDER BY session_id", st.groupID)
	read("deploy", "deploys", "repo = $1 AND program = $2", idRefGitHubFullRepo, st.deployProgram)
	read("dismissed", "user_issue_state", "issue_key = $1 ORDER BY to_jsonb(r)::text", st.dismIssue)
	read("design-gate", "design_gates", "issue = $1 ORDER BY step", st.gateIssue)
	read("project-controller", "project_controllers", "project_key = $1", st.ctrlProject)
	read("ask-follower", "ask_followers", "ask_id = $1::uuid AND session_id = $2", st.askID, famLegacyFoll)
	read("comment-follower", "comment_thread_follows", "comment_id = $1::uuid AND session_id = $2", st.commentID, famLegacyFoll)
	read("result-screenshot", "check_results", "id = $1::uuid", st.resultID)
	versions, err := stack.Pool.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("%s read the applied migrations: %v", stack.Role, err)
	}
	defer versions.Close()
	for versions.Next() {
		var version int64
		if err := versions.Scan(&version); err != nil {
			t.Fatalf("%s scan an applied migration: %v", stack.Role, err)
		}
		image.versions = append(image.versions, version)
	}
	if err := versions.Err(); err != nil {
		t.Fatalf("%s read the applied migrations: %v", stack.Role, err)
	}
	return image
}

func famLegacySeedOnWarning(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	fieldRowEnsureProject(t, w, famLegacyProject)
	const ctrlProj = "FLGC"
	fieldRowEnsureProject(t, w, ctrlProj)

	actorObj := map[string]string{"kind": "session", "id": idRefSharedAgentSess}

	labelIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy label issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPatch, "/api/v1/issues/"+labelIssue, map[string]any{
		"labels": []string{famLegacyLabel},
		"actor":  actorObj,
	}, http.StatusOK)

	linkIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy external link issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPatch, "/api/v1/issues/"+linkIssue, map[string]any{
		"external_links": []map[string]string{{"url": famLegacyLink}},
		"actor":          actorObj,
	}, http.StatusOK)

	stepIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy step fix_check issue")
	stepID := fieldRowDeterministicUUID("famLegacy-step")
	fieldRowPutStep(t, w, stepIssue, stepID, famLegacyProject)
	famWholeSetMustStatus(t, w, credSharedAgent, http.MethodPut, "/api/v1/issues/"+stepIssue+"/steps/"+stepID+"/commit-set", map[string]any{
		"actor":      map[string]string{"kind": "session", "id": "legion-daemon:" + famLegacyProject},
		"task":       "default",
		"step":       2,
		"kind":       "step",
		"role":       "implementer",
		"type":       "implementation",
		"generation": 1,
		"fix_check":  famLegacyStep,
	}, http.StatusOK)

	docIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy artifact issue")
	issueDocID, issueDocSlug := fieldRowUploadDocument(t, w, docIssue, famLegacyIssueDoc, "# Legacy issue doc\n")

	projUploadAns := famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPost, "/api/v1/projects/"+famLegacyProject+"/artifacts", map[string]any{
		"name":    famLegacyProjDoc,
		"content": "# Legacy project doc\n",
		"actor":   actorObj,
	}, http.StatusCreated)
	var projUpload struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(projUploadAns.body, &projUpload); err != nil || projUpload.Artifact.ID == "" {
		t.Fatalf("W decode legacy project doc: err=%v body=%s", err, string(projUploadAns.body))
	}

	agentSess := fieldRowDeterministicUUID("famLegacy-agent-session")
	mpBytes, mpCT := fieldRowBuildMultipart(t, []fieldRowMPPart{
		{Field: "name", Body: []byte(famLegacyAgentFile)},
		{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
		{Field: "file", Filename: "legacy.bin", ContentType: "application/octet-stream", Body: []byte("legacy binary")},
	})
	agentAns := fieldRowDirectSend(t, w, credPersonalPerson, http.MethodPost,
		"/api/v1/agents/"+agentSess+"/artifacts", string(mpBytes), http.Header{"Content-Type": {mpCT}})
	if agentAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy agent artifact: status=%d body=%s", agentAns.status, string(agentAns.body))
	}
	var agentUpload struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(agentAns.body, &agentUpload); err != nil || agentUpload.Artifact.ID == "" {
		t.Fatalf("W decode legacy agent artifact: err=%v body=%s", err, string(agentAns.body))
	}

	groupID := fieldRowCreateSessionGroup(t, w, famLegacyGrpName, []string{famLegacyGrpMem})

	const deployProg = "lg-legacy-prog"
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPost, "/api/v1/deploys", map[string]any{
		"repo":               idRefGitHubFullRepo,
		"program":            deployProg,
		"commit":             idRefGitHubCommit,
		"url":                famLegacyDeployURL,
		"config_fingerprint": famLegacyDeployFP,
	}, http.StatusCreated)

	dismIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy dismissed issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPut, "/api/v1/me/issues/"+dismIssue+"/state", map[string]any{
		"dismissed": []string{famLegacyDism},
	}, http.StatusOK)

	gateIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy gate issue")
	famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPut, "/api/v1/issues/"+gateIssue+"/design-gates", map[string]any{
		"gates": []map[string]any{{"step": "spec", "artifact_id": famLegacyGate}},
		"actor": actorObj,
	}, http.StatusOK)

	ctrlPath := "/api/v1/projects/" + ctrlProj + "/controller"
	ctrlHeaders := fieldRowDaemonHeaders(t, w, ctrlProj, http.MethodPut, ctrlPath)
	ctrlPayload, _ := json.Marshal(map[string]any{"session": famLegacyCtrl, "revision": fieldRowNextControllerRev(w, ctrlProj)})
	ctrlAns := fieldRowDirectSend(t, w, credUnauthenticated, http.MethodPut, ctrlPath, string(ctrlPayload), ctrlHeaders)
	if ctrlAns.status != http.StatusOK {
		t.Fatalf("W seed legacy controller: status=%d body=%s", ctrlAns.status, string(ctrlAns.body))
	}

	follIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy follower issue")
	askID := fieldRowCreateAsk(t, w, follIssue, "Legacy follower ask?")
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/asks/"+askID+"/followers/"+fieldRowPathEscape(famLegacyFoll), nil, http.StatusNoContent)
	commentID := fieldRowCreateComment(t, w, follIssue, "Legacy follower comment")
	famWholeSetMustStatus(t, w, credPersonCookie, http.MethodPut,
		"/api/v1/comments/"+commentID+"/followers/"+fieldRowPathEscape(famLegacyFoll), nil, http.StatusNoContent)

	resultIssue, _ := fieldRowCreateIssue(t, w, famLegacyProject, "Legacy screenshot issue")
	fieldRowUploadDocument(t, w, resultIssue, "verification.md", fieldRowTwoChecks)
	_, shotSlug := fieldRowUploadImage(t, w, resultIssue, "shot.png")
	resultShot := "dispatch://" + resultIssue + "/artifact/" + shotSlug + " " + famLegacyShotL + "\r" + famLegacyShotR
	resAns := famWholeSetMustStatus(t, w, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+resultIssue+"/results", map[string]any{
		"check":            "k1",
		"verdict":          "pass",
		"commit":           idRefGitHubCommit,
		"negative_control": "Removed guard and check failed.",
		"screenshots":      []string{resultShot},
		"actor":            actorObj,
	}, http.StatusCreated)
	var recOut struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resAns.body, &recOut); err != nil || recOut.Result.ID == "" {
		t.Fatalf("W decode legacy result: err=%v body=%s", err, string(resAns.body))
	}

	st := &famLegacySeeded{
		seeded:         true,
		labelIssue:     labelIssue,
		linkIssue:      linkIssue,
		stepIssue:      stepIssue,
		stepID:         stepID,
		docIssue:       docIssue,
		issueDocID:     issueDocID,
		issueDocSlug:   issueDocSlug,
		projDocID:      projUpload.Artifact.ID,
		projDocSlug:    projUpload.Artifact.Slug,
		agentSessionID: agentSess,
		agentFileID:    agentUpload.Artifact.ID,
		agentFileSlug:  agentUpload.Artifact.Slug,
		groupID:        groupID,
		deployProgram:  deployProg,
		dismIssue:      dismIssue,
		gateIssue:      gateIssue,
		ctrlProject:    ctrlProj,
		askID:          askID,
		commentID:      commentID,
		resultIssue:    resultIssue,
		resultID:       recOut.Result.ID,
		resultShot:     resultShot,
	}
	// W's rows as W left them, before W stops and H migrates and boots on its database.
	st.preBootImage = famLegacyReadImage(t, w, st)

	famLegacyStateMu.Lock()
	*famLegacyState = *st
	famLegacyStateMu.Unlock()
}

// famLegacyRun has H, upgraded on W's seeded database, and in complete mode B, upgraded on its own
// copy of that database, run the legacy reads, and then judges each build's whole rows of them
// against W's (famLegacyJudge).
func famLegacyRun(t *testing.T, h *identifierRefusalsHarness) {
	stack := h.ensureUpgradedFromWarning(t)
	famLegacyStateMu.Lock()
	st := *famLegacyState
	famLegacyStateMu.Unlock()
	if !st.seeded {
		t.Fatalf("legacy fixtures were not seeded before running")
	}
	famLegacyReads(t, h, stack, &st)
	var base *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		reference := famLegacyReference(h)
		if reference == "" {
			t.Fatal("legacy: no copy of W's seeded database was taken for B before H booted on it")
		}
		base = startIdentifierRoleStackWith(t, h.Inputs.Base.Role+"-legacy", h.Inputs.Base, h.Rig, identifierStackOptions{DatabaseURL: reference, inventoryPhase: "migration"})
		t.Run("base", func(t *testing.T) { famLegacyReads(t, h, base, &st) })
	}
	t.Run("unchanged", func(t *testing.T) {
		var bImage *r4NotRemovableKeyImage
		if base != nil {
			image := famLegacyReadImage(t, base, &st)
			bImage = &image
		}
		effects, failures := famLegacyJudge(st.preBootImage, bImage, famLegacyReadImage(t, stack, &st), r4NotRemovableEmbeddedMigration)
		for _, effect := range effects {
			t.Logf("legacy row %s", effect)
		}
		for _, failure := range failures {
			t.Errorf("legacy row %s", failure)
		}
		t.Logf("verified the whole rows of %d legacy reads of W, B (%t) and %s: %d W-to-%s differences a listed migration wrote, %d unexplained differences",
			len(st.preBootImage.rows), base != nil, stack.Role, len(effects), stack.Role, len(failures))
	})
}

// famLegacyReads has stack, a build upgraded on W's seeded rows, read each legacy row's surfaces,
// each read held to W's exact bytes.
func famLegacyReads(t *testing.T, h *identifierRefusalsHarness, stack *identifierRoleStack, st *famLegacySeeded) {
	getJSON := func(t *testing.T, path string) httpAnswer {
		t.Helper()
		ans, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       path,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("legacy-read"),
		})
		return ans
	}

	// exactRead reads a legacy row by the lone-CR value it stores, whose side tokens are protected
	// (sendBuiltWitnessed). The enforcement build's answer returns the value at returned, the read's
	// own members and successor Link, and its headers, the rest of its body and the lines it logged
	// hold no token of it (identifierLeakScan); B is the unprotected baseline, whose returned
	// headers must be the head's byte for byte.
	exactRead := func(t *testing.T, caseID, path string, tokens []identifierSideTokenPair, returned ...identifierReturnedMember) httpAnswer {
		t.Helper()
		req := identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       path,
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("legacy-read"),
			SideTokens: tokens,
		}
		ans, _, lines := stack.sendBuilt(t, req)
		if identifierEnforcingRole(stack.Input.Role) {
			identifierLeakScan(t, "legacy/"+caseID, req, ans, lines, tokens, returned...)
			return ans
		}
		for _, member := range returned {
			if member.Header != "" && !slices.Contains(ans.header.Values(member.Header), member.Value) {
				t.Errorf("legacy/%s: %s's %s holds no value byte for byte the head's returned %s holds", caseID, stack.Role, member.Header, member.Header)
			}
		}
		return ans
	}

	t.Run("labels", func(t *testing.T) {
		t.Run("exact-read", func(t *testing.T) {
			tokens := []identifierSideTokenPair{{FieldID: "?label", Left: famLegacyLabelL, Right: famLegacyLabelR}}
			for _, read := range []struct{ name, path, member string }{
				{"v1", "/api/v1/issues?" + url.Values{"project": {famLegacyProject}, "label": {famLegacyLabel}}.Encode(), "$[0].labels[0]"},
				{"v2", "/api/v2/issues?" + url.Values{"project": {famLegacyProject}, "label": {famLegacyLabel}}.Encode(), "$.items[0].labels[0]"},
				{"v2-project", "/api/v2/projects/" + famLegacyProject + "/issues?" + url.Values{"label": {famLegacyLabel}}.Encode(), "$.items[0].labels[0]"},
			} {
				ans := exactRead(t, "labels/exact-read/"+read.name, read.path, tokens, identifierReturnedMember{Path: read.member, Value: famLegacyLabel})
				if ans.status != http.StatusOK || !strings.Contains(string(ans.body), st.labelIssue) {
					t.Fatalf("exact label read %s: status=%d missing %s", read.name, ans.status, st.labelIssue)
				}
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			lfLabel := strings.ReplaceAll(famLegacyLabel, "\r", "\n")
			for _, path := range []string{
				"/api/v1/issues?" + url.Values{"project": {famLegacyProject}, "label": {lfLabel}}.Encode(),
				"/api/v2/issues?" + url.Values{"project": {famLegacyProject}, "label": {lfLabel}}.Encode(),
				"/api/v2/projects/" + famLegacyProject + "/issues?" + url.Values{"label": {lfLabel}}.Encode(),
			} {
				ans := getJSON(t, path)
				if ans.status != http.StatusOK || strings.Contains(string(ans.body), st.labelIssue) {
					t.Fatalf("LF label spelling %s must not match legacy CR issue %s", path, st.labelIssue)
				}
			}
		})
	})

	t.Run("artifacts", func(t *testing.T) {
		t.Run("exact-read", func(t *testing.T) {
			ans1 := getJSON(t, "/api/v1/artifacts/"+st.issueDocID)
			if ans1.status != http.StatusOK {
				t.Fatalf("GET v1 issue artifact: status=%d", ans1.status)
			}
			var doc1 struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(ans1.body, &doc1); err != nil || doc1.Name != famLegacyIssueDoc {
				t.Fatalf("v1 issue artifact name did not preserve exact CR bytes (err=%v)", err)
			}

			ansPath := exactRead(t, "artifacts/exact-read/by-name", "/api/v1/issues/"+st.docIssue+"/artifacts/"+fieldRowPathEscape(famLegacyIssueDoc),
				[]identifierSideTokenPair{{FieldID: "path:slug", Left: famLegacyIssueDocL, Right: famLegacyIssueDocR}},
				identifierReturnedMember{Path: "$.name", Value: famLegacyIssueDoc},
				identifierReturnedMember{Header: "Link", Value: identifierSuccessorLink("/issues/" + st.docIssue + "/artifacts?slug=" + url.QueryEscape(famLegacyIssueDoc))})
			if ansPath.status != http.StatusOK {
				t.Fatalf("GET v1 issue artifact by exact filename: status=%d", ansPath.status)
			}
			var docByName struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if err := json.Unmarshal(ansPath.body, &docByName); err != nil || docByName.ID != st.issueDocID || docByName.Name != famLegacyIssueDoc {
				t.Fatalf("v1 filename lookup did not match exact legacy CR document (err=%v)", err)
			}

			ans2 := getJSON(t, "/api/v2/projects/"+famLegacyProject+"/artifacts?slug="+url.QueryEscape(st.projDocSlug))
			if ans2.status != http.StatusOK {
				t.Fatalf("GET v2 project artifacts: status=%d", ans2.status)
			}
			var projList struct {
				Items []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"items"`
			}
			if err := json.Unmarshal(ans2.body, &projList); err != nil || len(projList.Items) != 1 || projList.Items[0].Name != famLegacyProjDoc {
				t.Fatalf("v2 project artifact read mismatch (err=%v len=%d)", err, len(projList.Items))
			}

			ans3 := getJSON(t, "/api/v2/agents/"+st.agentSessionID+"/artifacts?slug="+url.QueryEscape(st.agentFileSlug))
			if ans3.status != http.StatusOK {
				t.Fatalf("GET v2 agent artifacts: status=%d", ans3.status)
			}
			var agentList struct {
				Items []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"items"`
			}
			if err := json.Unmarshal(ans3.body, &agentList); err != nil || len(agentList.Items) != 1 || agentList.Items[0].Name != famLegacyAgentFile {
				t.Fatalf("v2 agent artifact read mismatch (err=%v len=%d)", err, len(agentList.Items))
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			lfName := strings.ReplaceAll(famLegacyIssueDoc, "\r", "\n")
			ans := getJSON(t, "/api/v2/artifacts/"+st.issueDocID)
			if ans.status != http.StatusOK {
				t.Fatalf("GET v2 issue artifact: status=%d", ans.status)
			}
			var doc struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(ans.body, &doc); err != nil || doc.Name != famLegacyIssueDoc || doc.Name == lfName {
				t.Fatalf("artifact name must preserve exact CR distinct from LF spelling")
			}

			// The access line writes this read's path, the by-name value's LF spelling, as it writes
			// any path, so the stop scan sets that spelling aside on this one request's line alone,
			// by a User-Agent that names the case and that no other request of the run sends.
			lfReq := identifierBuiltRequest{
				Method:     http.MethodGet,
				Path:       "/api/v1/issues/" + st.docIssue + "/artifacts/" + fieldRowPathEscape(lfName),
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("legacy-artifacts-line-feed-spelling-by-name"),
			}
			h.Rig.setAsideSeedLine(identifierSeedLine{
				Role:      stack.Role,
				UserAgent: lfReq.UserAgent,
				Tokens:    []identifierSideTokenPair{{FieldID: "path:slug", Left: famLegacyIssueDocL, Right: famLegacyIssueDocR}},
				Spelling:  fieldRowPathEscape(lfName),
			})
			lfPath, _, _ := stack.sendBuilt(t, lfReq)
			if lfPath.status != http.StatusNotFound {
				t.Fatalf("v1 filename lookup with LF spelling status=%d, want 404", lfPath.status)
			}
			lfProj := getJSON(t, "/api/v2/projects/"+famLegacyProject+"/artifacts?slug="+url.QueryEscape(strings.ReplaceAll(famLegacyProjDoc, "\r", "\n")))
			if lfProj.status != http.StatusOK || strings.Contains(string(lfProj.body), st.projDocID) {
				t.Fatalf("v2 project artifact lookup with LF filename must not match legacy CR document (status=%d)", lfProj.status)
			}
		})
	})

	t.Run("external-links", func(t *testing.T) {
		t.Run("exact-read", func(t *testing.T) {
			ans := getJSON(t, "/api/v1/issues/"+st.linkIssue)
			if ans.status != http.StatusOK {
				t.Fatalf("GET issue for external links: status=%d", ans.status)
			}
			var out struct {
				ExternalLinks []struct {
					URL string `json:"url"`
				} `json:"external_links"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil || len(out.ExternalLinks) == 0 || out.ExternalLinks[0].URL != famLegacyLink {
				t.Fatalf("external link read did not preserve exact trailing CR")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			lfURL := strings.ReplaceAll(famLegacyLink, "\r", "\n")
			if famLegacyLink == lfURL {
				t.Fatal("test invariant: CR and LF URL must differ")
			}
			ans := getJSON(t, "/api/v2/issues/"+st.linkIssue)
			if ans.status != http.StatusOK {
				t.Fatalf("GET v2 issue for external links: status=%d", ans.status)
			}
			var out struct {
				ExternalLinks []struct {
					URL string `json:"url"`
				} `json:"external_links"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil || len(out.ExternalLinks) == 0 || out.ExternalLinks[0].URL == lfURL || out.ExternalLinks[0].URL != famLegacyLink {
				t.Fatalf("external link member must keep exact CR bytes distinct from LF")
			}
		})
	})

	t.Run("fix-check", func(t *testing.T) {
		check := func(t *testing.T) string {
			t.Helper()
			ans := getJSON(t, "/api/v2/issues/"+st.stepIssue+"/steps")
			if ans.status != http.StatusOK {
				t.Fatalf("GET v2 steps: status=%d", ans.status)
			}
			var out struct {
				Items []struct {
					ID       string  `json:"id"`
					FixCheck *string `json:"fix_check"`
				} `json:"items"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			for _, it := range out.Items {
				if it.ID == st.stepID && it.FixCheck != nil {
					return *it.FixCheck
				}
			}
			t.Fatalf("step %s not found in GET /api/v2/issues/%s/steps", st.stepID, st.stepIssue)
			return ""
		}
		t.Run("exact-read", func(t *testing.T) {
			if got := check(t); got != famLegacyStep {
				t.Fatalf("fix_check sha=%s, want sha=%s", fieldRowHashString(got)[:12], fieldRowHashString(famLegacyStep)[:12])
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			if got := check(t); got == strings.ReplaceAll(famLegacyStep, "\r", "\n") {
				t.Fatal("fix_check was normalized to LF")
			}
		})
	})

	t.Run("session-group", func(t *testing.T) {
		readGroup := func(t *testing.T) (string, []string) {
			t.Helper()
			ans, _, _, _, clocks := stack.sendBuiltWitnessed(t, identifierBuiltRequest{
				Method:     http.MethodGet,
				Path:       "/api/v2/delivery/timeline",
				Credential: credPersonalPerson,
				UserAgent:  h.nextUserAgent("legacy-read"),
			})
			if ans.status != http.StatusOK {
				t.Fatalf("GET v2 delivery timeline: status=%d body=%s", ans.status, string(ans.body))
			}
			famLegacyCheckDefaultWindow(t, ans.body, clocks)
			var out struct {
				SessionGroups []struct {
					ID       string   `json:"id"`
					Name     string   `json:"name"`
					Sessions []string `json:"sessions"`
				} `json:"session_groups"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			for _, g := range out.SessionGroups {
				if g.ID == st.groupID {
					return g.Name, g.Sessions
				}
			}
			t.Fatalf("session group %s not found", st.groupID)
			return "", nil
		}
		t.Run("exact-read", func(t *testing.T) {
			name, sessions := readGroup(t)
			if name != famLegacyGrpName || !slices.Contains(sessions, famLegacyGrpMem) {
				t.Fatalf("session group did not preserve exact CR name/member")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			name, sessions := readGroup(t)
			if name == strings.ReplaceAll(famLegacyGrpName, "\r", "\n") || slices.Contains(sessions, strings.ReplaceAll(famLegacyGrpMem, "\r", "\n")) {
				t.Fatal("session group name or member was normalized to LF")
			}
		})
	})

	t.Run("deploy", func(t *testing.T) {
		readDeploy := func(t *testing.T) (string, string) {
			t.Helper()
			ans := getJSON(t, "/api/v1/deploys?repo="+url.QueryEscape(idRefGitHubFullRepo))
			if ans.status != http.StatusOK {
				t.Fatalf("GET v1 deploys: status=%d", ans.status)
			}
			var out struct {
				Deploys []struct {
					Program           string  `json:"program"`
					URL               string  `json:"url"`
					ConfigFingerprint *string `json:"config_fingerprint"`
				} `json:"deploys"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			for _, d := range out.Deploys {
				if d.Program == st.deployProgram && d.ConfigFingerprint != nil {
					return d.URL, *d.ConfigFingerprint
				}
			}
			t.Fatalf("deploy %s not found", st.deployProgram)
			return "", ""
		}
		t.Run("exact-read", func(t *testing.T) {
			u, fp := readDeploy(t)
			if u != famLegacyDeployURL || fp != famLegacyDeployFP {
				t.Fatal("deploy url or config_fingerprint did not preserve exact CR")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			u, fp := readDeploy(t)
			if u == strings.ReplaceAll(famLegacyDeployURL, "\r", "\n") || fp == strings.ReplaceAll(famLegacyDeployFP, "\r", "\n") {
				t.Fatal("deploy url or config_fingerprint was normalized to LF")
			}
		})
	})

	t.Run("dismissed-and-pinned", func(t *testing.T) {
		readMark := func(t *testing.T) []string {
			t.Helper()
			ans := getJSON(t, "/api/v2/me/marks/issue/"+st.dismIssue)
			if ans.status != http.StatusOK {
				t.Fatalf("GET v2 issue mark: status=%d", ans.status)
			}
			var out struct {
				PinnedItems []string `json:"pinned_items"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			return out.PinnedItems
		}
		t.Run("exact-read", func(t *testing.T) {
			if items := readMark(t); !slices.Contains(items, famLegacyDism) {
				t.Fatal("pinned_items did not preserve exact CR marker")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			if items := readMark(t); slices.Contains(items, strings.ReplaceAll(famLegacyDism, "\r", "\n")) {
				t.Fatal("pinned_items normalized CR marker to LF")
			}
		})
	})

	t.Run("design-gate", func(t *testing.T) {
		readGate := func(t *testing.T) string {
			t.Helper()
			ans := getJSON(t, "/api/v1/issues/"+st.gateIssue)
			if ans.status != http.StatusOK {
				t.Fatalf("GET issue for design gates: status=%d body=%s", ans.status, string(ans.body))
			}
			var out struct {
				DesignGates []struct {
					Step       string `json:"step"`
					ArtifactID string `json:"artifact_id"`
				} `json:"design_gates"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			for _, g := range out.DesignGates {
				if g.Step == "spec" {
					return g.ArtifactID
				}
			}
			t.Fatalf("spec design gate missing for %s", st.gateIssue)
			return ""
		}
		t.Run("exact-read", func(t *testing.T) {
			if got := readGate(t); got != famLegacyGate {
				t.Fatal("design gate artifact_id did not preserve exact CR")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			if got := readGate(t); got == strings.ReplaceAll(famLegacyGate, "\r", "\n") {
				t.Fatal("design gate artifact_id was normalized to LF")
			}
		})
	})

	t.Run("project-controller", func(t *testing.T) {
		readCtrl := func(t *testing.T) string {
			t.Helper()
			ans := getJSON(t, "/api/v1/projects/"+st.ctrlProject+"/controller")
			if ans.status != http.StatusOK {
				t.Fatalf("GET controller: status=%d", ans.status)
			}
			var out struct {
				Session *string `json:"session"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil || out.Session == nil {
				t.Fatalf("decode controller: err=%v", err)
			}
			return *out.Session
		}
		t.Run("exact-read", func(t *testing.T) {
			if got := readCtrl(t); got != famLegacyCtrl {
				t.Fatal("controller session did not preserve exact CR")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			if got := readCtrl(t); got == strings.ReplaceAll(famLegacyCtrl, "\r", "\n") {
				t.Fatal("controller session was normalized to LF")
			}
		})
	})

	t.Run("ask-followers", func(t *testing.T) {
		readFollowers := func(t *testing.T) []string {
			t.Helper()
			ans := getJSON(t, "/api/v1/asks/"+st.askID+"/followers")
			if ans.status != http.StatusOK {
				t.Fatalf("GET ask followers: status=%d", ans.status)
			}
			var out struct {
				Followers []struct {
					SessionID string `json:"session_id"`
				} `json:"followers"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(out.Followers))
			for _, f := range out.Followers {
				ids = append(ids, f.SessionID)
			}
			return ids
		}
		t.Run("exact-read", func(t *testing.T) {
			if ids := readFollowers(t); !slices.Contains(ids, famLegacyFoll) {
				t.Fatal("ask followers did not preserve exact CR session_id")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			if ids := readFollowers(t); slices.Contains(ids, strings.ReplaceAll(famLegacyFoll, "\r", "\n")) {
				t.Fatal("ask followers normalized CR session_id to LF")
			}
		})
	})

	t.Run("result-screenshots", func(t *testing.T) {
		readShots := func(t *testing.T) []string {
			t.Helper()
			ans := getJSON(t, "/api/v1/issues/"+st.resultIssue+"/results")
			if ans.status != http.StatusOK {
				t.Fatalf("GET issue results: status=%d", ans.status)
			}
			var out struct {
				Checks []struct {
					Results []struct {
						ID          string   `json:"id"`
						Screenshots []string `json:"screenshots"`
					} `json:"results"`
				} `json:"checks"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil {
				t.Fatal(err)
			}
			for _, chk := range out.Checks {
				for _, r := range chk.Results {
					if r.ID == st.resultID {
						return r.Screenshots
					}
				}
			}
			t.Fatalf("result %s not found in GET /api/v1/issues/%s/results", st.resultID, st.resultIssue)
			return nil
		}
		t.Run("exact-read", func(t *testing.T) {
			if shots := readShots(t); !slices.Equal(shots, []string{st.resultShot}) {
				t.Fatal("result screenshots did not preserve exact CR bytes")
			}
		})
		t.Run("line-feed-spelling-is-another-identifier", func(t *testing.T) {
			if shots := readShots(t); slices.Contains(shots, strings.ReplaceAll(st.resultShot, "\r", "\n")) {
				t.Fatal("result screenshots normalized CR to LF")
			}
		})
	})
}

// famLegacyJudge judges the whole rows of the legacy reads: w as W left them, b as B left them after
// upgrading its own copy of W's database and running the reads (nil where the run has no B, as in
// production mode), and h as the head left them. A place where b and h differ fails: this tree adds
// no migration to main's, so B applies every migration the head does. A place where w and h differ
// passes only where b holds h's value there, a migration the head applied and W had not writes it
// (r4NotRemovablePlace.writtenBy), and an entry of the W-to-B list names the member
// (identifierWToBListedMembers): it is reported with the entry and each such migration's file, and
// fails by name otherwise. An entry with a legacy rule for the place's table (Legacy) judges every
// such place of that table, and a place it refuses fails naming the entry. No message names a
// stored value.
func famLegacyJudge(w r4NotRemovableKeyImage, b *r4NotRemovableKeyImage, h r4NotRemovableKeyImage, migration func(version int64) (r4NotRemovableMigration, error)) (effects, failures []string) {
	var applied []r4NotRemovableMigration
	for _, version := range h.versions {
		if slices.Contains(w.versions, version) {
			continue
		}
		m, err := migration(version)
		if err != nil {
			failures = append(failures, fmt.Sprintf("migration %d that the head applied cannot be read: %v", version, err))
			continue
		}
		applied = append(applied, m)
	}
	differsOnBAndH := map[r4NotRemovablePlace]bool{}
	if b != nil {
		for _, place := range r4NotRemovableImageDiff(*b, h) {
			differsOnBAndH[place] = true
			failures = append(failures, fmt.Sprintf("%s differs between B's rows and the head's", place))
		}
	}
	for _, place := range r4NotRemovableImageDiff(w, h) {
		if differsOnBAndH[place] {
			continue
		}
		var by []string
		for _, m := range applied {
			if place.writtenBy(m.text) {
				by = append(by, m.name)
			}
		}
		table, column, _ := strings.Cut(place.at, ".")
		table, _, _ = strings.Cut(table, "[")
		var entries []string
		refused := map[string]error{}
		for _, listed := range identifierWToBListedMembers {
			if listed.Table != table {
				continue
			}
			if listed.Legacy != nil {
				if err := listed.Legacy(place.at, w.rows[place.key], h.rows[place.key]); err != nil {
					refused[listed.Entry] = err
					continue
				}
			}
			if listed.Member == column {
				entries = append(entries, listed.Entry)
			}
		}
		switch {
		case len(by) == 0:
			failures = append(failures, fmt.Sprintf("%s differs from the row W wrote, and no migration the head applied writes it", place))
		case len(refused) > 0:
			for _, entry := range slices.Sorted(maps.Keys(refused)) {
				failures = append(failures, fmt.Sprintf("%s differs from the row W wrote, written by migration %s, and the W-to-B list entry %s refuses it: %v", place, strings.Join(by, ", "), entry, refused[entry]))
			}
		case len(entries) == 0:
			failures = append(failures, fmt.Sprintf("%s differs from the row W wrote, written by migration %s, and no W-to-B list entry names %s.%s", place, strings.Join(by, ", "), table, column))
		default:
			effects = append(effects, fmt.Sprintf("%s written by migration %s, the W-to-B difference list entry %s names", place, strings.Join(by, ", "), strings.Join(entries, ", ")))
		}
	}
	return effects, failures
}

// TestLegacyJudgeHoldsBsRowsToHs holds the legacy judgment (famLegacyJudge) to B's rows and to the
// W-to-B list: rows the three builds hold alike pass with no effect; a column the head alone changed
// fails even though a migration both builds applied writes that column; a column a migration both
// applied rewrote fails where no list entry names it, and passes, named with its entry and the
// migration's file, where one does. WB-62's legacy rule (wtobWB62Legacy) passes the controller
// columns B's migration 20261221234500 adds and copies, and fails, naming WB-62, another value or
// another column of the row.
func TestLegacyJudgeHoldsBsRowsToHs(t *testing.T) {
	const added = int64(20270101000000)
	migrations := map[int64]r4NotRemovableMigration{added: {
		name: "20270101000000_render_stamp_fold.up.sql",
		text: "update issues set labels = lower(labels::text)::jsonb; update artifact_versions set renderer_version = 2;",
	}}
	migration := func(version int64) (r4NotRemovableMigration, error) {
		m, ok := migrations[version]
		if !ok {
			return r4NotRemovableMigration{}, fmt.Errorf("no migration %d", version)
		}
		return m, nil
	}
	image := func(labels, renderer string, versions ...int64) r4NotRemovableKeyImage {
		return r4NotRemovableKeyImage{versions: versions, rows: map[string]map[string]string{
			"labels":         {"issues[0].key": `"FLG0-1"`, "issues[0].labels": labels},
			"issue-artifact": {"artifact_versions[0].number": "1", "artifact_versions[0].renderer_version": renderer},
		}}
	}
	w := image(`["LGA\rLGB"]`, "1", 1)
	alike := image(`["LGA\rLGB"]`, "1", 1, added)
	if effects, failures := famLegacyJudge(w, &alike, image(`["LGA\rLGB"]`, "1", 1, added), migration); len(effects) != 0 || len(failures) != 0 {
		t.Fatalf("rows the three builds hold alike: effects %q failures %q, want none", effects, failures)
	}
	if _, failures := famLegacyJudge(w, &alike, image(`["lga\rlgb"]`, "1", 1, added), migration); len(failures) == 0 {
		t.Error("a legacy column the head alone changed passed as the effect of a migration B applied too")
	}
	unlisted := image(`["lga\rlgb"]`, "1", 1, added)
	if _, failures := famLegacyJudge(w, &unlisted, image(`["lga\rlgb"]`, "1", 1, added), migration); len(failures) != 1 || !strings.Contains(failures[0], "no W-to-B list entry names issues.labels") {
		t.Errorf("a column a migration both applied rewrote, which no list entry names: failures %q, want the one naming issues.labels", failures)
	}
	listed := image(`["LGA\rLGB"]`, "2", 1, added)
	effects, failures := famLegacyJudge(w, &listed, image(`["LGA\rLGB"]`, "2", 1, added), migration)
	if len(failures) != 0 || len(effects) != 1 || !strings.Contains(effects[0], "WB-19") || !strings.Contains(effects[0], migrations[added].name) {
		t.Errorf("a column a migration both applied rewrote, which WB-19 names: effects %q failures %q, want one effect naming WB-19 and the migration's file", effects, failures)
	}

	const binding = int64(20261221234500)
	bound, err := r4NotRemovableEmbeddedMigration(binding)
	if err != nil {
		t.Fatalf("read migration %d: %v", binding, err)
	}
	controller := func(session string, columns ...string) r4NotRemovableKeyImage {
		row := map[string]string{"project_controllers[0].project_key": `"FLG0"`, "project_controllers[0].session": session, "project_controllers[0].published_session": "null"}
		for i := 0; i+1 < len(columns); i += 2 {
			row["project_controllers[0]."+columns[i]] = columns[i+1]
		}
		versions := []int64{1}
		if len(columns) > 0 {
			versions = append(versions, binding)
		}
		return r4NotRemovableKeyImage{versions: versions, rows: map[string]map[string]string{"controller": row}}
	}
	byVersion := func(version int64) (r4NotRemovableMigration, error) {
		if version != binding {
			return r4NotRemovableMigration{}, fmt.Errorf("no migration %d", version)
		}
		return bound, nil
	}
	wController := controller(`"s-1"`)
	copied := controller(`"s-1"`, "status_session", `"s-1"`, "published_status_session", "null")
	effects, failures = famLegacyJudge(wController, &copied, copied, byVersion)
	if len(failures) != 0 || len(effects) != 2 || !strings.Contains(effects[0], "WB-62") || !strings.Contains(effects[1], "WB-62") {
		t.Errorf("the controller columns the migration added and copied: effects %q failures %q, want two effects naming WB-62", effects, failures)
	}
	for name, c := range map[string]struct {
		head r4NotRemovableKeyImage
		want string
	}{
		"a value the migration does not copy": {controller(`"s-1"`, "status_session", `"s-2"`, "published_status_session", "null"), "status_session is not session"},
		"another column of the row":           {controller(`"s-3"`, "status_session", `"s-3"`, "published_status_session", "null"), "WB-62 names no member session"},
	} {
		_, failures := famLegacyJudge(wController, &c.head, c.head, byVersion)
		if len(failures) != 1 || !strings.Contains(failures[0], "entry WB-62 refuses it") || !strings.Contains(failures[0], c.want) {
			t.Errorf("%s: failures %q, want one naming WB-62 and %q", name, failures, c.want)
		}
		t.Logf("must-fail control %s: %q", name, failures)
	}
}

// famLegacyCheckDefaultWindow holds a timeline read that named no window to its witness, the one
// bracket of the request that generated both of its clock samples, and to its producer's exact
// window derivations.
func famLegacyCheckDefaultWindow(t *testing.T, body []byte, clocks map[string]identifierClockValue) {
	t.Helper()
	root, err := decodeStrictJSON(body)
	if err != nil {
		t.Fatalf("decode the default-window timeline: %v", err)
	}
	if len(clocks) == 0 {
		t.Fatal("the default-window timeline read carries no mapped clock value to witness")
	}
	for _, path := range sortedMapKeys(clocks, nil) {
		value, _ := identifierJSONPathValue(root, path)
		raw, ok := value.(string)
		if !ok {
			t.Errorf("default-window timeline %s is not a timestamp string", path)
			continue
		}
		if err := identifierClockValueError(raw, clocks[path].identifierMappedClock, clocks[path].Witness); err != nil {
			t.Errorf("default-window timeline %s: %v", path, err)
		}
	}
	if err := identifierDefaultWindowError(root, []string{"$.window", "$.measures.window"}, "$.measures.computed_at"); err != nil {
		t.Errorf("default-window timeline: %v", err)
	}
	t.Logf("default-window timeline witness: %s", clocks["$.measures.computed_at"].Witness.summary())
}
