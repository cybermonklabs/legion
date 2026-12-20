//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The refusals of the step, plan and attestation writes that print a value the request names
// (internal/dispatch/workflowstore write.go, plans.go and attestations.go, and the path of the
// attestation route in api/attestations.go): the head shows a value that holds a lone carriage
// return as the words that name such a value, and every other value and every other byte as B
// prints them, on a fresh refusal and on a repeat of a refusal W or B stored under a key.

func init() {
	registerR4Case(r4Case{
		Name:  "refusal/write-ids",
		PRow:  "P06",
		DRows: []string{"D38"},
		Run:   r4StepInputCase,
	})
}

// r4StepInputSite is one refusal: its route, the status and code B and the head answer it with,
// whether W refuses the value the same way, and the request that sends value v in its slot on
// issue, with id the record id its path names where the slot is not the id.
type r4StepInputSite struct {
	name, pattern string
	status        int
	code          string
	warning       bool
	credential    identifierCredentialKind
	path          func(issue, id, v string) string
	body          func(v string) map[string]any
}

// r4StepInputDaemon is the actor the Legion daemon of the stacks' project writes as.
var r4StepInputDaemon = map[string]any{"kind": "session", "id": "legion-daemon:" + idRefProjectKey}

func r4StepInputSites() []r4StepInputSite {
	const (
		stepRoute   = "/api/v2/issues/{key}/steps/{id}"
		attestRoute = "/api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"
		planRoute   = "/api/v2/issues/{key}/plans/{id}"
		stepInput   = "STEP_INPUT"
		planInput   = "PLAN_INPUT"
	)
	with := func(body, slot map[string]any) map[string]any {
		out := maps.Clone(body)
		maps.Copy(out, slot)
		return out
	}
	stepBody := func(slot map[string]any) map[string]any {
		return with(map[string]any{
			"actor": r4StepInputDaemon, "agent": "legion-implementer", "generation": 1, "kind": "step", "role": "implementer",
			"started_at": "2026-12-20T10:00:00Z", "step": 1, "task": "default", "type": "implementation",
		}, slot)
	}
	identity := func(slot map[string]any) map[string]any {
		return with(map[string]any{
			"actor": r4StepInputDaemon, "task": "default", "step": 1, "kind": "step", "role": "implementer",
			"type": "implementation", "generation": 1,
		}, slot)
	}
	steps := func(suffix string) func(issue, id, v string) string {
		return func(issue, id, _ string) string { return "/api/v2/issues/" + issue + "/steps/" + id + suffix }
	}
	// attestAt is the attestation path with v at its segment at (generation, task, attester, place),
	// or none where at is -1.
	attestAt := func(at int) func(issue, id, v string) string {
		return func(issue, _, v string) string {
			segments := []string{"1", "a", "c", "1"}
			if at >= 0 {
				segments[at] = url.PathEscape(v)
			}
			return "/api/v2/issues/" + issue + "/attestations/" + strings.Join(segments, "/")
		}
	}
	attestBody := func(slot map[string]any) map[string]any {
		return with(map[string]any{
			"actor": r4StepInputDaemon, "step": "8a4f2f9e-6f1c-4d3e-9b1a-2c5e7d9f0a11", "entry": 1, "attempt": 1,
			"source_head": strings.Repeat("a", 40), "read_head": strings.Repeat("c", 40), "verdict": "pass",
			"report": "3c1b5d7e-2a4f-4e6b-8d0c-9f1e3a5b7c22",
		}, slot)
	}
	plans := func(issue, id, _ string) string { return "/api/v2/issues/" + issue + "/plans/" + id }
	planBody := func(task, more map[string]any) map[string]any {
		return with(map[string]any{
			"actor": r4StepInputDaemon, "generation": 1, "source": "default",
			"tasks": []map[string]any{with(map[string]any{"id": "default", "steps": []string{"implementer"}}, task)},
		}, more)
	}
	daemonStep := func(name string, warning bool, slot func(v string) map[string]any) r4StepInputSite {
		return r4StepInputSite{name: name, pattern: stepRoute, status: http.StatusBadRequest, code: stepInput, warning: warning,
			credential: credSharedAgent, path: steps(""), body: func(v string) map[string]any { return stepBody(slot(v)) }}
	}
	attestation := func(name string, at int, slot func(v string) map[string]any) r4StepInputSite {
		return r4StepInputSite{name: name, pattern: attestRoute, status: http.StatusBadRequest, code: stepInput,
			credential: credSharedAgent, path: attestAt(at), body: func(v string) map[string]any { return attestBody(slot(v)) }}
	}
	plan := func(name string, warning bool, path func(issue, id, v string) string, body func(v string) map[string]any) r4StepInputSite {
		return r4StepInputSite{name: name, pattern: planRoute, status: http.StatusBadRequest, code: planInput, warning: warning,
			credential: credSharedAgent, path: path, body: body}
	}
	none := func(string) map[string]any { return nil }
	slot := func(name string) func(v string) map[string]any {
		return func(v string) map[string]any { return map[string]any{name: v} }
	}
	return []r4StepInputSite{
		{name: "step-id", pattern: stepRoute, status: http.StatusBadRequest, code: stepInput, warning: true, credential: credSharedAgent,
			path: func(issue, _, v string) string { return "/api/v2/issues/" + issue + "/steps/" + url.PathEscape(v) },
			body: func(string) map[string]any { return stepBody(nil) }},
		daemonStep("step-task", true, slot("task")),
		daemonStep("step-role", true, slot("role")),
		daemonStep("step-type", true, slot("type")),
		daemonStep("step-answers-model", true, func(v string) map[string]any {
			return map[string]any{"answers": []map[string]any{{"model": v, "calls": 1}}}
		}),
		daemonStep("step-report", true, slot("report")),
		daemonStep("step-repo", false, func(v string) map[string]any { return map[string]any{"repo": v, "pull_request": 7} }),
		{name: "step-start-commit", pattern: stepRoute + "/commit-set", status: http.StatusBadRequest, code: stepInput, warning: true,
			credential: credSharedAgent, path: steps("/commit-set"), body: func(v string) map[string]any { return identity(slot("start_commit")(v)) }},
		{name: "step-end-commit", pattern: stepRoute + "/commit-set", status: http.StatusBadRequest, code: stepInput, warning: true,
			credential: credSharedAgent, path: steps("/commit-set"), body: func(v string) map[string]any { return identity(slot("end_commit")(v)) }},
		{name: "step-experiment", pattern: stepRoute + "/experiment", status: http.StatusBadRequest, code: stepInput, warning: true,
			credential: credSharedAgent, path: steps("/experiment"), body: func(v string) map[string]any {
				return identity(map[string]any{"experiment": v, "variant": "control"})
			}},
		{name: "step-variant", pattern: stepRoute + "/experiment", status: http.StatusBadRequest, code: stepInput, warning: true,
			credential: credSharedAgent, path: steps("/experiment"), body: func(v string) map[string]any {
				return identity(map[string]any{"experiment": "trial", "variant": v})
			}},
		// The issue's assignee, the person the stacks' project assigns its issues to, records an
		// acceptance alone.
		{name: "acceptance-role", pattern: stepRoute, status: http.StatusForbidden, code: "STEP_WRITER",
			credential: credPersonalPerson, path: steps(""), body: func(v string) map[string]any {
				return map[string]any{
					"task": "default", "step": 4, "kind": "step", "role": v, "generation": 1, "result": "passed",
					"ended_at": "2026-12-20T10:30:00Z", "repo": "acme/widgets", "pull_request": 12,
				}
			}},
		attestation("attestation-generation", 0, none),
		attestation("attestation-task", 1, none),
		attestation("attestation-attester", 2, none),
		attestation("attestation-place", 3, none),
		attestation("attestation-step", -1, slot("step")),
		attestation("attestation-source-head", -1, slot("source_head")),
		attestation("attestation-read-head", -1, slot("read_head")),
		attestation("attestation-report", -1, slot("report")),
		plan("plan-id", true, func(issue, _, v string) string { return "/api/v2/issues/" + issue + "/plans/" + url.PathEscape(v) },
			func(string) map[string]any { return planBody(nil, nil) }),
		plan("plan-artifact-id", true, plans, func(v string) map[string]any {
			return planBody(nil, map[string]any{"source": "owner", "artifact_id": v, "version": 1})
		}),
		plan("plan-task", true, plans, func(v string) map[string]any { return planBody(map[string]any{"id": v}, nil) }),
		plan("plan-step-role", true, plans, func(v string) map[string]any { return planBody(map[string]any{"steps": []string{v}}, nil) }),
		plan("plan-step-key", true, plans, func(v string) map[string]any {
			return planBody(map[string]any{"steps": []string{"tester:" + v}}, nil)
		}),
		plan("plan-needs", true, plans, func(v string) map[string]any { return planBody(map[string]any{"needs": []string{v}}, nil) }),
		plan("plan-attesters", false, plans, func(v string) map[string]any {
			return planBody(map[string]any{"attesters": []map[string]any{{"task": v, "place": 1}}}, nil)
		}),
	}
}

