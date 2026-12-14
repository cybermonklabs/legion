//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	preBootDigests map[string]string
}

var famLegacyState = &famLegacySeeded{
	preBootDigests: map[string]string{},
}

var famLegacyStateMu sync.Mutex

func init() {
	registerIdentifierWarningSeeder("famLegacySeed", famLegacySeedOnWarning)
	registerIdentifierFamily(identifierFamilyHook{
		Name:            "legacy",
		Modes:           []string{idRefModeComplete, idRefModeProduction},
		Implemented:     true,
		NeedsUpgradedDB: true,
		Run:             famLegacyRun,
	})
}

func famLegacyDigestRow(t *testing.T, stack *identifierRoleStack, query string, args ...any) string {
	t.Helper()
	rows, err := stack.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s legacy digest query (%s): %v", stack.Role, query, err)
	}
	defer rows.Close()
	h := sha256.New()
	count := 0
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("%s scan legacy digest row: %v", stack.Role, err)
		}
		_, _ = h.Write([]byte(line))
		_, _ = h.Write([]byte{'\n'})
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s iterate legacy digest rows: %v", stack.Role, err)
	}
	if count == 0 {
		t.Fatalf("%s legacy digest query returned 0 rows: %s", stack.Role, query)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func famLegacyCaptureDigests(t *testing.T, stack *identifierRoleStack, st *famLegacySeeded) map[string]string {
	t.Helper()
	return map[string]string{
		"labels": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT key, labels FROM issues WHERE key = $1) r`, st.labelIssue),
		"external-links": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT issue_key, url FROM issue_external_links WHERE issue_key = $1 ORDER BY url) r`, st.linkIssue),
		"fix-check": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT id, attributes->>'fix_check' AS fix_check FROM workflow_nodes WHERE id = $1) r`, st.stepID),
		"issue-artifact": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT id, name, slug FROM artifacts WHERE id = $1::uuid) r`, st.issueDocID),
		"project-artifact": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT id, name, slug FROM artifacts WHERE id = $1::uuid) r`, st.projDocID),
		"agent-artifact": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT id, name, slug FROM artifacts WHERE id = $1::uuid) r`, st.agentFileID),
		"session-group": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT g.id, g.name, m.session_id FROM delivery_session_groups g JOIN delivery_session_group_members m ON m.group_id = g.id WHERE g.id = $1::uuid ORDER BY m.session_id) r`, st.groupID),
		"deploy": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT repo, program, url, config_fingerprint FROM deploys WHERE repo = $1 AND program = $2) r`, idRefGitHubFullRepo, st.deployProgram),
		"dismissed": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT issue_key, dismissed FROM user_issue_state WHERE issue_key = $1) r`, st.dismIssue),
		"design-gate": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT issue, step, artifact_id FROM design_gates WHERE issue = $1 ORDER BY step) r`, st.gateIssue),
		"project-controller": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT project_key, session, published_session FROM project_controllers WHERE project_key = $1) r`, st.ctrlProject),
		"ask-follower": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT ask_id, session_id FROM ask_followers WHERE ask_id = $1::uuid AND session_id = $2) r`, st.askID, famLegacyFoll),
		"comment-follower": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT comment_id, session_id, follows FROM comment_thread_follows WHERE comment_id = $1::uuid AND session_id = $2) r`, st.commentID, famLegacyFoll),
		"result-screenshot": famLegacyDigestRow(t, stack,
			`SELECT row_to_json(r)::text FROM (SELECT id, screenshots FROM check_results WHERE id = $1::uuid) r`, st.resultID),
	}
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
	// Capture pre-head-boot digests on W's database before W stops and H migrates/boots on it.
	st.preBootDigests = famLegacyCaptureDigests(t, w, st)

	famLegacyStateMu.Lock()
	*famLegacyState = *st
	famLegacyStateMu.Unlock()
}

func famLegacySeedDirectSQL(t *testing.T, stack *identifierRoleStack) {
	t.Helper()
	ctx := context.Background()
	fieldRowEnsureProject(t, stack, famLegacyProject)
	const ctrlProj = "FLGC"
	fieldRowEnsureProject(t, stack, ctrlProj)

	labelIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy label issue")
	if _, err := stack.Pool.Exec(ctx, `UPDATE issues SET labels = ARRAY[$2::text] WHERE key = $1`, labelIssue, famLegacyLabel); err != nil {
		t.Fatal(err)
	}

	linkIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy external link issue")
	if _, err := stack.Pool.Exec(ctx, `INSERT INTO issue_external_links (issue_key, url, kind) VALUES ($1, $2, 'url')`, linkIssue, famLegacyLink); err != nil {
		t.Fatal(err)
	}

	stepIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy step fix_check issue")
	stepID := fieldRowDeterministicUUID("famLegacy-step-prod")
	fieldRowPutStep(t, stack, stepIssue, stepID, famLegacyProject)
	if _, err := stack.Pool.Exec(ctx, `UPDATE workflow_nodes SET attributes = jsonb_set(attributes, '{fix_check}', to_jsonb($2::text)) WHERE id = $1`, stepID, famLegacyStep); err != nil {
		t.Fatal(err)
	}

	docIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy artifact issue")
	issueDocID, issueDocSlug := fieldRowUploadDocument(t, stack, docIssue, "legacy-issue-seed.md", "# Legacy issue doc\n")
	if _, err := stack.Pool.Exec(ctx, `UPDATE artifacts SET name = $2 WHERE id = $1::uuid`, issueDocID, famLegacyIssueDoc); err != nil {
		t.Fatal(err)
	}

	projUploadAns := famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/projects/"+famLegacyProject+"/artifacts", map[string]any{
		"name":    "legacy-proj-seed.md",
		"content": "# Legacy project doc\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}, http.StatusCreated)
	var projUpload struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(projUploadAns.body, &projUpload)
	if _, err := stack.Pool.Exec(ctx, `UPDATE artifacts SET name = $2 WHERE id = $1::uuid`, projUpload.Artifact.ID, famLegacyProjDoc); err != nil {
		t.Fatal(err)
	}

	agentSess := fieldRowDeterministicUUID("famLegacy-agent-session-prod")
	mpBytes, mpCT := fieldRowBuildMultipart(t, []fieldRowMPPart{
		{Field: "name", Body: []byte("legacy-agent-seed.bin")},
		{Field: "actor", Body: []byte(`{"kind":"session","id":"` + idRefSharedAgentSess + `"}`)},
		{Field: "file", Filename: "legacy.bin", ContentType: "application/octet-stream", Body: []byte("legacy binary")},
	})
	agentAns := fieldRowDirectSend(t, stack, credPersonalPerson, http.MethodPost,
		"/api/v1/agents/"+agentSess+"/artifacts", string(mpBytes), http.Header{"Content-Type": {mpCT}})
	var agentUpload struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	_ = json.Unmarshal(agentAns.body, &agentUpload)
	if _, err := stack.Pool.Exec(ctx, `UPDATE artifacts SET name = $2 WHERE id = $1::uuid`, agentUpload.Artifact.ID, famLegacyAgentFile); err != nil {
		t.Fatal(err)
	}

	groupID := fieldRowCreateSessionGroup(t, stack, "lg-seed-grp", []string{"lg-seed-mem"})
	if _, err := stack.Pool.Exec(ctx, `UPDATE delivery_session_groups SET name = $2 WHERE id = $1::uuid`, groupID, famLegacyGrpName); err != nil {
		t.Fatal(err)
	}
	if _, err := stack.Pool.Exec(ctx, `UPDATE delivery_session_group_members SET session_id = $2 WHERE group_id = $1::uuid`, groupID, famLegacyGrpMem); err != nil {
		t.Fatal(err)
	}
	var settingsCount int
	if err := stack.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM delivery_settings`).Scan(&settingsCount); err == nil && settingsCount == 0 {
		famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPut, "/api/v1/settings/delivery",
			fieldRowDeliverySettingsPayload("deploy_workflow_path", ".github/workflows/lg-seed.yml"), http.StatusOK)
	}

	const deployProg = "lg-legacy-prog"
	famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/deploys", map[string]any{
		"repo":               idRefGitHubFullRepo,
		"program":            deployProg,
		"commit":             idRefGitHubCommit,
		"url":                "https://deploys.example.test/clean",
		"config_fingerprint": "clean-fp",
	}, http.StatusCreated)
	if _, err := stack.Pool.Exec(ctx, `UPDATE deploys SET url = $3, config_fingerprint = $4 WHERE repo = $1 AND program = $2`,
		idRefGitHubFullRepo, deployProg, famLegacyDeployURL, famLegacyDeployFP); err != nil {
		t.Fatal(err)
	}

	dismIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy dismissed issue")
	famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPut, "/api/v1/me/issues/"+dismIssue+"/state", map[string]any{
		"dismissed": []string{"clean-seed"},
	}, http.StatusOK)
	dismJSON, _ := json.Marshal([]string{famLegacyDism})
	if _, err := stack.Pool.Exec(ctx, `UPDATE user_issue_state SET dismissed = $2::jsonb WHERE issue_key = $1`, dismIssue, string(dismJSON)); err != nil {
		t.Fatal(err)
	}

	gateIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy gate issue")
	if _, err := stack.Pool.Exec(ctx, `INSERT INTO design_gates (issue, step, artifact_id) VALUES ($1, 'spec', $2)`, gateIssue, famLegacyGate); err != nil {
		t.Fatal(err)
	}

	if _, err := stack.Pool.Exec(ctx, `INSERT INTO project_controllers (project_key, session, written_at, publication_revision, published_session) VALUES ($1, $2, NOW(), 1, $2) ON CONFLICT (project_key) DO UPDATE SET session = EXCLUDED.session, published_session = EXCLUDED.published_session`, ctrlProj, famLegacyCtrl); err != nil {
		t.Fatal(err)
	}

	follIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy follower issue")
	askID := fieldRowCreateAsk(t, stack, follIssue, "Legacy follower ask?")
	fieldRowSeedFollowerSQL(t, stack, "ask", askID, famLegacyFoll)
	commentID := fieldRowCreateComment(t, stack, follIssue, "Legacy follower comment")
	fieldRowSeedFollowerSQL(t, stack, "comment", commentID, famLegacyFoll)

	resultIssue, _ := fieldRowCreateIssue(t, stack, famLegacyProject, "Legacy screenshot issue")
	fieldRowUploadDocument(t, stack, resultIssue, "verification.md", fieldRowTwoChecks)
	_, shotSlug := fieldRowUploadImage(t, stack, resultIssue, "shot.png")
	resultShot := "dispatch://" + resultIssue + "/artifact/" + shotSlug + " " + famLegacyShotL + "\r" + famLegacyShotR
	resAns := famWholeSetMustStatus(t, stack, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+resultIssue+"/results", map[string]any{
		"check":            "k1",
		"verdict":          "pass",
		"commit":           idRefGitHubCommit,
		"negative_control": "Removed guard and check failed.",
		"screenshots":      []string{"dispatch://" + resultIssue + "/artifact/" + shotSlug},
		"actor":            map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}, http.StatusCreated)
	var recOut struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(resAns.body, &recOut)
	if _, err := stack.Pool.Exec(ctx, `UPDATE check_results SET screenshots = ARRAY[$2::text] WHERE id = $1::uuid`, recOut.Result.ID, resultShot); err != nil {
		t.Fatal(err)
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
	st.preBootDigests = famLegacyCaptureDigests(t, stack, st)

	famLegacyStateMu.Lock()
	*famLegacyState = *st
	famLegacyStateMu.Unlock()
}

