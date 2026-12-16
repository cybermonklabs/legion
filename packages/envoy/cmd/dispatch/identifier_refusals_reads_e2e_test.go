//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type actRowReadMount struct {
	pattern string
	arms    []string
}

var actRowReadMounts = []actRowReadMount{
	{"/api/v1/agents/{session_id}/artifacts", nil},
	{"/api/v1/agents/{session_id}/messages", nil},
	{"/api/v1/broadcasts", nil},
	{"/api/v1/broadcasts/{id}", nil},
	{"/api/v1/credential-grants", nil},
	{"/api/v1/credential-requests", nil},
	{"/api/v1/credentials/capabilities", nil},
	{"/api/v1/definitions/{id}", nil},
	{"/api/v1/inbox", nil},
	{"/api/v1/issues", []string{"pinned=true"}},
	{"/api/v1/machine-logins", nil},
	{"/api/v1/me/agent-tokens", nil},
	{"/api/v1/me/agents/state", nil},
	{"/api/v1/me/answers", nil},
	{"/api/v1/me/asks/by-session", nil},
	{"/api/v1/me/asks/waiting-count", nil},
	{"/api/v1/me/definitions", nil},
	{"/api/v1/me/documents/{id}/read", nil},
	{"/api/v1/me/replies", nil},
	{"/api/v1/me/reviews", nil},
	{"/api/v1/me/state", nil},
	{"/api/v1/people/{login}/nodes", nil},
	{"/api/v1/projects/{key}/asks/waiting-count", nil},
	{"/api/v1/settings/project-default-assignees", nil},
	{"/api/v1/signins", nil},
	{"/api/v2/agents/{session_id}/artifacts", []string{"no-slug"}},
	{"/api/v2/agents/{session_id}/messages", nil},
	{"/api/v2/artifacts/{id}/asks", []string{"include=mark"}},
	{"/api/v2/asks", []string{"waiting_on=me", "include=mark"}},
	{"/api/v2/asks/{id}", []string{"include=mark"}},
	{"/api/v2/broadcasts", nil},
	{"/api/v2/broadcasts/{id}", nil},
	{"/api/v2/credential-grants", nil},
	{"/api/v2/credential-requests", nil},
	{"/api/v2/definitions/{id}", nil},
	{"/api/v2/issues", []string{"pinned=true"}},
	{"/api/v2/issues/{key}/asks", []string{"include=mark"}},
	{"/api/v2/machine-logins", nil},
	{"/api/v2/me/agent-tokens", nil},
	{"/api/v2/me/answers", nil},
	{"/api/v2/me/asks/by-session", nil},
	{"/api/v2/me/asks/waiting-count", nil},
	{"/api/v2/me/definitions", nil},
	{"/api/v2/me/marks", nil},
	{"/api/v2/me/marks/{kind}/{id}", nil},
	{"/api/v2/me/signins", nil},
	{"/api/v2/me/threads", nil},
	{"/api/v2/nodes", nil},
	{"/api/v2/projects/{key}/asks/waiting-count", nil},
	{"/api/v2/projects/{key}/issues", []string{"pinned=true"}},
	{"/api/v2/settings/credential-broker", nil},
}

func init() {
	for _, mount := range actRowReadMounts {
		arms := mount.arms
		if len(arms) == 0 {
			arms = []string{""}
		}
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, arm := range arms {
				for _, credential := range []string{"person-token", "broker-own-session", "broker-other-session"} {
					branch := credential
					if arm != "" {
						branch = arm + "/" + credential
					}
					actRowRegisterDefs([]actRowEntryDef{{
						ID: actRowID(method, mount.pattern, "?session", branch), Method: method, Pattern: mount.pattern,
						Field: "?session", Branch: branch, Forms: actRowFormsRead,
					}}, actRowBuildRead)
				}
			}
		}
	}
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "actRow-reader-baselines", Seed: actRowSeedReadBaselines})
	// The legacy reader rows, which label-filter and unchanged-readers read on the migrated
	// database, are seeded on the top-level test after the read baselines by a seeder of their
	// own: their delivery settings write checks the deploy repository through the GitHub App
	// (PUT /api/v1/settings/delivery), and no read baseline needs the App.
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "actRow-legacy-readers", App: true, Seed: actRowSeedLegacyReaders})
	registerIdentifierFamily(identifierFamilyHook{
		Name: "reads", Modes: []string{idRefModeComplete, idRefModeProduction}, Implemented: true, NeedsUpgradedDB: true,
		Run: actRowRunReads,
	})
}