type r4StepInputForm struct {
	name, value string
	loneCR      bool
}

// r4StepInputForms are the values a site's slot takes, each its own synthetic identifier, named
// from prefix. A value with no lone carriage return is outside every slot's form too, so each
// build refuses it: a space beside a literal backslash-r and in an ordinary value keeps each
// outside an agent's text, which takes either alone.
func r4StepInputForms(prefix string) []r4StepInputForm {
	return []r4StepInputForm{
		{"lone-cr", prefix + "AA\r" + prefix + "BB", true},
		{"mixed", prefix + "MXAA\r" + prefix + "MXMID\r\n" + prefix + "MXBB", true},
		{"lf", prefix + "LFAA\n" + prefix + "LFBB", false},
		{"crlf", prefix + "CLAA\r\n" + prefix + "CLBB", false},
		{"literal", prefix + `BSAA\r ` + prefix + "BSBB", false},
		{"ordinary", prefix + "ORDAA " + prefix + "ORDBB", false},
	}
}

var r4StepInputQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// r4StepInputShown is B's refusal text bVal as the head writes it: each value it prints with %q
// that holds a lone carriage return written as the words that name such a value, quoted, and every
// other byte as B wrote it. A text that prints no such value has no head form of its own.
func r4StepInputShown(bVal string) (string, error) {
	changed := false
	shown := r4StepInputQuoted.ReplaceAllStringFunc(bVal, func(quoted string) string {
		value, err := strconv.Unquote(quoted)
		if err != nil || !r4NativeHoldsLoneCR(value) {
			return quoted
		}
		changed = true
		return strconv.Quote(r4NativeLoneCRWords)
	})
	if !changed {
		return "", fmt.Errorf("B's text prints no value that holds a lone CR (sha256=%s)", sha256HexString(bVal)[:16])
	}
	return shown, nil
}

