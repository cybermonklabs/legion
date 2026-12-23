//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const (
	actRowLegacyProject         = "ARLG"
	actRowLegacyLabelLeft       = "ARLGLBL"
	actRowLegacyLabelRight      = "ARLGPART"
	actRowLegacyLabel           = actRowLegacyLabelLeft + "\r" + actRowLegacyLabelRight
	actRowLegacyLabelLF         = actRowLegacyLabelLeft + "\n" + actRowLegacyLabelRight
	actRowLegacyFollower        = "ses-arlg-fol\r-01"
	actRowLegacyCommentFollower = "ses-arlg-cfol\r-01"
	actRowLegacyDocLeft         = "ARLGDOCL"
	actRowLegacyDocRight        = "ARLGDOCR"
	actRowLegacyDocName         = actRowLegacyDocLeft + "\r" + actRowLegacyDocRight + ".md"
	actRowLegacyProjDocName     = "legacy-proj\r-note.md"
	actRowLegacyAgentFileName   = "legacy-agent\r-file.txt"
	actRowLegacyURL             = "https://github.com/acme/widgets/pull/42\r"
	actRowLegacyGroupName       = "Legacy\rCrew"
	actRowLegacyGroupMember     = "ses-arlg-grp\r-01"
	actRowLegacyGateArtifact    = "gate-arlg\r-art"
	actRowLegacyAuthorSession   = "ses-arlg-auth\r-01"
	actRowLegacyWorkflowPath    = ".github/workflows/arlg\r-deploy.yml"
	actRowLegacyPRWorkflowPath  = ".github/workflows/arlg\r-pr.yml"
)

type actRowLegacyFixtures struct {
	mu               sync.Mutex
	seeded           bool
	IssueKey         string
	DocID            string
	DocSlug          string
	ProjectDocID     string
	ProjectDocSlug   string
	AgentDocID       string
	AgentDocSlug     string
	AskID            string
	CommentID        string
	AuthoredComment  string
	AuthoredResultID string
	MessageID        string
	GroupID          string
	ScreenshotRef    string
	WarningLabelHits map[string]int
}

var actRowLegacy = &actRowLegacyFixtures{WarningLabelHits: map[string]int{}}

// actRowExactRead is an unchanged reader's read of a stored legacy value by that value: the side
// tokens of the lone-CR value it sends, and the members of its answer that return the value.
type actRowExactRead struct {
	tokens   []identifierSideTokenPair
	returned []identifierReturnedMember
}