func actRowEnsureReadFixtures(t *testing.T, stack *identifierRoleStack) *actRowReadFixtures {
	t.Helper()
	st := actRowStateFor(stack)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.readFixtures != nil {
		return st.readFixtures
	}
	env := &identifierCaseEnv{Stack: stack, Project: "ARDR", Seq: 900001}
	stack.ensureSeedProject(t, env.Project)
	issue := actRowSeedIssue(t, env, "Reader fixtures")
	projectDoc, slug := actRowSeedProjectDoc(t, env, "reader-fixture.md", "A transaction commits all writes together.\n")
	ask := actRowSeedAsk(t, env, issue.Key, "Which reader fixture should proceed?")
	comment := actRowSeedPersonComment(t, env, issue.Key, "Reader fixture thread.")
	st.readFixtures = &actRowReadFixtures{
		IssueKey: issue.Key, PrimaryDocID: issue.PrimaryDocID,
		ProjectDocID: projectDoc, ProjectDocSlug: slug,
		AskID: ask, CommentID: comment, ThreadID: comment,
	}
	return st.readFixtures
}

func actRowBuildRead(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string, cred actRowCredKind, session string, tokens []identifierSideTokenPair) identifierBuiltRequest {
	t.Helper()
	actRowEnsureBrokerRelays(t, env.Stack)
	path := strings.ReplaceAll(entry.Pattern, "{session_id}", idRefBrokerSession)
	path = strings.ReplaceAll(path, "{login}", idRefPersonEmail)
	path = strings.ReplaceAll(path, "{kind}", "issue")
	if strings.ContainsAny(path, "{}") {
		f := actRowEnsureReadFixtures(t, env.Stack)
		if strings.Contains(entry.Pattern, "/projects/{key}") {
			path = strings.ReplaceAll(path, "{key}", "ARDR")
		} else {
			path = strings.ReplaceAll(path, "{key}", f.IssueKey)
		}
		switch {
		case strings.Contains(entry.Pattern, "/broadcasts/{id}"):
			if f.BroadcastID == "" {
				body := actRowMustJSON(t, map[string]any{
					"body":        "Reader fixture broadcast.",
					"delivery":    "steer",
					"session_ids": []string{actRowEnsureBroadcastSession(t, env.Stack)},
				})
				ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/broadcasts", body)
				if ans.status != http.StatusCreated {
					t.Fatalf("seed reader broadcast: status=%d", ans.status)
				}
				var out struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
					t.Fatalf("decode reader broadcast: err=%v", err)
				}
				f.BroadcastID = out.ID
				actRowNoteBroadcastBody(env.Stack, "Reader fixture broadcast.")
				env.Stack.quiesce(t, "after seed reader broadcast")
			}
			path = strings.ReplaceAll(path, "{id}", f.BroadcastID)
		case strings.Contains(entry.Pattern, "/definitions/{id}"):
			if f.DefinitionID == "" {
				body := actRowMustJSON(t, map[string]any{"document": f.ProjectDocID, "words": []string{"transaction"}})
				ans := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPost, "/api/v1/definitions", body)
				if ans.status != http.StatusCreated {
					t.Fatalf("seed reader definition: status=%d", ans.status)
				}
				var out struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
					t.Fatalf("decode reader definition: err=%v", err)
				}
				f.DefinitionID = out.ID
				actRowNoteDefinitionID(env.Stack, out.ID)
			}
			path = strings.ReplaceAll(path, "{id}", f.DefinitionID)
		case strings.Contains(entry.Pattern, "/me/marks/"):
			path = strings.ReplaceAll(path, "{id}", f.IssueKey)
		case strings.Contains(entry.Pattern, "/asks/{id}"):
			path = strings.ReplaceAll(path, "{id}", f.AskID)
		default:
			path = strings.ReplaceAll(path, "{id}", f.ProjectDocID)
		}
		actRowUpdateCase(env.Seq, env.Stack, func(r *actRowCaseRecord) {
			r.IssueKey = f.IssueKey
			r.PrimaryDocID = f.PrimaryDocID
			r.ArtifactID = f.ProjectDocID
			r.AskID = f.AskID
			r.CommentID = f.CommentID
			r.BroadcastID = f.BroadcastID
			r.DefinitionID = f.DefinitionID
		})
	}
	if strings.HasPrefix(entry.Branch, "pinned=true/") {
		path = actRowAppendQueryParam(path, "pinned", "true")
	}
	if strings.HasPrefix(entry.Branch, "include=mark/") {
		path = actRowAppendQueryParam(path, "include", "mark")
	}
	if strings.HasPrefix(entry.Branch, "waiting_on=me/") {
		path = actRowAppendQueryParam(path, "waiting_on", "me")
	}
	if entry.Pattern == "/api/v2/nodes" {
		path = actRowAppendQueryParam(path, "person", idRefPersonEmail)
	}
	if strings.HasPrefix(path, "/api/v1/") && (entry.Pattern == "/api/v1/credential-grants" || entry.Pattern == "/api/v1/credential-requests") {
		path = actRowAppendQueryParam(path, "approver", "me")
	}
	path = actRowAppendQueryParam(path, "session", session)
	req := identifierBuiltRequest{Method: entry.Method, Path: path, SideTokens: tokens}
	if entry.Method == http.MethodHead {
		// A HEAD reads its own as_of and sends none of it: only that value's encoding reaches the
		// HEAD, through its Content-Length.
		req.HeadVolatileTimestamps = sortedMapKeys(identifierMappedClockPaths(http.MethodHead, path), nil)
	}
	return req
}