// r4StepInputHeadConfig is how the head's answer compares with left's under binder: where value
// holds a lone carriage return, its error, and each copy of that error its key stored, is left's
// with that value written as the words (r4StepInputShown).
func r4StepInputHeadConfig(binder *identifierIDBinder, left, head r4Observation, value string) r4ComparisonConfig {
	cfg := r4ComparisonConfig{IDBinder: binder}
	if !r4NativeHoldsLoneCR(value) {
		return cfg
	}
	cfg.AnswerConfigs = map[string]identifierComparisonConfig{
		"ans": {R4Permissions: []identifierR4Permission{r4NativeExactStringPerm("P06", "$.error", r4StepInputShown)}},
	}
	r4PermitStoredErrors(&cfg, left, head, "ans", "P06", r4StepInputShown)
	return cfg
}

// r4StepInputExchange is one side's send of a site's request: the request, its answer, the
// observation a step compares (its answer "ans", with its window), its request log and the lines
// its process wrote while it ran.
type r4StepInputExchange struct {
	req   identifierBuiltRequest
	ans   httpAnswer
	obs   r4Observation
	lines []string
	logs  map[string]r4OutputsRequestLog
}

// logObs is the exchange's request log as an observation of its own. The case compares it from B
// to the head alone: W's process lines are compared with B's by the census's W-to-B comparator.
func (e r4StepInputExchange) logObs() r4Observation {
	obs := r4Observation{Role: e.obs.Role}
	r4OutputsObserveRequestLogs(&obs, e.logs)
	return obs
}

