//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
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
	{"/api/v1/me/agreements", nil},
	{"/api/v1/me/answers", nil},
	{"/api/v1/me/asks/by-session", nil},
	{"/api/v1/me/asks/waiting-count", nil},
	{"/api/v1/me/definitions", nil},
	{"/api/v1/me/documents/{id}/read", nil},
	{"/api/v1/me/replies", nil},
	{"/api/v1/me/reviews", nil},
	{"/api/v1/me/state", nil},
	{"/api/v1/members", nil},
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
	{"/api/v2/going-runs/{id}", nil},
	{"/api/v2/going-runs/{id}/events", nil},
	{"/api/v2/going-runs/{id}/plan", nil},
	{"/api/v2/issues", []string{"pinned=true"}},
	{"/api/v2/issues/{key}/asks", []string{"include=mark"}},
	{"/api/v2/machine-logins", nil},
	{"/api/v2/me/agent-tokens", nil},
	{"/api/v2/me/answers", nil},
	{"/api/v2/me/asks/by-session", nil},
	{"/api/v2/me/asks/waiting-count", nil},
	{"/api/v2/me/definitions", nil},
	{"/api/v2/me/inbox", nil},
	{"/api/v2/me/marks", nil},
	{"/api/v2/me/marks/{kind}/{id}", nil},
	{"/api/v2/me/signins", nil},
	{"/api/v2/me/threads", nil},
	{"/api/v2/members", nil},
	{"/api/v2/nodes", nil},
	{"/api/v2/projects/{key}/asks/waiting-count", nil},
	{"/api/v2/projects/{key}/issues", []string{"pinned=true"}},
	{"/api/v2/settings/credential-broker", nil},
}

// actRowReadUnnamedAnswers is, by pattern, a read's answer to a token whose ?session names no other
// session, where that answer is no 200: the members reads answer an administrator's own sign-in
// alone (requireAdmin, api/members.go:30-45 at 298a7f84), and the seeded run proposed no plan
// (getGoingPlan, api/going_plan_adapter.go:98-110).
var actRowReadUnnamedAnswers = map[string]struct {
	status int
	code   string
}{
	"/api/v1/members":              {http.StatusForbidden, "ADMIN_REQUIRED"},
	"/api/v2/members":              {http.StatusForbidden, "ADMIN_REQUIRED"},
	"/api/v2/going-runs/{id}/plan": {http.StatusNotFound, "GOING_PLAN_NOT_FOUND"},
}