type actRowReadCapture struct {
	entry    identifierInventoryEntry
	form     string
	clean    identifierObservedAnswer
	dirty    identifierObservedAnswer
	warnings int
}

var (
	actRowReadCapturesMu sync.Mutex
	actRowWarningReads   = map[string]actRowReadCapture{}
)

// The W seeding runs on the harness's top-level test, so a subtest named outside the reads
// family is one a -run selector of that family leaves out. Each W baseline is named under the
// reads case it serves.
func actRowSeedReadBaselines(t *testing.T, w *identifierRoleStack) {
	t.Helper()
	inv := loadIdentifierInventory(t)
	for _, entry := range inv.Entries {
		if entry.Row != 2 || entry.Class != "reads" || entry.warningBuildMode() != "reads" {
			continue
		}
		for _, form := range actRowReadCRForms(entry) {
			t.Run("reads/"+entry.ID+"/"+form+"/w-baseline", func(t *testing.T) {
				capture := actRowObserveRead(t, w, entry, form)
				actRowReadCapturesMu.Lock()
				actRowWarningReads[entry.ID+"/"+form] = capture
				actRowReadCapturesMu.Unlock()
			})
		}
	}
}

// The only form names no session, so on every route it reaches the token's own-session answer,
// not the other-session branch. It runs for that branch only where W does not mount the route,
// since there B's answer to it is the whole baseline H must keep.
func actRowReadCRForms(entry identifierInventoryEntry) []string {
	if strings.HasSuffix(entry.Branch, "broker-other-session") && entry.warningBuildMode() != "absent" {
		return []string{"leading", "interior", "trailing"}
	}
	return []string{"leading", "interior", "trailing", "only"}
}

// actRowReadKey names one of a read form's two requests, label "clean" or "cr", alike on every
// build: its User-Agent, and the key its exchange hook keeps the person's pins under.
func actRowReadKey(label string, entry identifierInventoryEntry, form string) string {
	return "actrow-read-" + label + "-" + entry.ID + "-" + form
}