func r4StepInputSend(t *testing.T, role string, s *identifierRoleStack, req identifierBuiltRequest, pattern string) r4StepInputExchange {
	t.Helper()
	ans, observed, lines, log := r4OutputsSendLogged(t, s, req, pattern)
	return r4StepInputExchange{
		req: req, ans: ans, lines: lines, logs: map[string]r4OutputsRequestLog{"ans": log},
		obs: r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"ans": observed}, Window: observed.Window},
	}
}

func r4StepInputRequest(t *testing.T, h *identifierRefusalsHarness, role string, site r4StepInputSite, issue, id, value, key string) identifierBuiltRequest {
	t.Helper()
	body, err := json.Marshal(site.body(value))
	if err != nil {
		t.Fatalf("encode %s's body: %v", site.name, err)
	}
	return identifierBuiltRequest{
		Method: http.MethodPut, Path: site.path(issue, id, value), Body: string(body), Credential: site.credential,
		IdempotencyKey: key, UserAgent: h.nextUserAgent("stepinput-" + strings.ToLower(role) + "-" + site.name),
	}
}

// r4StepInputCheckRefusal fails unless ans is site's refusal.
func r4StepInputCheckRefusal(t *testing.T, label string, site r4StepInputSite, ans httpAnswer) bool {
	t.Helper()
	if code, _ := r4NativeJSONErrorField(t, ans.body); ans.status != site.status || code != site.code {
		t.Errorf("%s: status=%d code=%q, want %d %s", label, ans.status, code, site.status, site.code)
		return false
	}
	return true
}