// actRowSeedStoppedGoingRun is a run of the person's that is stopped already, so a read of its
// event stream ends with the run's last frame (streamGoingRunEvents, api/going_run_stream.go:316)
// rather than at its five-minute idle bound.
func actRowSeedStoppedGoingRun(t *testing.T, env *identifierCaseEnv) string {
	t.Helper()
	id := actRowSeedGoingRun(t, env)
	stop := actRowSendAs(t, env.Stack, credPersonCookie, http.MethodPut, "/api/v2/going-runs/"+id+"/state", actRowMustJSON(t, map[string]any{"state": "stopped"}))
	if stop.status != http.StatusOK {
		t.Fatalf("%s stop the seeded run %s: status=%d body=%s", env.Stack.Role, id, stop.status, string(stop.body))
	}
	return id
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
	// The legacy reader rows, which label-filter and unchanged-readers read on the migrated
	// database, are seeded on the top-level test by a seeder of their own with the GitHub App: their
	// delivery settings write checks the deploy repository through it (PUT /api/v1/settings/delivery).
	registerIdentifierWarningSeeder(identifierWarningSeedHook{Name: "actRow-legacy-readers", App: true, Seed: actRowSeedLegacyReaders})
	registerIdentifierFamily(identifierFamilyHook{
		Name: identifierReadsFamily, Modes: []string{idRefModeComplete, idRefModeProduction}, Implemented: true, NeedsUpgradedDB: true,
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
		case strings.Contains(entry.Pattern, "/going-runs/{id}"):
			if f.GoingRunID == "" {
				f.GoingRunID = actRowSeedStoppedGoingRun(t, env)
			}
			path = strings.ReplaceAll(path, "{id}", f.GoingRunID)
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

// actRowReadCapture is one stack's clean and CR read of entry's form. requests, sent and effects
// are, in the order of actRowReadLabels, each read's request as the stack built it, as the stack
// sent it and the request effects its capture collected, which a comparison of two builds takes
// beside the answer (compared); the comparison of one stack's clean and CR reads takes none of them.
type actRowReadCapture struct {
	entry    identifierInventoryEntry
	form     string
	clean    identifierObservedAnswer
	dirty    identifierObservedAnswer
	requests [2]identifierBuiltRequest
	sent     [2]*identifierSentRequest
	effects  [2]*identifierRequestEffectDelta
}

// actRowReadLabels names a read form's two reads, clean first (actRowReadKey).
var actRowReadLabels = [2]string{"clean", "cr"}

// compared is read i of c, as actRowReadLabels orders them, as a comparison of two builds takes it:
// its answer with the request the stack sent and the request effects its capture collected.
func (c actRowReadCapture) compared(i int) identifierObservedAnswer {
	obs := c.clean
	if i == 1 {
		obs = c.dirty
	}
	obs.Sent, obs.RequestEffects = c.sent[i], c.effects[i]
	return obs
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
	dirtyValue, dirtyTokens := actRowSessionValue(form, cred, idRefBrokerSession)
	cleanValue, _ := actRowSessionValue("ordinary", cred, idRefBrokerSession)
	want := entry.Status
	cleanForm := "ordinary"
	if cred == actRowCredBrokerOwn && form == "interior" {
		cleanValue, want, cleanForm = actRowOtherSession, http.StatusForbidden, form
	}
	if cred == actRowCredBrokerOther && form == "only" {
		cleanValue, want, cleanForm = "", http.StatusOK, form
		if unnamed, own := actRowReadUnnamedAnswers[entry.Pattern]; own {
			want = unnamed.status
		}
	}
	clean := actRowBuildRead(t, env, entry, cleanForm, cred, cleanValue, nil)
	dirty := actRowBuildRead(t, env, entry, form, cred, dirtyValue, dirtyTokens)
	if cred == actRowCredBrokerOwn && len(dirtyTokens) == 0 && r4StringHoldsLoneCR(dirtyValue) && strings.Trim(dirtyValue, "\r") != "" {
		dirty.UnprotectedLoneCR = actRowOwnSessionLoneCR(t, stack, false, dirtyValue)
	}
	clean.Credential, dirty.Credential = credPersonalPerson, credPersonalPerson
	if cred != actRowCredPersonal {
		clean.Credential, dirty.Credential = credBrokerPerson, credBrokerPerson
	}
	clean.UserAgent = actRowReadKey("clean", entry, form)
	dirty.UserAgent = actRowReadKey("cr", entry, form)
	if cred != actRowCredPersonal {
		clean.FreshBrokerToken = stack.Rig.freshBrokerPersonToken(clean.UserAgent)
		dirty.FreshBrokerToken = stack.Rig.freshBrokerPersonToken(dirty.UserAgent)
	}
	if hook := actRowExchangeHook(entry, env.Seq); hook.Read != nil {
		clean.ExchangeHook = identifierExchangeHook{Key: clean.UserAgent, Read: hook.Read}
		dirty.ExchangeHook = identifierExchangeHook{Key: dirty.UserAgent, Read: hook.Read}
	}
	// Each read takes a request capture of its own inside the window, so its rows, probes and calls
	// are compared across builds; the window's own snapshots hold the stack's rows unchanged across
	// both reads.
	clean.inventoryEffects, dirty.inventoryEffects = &identifierRequestEffectDelta{}, &identifierRequestEffectDelta{}
	if tables := identifierWToBCaptureTables(entry); len(tables) > 0 {
		clean.ReadTables, dirty.ReadTables = tables, tables
	}
	stack.openWindow(t, stack.Role+" before read "+entry.ID)
	// A read that lists the caller's tokens answers its own credential's last_used_at, which the read
	// stamps once a minute has passed since the last stamp; a stamp falling due between the clean and
	// the CR read, or their paired GETs, would differ between them and from the other stack.
	famKeyedSettleTokenUse(t, stack.Role+" before read "+entry.ID, stack, famKeyedBuiltAuthorization(stack, clean), []string{"agent_tokens"})
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, nil, nil)
	cleanAnswer, _, cleanWindow, _, cleanClocks := stack.sendBuiltWitnessed(t, clean)
	dirtyAnswer, _, dirtyWindow, logs, dirtyClocks := stack.sendBuiltWitnessed(t, dirty)
	if identifierEnforcingRole(stack.Input.Role) {
		identifierLeakScan(t, "reads/"+entry.ID+"/"+form, dirty, dirtyAnswer, logs, dirty.SideTokens)
	}
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, nil, nil)
	assertEffectSnapshotEqual(t, entry.ID+" read", before, after)
	if cleanAnswer.status != want || dirtyAnswer.status != want {
		t.Errorf("%s %s (%s): status clean=%d CR=%d want=%d", stack.Role, entry.ID, form, cleanAnswer.status, dirtyAnswer.status, want)
	}
	wantCode := ""
	switch {
	case cred == actRowCredBrokerOwn && form == "interior", cred == actRowCredBrokerOther && form != "only":
		wantCode = "ACTOR_SESSION_MISMATCH"
	default:
		wantCode = actRowReadUnnamedAnswers[entry.Pattern].code
	}
	if wantCode != "" && entry.Method != http.MethodHead {
		refusal, err := parseRefusalBody(dirtyAnswer.body)
		if err != nil || refusal.Code != wantCode {
			t.Errorf("%s %s (%s): refusal code=%q want=%q parse_err=%v", stack.Role, entry.ID, form, refusal.Code, wantCode, err)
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
		requests: [2]identifierBuiltRequest{clean, dirty},
		sent:     [2]*identifierSentRequest{stack.sentRequest(clean, entry.Pattern), stack.sentRequest(dirty, entry.Pattern)},
		effects:  [2]*identifierRequestEffectDelta{clean.inventoryEffects, dirty.inventoryEffects},
	}
	cmp := compareIdentifierAnswers(capture.clean, capture.dirty, identifierComparisonConfig{
		Mode:           compareSameStack,
		TimestampPaths: clean.TimestampPaths,
	})
	if !cmp.Equal {
		t.Errorf("%s %s (%s): CR read differs from clean baseline: %s", stack.Role, entry.ID, form, strings.Join(cmp.Differences, "; "))
	}
	return capture
}

// actRowReadStacks are the stacks the reads family reads on: W, B in complete mode alone, and the
// head role.
type actRowReadStacks struct {
	warning, base, head *identifierRoleStack
}

// actRowStartReadStacks starts W, B and head stacks, each on a database of its own, that only the
// reads family writes to. A read that lists every row its person or the deployment holds (agent
// tokens, project default assignees) answers whatever each earlier family wrote there, and the
// families write different rows to the stacks they share; here each side holds only what the reads
// builders seed, in one order.
func actRowStartReadStacks(t *testing.T, h *identifierRefusalsHarness) actRowReadStacks {
	t.Helper()
	start := func(input identifierRoleInput) *identifierRoleStack {
		stack := startIdentifierRoleStack(t, input.Role+"-reads", input, h.Rig, "")
		t.Cleanup(func() { stack.stop(t) })
		return stack
	}
	stacks := actRowReadStacks{warning: start(h.Inputs.Warning)}
	if h.Inputs.Mode == idRefModeComplete {
		stacks.base = start(h.Inputs.Base)
	}
	stacks.head = start(h.Inputs.Head)
	return stacks
}

// actRowIsReadEntry reports whether the reads family reads entry on its own stacks, as a read unit
// of its own (identifierUnitRead). The row-6 label reads run in label-filter, under the family's own
// unit.
func actRowIsReadEntry(entry identifierInventoryEntry) bool {
	return entry.Row == 2 && entry.Class == entryClassReads
}

// actRowRunReads reads each form of each read entry the run holds on W where W mounts the route,
// on B in complete mode and on the head role, and compares each of the form's two reads W with B,
// and B with H; production mode, which runs no B, compares W's with P's (actRowCompareReads). The
// readers outside those entries run where the run holds the family's own unit.
func actRowRunReads(t *testing.T, h *identifierRefusalsHarness) {
	t.Helper()
	stacks := actRowStartReadStacks(t, h)
	for _, entry := range h.Inventory.Entries {
		if !actRowIsReadEntry(entry) || !h.Inputs.holds(identifierShardUnit{Kind: identifierUnitRead, Name: entry.ID}) {
			continue
		}
		t.Run(entry.ID, func(t *testing.T) {
			for _, form := range actRowReadCRForms(entry) {
				t.Run(form, func(t *testing.T) {
					identifierInventoryLabel(t, "reads/"+entry.ID+"/"+form)
					mounted := entry.warningBuildMode() == "reads"
					var w, base actRowReadCapture
					if mounted {
						w = actRowObserveRead(t, stacks.warning, entry, form)
					} else {
						identifierInventoryNotComparedReason(t, "w-route-absent", fmt.Sprintf(
							"W does not mount %s %s: the identifier inventory (internal/dispatch/api/testdata/identifier-inventory.json) gives the entry warningBuild %q",
							entry.Method, entry.Pattern, entry.warningBuildMode()))
					}
					if stacks.base != nil {
						base = actRowObserveRead(t, stacks.base, entry, form)
					} else if mounted {
						identifierInventoryNotComparedReason(t, "no-b-in-mode", "production mode runs no B; reads compares W's reads with P's")
					}
					head := actRowObserveRead(t, stacks.head, entry, form)
					for i := range actRowReadLabels {
						switch {
						case stacks.base != nil:
							if mounted {
								actRowCompareReads(t, h, compareWToB, i, stacks.warning, stacks.base, w, base)
							}
							actRowCompareReads(t, h, compareBToH, i, stacks.base, stacks.head, base, head)
						case mounted:
							actRowCompareReads(t, h, compareWToH, i, stacks.warning, stacks.head, w, head)
						}
					}
				})
			}
			h.Coverage.recordRead(entry.ID)
		})
	}
	if h.Inputs.holds(identifierShardUnit{Kind: identifierUnitFamily, Name: identifierReadsFamily}) {
		t.Run("cached-broker-answer-control", func(t *testing.T) { actRowCachedBrokerAnswerControl(t, stacks.head) })
		actRowRunLegacyReaders(t, h)
	}
}

// actRowCachedBrokerAnswerControl is the must-fail control of identifierFreshBrokerAnswer on a live
// stack: two captures present one fresh broker token with no wait between them, as every read
// would were its token not its own, and the check must pass the first window and name the second,
// which Dispatch answers from the cache entry the first filled.
func actRowCachedBrokerAnswerControl(t *testing.T, stack *identifierRoleStack) {
	t.Helper()
	token := stack.Rig.freshBrokerPersonToken("cached-answer-control-" + stack.Role)
	path := "/api/v1/inbox?session=" + url.QueryEscape(idRefBrokerSession)
	tables := []string{"dpop_proofs"}
	stack.renewFixtureSessions(t)
	window := func(userAgent string) (*identifierRequestEffectDelta, time.Time) {
		capture := stack.beginInventoryEffectCapture(t, tables, nil, false, identifierWindowSpanBound)
		h := stack.credentialHeaders(t, credBrokerPerson, http.MethodGet, path)
		h.Set("Authorization", "DPoP "+token)
		stack.resignProof(t, http.MethodGet, path, h)
		h.Set("User-Agent", userAgent)
		logFrom := len(stack.Process.Output.String())
		sent := time.Now()
		if ans := doHTTPRequest(t, stack.DirectHTTP, http.MethodGet, stack.Process.url(path), idRefCanonicalHost, h, ""); ans.status != http.StatusOK {
			t.Errorf("%s %s: status=%d, want 200", userAgent, path, ans.status)
		}
		identifierAwait(identifierAccessLineBound, func() bool {
			out := stack.Process.Output.String()
			return logFrom <= len(out) && strings.Contains(out[logFrom:], userAgent)
		})
		delta, guard, _ := stack.finishInventoryEffectCapture(capture, identifierDeclaredTables(identifierBuiltRequest{}), tables, nil)
		for _, finding := range guard {
			t.Errorf("%s: %s", userAgent, finding)
		}
		if !identifierRequestEffectsObserved(delta) {
			t.Fatalf("%s: the capture observed no effects: %+v", userAgent, delta.Failure)
		}
		return delta, sent
	}

	first, _ := window("actrow-cached-answer-control-first")
	if err := identifierFreshBrokerAnswer(first, token); err != nil {
		t.Fatalf("the first window to present its token: %v", err)
	}
	stack.Probes.BrokerFront.mu.Lock()
	introspected := stack.Probes.BrokerFront.lastIntrospection
	stack.Probes.BrokerFront.mu.Unlock()
	second, sent := window("actrow-cached-answer-control-second")
	if gap := sent.Sub(introspected); gap >= ciphertoken.AffirmativeCacheTTL {
		t.Fatalf("the second window's request went %s after the first window's introspection, past ciphertoken.AffirmativeCacheTTL: Dispatch may have asked the broker again, so the control shows nothing", gap.Round(time.Millisecond))
	}
	err := identifierFreshBrokerAnswer(second, token)
	if err == nil {
		t.Fatalf("the second window to present the first window's token passed the check")
	}
	t.Logf("the check names the second window: %v", err)
}

// actRowCompareReads compares left's read i of its capture's entry and form (actRowReadLabels) with
// right's, each with its request effects, in mode: B-to-H under no compatibility rule, and W with B,
// or W with P in production mode, under the compatibility list's entries for the case
// (identifierWarningComparison). Its binder binds the read's fixtures, the person's pins and token
// rows each side's exchange hook read, and the values each answer names to each side's own rows.
// A difference fails the case; in collect mode a comparison with W is recorded alone
// (identifierWarningComparisonFailure).
func actRowCompareReads(t *testing.T, h *identifierRefusalsHarness, mode identifierComparisonMode, i int, left, right *identifierRoleStack, lCap, rCap actRowReadCapture) {
	t.Helper()
	entry, form, label := rCap.entry, rCap.form, actRowReadLabels[i]
	leftObs, rightObs := lCap.compared(i), rCap.compared(i)
	leftBody, rightBody := leftObs.Body, rightObs.Body
	if entry.Method == http.MethodHead && leftObs.PairedGET != nil && rightObs.PairedGET != nil {
		leftBody, rightBody = leftObs.PairedGET.Body, rightObs.PairedGET.Body
	}
	built := identifierBuiltRequest{IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}}
	binder := newIdentifierIDBinder()
	lRec := actRowGetCase(900002, left)
	rRec := actRowGetCase(900002, right)
	hookReq := identifierBuiltRequest{Method: entry.Method, ExchangeHook: identifierExchangeHook{Key: actRowReadKey(label, entry, form)}}
	lRec.AgentPins = identifierBoundExchangeRead[actRowAgentPins](left, &hookReq)
	rRec.AgentPins = identifierBoundExchangeRead[actRowAgentPins](right, &hookReq)
	lRec.TokenRows = identifierBoundExchangeRead[actRowTokenRows](left, &hookReq)
	rRec.TokenRows = identifierBoundExchangeRead[actRowTokenRows](right, &hookReq)
	actRowBindCasePathIDs(lRec, rRec, binder)
	if len(leftBody) > 0 && len(rightBody) > 0 {
		if lRoot, lErr := decodeStrictJSON(leftBody); lErr == nil {
			if rRoot, rErr := decodeStrictJSON(rightBody); rErr == nil {
				actRowBindReadExplicit(context.Background(), entry, lRec, rRec,
					actRowSnapshotKnownSeeds(left), actRowSnapshotKnownSeeds(right),
					left.Pool, right.Pool, lRoot, rRoot, &built, binder)
			}
		}
		actRowBindExplicit(t, entry, lRec, rRec, left.Pool, right.Pool, leftBody, rightBody, &built, binder)
	}
	req := rCap.requests[i]
	effects := h.effectConfig(t, req)
	if mode == compareBToH {
		res := compareIdentifierAnswers(leftObs, rightObs, identifierComparisonConfig{
			Mode:           compareBToH,
			IDBinder:       binder,
			IDPaths:        built.IDPaths,
			TimestampPaths: built.TimestampPaths,
			Effects:        effects,
		})
		if !res.Equal {
			t.Errorf("%s (%s %s) B-to-H comparison failed:\n  %s", entry.ID, form, label, strings.Join(res.Differences, "\n  "))
		}
		return
	}
	res := identifierWarningComparison(mode, "reads/"+entry.ID+"/"+form+"/"+label, leftObs, rightObs, req, built,
		identifierRequestLoneCRValues(req, h.ByID), identifierInboxCountsFixture(t, rightObs, right), binder, nil, effects)
	if failure := identifierWarningComparisonFailure(res, identifierInventoryEnabled()); failure != "" {
		t.Errorf("%s (%s %s) %s", entry.ID, form, label, failure)
	}
}

// TestIdentifierReadsCompareEachReadsEffectsAcrossBuilds holds a read's comparisons of two builds to
// the request effects each side's capture collected and the request each side sent: W's and B's
// reads, and B's and H's, with the same answers and captures that agree compare equal, W-to-B
// under the compatibility list, and a call or a probe only the right side's capture holds fails
// each. A read as one stack's clean-and-CR comparison takes it carries neither, so that comparison
// sees no effect; the control shows that observation alone would miss the call.
func TestIdentifierReadsCompareEachReadsEffectsAcrossBuilds(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	const path = "/api/v2/me/marks?session=ARLEFT%0DARRIGHT"
	req := identifierBuiltRequest{Method: http.MethodGet, Path: path, Credential: credPersonalPerson}
	listenerRead := identifierProbeCall(http.MethodGet, "/v1/registry/s", http.StatusOK,
		&identifierCapturedRequest{EscapedPath: "/v1/registry/s", RequestURI: "/v1/registry/s", Header: map[string]any{}})
	capture := func(win identifierTimeWindow, calls ...map[string]any) actRowReadCapture {
		delta := func() *identifierRequestEffectDelta {
			return &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"issues": {}}, Probes: map[string]int64{"listener_requests": int64(len(calls))},
				Calls: map[string][]map[string]any{"listener": slices.Clone(calls)}, Window: win,
			}
		}
		answer := identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"items":[]}`), Window: win}
		sent := &identifierSentRequest{Method: http.MethodGet, Pattern: "/api/v2/me/marks", Path: "/api/v2/me/marks", RawQuery: "session=ARLEFT%0DARRIGHT", Credential: credPersonalPerson}
		return actRowReadCapture{
			entry: identifierInventoryEntry{ID: "reads-marks", Method: http.MethodGet, Pattern: "/api/v2/me/marks", Field: "?session"}, form: "interior",
			clean: answer, dirty: answer, requests: [2]identifierBuiltRequest{req, req},
			sent: [2]*identifierSentRequest{sent, sent}, effects: [2]*identifierRequestEffectDelta{delta(), delta()},
		}
	}
	compare := func(mode identifierComparisonMode, left, right actRowReadCapture) identifierComparisonResult {
		if mode == compareBToH {
			return compareIdentifierAnswers(left.compared(1), right.compared(1), identifierComparisonConfig{Mode: compareBToH})
		}
		return identifierWarningComparison(mode, "reads/reads-marks/interior/cr", left.compared(1), right.compared(1), req, identifierBuiltRequest{},
			nil, identifierWToBFixture{}, newIdentifierIDBinder(), nil, identifierEffectConfig{})
	}
	quiet, read := capture(rWin), capture(rWin, listenerRead)
	for _, mode := range []identifierComparisonMode{compareWToB, compareBToH} {
		t.Run(string(mode), func(t *testing.T) {
			if res := compare(mode, capture(lWin), quiet); !res.Equal {
				t.Fatalf("the same reads whose captures agree must compare equal: %v", res.Differences)
			}
			res := compare(mode, capture(lWin), read)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "effect:listener") }) {
				t.Fatalf("a listener call only the right side's read made must fail the comparison: %v", res.Differences)
			}
			if mode == compareWToB && res.CompatList != wToBCompatibilityListVersion {
				t.Fatalf("W-to-B must ask the compatibility list, got %q", res.CompatList)
			}
		})
	}
	if obs := read.compared(1); obs.RequestEffects == nil || obs.Sent == nil {
		t.Fatal("a read compared across builds must carry its capture and its sent request")
	}
	if read.dirty.RequestEffects != nil || read.dirty.Sent != nil {
		t.Fatal("the read one stack's clean-and-CR comparison takes must carry neither")
	}
	if res := compareIdentifierAnswers(capture(lWin).dirty, read.dirty, identifierComparisonConfig{Mode: compareBToH}); !res.Equal {
		t.Fatalf("control: without the capture the comparison cannot see the call, so it must pass: %v", res.Differences)
	}
}

// TestIdentifierReadsFreshBrokerTokenControls holds a read's fresh broker token to its two rules.
// The read's own window must hold the broker's introspection of its token: identifierFreshBrokerAnswer
// passes that window and names one holding no introspection, or another token's alone, as answered
// from a cache entry. And every stack of one read presents one token, so the introspection each
// window holds compares equal across builds with nothing bound, where a token of each window's own
// would differ there.
func TestIdentifierReadsFreshBrokerTokenControls(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	const token = "idref-broker-person-token-actrow-read-clean-r02-get-api-v1-inbox-q-session-broker-own-session-interior"
	introspection := func(token string) map[string]any {
		return identifierProbeCall(http.MethodPost, ciphertoken.IntrospectPath, http.StatusOK, &identifierCapturedRequest{
			Host: "127.0.0.1", EscapedPath: ciphertoken.IntrospectPath, RequestURI: ciphertoken.IntrospectPath,
			Query: map[string]any{}, Header: map[string]any{}, Body: []byte(url.Values{"token": {token}}.Encode()),
		})
	}
	delta := func(win identifierTimeWindow, calls ...map[string]any) *identifierRequestEffectDelta {
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"dpop_proofs": {}}, Probes: map[string]int64{},
			Calls: map[string][]map[string]any{"broker-introspection": calls}, Window: win,
		}
	}

	for _, c := range []struct {
		name  string
		delta *identifierRequestEffectDelta
		fails bool
	}{
		{name: "its own token's introspection", delta: delta(lWin, introspection(token))},
		{name: "no introspection", delta: delta(lWin), fails: true},
		{name: "another token's introspection alone", delta: delta(lWin, introspection(token+"-other")), fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := identifierFreshBrokerAnswer(c.delta, token)
			switch {
			case !c.fails && err != nil:
				t.Fatalf("a window holding its own token's introspection fails the check: %v", err)
			case c.fails && (err == nil || !strings.Contains(err.Error(), "came from a cache entry a prior window filled") || !strings.Contains(err.Error(), token)):
				t.Fatalf("a window holding %s must fail the check naming its token; got %v", c.name, err)
			}
		})
	}

	answer := func(win identifierTimeWindow, d *identifierRequestEffectDelta) identifierObservedAnswer {
		return identifierObservedAnswer{
			Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"items":[]}`),
			Window: win, RequestEffects: d,
			Sent: &identifierSentRequest{Method: http.MethodGet, Pattern: "/api/v1/inbox", Path: "/api/v1/inbox", RawQuery: "session=s", Credential: credBrokerPerson},
		}
	}
	compare := func(lToken, rToken string) identifierComparisonResult {
		return compareIdentifierAnswers(answer(lWin, delta(lWin, introspection(lToken))), answer(rWin, delta(rWin, introspection(rToken))),
			identifierComparisonConfig{Mode: compareBToH})
	}
	if res := compare(token, token); !res.Equal {
		t.Errorf("one token on both stacks must compare equal with nothing bound: %v", res.Differences)
	}
	if res := compare(token+"-b", token+"-h"); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "effect:broker-introspection") }) {
		t.Errorf("control: a token of each window's own must differ in the introspection's body; differences: %v", res.Differences)
	}
}