func actRowSeedLegacyReaders(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	actRowLegacy.mu.Lock()
	defer actRowLegacy.mu.Unlock()
	if actRowLegacy.seeded {
		return
	}
	w.ensureSeedProject(t, actRowLegacyProject)

	createIssue := actRowSendAs(t, w, credSharedAgent, http.MethodPost, "/api/v1/issues", actRowMustJSON(t, map[string]any{
		"project": actRowLegacyProject,
		"title":   "Legacy reader fixture issue",
		"labels":  []string{actRowLegacyLabel},
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}))
	if createIssue.status != http.StatusCreated {
		t.Fatalf("W seed legacy labeled issue: status=%d body=%s", createIssue.status, string(createIssue.body))
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(createIssue.body, &created); err != nil || created.Key == "" {
		t.Fatalf("W decode legacy issue: err=%v body=%s", err, string(createIssue.body))
	}
	actRowLegacy.IssueKey = created.Key

	for _, pat := range []string{"/api/v1/issues", "/api/v2/issues", "/api/v2/projects/" + actRowLegacyProject + "/issues"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			p := actRowAppendQueryParam(pat, "label", actRowLegacyLabel)
			if !strings.Contains(pat, "/projects/") {
				p = actRowAppendQueryParam(p, "project", actRowLegacyProject)
			}
			ans := actRowSendAs(t, w, credPersonalPerson, method, p, "")
			if ans.status != http.StatusOK {
				t.Fatalf("W label filter baseline %s %s: status=%d body=%s", method, pat, ans.status, string(ans.body))
			}
			if method == http.MethodGet && !strings.Contains(string(ans.body), created.Key) {
				t.Fatalf("W label filter baseline %s did not match seeded legacy issue %s", pat, created.Key)
			}
			actRowLegacy.WarningLabelHits[method+" "+pat] = ans.status
		}
	}

	patchLink := actRowSendAs(t, w, credSharedAgent, http.MethodPatch, "/api/v1/issues/"+created.Key, actRowMustJSON(t, map[string]any{
		"external_links": []map[string]string{{"url": actRowLegacyURL, "kind": "pr"}},
		"actor":          map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}))
	if patchLink.status != http.StatusOK {
		t.Fatalf("W seed legacy external link: status=%d body=%s", patchLink.status, string(patchLink.body))
	}

	docAns := actRowSendAs(t, w, credSharedAgent, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts", actRowMustJSON(t, map[string]any{
		"name":    actRowLegacyDocName,
		"content": "Legacy issue document.\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}))
	if docAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy issue doc: status=%d body=%s", docAns.status, string(docAns.body))
	}
	var docOut struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(docAns.body, &docOut); err != nil || docOut.Artifact.ID == "" {
		t.Fatalf("W decode legacy issue doc: err=%v", err)
	}
	actRowLegacy.DocID, actRowLegacy.DocSlug = docOut.Artifact.ID, docOut.Artifact.Slug

	projDocAns := actRowSendAs(t, w, credSharedAgent, http.MethodPost, "/api/v1/projects/"+actRowLegacyProject+"/artifacts", actRowMustJSON(t, map[string]any{
		"name":    actRowLegacyProjDocName,
		"content": "Legacy project document.\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}))
	if projDocAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy project doc: status=%d body=%s", projDocAns.status, string(projDocAns.body))
	}
	var projDocOut struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(projDocAns.body, &projDocOut); err != nil || projDocOut.Artifact.ID == "" {
		t.Fatalf("W decode legacy project doc: err=%v", err)
	}
	actRowLegacy.ProjectDocID, actRowLegacy.ProjectDocSlug = projDocOut.Artifact.ID, projDocOut.Artifact.Slug

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", actRowLegacyAgentFileName)
	_ = mw.WriteField("actor", actRowMustJSON(t, map[string]string{"kind": "session", "id": idRefBrokerSession}))
	fw, err := mw.CreateFormFile("file", "legacy-agent-file.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("legacy agent bytes"))
	_ = mw.Close()
	mpH := w.credentialHeaders(t, credSharedAgent, http.MethodPost, "/api/v1/agents/"+idRefBrokerSession+"/artifacts")
	mpH.Set("Content-Type", mw.FormDataContentType())
	mpH.Set("User-Agent", "actrow-seed-legacy-agent-doc")
	agentDocAns := doHTTPRequest(t, w.DirectHTTP, http.MethodPost, w.Process.url("/api/v1/agents/"+idRefBrokerSession+"/artifacts"), idRefCanonicalHost, mpH, mpBuf.String())
	if agentDocAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy agent artifact: status=%d body=%s", agentDocAns.status, string(agentDocAns.body))
	}
	var agentDocOut struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(agentDocAns.body, &agentDocOut); err != nil || agentDocOut.Artifact.ID == "" {
		t.Fatalf("W decode legacy agent artifact: err=%v", err)
	}
	actRowLegacy.AgentDocID, actRowLegacy.AgentDocSlug = agentDocOut.Artifact.ID, agentDocOut.Artifact.Slug

	env := &identifierCaseEnv{Stack: w, Project: actRowLegacyProject, Seq: 910001}
	askID := actRowSeedAsk(t, env, created.Key, "Legacy follower question?")
	actRowLegacy.AskID = askID
	followAsk := actRowSendAs(t, w, credPersonCookie, http.MethodPut, "/api/v1/asks/"+askID+"/followers/"+url.PathEscape(actRowLegacyFollower), "{}")
	if followAsk.status != http.StatusNoContent {
		t.Fatalf("W seed legacy ask follower: status=%d body=%s", followAsk.status, string(followAsk.body))
	}

	commentID := actRowSeedPersonComment(t, env, created.Key, "Legacy comment follower thread.")
	actRowLegacy.CommentID = commentID
	followComment := actRowSendAs(t, w, credPersonCookie, http.MethodPut, "/api/v1/comments/"+commentID+"/followers/"+url.PathEscape(actRowLegacyCommentFollower), "{}")
	if followComment.status != http.StatusNoContent {
		t.Fatalf("W seed legacy comment follower: status=%d body=%s", followComment.status, string(followComment.body))
	}

	authoredComment := actRowSendAs(t, w, credSharedAgent, http.MethodPost, "/api/v1/issues/"+created.Key+"/comments", actRowMustJSON(t, map[string]any{
		"body":  "Comment by legacy lone-CR session.",
		"actor": map[string]string{"kind": "session", "id": actRowLegacyAuthorSession},
	}))
	if authoredComment.status != http.StatusCreated {
		t.Fatalf("W seed legacy authored comment: status=%d body=%s", authoredComment.status, string(authoredComment.body))
	}
	var acOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(authoredComment.body, &acOut); err != nil || acOut.ID == "" {
		t.Fatalf("W decode legacy authored comment: err=%v", err)
	}
	actRowLegacy.AuthoredComment = acOut.ID

	msgAns := actRowSendAs(t, w, credPersonCookie, http.MethodPost, "/api/v1/agents/"+actRowMessageTarget+"/messages", actRowMustJSON(t, map[string]any{
		"body":     "Legacy direct thread message.",
		"delivery": "steer",
	}))
	if msgAns.status != http.StatusCreated {
		t.Fatalf("W seed direct message: status=%d body=%s", msgAns.status, string(msgAns.body))
	}
	var msgOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(msgAns.body, &msgOut); err != nil || msgOut.ID == "" {
		t.Fatalf("W decode direct message: err=%v", err)
	}
	actRowLegacy.MessageID = msgOut.ID

	grpAns := actRowSendAs(t, w, credPersonCookie, http.MethodPost, "/api/v1/delivery/session-groups", actRowMustJSON(t, map[string]any{
		"name":     actRowLegacyGroupName,
		"sessions": []string{actRowLegacyGroupMember},
	}))
	if grpAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy session group: status=%d body=%s", grpAns.status, string(grpAns.body))
	}
	var grpOut struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(grpAns.body, &grpOut); err != nil || grpOut.ID == "" {
		t.Fatalf("W decode legacy session group: err=%v", err)
	}
	actRowLegacy.GroupID = grpOut.ID

	delivAns := actRowSendAs(t, w, credPersonCookie, http.MethodPut, "/api/v1/settings/delivery", actRowMustJSON(t, map[string]any{
		"deploy_repo":             idRefGitHubFullRepo,
		"deploy_workflow_path":    actRowLegacyWorkflowPath,
		"pr_checks_workflow_path": actRowLegacyPRWorkflowPath,
		"production_job_names":    []string{"prod\r-job"},
		"population_authors":      []string{"bot\r-author"},
		"excluded_repos":          []string{"acme/excl\r-repo"},
	}))
	if delivAns.status != http.StatusOK {
		t.Fatalf("W seed legacy delivery settings: status=%d body=%s", delivAns.status, string(delivAns.body))
	}

	daemonTok := "actrow-daemon-" + actRowLegacyProject
	daemonSess := ciphertoken.LegionDaemonSessionPrefix + actRowLegacyProject
	identifierBrokerSays(w.Rig.broker, daemonTok, ciphertoken.Introspection{
		Active:       true,
		Session:      daemonSess,
		Person:       idRefPersonEmail,
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{actRowLegacyProject},
		Scope:        ciphertoken.ScopeLegionStatus,
		ExpiresAt:    time.Now().Add(2 * time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   w.Rig.agentCaller.JKT(),
	})
	ctrlPath := "/api/v1/projects/" + actRowLegacyProject + "/controller"
	ctrlSigned := w.Rig.agentCaller.Signed(t, http.MethodPut, idRefCanonicalOrigin+ctrlPath, daemonTok)
	ctrlH := http.Header{
		"Authorization": {ctrlSigned.Header.Get("Authorization")},
		"DPoP":          {ctrlSigned.Header.Get("DPoP")},
		"User-Agent":    {"actrow-seed-legacy-controller"},
	}
	ctrlAns := doHTTPRequest(t, w.DirectHTTP, http.MethodPut, w.Process.url(ctrlPath), idRefCanonicalHost, ctrlH,
		actRowMustJSON(t, map[string]any{"session": "ctrl-arlg\r-01", "revision": 1}))
	if ctrlAns.status != http.StatusOK {
		t.Fatalf("W seed legacy controller: status=%d body=%s", ctrlAns.status, string(ctrlAns.body))
	}

	gateAns := actRowSendAs(t, w, credSharedAgent, http.MethodPut, "/api/v1/issues/"+created.Key+"/design-gates", actRowMustJSON(t, map[string]any{
		"gates": []map[string]any{{"step": "spec", "artifact_id": actRowLegacyGateArtifact}},
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}))
	if gateAns.status != http.StatusOK {
		t.Fatalf("W seed legacy design gate: status=%d body=%s", gateAns.status, string(gateAns.body))
	}

	actRowSeedIssueDoc(t, env, created.Key, "verification.md",
		":::check{#arlg-legacy-check surface=\"api\" run=\"legacy check run\"}\nThe stored result remains readable.\n:::\n")
	imageSlug := actRowSeedResultImage(t, w, created.Key)
	resAns := actRowSendAs(t, w, credSharedAgent, http.MethodPost, "/api/v1/issues/"+created.Key+"/results", actRowMustJSON(t, map[string]any{
		"check":            "arlg-legacy-check",
		"verdict":          "pass",
		"commit":           idRefGitHubCommit,
		"surface":          "api",
		"run":              "legacy check run",
		"observed":         "observed legacy result",
		"negative_control": "Removed the comparison and observed the check fail.",
		"screenshots":      []string{fmt.Sprintf("dispatch://%s/artifact/%s\r", created.Key, imageSlug)},
		"actor":            map[string]string{"kind": "session", "id": actRowLegacyAuthorSession},
	}))
	if resAns.status != http.StatusCreated {
		t.Fatalf("W seed legacy result: status=%d body=%s", resAns.status, string(resAns.body))
	}
	var resOut struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resAns.body, &resOut); err != nil || resOut.Result.ID == "" {
		t.Fatalf("W decode legacy result: err=%v body=%s", err, string(resAns.body))
	}
	actRowLegacy.AuthoredResultID = resOut.Result.ID

	actRowLegacy.seeded = true
}

func actRowSeedResultImage(t *testing.T, stack *identifierRoleStack, issueKey string) string {
	t.Helper()
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("name", "legacy-result.png"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="legacy-result.png"`},
		"Content-Type":        {"image/png"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(pngBytes); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/issues/" + issueKey + "/artifacts"
	headers := stack.credentialHeaders(t, credPersonCookie, http.MethodPost, path)
	headers.Set("Content-Type", writer.FormDataContentType())
	headers.Set("User-Agent", "actrow-seed-result-image")
	ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodPost, stack.Process.url(path), idRefCanonicalHost, headers, body.String())
	if ans.status != http.StatusCreated {
		t.Fatalf("W seed result image: status=%d body=%s", ans.status, string(ans.body))
	}
	var out struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Artifact.Slug == "" {
		t.Fatalf("W decode result image: err=%v body=%s", err, string(ans.body))
	}
	return out.Artifact.Slug
}

func actRowRunLegacyReaders(t *testing.T, h *identifierRefusalsHarness) {
	t.Helper()

	t.Run("label-filter", func(t *testing.T) {
		upgradedH := h.ensureUpgradedFromWarning(t)
		targetStacks := []*identifierRoleStack{upgradedH}
		if h.Inputs.Mode == idRefModeComplete {
			targetStacks = []*identifierRoleStack{h.ensureBaseOn(t, h.UpgradedDB), upgradedH}
		}
		labelTokens := []identifierSideTokenPair{{FieldID: "?label", Left: actRowLegacyLabelLeft, Right: actRowLegacyLabelRight}}
		for _, read := range []struct{ pat, member string }{
			{"/api/v1/issues", "$[0].labels[0]"},
			{"/api/v2/issues", "$.items[0].labels[0]"},
			{"/api/v2/projects/" + actRowLegacyProject + "/issues", "$.items[0].labels[0]"},
		} {
			pat := read.pat
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				name := strings.ToLower(method) + "-" + actRowSlug(pat)
				t.Run(name, func(t *testing.T) {
					for _, stack := range targetStacks {
						pExact := actRowAppendQueryParam(pat, "label", actRowLegacyLabel)
						pLF := actRowAppendQueryParam(pat, "label", actRowLegacyLabelLF)
						pOnly := actRowAppendQueryParam(pat, "label", "\r")
						if !strings.Contains(pat, "/projects/") {
							pExact = actRowAppendQueryParam(pExact, "project", actRowLegacyProject)
							pLF = actRowAppendQueryParam(pLF, "project", actRowLegacyProject)
							pOnly = actRowAppendQueryParam(pOnly, "project", actRowLegacyProject)
						}
						exactReq := identifierBuiltRequest{
							Method: method, Path: pExact, Credential: credPersonalPerson,
							UserAgent:  "actrow-label-exact-" + stack.Role + "-" + name,
							SideTokens: labelTokens,
						}
						ans, _, logs := stack.sendBuilt(t, exactReq)
						if identifierEnforcingRole(stack.Input.Role) {
							// The exact read returns the stored label at its one issue's one label, and
							// a HEAD returns no body.
							var returned []identifierReturnedMember
							if method == http.MethodGet {
								returned = append(returned, identifierReturnedMember{Path: read.member, Value: actRowLegacyLabel})
							}
							identifierLeakScan(t, "reads/label-filter/"+name+"/"+stack.Role, exactReq, ans, logs, labelTokens, returned...)
						}
						if ans.status != http.StatusOK {
							t.Errorf("%s %s %s exact legacy label: status=%d want 200", stack.Role, method, pat, ans.status)
						}
						if actRowLegacy.IssueKey != "" && method == http.MethodGet {
							if !strings.Contains(string(ans.body), actRowLegacy.IssueKey) {
								t.Errorf("%s %s %s exact legacy label did not return %s", stack.Role, method, pat, actRowLegacy.IssueKey)
							}
						}
						if method == http.MethodHead && len(ans.body) != 0 {
							t.Errorf("%s HEAD %s returned %d body bytes", stack.Role, pat, len(ans.body))
						}
						if stack.Role != "B" && !strings.HasPrefix(stack.Role, "B-") {
							parsed, err := parseDispatchLogOutput([]byte(strings.Join(logs, "\n")))
							if err != nil || len(parsed.Warnings) != 0 {
								t.Errorf("%s %s %s label read emitted %d warnings, want 0: the head build warns on no read", stack.Role, method, pat, len(parsed.Warnings))
							}
						}
						if actRowLegacy.IssueKey != "" && method == http.MethodGet {
							lfAns, _, _ := stack.sendBuilt(t, identifierBuiltRequest{
								Method: method, Path: pLF, Credential: credPersonalPerson,
								UserAgent: "actrow-label-lf-" + stack.Role + "-" + name,
							})
							if lfAns.status != http.StatusOK || strings.Contains(string(lfAns.body), actRowLegacy.IssueKey) {
								t.Errorf("%s %s %s LF spelling unexpectedly matched legacy CR label (status=%d)", stack.Role, method, pat, lfAns.status)
							}
						}
						onlyReq := identifierBuiltRequest{
							Method: method, Path: pOnly, Credential: credPersonalPerson,
							UserAgent: "actrow-label-only-" + stack.Role + "-" + name,
						}
						onlyAns, _, onlyLogs := stack.sendBuilt(t, onlyReq)
						if identifierEnforcingRole(stack.Input.Role) {
							identifierLeakScan(t, "reads/label-filter/"+name+"/"+stack.Role+"/only", onlyReq, onlyAns, onlyLogs, nil)
						}
						if onlyAns.status != http.StatusBadRequest {
							t.Errorf("%s %s %s only-CR label compat: status=%d want 400 LABELS_INPUT", stack.Role, method, pat, onlyAns.status)
						}
					}
				})
			}
		}
	})

	t.Run("boundary-removed", func(t *testing.T) {
		f := actRowEnsureReadFixtures(t, h.Head)
		routes := []string{
			"/api/v1/agents/known?id=" + idRefBrokerSession,
			"/api/v2/known-sessions?id=" + idRefBrokerSession,
			"/api/v1/users",
			"/api/v2/users",
			"/api/v1/issues/" + f.IssueKey + "/subscribers",
			"/api/v2/issues/" + f.IssueKey + "/subscribers",
			"/api/v1/artifacts/" + f.ProjectDocID + "/subscribers",
			"/api/v2/artifacts/" + f.ProjectDocID + "/subscribers",
		}
		for _, pat := range routes {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				name := strings.ToLower(method) + "-" + actRowSlug(pat)
				t.Run(name, func(t *testing.T) {
					p := actRowAppendQueryParam(pat, "session", actRowSideLeft+"\r"+actRowSideRight)
					tokens := []identifierSideTokenPair{{FieldID: "?session", Left: actRowSideLeft, Right: actRowSideRight}}
					req := identifierBuiltRequest{
						Method: method, Path: p, Credential: credPersonalPerson,
						UserAgent:  "actrow-removed-" + name,
						SideTokens: tokens,
					}
					ans, _, logs := h.Head.sendBuilt(t, req)
					identifierLeakScan(t, "reads/boundary-removed/"+name, req, ans, logs, tokens)
					if ans.status != http.StatusOK {
						t.Errorf("H %s %s with lone-CR ?session: status=%d want 200", method, pat, ans.status)
					}
					parsed, err := parseDispatchLogOutput([]byte(strings.Join(logs, "\n")))
					if err != nil || len(parsed.Warnings) != 0 {
						t.Errorf("H %s %s emitted %d warnings, want 0", method, pat, len(parsed.Warnings))
					}
				})
			}
		}
	})

	if actRowLegacy.seeded {
		upgradedH := h.ensureUpgradedFromWarning(t)
		var upgradedB *identifierRoleStack
		if h.Inputs.Mode == idRefModeComplete {
			upgradedB = h.ensureBaseOn(t, h.UpgradedDB)
		}

		t.Run("unchanged-readers", func(t *testing.T) {
			// An exact read gives the side tokens of the stored lone-CR value it reads by and the
			// members its answer returns that value at (actRowExactRead); the head's answer and lines
			// hold the value nowhere else (identifierLeakScan).
			checkReader := func(name, method, path string, cred identifierCredentialKind, wantNeedle string, exact ...actRowExactRead) {
				t.Run(name, func(t *testing.T) {
					var read actRowExactRead
					if len(exact) > 0 {
						read = exact[0]
					}
					reqB := identifierBuiltRequest{
						Method: method, Path: path, Credential: cred, UserAgent: "actrow-ur-b-" + name, SideTokens: read.tokens,
					}
					reqH := identifierBuiltRequest{
						Method: method, Path: path, Credential: cred, UserAgent: "actrow-ur-h-" + name, SideTokens: read.tokens,
					}
					var ansB httpAnswer
					var winB identifierTimeWindow
					var clocksB map[string]identifierClockValue
					if upgradedB != nil {
						ansB, _, winB, _, clocksB = upgradedB.sendBuiltWitnessed(t, reqB)
					}
					ansH, _, winH, logsH, clocksH := upgradedH.sendBuiltWitnessed(t, reqH)
					if read.tokens != nil {
						identifierLeakScan(t, "reads/unchanged-readers/"+name, reqH, ansH, logsH, read.tokens, read.returned...)
						for _, member := range read.returned {
							if member.Header != "" && upgradedB != nil && !slices.Contains(ansB.header.Values(member.Header), member.Value) {
								t.Errorf("%s: B's %s holds no value byte for byte the head's returned %s holds", name, member.Header, member.Header)
							}
						}
					}
					if upgradedB != nil && ansB.status != http.StatusOK {
						t.Errorf("%s %s: status B=%d want 200", method, path, ansB.status)
						return
					}
					if ansH.status != http.StatusOK {
						t.Errorf("%s %s: status %s=%d want 200", method, path, upgradedH.Input.Role, ansH.status)
						return
					}
					if method == http.MethodGet && wantNeedle != "" {
						needle := wantNeedle
						if strings.ContainsRune(needle, '\r') {
							needle = strings.Trim(actRowMustJSON(t, needle), `"`)
						}
						if !strings.Contains(string(ansH.body), needle) {
							t.Errorf("%s %s: %s response missing expected legacy identifier marker", method, path, upgradedH.Input.Role)
						}
					}
					if upgradedB != nil {
						obsB := identifierObservedAnswer{
							Method: method, Status: ansB.status, Header: ansB.header,
							Body: ansB.body, Window: winB, BuildCommit: upgradedB.Health.Commit, Clocks: clocksB,
						}
						obsH := identifierObservedAnswer{
							Method: method, Status: ansH.status, Header: ansH.header,
							Body: ansH.body, Window: winH, BuildCommit: upgradedH.Health.Commit, Clocks: clocksH,
						}
						if method == http.MethodHead {
							obsB.PairedGET = upgradedB.sendPairedGET(t, "B "+name, reqB, ansB, winB)
							obsH.PairedGET = upgradedH.sendPairedGET(t, "H "+name, reqH, ansH, winH)
						}
						cmp := compareIdentifierAnswers(obsB, obsH, identifierComparisonConfig{Mode: compareBToH})
						if !cmp.Equal {
							t.Errorf("%s %s: B-to-H mismatch: %s", method, path, strings.Join(cmp.Differences, "; "))
						}
					} else if method == http.MethodHead {
						_ = upgradedH.sendPairedGET(t, upgradedH.Input.Role+" "+name, reqH, ansH, winH)
					}
					parsed, err := parseDispatchLogOutput([]byte(strings.Join(logsH, "\n")))
					if err != nil || len(parsed.Warnings) != 0 {
						t.Errorf("%s %s %s emitted %d warnings, want 0", upgradedH.Input.Role, method, path, len(parsed.Warnings))
					}
				})
			}

			for _, ver := range []string{"v1", "v2"} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					checkReader("comment-followers-"+ver+"-"+strings.ToLower(method), method,
						"/api/"+ver+"/comments/"+actRowLegacy.CommentID+"/followers", credPersonalPerson, actRowLegacyCommentFollower)
				}
			}
			checkReader("ask-followers-v1", http.MethodGet,
				"/api/v1/asks/"+actRowLegacy.AskID+"/followers", credPersonalPerson, actRowLegacyFollower)

			checkReader("getArtifact-v1", http.MethodGet, "/api/v1/artifacts/"+actRowLegacy.DocID, credPersonalPerson, actRowLegacy.DocID)
			checkReader("getArtifactV2", http.MethodGet, "/api/v2/artifacts/"+actRowLegacy.DocID, credPersonalPerson, actRowLegacy.DocID)
			checkReader("listArtifacts-v1", http.MethodGet, "/api/v1/issues/"+actRowLegacy.IssueKey+"/artifacts", credPersonalPerson, actRowLegacy.DocID)
			checkReader("loadArtifactByRefKey-issue-slug", http.MethodGet,
				"/api/v1/issues/"+actRowLegacy.IssueKey+"/artifacts/"+url.PathEscape(actRowLegacy.DocSlug), credPersonalPerson, actRowLegacy.DocID)
			checkReader("lookupArtifactByNameOrSlug-issue-name", http.MethodGet,
				"/api/v1/issues/"+actRowLegacy.IssueKey+"/artifacts/"+url.PathEscape(actRowLegacyDocName), credPersonalPerson, actRowLegacy.DocID,
				actRowExactRead{
					tokens: []identifierSideTokenPair{{FieldID: "path:slug", Left: actRowLegacyDocLeft, Right: actRowLegacyDocRight}},
					returned: []identifierReturnedMember{
						{Path: "$.name", Value: actRowLegacyDocName},
						{Header: "Link", Value: identifierSuccessorLink("/issues/" + actRowLegacy.IssueKey + "/artifacts?slug=" + url.QueryEscape(actRowLegacyDocName))},
					},
				})
			checkReader("listProjectArtifacts-v1", http.MethodGet, "/api/v1/projects/"+actRowLegacyProject+"/artifacts", credPersonalPerson, actRowLegacy.ProjectDocID)
			checkReader("listProjectArtifactsV2-slug", http.MethodGet,
				actRowAppendQueryParam("/api/v2/projects/"+actRowLegacyProject+"/artifacts", "slug", actRowLegacy.ProjectDocSlug), credPersonalPerson, actRowLegacy.ProjectDocID)
			checkReader("listAgentArtifactsV2-slug", http.MethodGet,
				actRowAppendQueryParam("/api/v2/agents/"+idRefBrokerSession+"/artifacts", "slug", actRowLegacy.AgentDocSlug), credPersonalPerson, actRowLegacy.AgentDocID)

			checkReader("readableThreadAs-v1", http.MethodGet,
				actRowAppendQueryParam("/api/v1/messages/"+actRowLegacy.MessageID, "session", actRowMessageTarget), credPersonalPerson, actRowLegacy.MessageID)
			checkReader("readableThreadAs-v2", http.MethodGet,
				actRowAppendQueryParam("/api/v2/messages/"+actRowLegacy.MessageID, "session", actRowMessageTarget), credPersonalPerson, actRowLegacy.MessageID)

			t.Run("issueRefKeys-v2", func(t *testing.T) {
				p := actRowAppendQueryParam("/api/v2/issues", "ref", "acme/widgets#42")
				var ansB httpAnswer
				var winB identifierTimeWindow
				if upgradedB != nil {
					ansB, winB, _ = upgradedB.sendBuilt(t, identifierBuiltRequest{
						Method: http.MethodGet, Path: p, Credential: credPersonalPerson, UserAgent: "actrow-ur-b-issueRefKeys",
					})
				}
				ansH, winH, logsH := upgradedH.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodGet, Path: p, Credential: credPersonalPerson, UserAgent: "actrow-ur-h-issueRefKeys",
				})
				if upgradedB != nil && ansB.status != http.StatusOK {
					t.Errorf("GET %s: status B=%d want 200", p, ansB.status)
					return
				}
				if ansH.status != http.StatusOK {
					t.Errorf("GET %s: status %s=%d want 200", p, upgradedH.Input.Role, ansH.status)
					return
				}
				if strings.Contains(string(ansH.body), actRowLegacy.IssueKey) {
					t.Errorf("GET %s: exact url=any($1) unexpectedly normalized legacy CR URL to match %s", p, actRowLegacy.IssueKey)
				}
				if upgradedB != nil {
					cmp := compareIdentifierAnswers(
						identifierObservedAnswer{Method: http.MethodGet, Status: ansB.status, Header: ansB.header, Body: ansB.body, Window: winB, BuildCommit: upgradedB.Health.Commit},
						identifierObservedAnswer{Method: http.MethodGet, Status: ansH.status, Header: ansH.header, Body: ansH.body, Window: winH, BuildCommit: upgradedH.Health.Commit},
						identifierComparisonConfig{Mode: compareBToH},
					)
					if !cmp.Equal {
						t.Errorf("GET %s: B-to-H mismatch: %s", p, strings.Join(cmp.Differences, "; "))
					}
				}
				parsed, err := parseDispatchLogOutput([]byte(strings.Join(logsH, "\n")))
				if err != nil || len(parsed.Warnings) != 0 {
					t.Errorf("%s GET %s emitted %d warnings, want 0", upgradedH.Input.Role, p, len(parsed.Warnings))
				}
			})

			checkReader("delivery-settings-v1", http.MethodGet, "/api/v1/settings/delivery", credPersonalPerson, "")
			checkReader("delivery-settings-v2", http.MethodGet, "/api/v2/settings/delivery", credPersonalPerson, "")
			windowTo := time.Now().UTC().Truncate(time.Second)
			windowFrom := windowTo.Add(-24 * time.Hour)
			timelinePath := actRowAppendQueryParam(
				actRowAppendQueryParam("/api/v2/delivery/timeline", "from", windowFrom.Format(time.RFC3339)),
				"to", windowTo.Format(time.RFC3339),
			)
			checkReader("session-groups-timeline-v2", http.MethodGet, timelinePath, credPersonalPerson, actRowLegacy.GroupID)
			checkReader("controller-v1", http.MethodGet, "/api/v1/projects/"+actRowLegacyProject+"/controller", credPersonalPerson, "")
			checkReader("controller-v2", http.MethodGet, "/api/v2/projects/"+actRowLegacyProject+"/controller", credPersonalPerson, "")
			checkReader("design-gates-issue-v1", http.MethodGet, "/api/v1/issues/"+actRowLegacy.IssueKey, credPersonalPerson, actRowLegacy.IssueKey)
			checkReader("design-gates-issue-v2", http.MethodGet, "/api/v2/issues/"+actRowLegacy.IssueKey, credPersonalPerson, actRowLegacy.IssueKey)
			checkReader("results-v1", http.MethodGet, "/api/v1/issues/"+actRowLegacy.IssueKey+"/results", credPersonalPerson, "")

			t.Run("not-author-stored-compare", func(t *testing.T) {
				body := actRowMustJSON(t, map[string]any{
					"body":  "Unauthorized edit attempt.",
					"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				})
				ansH, _, _ := upgradedH.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPatch, Path: "/api/v1/comments/" + actRowLegacy.AuthoredComment,
					Body: body, Credential: credSharedAgent, UserAgent: "actrow-not-author-h",
				})
				rb, err := parseRefusalBody(ansH.body)
				if ansH.status != http.StatusForbidden || err != nil || rb.Code != "NOT_AUTHOR" {
					t.Errorf("NOT_AUTHOR stored compare: status=%d code=%q err=%v, want 403 NOT_AUTHOR", ansH.status, rb.Code, err)
				}
			})

			t.Run("retraction-forbidden-stored-compare", func(t *testing.T) {
				body := actRowMustJSON(t, map[string]any{
					"reason": "Unauthorized retraction attempt.",
					"actor":  map[string]string{"kind": "session", "id": idRefSharedAgentSess},
				})
				ansH, _, _ := upgradedH.sendBuilt(t, identifierBuiltRequest{
					Method: http.MethodPost, Path: "/api/v1/results/" + actRowLegacy.AuthoredResultID + "/retract",
					Body: body, Credential: credSharedAgent, UserAgent: "actrow-retract-forbid-h",
				})
				rb, err := parseRefusalBody(ansH.body)
				if ansH.status != http.StatusForbidden || err != nil || rb.Code != "RETRACTION_FORBIDDEN" {
					t.Errorf("RETRACTION_FORBIDDEN stored compare: status=%d code=%q err=%v, want 403 RETRACTION_FORBIDDEN", ansH.status, rb.Code, err)
				}
			})
		})
	}

	t.Run("v27-branch-consumption", func(t *testing.T) {
		env := &identifierCaseEnv{Stack: h.Head, Project: "ARBC", Seq: 920001}
		h.Head.ensureSeedProject(t, env.Project)
		sessionTokens := []identifierSideTokenPair{{FieldID: "?session", Left: actRowSideLeft, Right: actRowSideRight}}

		t.Run("correctionActor-broker-reads-no-act", func(t *testing.T) {
			docID, _ := actRowSeedProjectDoc(t, env, "bc-doc-v1.md", "Branch consumption doc.\n")
			for _, ver := range []string{"v1", "v2"} {
				p := actRowAppendQueryParam("/api/"+ver+"/artifacts/"+docID, "session", actRowSideLeft+"\r"+actRowSideRight)
				req := identifierBuiltRequest{
					Method:     http.MethodPatch,
					Path:       p,
					Body:       actRowMustJSON(t, map[string]any{"name": "bc-renamed-" + ver + ".md"}),
					Credential: credBrokerPerson,
					UserAgent:  "actrow-bc-correction-" + ver,
					SideTokens: sessionTokens,
				}
				ans, _, logs := h.Head.sendBuilt(t, req)
				identifierLeakScan(t, "reads/v27-branch-consumption/correctionActor-"+ver, req, ans, logs, sessionTokens)
				if ans.status != http.StatusOK {
					t.Errorf("correctionActor broker %s with lone-CR ?session: status=%d want 200", ver, ans.status)
				}
				parsed, err := parseDispatchLogOutput([]byte(strings.Join(logs, "\n")))
				if err != nil || len(parsed.Warnings) != 0 {
					t.Errorf("correctionActor broker %s emitted %d warnings, want 0", ver, len(parsed.Warnings))
				}
			}
		})

		t.Run("same-session-subscriber-early-return", func(t *testing.T) {
			subEnv := &identifierCaseEnv{Stack: h.Head, Project: "ARBCS", Seq: 920002}
			issue := actRowSeedIssue(t, subEnv, "Same-session subscriber")
			topic := "notifications.dispatch.issue." + issue.Key + ".>"
			actRowRegisterListenerSession(t, h.Head, idRefBrokerSession, "Broker own sub", []string{topic})
			p := actRowAppendQueryParam("/api/v1/issues/"+issue.Key+"/subscribers/"+idRefBrokerSession, "session", actRowSideLeft+"\r"+actRowSideRight)
			req := identifierBuiltRequest{
				Method:     http.MethodDelete,
				Path:       p,
				Credential: credBrokerPerson,
				UserAgent:  "actrow-bc-same-sub",
				SideTokens: sessionTokens,
			}
			ans, _, logs := h.Head.sendBuilt(t, req)
			identifierLeakScan(t, "reads/v27-branch-consumption/same-session-subscriber", req, ans, logs, sessionTokens)
			if ans.status != http.StatusNoContent {
				t.Errorf("same-session subscriber DELETE with lone-CR ?session: status=%d want 204", ans.status)
			}
			parsed, err := parseDispatchLogOutput([]byte(strings.Join(logs, "\n")))
			if err != nil || len(parsed.Warnings) != 0 {
				t.Errorf("same-session subscriber DELETE emitted %d warnings, want 0", len(parsed.Warnings))
			}
		})

		t.Run("same-session-follower-early-return", func(t *testing.T) {
			folEnv := &identifierCaseEnv{Stack: h.Head, Project: "ARBCF", Seq: 920003}
			issue := actRowSeedIssue(t, folEnv, "Same-session follower")
			askID := actRowSeedAsk(t, folEnv, issue.Key, "Same-session follower ask?")
			p := actRowAppendQueryParam("/api/v1/asks/"+askID+"/followers/"+idRefBrokerSession, "session", actRowSideLeft+"\r"+actRowSideRight)
			req := identifierBuiltRequest{
				Method:     http.MethodPut,
				Path:       p,
				Body:       "{}",
				Credential: credBrokerPerson,
				UserAgent:  "actrow-bc-same-fol",
				SideTokens: sessionTokens,
			}
			ans, _, logs := h.Head.sendBuilt(t, req)
			identifierLeakScan(t, "reads/v27-branch-consumption/same-session-follower", req, ans, logs, sessionTokens)
			if ans.status != http.StatusNoContent {
				t.Errorf("same-session follower PUT with lone-CR ?session: status=%d want 204", ans.status)
			}
			parsed, err := parseDispatchLogOutput([]byte(strings.Join(logs, "\n")))
			if err != nil || len(parsed.Warnings) != 0 {
				t.Errorf("same-session follower PUT emitted %d warnings, want 0", len(parsed.Warnings))
			}
		})
	})
}