func r4StepInputCase(t *testing.T, h *identifierRefusalsHarness) {
	raw := r4ExpectsRaw(h)
	base, warn := identifierRunsBase(h), identifierRunsWarning(h)
	sites := r4StepInputSites()
	idOf := func(site r4StepInputSite, form r4StepInputForm) string {
		return uuid.NewSHA1(uuid.NameSpaceURL, []byte("r4/refusal/write-ids/"+site.name+"/"+form.name)).String()
	}
	prefixOf := func(index int) string { return fmt.Sprintf("SIP%02d", index) }
	// The head is compared with B and B with W, or in production mode, which runs no B, with W.
	compareWithHead := func(t *testing.T, caseID string, w *r4Observation, l, hd r4Observation, wb, bh r4ComparisonConfig) {
		t.Helper()
		wObs, bObs := r4NotRemovableBeside(base, w, l)
		r4NativeAssertHead(t, raw, caseID, wObs, bObs, hd, wb, bh)
	}
	// compareLogs compares the head's request log with B's. In production mode, which runs no B,
	// the head's log is held to its own request instead.
	compareLogs := func(t *testing.T, caseID string, left, head r4StepInputExchange, binder *identifierIDBinder) {
		t.Helper()
		if !base {
			r4OutputsRequireRequestLog(t, "H "+caseID, head.logs["ans"])
			return
		}
		cfg := r4ComparisonConfig{IDBinder: binder}
		r4OutputsRequestLogConfig(&cfg, left.logs, head.logs, true)
		compareWithHead(t, caseID+"/logs", nil, left.logObs(), head.logObs(), r4ComparisonConfig{}, cfg)
		r4OutputsLogControls(t, caseID, left.logs, head.logs, binder)
	}
	checkShown := func(t *testing.T, caseID, slot string, form r4StepInputForm, left, head r4StepInputExchange) {
		t.Helper()
		_, lErr := r4NativeJSONErrorField(t, left.ans.body)
		if !strings.Contains(lErr, strconv.Quote(form.value)) {
			t.Errorf("%s: %s's refusal does not print the value as %%q writes it", caseID, left.obs.Role)
		}
		if raw {
			r4NativeRequireRawError(t, caseID+" error", "P06", left.ans.body, head.ans.body)
		} else if _, hErr := r4NativeJSONErrorField(t, head.ans.body); !strings.Contains(hErr, strconv.Quote(r4NativeLoneCRWords)) {
			t.Errorf("%s: the head's refusal does not show the value as LoneCRWords", caseID)
		}
		r4NativeAssertShown(t, raw, caseID, "P06",
			r4NativeShown{body: left.ans.body, header: left.ans.header, lines: left.lines},
			r4NativeShown{body: head.ans.body, header: head.ans.header, lines: head.lines},
			r4NativeLoneCRTokens(slot, form.value), nil)
	}

	type side struct {
		role  string
		stack *identifierRoleStack
		issue string
	}
	newSide := func(t *testing.T, role string, input identifierRoleInput) (side, *r4NativeEphemeralStack) {
		t.Helper()
		eph := r4NativeStartProbeStack(t, h, input.Role+"-stepinput", input)
		return side{role: role, stack: eph.Stack, issue: r4NativeCreateIssue(t, eph.Stack, "Step input refusals")}, eph
	}
	binderOf := func(t *testing.T, left, right side) *identifierIDBinder {
		t.Helper()
		binder := newIdentifierIDBinder()
		if err := binder.BindPair(left.issue, right.issue, "issues.key"); err != nil {
			t.Fatalf("bind %s's issue to %s's: %v", left.role, right.role, err)
		}
		return binder
	}

	// Each side's fresh refusals run on a probe stack of its own, which starts from an empty
	// database, so every side's issue takes the same key, and every side sends one request, its
	// record id and its key for each site and form.
	t.Run("fresh", func(t *testing.T) {
		hSide, hEph := newSide(t, "H", h.Inputs.Head)
		defer hEph.stop(t)
		var bSide, wSide *side
		if base {
			s, eph := newSide(t, "B", h.Inputs.Base)
			defer eph.stop(t)
			bSide = &s
		}
		if warn {
			s, eph := newSide(t, "W", h.Inputs.Warning)
			defer eph.stop(t)
			wSide = &s
		}
		for index, site := range sites {
			for _, form := range r4StepInputForms(prefixOf(index)) {
				t.Run(site.name+"/"+form.name, func(t *testing.T) {
					caseID := "r4/refusal/write-ids/fresh/" + site.name + "/" + form.name
					id, key := idOf(site, form), "r4-stepinput-fresh-"+site.name+"-"+form.name
					send := func(s side) r4StepInputExchange {
						return r4StepInputSend(t, s.role, s.stack, r4StepInputRequest(t, h, s.role, site, s.issue, id, form.value, key), site.pattern)
					}
					hd := send(hSide)
					if !r4StepInputCheckRefusal(t, "H "+site.name+"/"+form.name, site, hd.ans) {
						return
					}
					// The left side is B, or in production mode W where W refuses the value.
					var left *r4StepInputExchange
					var leftSide *side
					switch {
					case bSide != nil:
						l := send(*bSide)
						left, leftSide = &l, bSide
					case wSide != nil && site.warning:
						l := send(*wSide)
						left, leftSide = &l, wSide
					}
					if left == nil {
						r4RequireOwnWrites(t, "H "+site.name+"/"+form.name, hSide.stack, hd.req, hd.ans, hd.obs.Answers["ans"].RequestEffects, true)
						r4OutputsRequireRequestLog(t, "H "+site.name+"/"+form.name, hd.logs["ans"])
						if form.loneCR {
							r4NativeAssertNoLeakOnH(t, caseID, hd.ans.body, hd.ans.header, hd.lines, r4NativeLoneCRTokens(site.name, form.value), nil)
						}
						return
					}
					if !r4StepInputCheckRefusal(t, leftSide.role+" "+site.name+"/"+form.name, site, left.ans) {
						return
					}
					var wObs *r4Observation
					var wb r4ComparisonConfig
					switch {
					case bSide != nil && wSide != nil && site.warning:
						w := send(*wSide)
						if !r4StepInputCheckRefusal(t, "W "+site.name+"/"+form.name, site, w.ans) {
							return
						}
						wObs, wb = &w.obs, r4ComparisonConfig{IDBinder: binderOf(t, *wSide, *bSide)}
					case bSide != nil:
						identifierInventoryNoWToB(t, "W has no refusal of "+site.name)
					}
					binder := binderOf(t, *leftSide, hSide)
					compareWithHead(t, caseID, wObs, left.obs, hd.obs, wb, r4StepInputHeadConfig(binder, left.obs, hd.obs, form.value))
					compareLogs(t, caseID, *left, hd, binder)
					if form.loneCR {
						checkShown(t, caseID, site.name, form, *left, hd)
					}
				})
			}
		}
	})

	// A refusal a build before the head stored under a key: W or B stores each lone-CR form and two
	// controls on a database of its own, repeats each key itself, B repeats the keys W stored, and
	// then the head, on the same database, repeats each under either Prefer.
	type stored struct {
		label   string
		site    r4StepInputSite
		form    r4StepInputForm
		req     identifierBuiltRequest
		body    []byte
		replays map[string]r4StepInputExchange
	}
	prefs := []struct{ label, header string }{{"nopref", ""}, {"pref", r4NativePreferRecip}}
	repeat := func(t *testing.T, role string, s *identifierRoleStack, sk stored, prefer string) r4StepInputExchange {
		t.Helper()
		req := sk.req
		req.Headers = http.Header{}
		if prefer != "" {
			req.Headers.Set("Prefer", prefer)
		}
		req.UserAgent = h.nextUserAgent("stepinput-rep-" + strings.ToLower(role) + "-" + sk.site.name)
		rep := r4StepInputSend(t, role, s, req, sk.site.pattern)
		if rep.ans.status != sk.site.status || rep.ans.header.Get("Idempotency-Key") != req.IdempotencyKey || rep.ans.header.Get("Idempotency-Replayed") != "?1" {
			t.Errorf("%s repeat of %s: status=%d key=%q replayed=%q, want %d with the key replayed", role, sk.label, rep.ans.status,
				rep.ans.header.Get("Idempotency-Key"), rep.ans.header.Get("Idempotency-Replayed"), sk.site.status)
		}
		return rep
	}
	runStoredReplay := func(t *testing.T, seederRole string, seederInput identifierRoleInput) {
		t.Helper()
		dbURL := storetest.Empty(t)
		sEph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: seederRole + "-stepinput", Input: seederInput, Rig: h.Rig, DatabaseURL: dbURL})
		issue := r4NativeCreateIssue(t, sEph.Stack, "Step input stored refusals")
		var saved []stored
		for index, site := range sites {
			if seederRole == "W" && !site.warning {
				continue
			}
			for _, form := range r4StepInputForms(prefixOf(index)) {
				if form.name != "lone-cr" && form.name != "mixed" && form.name != "crlf" && form.name != "literal" {
					continue
				}
				label := seederRole + "/" + site.name + "/" + form.name
				req := r4StepInputRequest(t, h, seederRole, site, issue, idOf(site, form), form.value, "r4-stepinput-stored-"+strings.ToLower(seederRole)+"-"+site.name+"-"+form.name)
				ans, _, _ := sEph.Stack.sendBuilt(t, req)
				if !r4StepInputCheckRefusal(t, label, site, ans) {
					t.FailNow()
				}
				saved = append(saved, stored{label: label, site: site, form: form, req: req, body: bytes.Clone(ans.body), replays: map[string]r4StepInputExchange{}})
			}
		}
		replayAll := func(role string, s *identifierRoleStack) {
			for i := range saved {
				for _, pref := range prefs {
					saved[i].replays[role+"/"+pref.label] = repeat(t, role, s, saved[i], pref.header)
				}
			}
		}
		replayAll(seederRole, sEph.Stack)
		sEph.stop(t)
		bServes := seederRole == "W" && base
		if bServes {
			bUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: "B-stepinput-from-W", Input: h.Inputs.Base, Rig: h.Rig, DatabaseURL: dbURL, SkipSeedProject: true})
			replayAll("B", bUp.Stack)
			bUp.stop(t)
		}
		hUp := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{Role: "H-stepinput-from-" + seederRole, Input: h.Inputs.Head, Rig: h.Rig, DatabaseURL: dbURL, SkipSeedProject: true})
		defer hUp.stop(t)
		before := map[string]string{}
		for _, sk := range saved {
			before[sk.req.IdempotencyKey] = r4NativeRequestKeyDigest(t, hUp.Stack, sk.req.IdempotencyKey)
		}
		replayAll("H", hUp.Stack)
		for _, sk := range saved {
			for _, pref := range prefs {
				name := sk.label + "/replay-" + pref.label
				caseID := "r4/refusal/write-ids/stored-replay/" + name
				hRep := sk.replays["H/"+pref.label]
				// A repeat of a stored refusal stores nothing.
				r4RequireOwnWrites(t, "H replay "+name, hUp.Stack, hRep.req, hRep.ans, hRep.obs.Answers["ans"].RequestEffects, false)
				code, hErr := r4NativeJSONErrorField(t, hRep.ans.body)
				_, storedErr := r4NativeJSONErrorField(t, sk.body)
				if code != sk.site.code {
					t.Errorf("H replay %s code=%q, want %s", name, code, sk.site.code)
				}
				leftRole := seederRole
				if bServes {
					leftRole = "B"
				}
				left := sk.replays[leftRole+"/"+pref.label]
				switch {
				case sk.form.loneCR && raw:
					r4RequireRaw(t, "H replay "+name+" error", "P06", storedErr, hErr)
					r4NativeAssertShown(t, raw, caseID, "P06",
						r4NativeShown{body: left.ans.body, header: left.ans.header, lines: left.lines},
						r4NativeShown{body: hRep.ans.body, header: hRep.ans.header, lines: hRep.lines},
						r4NativeLoneCRTokens(sk.site.name, sk.form.value), nil)
				case sk.form.loneCR:
					if !strings.Contains(storedErr, strconv.Quote(sk.form.value)) {
						t.Errorf("H replay %s: the stored refusal does not print the value as %%q writes it", name)
					}
					if want, err := r4StepInputShown(storedErr); err != nil || hErr != want {
						t.Errorf("H replay %s error is not the stored error with only the lone-CR value shown as LoneCRWords (err=%v)", name, err)
					}
					r4NativeAssertNoLeakOnH(t, caseID, hRep.ans.body, hRep.ans.header, hRep.lines, r4NativeLoneCRTokens(sk.site.name, sk.form.value), nil)
				case !bytes.Equal(hRep.ans.body, sk.body):
					t.Errorf("H replay control %s altered the stored bytes of a value with no lone CR", name)
				}
				var wObs *r4Observation
				var wb r4ComparisonConfig
				if seederRole == "W" {
					wb = r4WToBReplay(r4ComparisonConfig{}, "ans", wtobReplayWCreated, wtobReplayWCreated)
				}
				if bServes {
					w := sk.replays["W/"+pref.label]
					wObs = &w.obs
				}
				binder := newIdentifierIDBinder()
				compareWithHead(t, caseID, wObs, left.obs, hRep.obs, wb, r4StepInputHeadConfig(binder, left.obs, hRep.obs, sk.form.value))
				compareLogs(t, caseID, left, hRep, binder)
			}
			if after := r4NativeRequestKeyDigest(t, hUp.Stack, sk.req.IdempotencyKey); after != before[sk.req.IdempotencyKey] {
				t.Errorf("H's repeats of %s changed its stored request_keys row", sk.label)
			}
		}
		if seederRole == "B" {
			identifierInventoryNoWToB(t, "no W repeats a key B stored: W cannot boot on the database B migrated (famMiscRunMixedBuild)")
		}
	}
	if warn {
		t.Run("stored-replay/from-W", func(t *testing.T) { runStoredReplay(t, "W", h.Inputs.Warning) })
	}
	if base {
		t.Run("stored-replay/from-B", func(t *testing.T) { runStoredReplay(t, "B", h.Inputs.Base) })
	}
}