func actRowObserveRead(t *testing.T, stack *identifierRoleStack, entry identifierInventoryEntry, form string) actRowReadCapture {
	t.Helper()
	cred := actRowCredKindFromBranch(entry.Branch)
	env := &identifierCaseEnv{Stack: stack, Project: "ARDR", Seq: 900002, Form: form}
	dirtyValue, _ := actRowSessionValue(form, cred, idRefBrokerSession)
	cleanValue, _ := actRowSessionValue("ordinary", cred, idRefBrokerSession)
	want := entry.Status
	cleanForm := "ordinary"
	if cred == actRowCredBrokerOwn && form == "interior" {
		cleanValue, want, cleanForm = actRowOtherSession, http.StatusForbidden, form
	}
	if cred == actRowCredBrokerOther && form == "only" {
		cleanValue, want, cleanForm = "", http.StatusOK, form
	}
	clean := actRowBuildRead(t, env, entry, cleanForm, cred, cleanValue, nil)
	dirty := actRowBuildRead(t, env, entry, form, cred, dirtyValue, nil)
	clean.Credential, dirty.Credential = credPersonalPerson, credPersonalPerson
	if cred != actRowCredPersonal {
		clean.Credential, dirty.Credential = credBrokerPerson, credBrokerPerson
	}
	clean.UserAgent = actRowReadKey("clean", entry, form)
	dirty.UserAgent = actRowReadKey("cr", entry, form)
	if hook := actRowAgentPinHook(entry, env.Seq); hook.Read != nil {
		clean.ExchangeHook = identifierExchangeHook{Key: clean.UserAgent, Read: hook.Read}
		dirty.ExchangeHook = identifierExchangeHook{Key: dirty.UserAgent, Read: hook.Read}
	}
	stack.openWindow(t, stack.Role+" before read "+entry.ID)
	// A read that lists the caller's tokens answers its own credential's last_used_at, which the read
	// stamps once a minute has passed since the last stamp; a stamp falling due between the clean and
	// the CR read, or their paired GETs, would differ between them and from the other stack.
	if _, err := stack.Pool.Exec(context.Background(), `UPDATE agent_tokens SET last_used_at = now() - interval '59.5 seconds' WHERE token_hash = sha256(convert_to($1, 'UTF8'))`, stack.Creds.PersonalPersonToken); err != nil {
		t.Fatalf("boundary: hold the token's stamp 59.5 s old: %v", err)
	}
	famKeyedSettleTokenUse(t, stack.Role+" before read "+entry.ID, stack, famKeyedBuiltAuthorization(stack, clean), []string{"agent_tokens"})
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, nil, nil)
	cleanAnswer, _, cleanWindow, _, cleanClocks := stack.sendBuiltWitnessed(t, clean)
	dirtyAnswer, _, dirtyWindow, logs, dirtyClocks := stack.sendBuiltWitnessed(t, dirty)
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, nil, nil)
	assertEffectSnapshotEqual(t, entry.ID+" read", before, after)
	if cleanAnswer.status != want || dirtyAnswer.status != want {
		t.Errorf("%s %s (%s): status clean=%d CR=%d want=%d", stack.Role, entry.ID, form, cleanAnswer.status, dirtyAnswer.status, want)
	}
	if want == http.StatusForbidden && entry.Method != http.MethodHead {
		refusal, err := parseRefusalBody(dirtyAnswer.body)
		if err != nil || refusal.Code != "ACTOR_SESSION_MISMATCH" {
			t.Errorf("%s %s (%s): broker mismatch code=%q parse_err=%v", stack.Role, entry.ID, form, refusal.Code, err)
		}
	}
	parsed, parseErr := parseDispatchLogOutput([]byte(strings.Join(logs, "\n")))
	if parseErr != nil {
		t.Errorf("%s %s (%s): parse logs: %v", stack.Role, entry.ID, form, parseErr)
	} else if stack.Input.Role != "W" && stack.Input.Role != "B" && len(parsed.Warnings) != 0 {
		t.Errorf("%s %s (%s): read emitted %d identifier warnings, want 0: the head build warns on no read", stack.Role, entry.ID, form, len(parsed.Warnings))
	}
	cleanObs := identifierObservedAnswer{
		Method: entry.Method, Status: cleanAnswer.status, Header: cleanAnswer.header,
		Body: cleanAnswer.body, Window: cleanWindow, BuildCommit: stack.Health.Commit,
		HeadVolatileTimestamps: clean.HeadVolatileTimestamps, Clocks: cleanClocks,
	}
	dirtyObs := identifierObservedAnswer{
		Method: entry.Method, Status: dirtyAnswer.status, Header: dirtyAnswer.header,
		Body: dirtyAnswer.body, Window: dirtyWindow, BuildCommit: stack.Health.Commit,
		HeadVolatileTimestamps: dirty.HeadVolatileTimestamps, Clocks: dirtyClocks,
	}
	if entry.Method == http.MethodHead {
		cleanObs.PairedGET = stack.sendPairedGETWitnessed(t, stack.Role+" "+entry.ID+" ("+form+" clean)", clean, cleanAnswer, cleanWindow, cleanClocks)
		dirtyObs.PairedGET = stack.sendPairedGETWitnessed(t, stack.Role+" "+entry.ID+" ("+form+" cr)", dirty, dirtyAnswer, dirtyWindow, dirtyClocks)
	}
	capture := actRowReadCapture{
		entry:    entry,
		form:     form,
		clean:    cleanObs,
		dirty:    dirtyObs,
		warnings: len(parsed.Warnings),
	}
	cmp := compareIdentifierAnswers(capture.clean, capture.dirty, identifierComparisonConfig{
		Mode:           compareBToH,
		TimestampPaths: clean.TimestampPaths,
	})
	if !cmp.Equal {
		t.Errorf("%s %s (%s): CR read differs from clean baseline: %s", stack.Role, entry.ID, form, strings.Join(cmp.Differences, "; "))
	}
	return capture
}