func famLegacyRun(t *testing.T, h *identifierRefusalsHarness) {
	var stack *identifierRoleStack
	if h.Inputs.Mode == idRefModeComplete {
		stack = h.ensureUpgradedFromWarning(t)
	} else {
		// Production mode seeds delivery settings and deploys directly, which require the GitHub App.
		stack = h.startGitHubEntryStack(t, "legacy-production", h.Inputs.Head, false)
		famLegacySeedDirectSQL(t, stack)
	}
	famLegacyStateMu.Lock()
	st := *famLegacyState
	preDigests := map[string]string{}
	for k, v := range famLegacyState.preBootDigests {
		preDigests[k] = v
	}
	famLegacyStateMu.Unlock()
	if !st.seeded {
		t.Fatalf("legacy fixtures were not seeded before running")
	}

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

	t.Run("labels", func(t *testing.T) {
		t.Run("exact-read", func(t *testing.T) {
			for _, path := range []string{
				"/api/v1/issues?" + url.Values{"project": {famLegacyProject}, "label": {famLegacyLabel}}.Encode(),
				"/api/v2/issues?" + url.Values{"project": {famLegacyProject}, "label": {famLegacyLabel}}.Encode(),
				"/api/v2/projects/" + famLegacyProject + "/issues?" + url.Values{"label": {famLegacyLabel}}.Encode(),
			} {
				ans := getJSON(t, path)
				if ans.status != http.StatusOK || !strings.Contains(string(ans.body), st.labelIssue) {
					t.Fatalf("exact label read %s: status=%d missing %s", path, ans.status, st.labelIssue)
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

			ansPath := getJSON(t, "/api/v1/issues/"+st.docIssue+"/artifacts/"+fieldRowPathEscape(famLegacyIssueDoc))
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

			lfPath := getJSON(t, "/api/v1/issues/"+st.docIssue+"/artifacts/"+fieldRowPathEscape(lfName))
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

	t.Run("unchanged", func(t *testing.T) {
		afterDigests := famLegacyCaptureDigests(t, stack, &st)
		keys := make([]string, 0, len(preDigests))
		for k := range preDigests {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			beforeSHA := preDigests[k]
			afterSHA := afterDigests[k]
			if beforeSHA != afterSHA {
				t.Errorf("legacy row %s changed across upgrade/reads: before=%s after=%s",
					k, beforeSHA[:12], afterSHA[:min(12, len(afterSHA))])
			}
		}
		t.Logf("verified %d legacy row digests unchanged between pre-head-boot and post-read", len(keys))
	})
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
