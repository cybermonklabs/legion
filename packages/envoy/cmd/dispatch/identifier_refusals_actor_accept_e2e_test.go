//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Verification ("Qualified delivery-acceptance controls") lets the two delivery-acceptance rows,
// an unbound body actor.id under a credential that proves no session, take W's and B's stored
// later refusal as their failure control, because W accepts and stores no nonblank lone-CR form
// of them. This family qualifies each row on W, B and H stacks of their own, seeds every owner
// through real API and listener admission, and keeps every other assertion.
//
// No session that owns a delivery holds a lone CR (the inventory's noControl names the checks), so
// a lone-CR actor.id that W's and B's request and credential checks admit - bearerSessionActor's
// unbound branch only warns, server.go:1864-1867 at W 6cece6d2 and :2111-2114 at B 222d669e - is
// refused by the stored-data ownership check after the key layer claimed the key:
//
//   - POST /api/v1/messages/{id}/deliveries/{attempt}/accept. W: request_keys.go:546-547 names the
//     key back and claims it; acceptDelivery's requireActor (message_delivery.go:209) admits the
//     actor; acceptDeliveryAs (:214) reads the attempt (:257-271) and answers 403 ACCEPT_FORBIDDEN
//     at :281-282, which settleRequestKey (request_keys.go:583) stores. B: request_keys.go:562-563,
//     message_delivery.go:213, :218, :261-275 and :285-286, request_keys.go:599.
//   - PUT /api/v2/messages/{id}/deliveries/{attempt}/state, state accepted. The same claim, then
//     putDeliveryStateV2's requireActor (v2_threads.go:838 at W, :834 at B) and acceptDeliveryAs
//     (:856 at W, :852 at B) reach the same 403 (message_delivery.go:281-282 at W, :285-286 at B),
//     stored at the same settle.
//
// An unkeyed request skips the claim (request_keys.go:476-481 at W, :492-497 at B) and reaches the
// same 403 with no key row.
//
// The guard-removal mutant is H with loneCRActorIDRefusal (line_feeds.go:68-76) refusing nothing.
// A keyed request then passes the pre-claim rule (request_keys.go:552-557; lone_cr_keyed.go:702 for
// v1, :682 and :116 for v2), has its key named back and claimed (request_keys.go:569-570), passes
// bearerSessionActor (server.go:2114-2116), and acceptDeliveryAs answers it 403 ACCEPT_FORBIDDEN at
// message_delivery.go:286-287, which settleRequestKey (request_keys.go:606) stores; an unkeyed one
// reaches the same 403 through request_keys.go:493-498. That is B's answer on this path, so
// actorAcceptMutant states it, W's and B's answers must equal it, and H's must differ from it in
// status and code and, keyed, in the key named back and the row stored. Removing only the
// pre-claim call leaves a keyed 400 stored under a named-back key, and removing only the
// server.go:2114 call leaves an unkeyed 403: the keyed and the unkeyed fresh H cases fail them.

const (
	actorAcceptRoleW = "W-accept"
	actorAcceptRoleB = "B-accept"
	actorAcceptRoleH = "H-accept"

	// The commits the W and B lines above were read at; the qualification record says whether its
	// stacks run them.
	actorAcceptWLinesAt = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	actorAcceptBLinesAt = "9021eea7d34e53091f1de9125acd68d006d6021e"
)

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "delivery-acceptance-controls",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierDeliveryAcceptanceControls,
	})
}

type actorAcceptRoute struct {
	entryID string
	name    string
	state   bool
	path    func(id string) string
	// wantRepeat answers the owner accepting its accepted attempt again under a new key: v1 refuses
	// it 409 ACCEPT_ALREADY_ACCEPTED (acceptDeliveryAs's taken check), and v2 answers the unchanged
	// attempt 200 (putDeliveryStateV2's putChangesNothing).
	wantRepeat int
}

var actorAcceptRoutes = []actorAcceptRoute{
	{
		entryID:    "r01-post-api-v1-messages-id-deliveries-attempt-accept-actor-id",
		name:       "accept-v1",
		path:       func(id string) string { return "/api/v1/messages/" + id + "/deliveries/1/accept" },
		wantRepeat: http.StatusConflict,
	},
	{
		entryID:    "r01-put-api-v2-messages-id-deliveries-attempt-state-actor-id-state-accepted",
		name:       "state-accepted-v2",
		state:      true,
		path:       func(id string) string { return "/api/v2/messages/" + id + "/deliveries/1/state" },
		wantRepeat: http.StatusOK,
	},
}