// actRowStartReadStacks starts B and H stacks that only the reads family writes to. A read that
// lists every row its person or the deployment holds (agent tokens, project default assignees)
// answers whatever each earlier family wrote there, and the families write different rows to the
// B and H stacks they share; here each side holds only what the reads builders seed, in one order.
func actRowStartReadStacks(t *testing.T, h *identifierRefusalsHarness) (base, head *identifierRoleStack) {
	t.Helper()
	start := func(input identifierRoleInput) *identifierRoleStack {
		stack := startIdentifierRoleStack(t, input.Role+"-reads", input, h.Rig, "")
		t.Cleanup(func() { stack.stop(t) })
		return stack
	}
	if h.Inputs.Mode == idRefModeComplete {
		base = start(h.Inputs.Base)
	}
	return base, start(h.Inputs.Head)
}

func actRowRunReads(t *testing.T, h *identifierRefusalsHarness) {
	t.Helper()
	base, head := actRowStartReadStacks(t, h)
	stacks := []*identifierRoleStack{head}
	if base != nil {
		stacks = []*identifierRoleStack{base, head}
	}
	for _, entry := range h.Inventory.Entries {
		if entry.Row != 2 || entry.Class != "reads" {
			continue
		}
		t.Run(entry.ID, func(t *testing.T) {
			for _, form := range actRowReadCRForms(entry) {
				t.Run(form, func(t *testing.T) {
					var baseObs, headObs actRowReadCapture
					for _, stack := range stacks {
						obs := actRowObserveRead(t, stack, entry, form)
						if stack == base {
							baseObs = obs
						}
						if stack == head {
							headObs = obs
						}
					}
					actRowReadCapturesMu.Lock()
					wObs, hasW := actRowWarningReads[entry.ID+"/"+form]
					actRowReadCapturesMu.Unlock()
					if hasW && wObs.dirty.Status != headObs.dirty.Status {
						t.Errorf("%s (%s): status drifted W=%d %s=%d", entry.ID, form, wObs.dirty.Status, head.Input.Role, headObs.dirty.Status)
					}
					if base != nil {
						compareReadPair := func(label string, leftObs, rightObs identifierObservedAnswer) {
							leftBody, rightBody := leftObs.Body, rightObs.Body
							if entry.Method == http.MethodHead && leftObs.PairedGET != nil && rightObs.PairedGET != nil {
								leftBody, rightBody = leftObs.PairedGET.Body, rightObs.PairedGET.Body
							}
							built := identifierBuiltRequest{IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
							binder := newIdentifierIDBinder()
							lRec := actRowGetCase(900002, base)
							rRec := actRowGetCase(900002, head)
							pinReq := identifierBuiltRequest{Method: entry.Method, ExchangeHook: identifierExchangeHook{Key: actRowReadKey(label, entry, form)}}
							lRec.AgentPins = identifierBoundExchangeRead[actRowAgentPins](base, &pinReq)
							rRec.AgentPins = identifierBoundExchangeRead[actRowAgentPins](head, &pinReq)
							actRowBindCasePathIDs(lRec, rRec, binder)
							if len(leftBody) > 0 && len(rightBody) > 0 {
								if lRoot, lErr := decodeStrictJSON(leftBody); lErr == nil {
									if rRoot, rErr := decodeStrictJSON(rightBody); rErr == nil {
										actRowBindReadExplicit(context.Background(), entry, lRec, rRec,
											actRowSnapshotKnownSeeds(base), actRowSnapshotKnownSeeds(head),
											base.Pool, head.Pool, lRoot, rRoot, &built, binder)
									}
								}
								actRowBindExplicit(t, entry, lRec, rRec, base.Pool, head.Pool, leftBody, rightBody, &built, binder)
							}
							res := compareIdentifierAnswers(leftObs, rightObs, identifierComparisonConfig{
								Mode:           compareBToH,
								IDBinder:       binder,
								IDPaths:        built.IDPaths,
								TimestampPaths: built.TimestampPaths,
							})
							if !res.Equal {
								t.Errorf("%s (%s %s) B-to-H comparison failed:\n  %s", entry.ID, form, label, strings.Join(res.Differences, "\n  "))
							}
						}
						compareReadPair("clean", baseObs.clean, headObs.clean)
						compareReadPair("cr", baseObs.dirty, headObs.dirty)
					}
				})
			}
		})
	}
	actRowRunLegacyReaders(t, h)
}