// actorAcceptShape is what an answer is judged by against the guard-removal mutant: its status and
// code, whether it named the key back, and how many request_keys rows hold the key afterwards.
type actorAcceptShape struct {
	status  int
	code    string
	keyEcho bool
	keyRows int
}

// actorAcceptMutant is the mutant's answer to a nonblank lone-CR request on either row (the file
// comment gives the lines it reaches).
func actorAcceptMutant(keyed bool) actorAcceptShape {
	if keyed {
		return actorAcceptShape{status: http.StatusForbidden, code: "ACCEPT_FORBIDDEN", keyEcho: true, keyRows: 1}
	}
	return actorAcceptShape{status: http.StatusForbidden, code: "ACCEPT_FORBIDDEN"}
}

// actorAcceptOutcome is one lone-CR request's answer on one stack, as the qualification record
// keeps it.
type actorAcceptOutcome struct {
	stack, form, mode string
	shape             actorAcceptShape
	storedStatus      int
	storedCode        string
	hFailures         int
}

func runIdentifierDeliveryAcceptanceControls(t *testing.T, h *identifierRefusalsHarness) {
	inv := actorRowLoadInventory()
	start := func(role string, input identifierRoleInput) *identifierRoleStack {
		stack := startIdentifierRoleStackWith(t, role, input, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
		t.Cleanup(func() { stack.stop(t) })
		return stack
	}
	w := start(actorAcceptRoleW, h.Inputs.Warning)
	b := start(actorAcceptRoleB, h.Inputs.Base)
	hs := start(actorAcceptRoleH, h.Inputs.Head)

	for _, rt := range actorAcceptRoutes {
		entry, ok := inv[rt.entryID]
		if !ok {
			t.Fatalf("inventory has no delivery-acceptance entry %s", rt.entryID)
		}
		t.Run(rt.name, func(t *testing.T) {
			runActorAcceptRow(t, h, rt, entry, w, b, hs)
		})
	}
}

func runActorAcceptRow(t *testing.T, h *identifierRefusalsHarness, rt actorAcceptRoute, entry identifierInventoryEntry, w, b, hs *identifierRoleStack) {
	if entry.Control == nil || entry.Control.WarningStatus != http.StatusForbidden || entry.Control.WarningCode != "ACCEPT_FORBIDDEN" {
		t.Fatalf("inventory %s records no 403 ACCEPT_FORBIDDEN control, the later refusal this family qualifies", entry.ID)
	}
	baseSeq := h.caseCounter.Add(100) - 99

	var outcomes []actorAcceptOutcome
	observed := map[*identifierRoleStack]map[string]actorReplyObs{}
	for _, run := range []struct {
		kind  string
		stack *identifierRoleStack
	}{{"W", w}, {"B", b}, {"H", hs}} {
		t.Run(run.kind, func(t *testing.T) {
			obs, got := actorAcceptDrive(t, h, run.kind, run.stack, rt, entry, baseSeq)
			outcomes = append(outcomes, got...)
			observed[run.stack] = obs
		})
	}

	t.Run("qualification", func(t *testing.T) {
		actorAcceptQualification(t, rt, entry, outcomes, w, b)
	})

	steps := []string{"lf", "crlf"}
	for _, cp := range entry.Compat {
		steps = append(steps, cp.Form+"-keyed", cp.Form+"-unkeyed")
	}
	steps = append(steps, "first", "replay", "repeat")
	actorCompareSteps(t, h, "delivery-acceptance-controls/"+rt.name, steps, w, b, hs, observed)
}

// actorAcceptDrive runs one row on one stack. A first delivery takes the LF and CRLF spellings,
// whose keyed 403s are request-key rows every later case must leave unchanged, and the compat
// forms. Every lone-CR form the inventory lists, keyed and unkeyed, takes a delivery and an owner
// of its own, so no accepted request names the owner it spells. A second delivery, seeded as the
// first, takes the owner's keyed accept, its same-key replay and a repeat under a new key: an
// accept counts only within a minute of its attempt (acceptFresh), which the probes' waits could
// outrun.
func actorAcceptDrive(
	t *testing.T,
	h *identifierRefusalsHarness,
	kind string,
	stack *identifierRoleStack,
	rt actorAcceptRoute,
	entry identifierInventoryEntry,
	baseSeq int64,
) (map[string]actorReplyObs, []actorAcceptOutcome) {
	t.Helper()
	c := actorRowNewCase(t, &identifierCaseEnv{Stack: stack, Project: idRefProjectKey, Form: "ordinary", Seq: baseSeq}, entry, "ordinary")
	extra := append(c.extraTables(), "messages", "artifacts", "artifact_versions")
	sum := sha256.Sum256([]byte(entry.ID))
	owner := "ac" + hex.EncodeToString(sum[:8])
	label := kind + " " + rt.name
	userAgent := func(step string) string {
		return h.nextUserAgent(strings.ToLower(kind) + "-accept-" + rt.name + "-" + step)
	}
	key := func(step string) string { return fmt.Sprintf("ar1-ac-%s-%d-%s", rt.name, baseSeq, step) }
	obs := map[string]actorReplyObs{}
	var outcomes []actorAcceptOutcome

	probed := actorAcceptSeedDelivery(c, owner)
	for i, form := range []string{"lf", "crlf"} {
		val, _ := actorAcceptFormValue(t, owner, form)
		req := actorAcceptBuildReq(t, c, baseSeq+int64(1+i), rt, probed, val, key(form), nil, extra)
		req.UserAgent = userAgent(form)
		stepObs, logLines := actorSendObserved(t, stack, entry, req)
		if code := actorOwnSessCode(stepObs.ans.body); stepObs.ans.status != http.StatusForbidden || code != "ACCEPT_FORBIDDEN" {
			t.Errorf("%s %s: status=%d code=%q, want 403 ACCEPT_FORBIDDEN: the spelling names no session that owns the attempt",
				label, form, stepObs.ans.status, code)
		}
		actorAcceptWarnings(t, stack, entry.ID, form, req, logLines)
		obs[form] = stepObs
	}

	seq := baseSeq + 10
	for _, form := range entry.Control.Forms {
		for _, keyed := range []bool{true, false} {
			seq++
			stepSeq, mode := seq, actorAcceptMode(keyed)
			t.Run("lone-cr-"+form+"-"+mode, func(t *testing.T) {
				// A project of its own, so the issue its seed creates meets no near copy.
				probeCase := *c
				probeCase.t = t
				probeCase.project = actorRowProjectKey(entry.ID+"|"+form+"|"+mode, baseSeq)
				probeSum := sha256.Sum256([]byte(entry.ID + "|" + form + "|" + mode))
				probeOwner := "ac" + hex.EncodeToString(probeSum[:8])
				val, tokens := actorAcceptFormValue(t, probeOwner, form)
				reqKey := ""
				if keyed {
					reqKey = key("lone-" + form)
				}
				req := actorAcceptBuildReq(t, &probeCase, stepSeq, rt, actorAcceptSeedProbeDelivery(&probeCase, probeOwner), val, reqKey, tokens, extra)
				req.UserAgent = userAgent(form + "-" + mode)
				if kind != "H" {
					req.ExpectWarning = true
					req.ExpectedWarningRoute = entry.Method + " " + entry.Pattern
					req.ExpectedWarningField = "actor.id"
				}
				outcomes = append(outcomes, actorAcceptLoneCR(t, kind, stack, entry.ID, label+"/"+form+"/"+mode, form, mode, req, extra))
			})
		}
	}
	for _, cp := range entry.Compat {
		for _, keyed := range []bool{true, false} {
			seq++
			stepSeq, mode := seq, actorAcceptMode(keyed)
			step := cp.Form + "-" + mode
			t.Run("compat-"+step, func(t *testing.T) {
				val, tokens := actorAcceptFormValue(t, owner, cp.Form)
				reqKey := ""
				if keyed {
					reqKey = key(step)
				}
				req := actorAcceptBuildReq(t, c, stepSeq, rt, probed, val, reqKey, tokens, extra)
				req.UserAgent = userAgent(step)
				got, stepObs := actorAcceptCompat(t, kind, stack, entry, label+"/"+step, mode, cp, req, extra)
				outcomes = append(outcomes, got)
				obs[step] = stepObs
			})
		}
	}

	accepted := actorAcceptSeedDelivery(c, owner)
	stack.quiesce(t, stack.Role+" before the owner's accept on "+rt.name)
	firstKey := key("first")
	for i, st := range []struct {
		name string
		key  string
		want int
	}{
		{"first", firstKey, entry.Ordinary.Status},
		{"replay", firstKey, entry.Ordinary.Status},
		{"repeat", key("repeat"), rt.wantRepeat},
	} {
		req := actorAcceptBuildReq(t, c, baseSeq+50+int64(i), rt, accepted, owner, st.key, nil, extra)
		req.UserAgent = userAgent(st.name)
		stepObs, logLines := actorSendObserved(t, stack, entry, req)
		if stepObs.ans.status != st.want {
			t.Fatalf("%s %s: status=%d, want %d (body=%s)", label, st.name, stepObs.ans.status, st.want, string(stepObs.ans.body))
		}
		actorAcceptWarnings(t, stack, entry.ID, st.name, req, logLines)
		if st.name == "first" {
			actorAcceptAssertAccepted(t, stack, label, accepted, owner, st.key, st.want)
		}
		stepObs.predicted = actorAcceptPrediction(rt, st.name)
		obs[st.name] = stepObs
	}
	return obs, outcomes
}

// actorAcceptPrediction is the write_recipients B answers the owner's step of rt with, from the
// route's class, never from B's answer or rows; nil for a step that answers no write of its own:
// v1's repeat, refused 409, and the replay, which answers the audience the first accept stored
// (actorStoredAudience). At B 222d669e the first accept appends one message.accepted
// (acceptDeliveryAs, api/message_delivery.go:238 and :343), which names no attempt and is none of
// the events the person-inbox reads take, on a direct message no outbox route reaches; v2's repeat
// finds the attempt accepted and changes nothing (putDeliveryStateV2, api/v2_threads.go:838-848).
func actorAcceptPrediction(rt actorAcceptRoute, step string) *identifierWToBPrediction {
	var p identifierWToBPrediction
	switch {
	case step == "first":
		p = wtobPredictEvents(wtobPredictedEventOf("message.accepted"))
	case step == "repeat" && rt.state:
		p = wtobPredictNoEvent()
	default:
		return nil
	}
	return &p
}

// actorAcceptLoneCR sends one nonblank lone-CR accept and judges it by its stack. On H every
// field-refusal and no-effect assertion must hold, the answer must differ from the mutant's, and the
// answer and its lines must hold neither a side token nor the lone CR the request sent
// (identifierLeakScan). On W and B the answer must be the mutant's, the later 403 after the key
// claim, stored under the key and writing nothing else, and H's assertions must fail against it.
func actorAcceptLoneCR(t *testing.T, kind string, stack *identifierRoleStack, id, label, form, mode string, req identifierBuiltRequest, extra []string) actorAcceptOutcome {
	t.Helper()
	preKeys := actorReplyReadKeyRows(t, stack)
	stack.openWindow(t, stack.Role+" before "+label)
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	eventsBefore := actorReplyEventCount(t, stack)
	ans, _, logLines := stack.sendBuilt(t, req)
	stack.quiesce(t, stack.Role+" after "+label)
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	eventsAfter := actorReplyEventCount(t, stack)
	actorReplyAssertPreexistingKeysUnchanged(t, stack, preKeys)

	keyed := req.IdempotencyKey != ""
	out := actorAcceptOutcome{stack: kind, form: form, mode: mode}
	out.shape = actorAcceptShape{status: ans.status, code: actorOwnSessCode(ans.body), keyEcho: ans.header.Get("Idempotency-Key") != ""}
	if keyed {
		out.shape.keyRows, out.storedStatus, out.storedCode = actorRowKeyRow(t, stack, req.IdempotencyKey)
	}
	violations := actorReplyCheckFreshHRefusal(label, req, ans, logLines, before, after, eventsBefore, eventsAfter)
	out.hFailures = len(violations)
	t.Logf("accept %s: status=%d code=%q key_echo=%v key_rows=%d events %d->%d message_deliveries %d->%d request_keys %d->%d",
		label, out.shape.status, out.shape.code, out.shape.keyEcho, out.shape.keyRows, eventsBefore, eventsAfter,
		before.Counts["message_deliveries"], after.Counts["message_deliveries"], before.Counts["request_keys"], after.Counts["request_keys"])

	mutant := actorAcceptMutant(keyed)
	if kind == "H" {
		identifierLeakScan(t, label, req, ans, logLines, req.SideTokens)
		for _, v := range violations {
			t.Errorf("H fresh %s: %s", label, v)
		}
		if out.shape.status == mutant.status || out.shape.code == mutant.code {
			t.Errorf("H fresh %s: answered %d %s, as the guard-removal mutant does", label, out.shape.status, out.shape.code)
		}
		if keyed && out.shape.keyEcho == mutant.keyEcho {
			t.Errorf("H fresh %s: named the key back, as the guard-removal mutant's claim does", label)
		}
		if keyed && out.shape.keyRows == mutant.keyRows {
			t.Errorf("H fresh %s: %d request_keys rows hold the key, as the guard-removal mutant's stored 403 leaves", label, out.shape.keyRows)
		}
		return out
	}

	if out.shape != mutant {
		t.Errorf("%s: answer %+v, want the later ownership refusal %+v", label, out.shape, mutant)
	}
	allowed := map[string]bool{}
	if keyed {
		allowed["request_keys"] = true
		actorReplyAssertStoredKeyRow(t, stack, req.IdempotencyKey, mutant.status, mutant.code, ans.body)
	}
	if diffs := append(identifierSnapshotTableDiffs(before, after, allowed), identifierSnapshotProbeDiffs(before, after, nil)...); len(diffs) != 0 {
		t.Errorf("%s: the refusal had effects beyond its stored key answer:\n  %s", label, strings.Join(diffs, "\n  "))
	}
	if eventsBefore != eventsAfter {
		t.Errorf("%s: events %d->%d, want none from a refusal", label, eventsBefore, eventsAfter)
	}
	// The one warning line is W's and B's request check admitting the lone-CR actor.id, the check
	// the ownership refusal comes after.
	actorAcceptWarnings(t, stack, id, form, req, logLines)
	if len(violations) == 0 {
		t.Errorf("%s: H's refusal and no-effect assertions passed against %s's later refusal; they must fail there", label, kind)
	} else if out.shape == mutant {
		t.Logf("observed %s: no accepted form; the later %d %s (key echo=%v, rows=%d); H's assertions rejected it (%d failures)",
			label, out.shape.status, out.shape.code, out.shape.keyEcho, out.shape.keyRows, len(violations))
	}
	return out
}

// actorAcceptCompat sends a compat form, inside a window of its own and in a request capture of its
// own (actorSendObserved). The only form is blank after the trim, so it is no nonblank lone-CR form:
// every build answers it at bearerSessionActor's blank check (server.go: 1864-1865 at W, :2111-2112
// at B and H) with the inventory's compat answer, which a key stores.
func actorAcceptCompat(
	t *testing.T,
	kind string,
	stack *identifierRoleStack,
	entry identifierInventoryEntry,
	label, mode string,
	compat identifierInventoryCompat,
	req identifierBuiltRequest,
	extra []string,
) (actorAcceptOutcome, actorReplyObs) {
	t.Helper()
	preKeys := actorReplyReadKeyRows(t, stack)
	stack.openWindow(t, stack.Role+" before "+label)
	before := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	obs, logLines := actorSendObserved(t, stack, entry, req)
	ans := obs.ans
	stack.quiesce(t, stack.Role+" after "+label)
	after := captureEffectSnapshot(t, context.Background(), stack.Pool, stack.Probes, extra)
	actorReplyAssertPreexistingKeysUnchanged(t, stack, preKeys)

	out := actorAcceptOutcome{stack: kind, form: compat.Form, mode: mode}
	out.shape = actorAcceptShape{status: ans.status, code: actorOwnSessCode(ans.body), keyEcho: ans.header.Get("Idempotency-Key") != ""}
	if out.shape.status != compat.Status || out.shape.code != compat.Code {
		t.Errorf("%s: status=%d code=%q, want the compat answer %d %s", label, out.shape.status, out.shape.code, compat.Status, compat.Code)
	}
	assertCompatEffectSnapshot(t, label, before, after, compat, req.IdempotencyKey)
	if req.IdempotencyKey != "" {
		out.shape.keyRows, out.storedStatus, out.storedCode = actorRowKeyRow(t, stack, req.IdempotencyKey)
		if compat.KeyStoresAnswer {
			if !out.shape.keyEcho {
				t.Errorf("%s: the stored compat answer did not name its key back", label)
			}
			actorReplyAssertStoredKeyRow(t, stack, req.IdempotencyKey, compat.Status, compat.Code, ans.body)
		}
	}
	if kind == "H" {
		identifierLeakScan(t, label, req, ans, logLines, req.SideTokens)
	} else {
		actorAcceptWarnings(t, stack, entry.ID, compat.Form, req, logLines)
	}
	t.Logf("accept %s: status=%d code=%q key_echo=%v key_rows=%d stored=%d %q",
		label, out.shape.status, out.shape.code, out.shape.keyEcho, out.shape.keyRows, out.storedStatus, out.storedCode)
	return out, obs
}

// actorAcceptQualification is the row's qualification record: on W and B, every lone-CR form the
// inventory lists, keyed and unkeyed, with its answer and the request_keys row it left. A missing
// observation leaves the row unqualified, and an accepted one means the substitution does not
// apply, so both fail.
func actorAcceptQualification(t *testing.T, rt actorAcceptRoute, entry identifierInventoryEntry, outcomes []actorAcceptOutcome, w, b *identifierRoleStack) {
	t.Helper()
	t.Logf("qualification %s (%s %s, unbound body actor.id, a credential that proves no session): W runs %s (lines read at %s: %v), B runs %s (lines read at %s: %v); source bound: %s",
		rt.name, entry.Method, entry.Pattern,
		w.Health.Commit, actorAcceptWLinesAt[:8], actorAcceptSameCommit(w.Health.Commit, actorAcceptWLinesAt),
		b.Health.Commit, actorAcceptBLinesAt[:8], actorAcceptSameCommit(b.Health.Commit, actorAcceptBLinesAt),
		entry.NoControl)
	find := func(kind, form, mode string) (actorAcceptOutcome, bool) {
		for _, o := range outcomes {
			if o.stack == kind && o.form == form && o.mode == mode {
				return o, true
			}
		}
		return actorAcceptOutcome{}, false
	}
	for _, kind := range []string{"W", "B"} {
		for _, form := range entry.Control.Forms {
			for _, keyed := range []bool{true, false} {
				mode := actorAcceptMode(keyed)
				o, ok := find(kind, form, mode)
				if !ok {
					t.Errorf("qualification %s %s %s/%s: no observation, so the row is not qualified on %s", kind, rt.name, form, mode, kind)
					continue
				}
				if o.shape.status >= 200 && o.shape.status < 300 {
					t.Errorf("qualification %s %s %s/%s: answered %d, an accepted lone-CR write, so the substitution does not apply", kind, rt.name, form, mode, o.shape.status)
				}
				mutant := actorAcceptMutant(keyed)
				later := o.shape == mutant && (!keyed || (o.storedStatus == mutant.status && o.storedCode == mutant.code))
				t.Logf("qualification %s %s %s/%s: answered %d %s, key_echo=%v, key_rows=%d, stored=%d %q, the later ownership refusal=%v; H's assertions failed %d times against it",
					kind, rt.name, form, mode, o.shape.status, o.shape.code, o.shape.keyEcho, o.shape.keyRows, o.storedStatus, o.storedCode, later, o.hFailures)
			}
		}
		for _, cp := range entry.Compat {
			for _, keyed := range []bool{true, false} {
				mode := actorAcceptMode(keyed)
				o, ok := find(kind, cp.Form, mode)
				if !ok {
					t.Errorf("qualification %s %s %s/%s: no observation of the compat form", kind, rt.name, cp.Form, mode)
					continue
				}
				t.Logf("qualification %s %s %s/%s: blank after the trim, no nonblank form; answered %d %s, key_echo=%v, key_rows=%d, stored=%d %q",
					kind, rt.name, cp.Form, mode, o.shape.status, o.shape.code, o.shape.keyEcho, o.shape.keyRows, o.storedStatus, o.storedCode)
			}
		}
	}
	if !t.Failed() {
		t.Logf("qualification %s: neither W nor B accepted and stored a nonblank lone-CR form; the failure control is the 403 ACCEPT_FORBIDDEN each stores after its key claim", rt.name)
	}
}

func actorAcceptSameCommit(running, read string) bool {
	return running != "" && (strings.HasPrefix(read, running) || strings.HasPrefix(running, read))
}

func actorAcceptMode(keyed bool) string {
	if keyed {
		return "keyed"
	}
	return "unkeyed"
}

// actorAcceptFormValue spells form around owner: the only form is a lone CR alone, as
// actorRowValueAndTokens spells it, and every other form is the reply family's spelling.
func actorAcceptFormValue(t *testing.T, owner, form string) (string, []identifierSideTokenPair) {
	t.Helper()
	switch form {
	case "only":
		return "\r", nil
	case "leading", "interior", "trailing", "lf", "crlf":
		return actorReplyFormValue(owner, form)
	}
	t.Fatalf("no spelling of the inventory's %q form for a delivery-acceptance actor.id", form)
	return "", nil
}

// actorAcceptSeedDelivery has a person send owner, whom the stack's listener knows, an aside: a
// direct message whose fresh first attempt owner owns and may accept as its turn.
func actorAcceptSeedDelivery(c *actorRowCase, owner string) string {
	c.t.Helper()
	c.registerListenerSession(owner, []string{})
	ans := c.seedCall(http.MethodPost, "/api/v1/agents/"+url.PathEscape(owner)+"/messages", map[string]any{
		"body":     "A direct message its session accepts as its turn.",
		"delivery": "aside",
	}, credPersonCookie, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	return id
}

// actorAcceptSeedProbeDelivery seeds a lone-CR probe's own delivery: a person's message to owner,
// whom the stack's listener knows, on an issue in the case's project. Only its body names owner, so
// no build logs owner, as a direct message's path would.
func actorAcceptSeedProbeDelivery(c *actorRowCase, owner string) string {
	c.t.Helper()
	c.registerListenerSession(owner, []string{})
	issue := c.seedIssue()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body":     "A message on an issue to the session a lone-CR probe spells.",
		"target":   "session:" + owner,
		"delivery": "aside",
	}, credPersonCookie, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	return id
}

func actorAcceptBuildReq(
	t *testing.T,
	c *actorRowCase,
	seq int64,
	rt actorAcceptRoute,
	messageID, actorID, idempotencyKey string,
	tokens []identifierSideTokenPair,
	extra []string,
) identifierBuiltRequest {
	t.Helper()
	stepCase := *c
	stepCase.t = t
	stepCase.env = &identifierCaseEnv{Stack: c.stack, Project: c.env.Project, Form: "ordinary", Seq: seq}
	stepCase.form = "ordinary"
	stepCase.actorID = actorID
	stepCase.sideTokens = tokens
	body := map[string]any{"actor": actorRowSession(actorID)}
	if rt.state {
		body["state"] = "accepted"
	}
	req := stepCase.built(actorRowReq{path: rt.path(messageID), body: body, sources: actorRowMessageSources})
	req.IdempotencyKey = idempotencyKey
	req.ExtraTables = extra
	return req
}

// actorAcceptAssertAccepted reads what the owner's accept stored: its attempt accepted as the
// user's turn, one message.accepted event naming the owner, and the key holding the answer.
func actorAcceptAssertAccepted(t *testing.T, stack *identifierRoleStack, label, messageID, owner, key string, wantStatus int) {
	t.Helper()
	var accepted bool
	var acceptedAs, session string
	if err := stack.Pool.QueryRow(context.Background(), `
		SELECT accepted_at IS NOT NULL, coalesce(accepted_as, ''), coalesce(session_id, '')
		FROM message_deliveries WHERE message_id = $1::uuid AND attempt = 1`, messageID).Scan(&accepted, &acceptedAs, &session); err != nil {
		t.Fatalf("%s read the accepted attempt: %v", label, err)
	}
	if !accepted || acceptedAs != "user_turn" || session != owner {
		t.Errorf("%s: attempt 1 accepted=%v accepted_as=%q owned_by_owner=%v, want accepted as user_turn by its owner", label, accepted, acceptedAs, session == owner)
	}
	var events int
	if err := stack.Pool.QueryRow(context.Background(), `
		SELECT count(*) FROM events
		WHERE type = 'message.accepted' AND payload->>'message_id' = $1 AND actor->>'id' = $2`, messageID, owner).Scan(&events); err != nil {
		t.Fatalf("%s count message.accepted events: %v", label, err)
	}
	if events != 1 {
		t.Errorf("%s: %d message.accepted events name the owner, want 1", label, events)
	}
	if rows, status, _ := actorRowKeyRow(t, stack, key); rows != 1 || status != wantStatus {
		t.Errorf("%s: %d request_keys rows hold the accept's key with status %d, want 1 holding %d", label, rows, status, wantStatus)
	}
}

func actorAcceptWarnings(t *testing.T, stack *identifierRoleStack, id, step string, req identifierBuiltRequest, logLines []string) {
	t.Helper()
	logs, err := parseDispatchLogOutput([]byte(strings.Join(logLines, "\n")))
	if err != nil {
		t.Errorf("%s %s (%s): parse logs: %v", stack.Role, id, step, err)
		return
	}
	assertWarningLogCount(t, stack.Role, id, step, logs, req)
}

// TestActorAcceptStepsTakeTheRecipientsTheirRoutesPredict holds the owner's accept steps of each
// delivery-acceptance row W-to-B to the write_recipients its route's class predicts
// (actorAcceptPrediction), through the comparison the family makes of the step (actorCompareStep),
// with the answers and window events B 222d669e gives them: the first accept, which appends one
// message.accepted and names nobody; v2's repeat, which changes nothing; and the replay, under the
// audience the first accept's prediction gives. Each recorded step passes and each control fails by
// name (actorTestHoldsPrediction), and so does a replay whose first accept predicts nothing. Only
// the steps that answer a write of their own carry a prediction: v1's repeat is refused 409.
func TestActorAcceptStepsTakeTheRecipientsTheirRoutesPredict(t *testing.T) {
	t.Parallel()
	const item, owner, accepted, extra = "0195d1a0-3242-7000-8000-0000000000a1", "ac-owner", int64(57), int64(58)
	own := wtobTestEvent(accepted, "message.accepted", map[string]any{"message_id": item})
	for _, rt := range actorAcceptRoutes {
		method, body := http.MethodPost, `{"actor":{"kind":"session","id":"`+owner+`"}}`
		if rt.state {
			method, body = http.MethodPut, `{"actor":{"kind":"session","id":"`+owner+`"},"state":"accepted"}`
		}
		pattern := strings.Replace(rt.path("{id}"), "/deliveries/1/", "/deliveries/{attempt}/", 1)
		key := func(step string) string { return "ar1-ac-" + rt.name + "-1-" + step }
		// step is one side's observation of the owner's step under idempotencyKey: W's answer, and
		// B's with recipients, each in a window that appended events.
		step := func(side int, idempotencyKey, recipients string, headers map[string][]string, events ...r4TableRow) actorReplyObs {
			answer := `{"message_id":"` + item + `","attempt":1,"delivery":"aside","session_id":"` + owner + `","state":"sent","accepted_as":"user_turn"`
			if recipients != "" {
				answer += `,"write_recipients":` + recipients
			}
			return actorTestStep(side, method, pattern, rt.path(item), body, idempotencyKey, http.StatusOK, answer+"}\n", headers, events...)
		}
		fresh := func(name string, written []r4TableRow) {
			t.Run(rt.name+"/"+name, func(t *testing.T) {
				predicted := actorAcceptPrediction(rt, name)
				actorTestHoldsPrediction(t, "WB-1", false, len(written), func(t *testing.T, known bool, persons []string, more bool) identifierComparisonResult {
					events := slices.Clone(written)
					var ids []int64
					if len(events) > 0 {
						ids = []int64{accepted}
					}
					if more {
						events, ids = append(events, actorTestExtraEvent(extra)), append(ids, extra)
					}
					w := step(0, key(name), "", wtobTestHeaders("Vary", wtobVaryLines), events...)
					b := step(1, key(name), actorTestRecipients(known, persons, ids), wtobTestHeaders("Vary", wtobVaryMerged), events...)
					b.predicted = predicted
					return actorCompareStep(compareWToB, "delivery-acceptance-controls/"+rt.name+"/"+name, w, b, b.req, newIdentifierIDBinder(), identifierEffectConfig{}, nil)
				})
			})
		}
		fresh("first", []r4TableRow{own})
		if rt.state {
			fresh("repeat", nil)
		}

		t.Run(rt.name+"/replay", func(t *testing.T) {
			first := func(events ...r4TableRow) actorReplyObs {
				o := step(1, key("first"), actorTestRecipients(true, nil, []int64{accepted}), wtobTestHeaders("Vary", wtobVaryMerged), events...)
				o.predicted = actorAcceptPrediction(rt, "first")
				return o
			}
			replayed := func(vary []string) map[string][]string {
				return wtobTestHeaders("Vary", vary, "Idempotency-Replayed", wtobReplayedLine)
			}
			compare := func(earlier actorReplyObs, known bool, persons []string, ids []int64) identifierComparisonResult {
				w := step(0, key("first"), "", replayed(wtobVaryLines))
				b := step(1, key("first"), actorTestRecipients(known, persons, ids), replayed(wtobVaryMerged))
				b.predicted, b.repeats = actorAcceptPrediction(rt, "replay"), &earlier
				return actorCompareStep(compareWToB, "delivery-acceptance-controls/"+rt.name+"/replay", w, b, b.req, newIdentifierIDBinder(), identifierEffectConfig{}, nil)
			}
			actorTestHoldsPrediction(t, "WB-5", false, 1, func(t *testing.T, known bool, persons []string, more bool) identifierComparisonResult {
				if more {
					return compare(first(own, actorTestExtraEvent(extra)), known, persons, []int64{accepted, extra})
				}
				return compare(first(own), known, persons, []int64{accepted})
			})
			t.Run("a-first-accept-its-route-predicts-nothing-for", func(t *testing.T) {
				unpredicted := first(own)
				unpredicted.predicted = nil
				want := "compat list fixture: the audience B's write of the step whose key this step repeats stored: " + errWtobUnpredicted.Error()
				if res := compare(unpredicted, true, nil, []int64{accepted}); res.Equal || !slices.Contains(res.Differences, want) {
					t.Fatalf("the replay must fail with %q: %v", want, res.Differences)
				}
			})
		})

		t.Run(rt.name+"/every-write-step-carries-a-prediction", func(t *testing.T) {
			for _, s := range []string{"lf", "crlf", "only-keyed", "only-unkeyed", "first", "replay", "repeat"} {
				if got, want := actorAcceptPrediction(rt, s) != nil, s == "first" || s == "repeat" && rt.state; got != want {
					t.Errorf("%s/%s: predicts recipients %t, want %t", rt.name, s, got, want)
				}
			}
		})
	}
}
