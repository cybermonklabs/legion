// packages/envoy/internal/cipher/judge/judge_test.go
// What a run leaves behind: which requests never reach the model and how each ends, what a grant
// and a deny write, what a model that gives no verdict leaves, what the model is shown, and what
// the judged row holds. Every run here goes through stand-in HTTP servers and a fake request
// machine.
package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// finalWords is how every refusal ends: that the request will not be granted, and whom to tell.
const finalWords = ". This request will not be granted. Tell whoever gave you this work."

// noRetry fails when a sentence an agent reads tells it to try again.
func noRetry(t *testing.T, sentence string) {
	t.Helper()
	for _, said := range []string{"again", "retry", "without citing", "broker page"} {
		if strings.Contains(sentence, said) {
			t.Errorf("the refusal reads %q; want nothing in it that says %q", sentence, said)
		}
	}
}

// TestTheChecksBeforeTheModel is each check in turn: the model is never asked, and the request
// ends one of two ways. A key the policy now denies, and a key withheld from the session, refuse it
// for good, since no decision of anyone's could grant it: one refusal, naming the check, ending in
// the final words. Every other failure hands it to its person: one row, naming the check, and no
// refusal. The checks before the Dispatch reads stop the run before Dispatch is called at all.
func TestTheChecksBeforeTheModel(t *testing.T) {
	for _, c := range []struct {
		name          string
		want          string
		final         bool
		wantDetail    string
		readsDispatch bool
		request       func(*requests.PendingRequest)
		machine       func(*fakeRequests)
		dispatch      func(*dispatchStandIn)
	}{
		{
			name: "a key whose tags give the judge nothing of it", want: checkJudgeTag,
			wantDetail: "NO_JUDGE_KEY carries no judge tag",
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided = []string{"NO_JUDGE_KEY"}, []string{"NO_JUDGE_KEY"}
			},
		},
		{
			name: "a judge key beside a key whose tags give the judge nothing of it", want: checkJudgeTag,
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided = []string{testSecret, "NO_JUDGE_KEY"}, []string{testSecret, "NO_JUDGE_KEY"}
			},
		},
		{
			name: "a lifetime past the fifteen minutes of the class", want: checkLifetime,
			wantDetail: "past the 15m0s the judge decides",
			request:    func(p *requests.PendingRequest) { p.LifetimeSeconds = new(3600) },
		},
		{
			name: "a lifetime past a key's own judge seconds", want: checkLifetime,
			wantDetail: fmt.Sprintf("600 seconds of %s, past the %d", shortJudgeSecret, shortJudgeSeconds),
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided, p.LifetimeSeconds = []string{shortJudgeSecret}, []string{shortJudgeSecret}, new(600)
			},
		},
		{
			name: "two judge keys past the shorter one's judge seconds", want: checkLifetime,
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided, p.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(600)
			},
		},
		{
			name: "no signed lifetime at all", want: checkLifetime,
			request: func(p *requests.PendingRequest) { p.LifetimeSeconds = nil },
		},
		{
			name: "the policy denying the key now", want: checkPolicy, final: true,
			wantDetail: "the policy denies " + testSecret + " to this session now",
			machine:    func(f *fakeRequests) { f.decision.Outcome = policy.Deny },
		},
		{
			name: "the policy answering automatic now", want: checkPolicy,
			machine: func(f *fakeRequests) { f.decision.Outcome = policy.Automatic },
		},
		{
			name: "the policy that could not be re-read", want: checkPolicy,
			machine: func(f *fakeRequests) { f.policyErr = errors.New("the store did not answer") },
		},
		{
			name: "an administrator's key", want: checkAdmin,
			wantDetail: decidedByAPerson(testSecret),
			machine:    func(f *fakeRequests) { f.admin = true },
		},
		{
			name: "a key withheld from the session", want: checkWithheld, final: true,
			wantDetail: testSecret + " is withheld from this session",
			machine:    func(f *fakeRequests) { f.withheld = true },
		},
		{
			name: "a key its session got at once that needs a decision now", want: checkPolicy,
			wantDetail: agentKey + " needs a decision now",
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided = []string{testSecret, agentKey}, []string{testSecret}
			},
		},
		{
			name: "a key its session got at once that the policy now denies", want: checkPolicy, final: true,
			wantDetail: "the policy denies " + agentKey + " to this session now",
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided = []string{testSecret, agentKey}, []string{testSecret}
			},
			machine: func(f *fakeRequests) { f.deniedName = agentKey },
		},
		{
			name: "one key of two withheld from the session", want: checkWithheld, final: true,
			wantDetail: shortJudgeSecret + " is withheld from this session",
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided, p.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
			},
			machine: func(f *fakeRequests) { f.withheldName = shortJudgeSecret },
		},
		{
			name: "a key its session got at once, withheld from the session", want: checkWithheld, final: true,
			wantDetail: agentKey + " is withheld from this session",
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided = []string{testSecret, agentKey}, []string{testSecret}
			},
			machine: func(f *fakeRequests) { f.automaticName, f.withheldName = agentKey, agentKey },
		},
		{
			name: "a key the policy denies after a key that failed it for a while", want: checkPolicy, final: true,
			wantDetail: "the policy denies " + shortJudgeSecret + " to this session now",
			request: func(p *requests.PendingRequest) {
				p.Secrets, p.Decided, p.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
			},
			machine: func(f *fakeRequests) { f.automaticName, f.deniedName = testSecret, shortJudgeSecret },
		},
		{
			name: "an administrator's key withheld from the session", want: checkWithheld, final: true,
			wantDetail: testSecret + " is withheld from this session",
			machine:    func(f *fakeRequests) { f.admin, f.withheld = true, true },
		},
		{
			name: "a private project's key", want: checkProject,
			wantDetail: "belongs to a private project",
			machine:    func(f *fakeRequests) { f.private = true },
		},
		{
			name: "a project that could not be read", want: checkProject,
			wantDetail: "could not be read",
			machine:    func(f *fakeRequests) { f.projectErr = errors.New("dispatch answered 503") },
		},
		{
			name: "an issue read that failed", want: checkDispatch, readsDispatch: true,
			wantDetail: "issue " + testIssue + " could not be read",
			dispatch:   func(d *dispatchStandIn) { d.issueStatus = http.StatusInternalServerError },
		},
		{
			name: "an ask read that failed", want: checkDispatch, readsDispatch: true,
			wantDetail: "ask " + testAsk + " could not be read",
			request:    func(p *requests.PendingRequest) { *p = citedPending() },
			dispatch:   func(d *dispatchStandIn) { d.askStatus = http.StatusInternalServerError },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			request := pending()
			if c.request != nil {
				c.request(&request)
			}
			if c.machine != nil {
				c.machine(machine)
			}
			if c.dispatch != nil {
				c.dispatch(dispatch)
			}
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)

			var row map[string]any
			if c.final {
				var why string
				row, why = theOneRefusal(t, machine)
				if !strings.HasPrefix(why, "the model judge refused this request: ") || !strings.HasSuffix(why, finalWords) {
					t.Errorf("the refusal reads %q; want the judge's final words", why)
				}
				if c.wantDetail != "" && !strings.Contains(why, c.wantDetail) {
					t.Errorf("the refusal reads %q; want it to say %q", why, c.wantDetail)
				}
				noRetry(t, why)
			} else {
				row = theOneRow(t, machine)
			}
			if got := failedCheck(t, row); got != c.want {
				t.Errorf("the row names %q as the check that failed; want %q", got, c.want)
			}
			if c.wantDetail != "" && !strings.Contains(failedDetail(t, row), c.wantDetail) {
				t.Errorf("the failed check reads %q; want it to say %q", failedDetail(t, row), c.wantDetail)
			}
			if model.asked() != 0 || row["asked"] != false {
				t.Errorf("the model got %d requests and the row reads asked %v; want neither", model.asked(), row["asked"])
			}
			if read := len(dispatch.got()) > 0; read != c.readsDispatch {
				t.Errorf("Dispatch got %d requests; want any: %v", len(dispatch.got()), c.readsDispatch)
			}
		})
	}
}

// TestTheModelsTwoVerdicts: grant is written with the approval, in the one transaction
// ApplyJudgeDecision makes, and deny is the request's final refusal, carrying the model's own
// reason in the sentence its agent reads, which tells it nothing to try again. The row's verdict
// is the outcome, granted or refused, and its one call says what the model answered.
func TestTheModelsTwoVerdicts(t *testing.T) {
	t.Run(Grant, func(t *testing.T) {
		machine := runAgainstTheModel(t, verdictReply(Grant, "The reason meets the guidance."))
		applied, logged := machine.rows()
		if denied, _ := machine.refused(); len(applied) != 1 || len(logged) != 0 || len(denied) != 0 {
			t.Fatalf("the run applied %d, logged %d and refused %d; want the one grant", len(applied), len(logged), len(denied))
		}
		if applied[0]["verdict"] != requests.JudgedGranted || applied[0]["reason"] != "The reason meets the guidance." || applied[0]["asked"] != true || onlyCall(t, applied[0])["verdict"] != callGranted {
			t.Errorf("the row reads %v; want verdict granted, the reason, the model asked, and its one call granted", applied[0])
		}
	})
	t.Run(Deny, func(t *testing.T) {
		machine := runAgainstTheModel(t, verdictReply(Deny, "The reason cites no approved post"))
		row, why := theOneRefusal(t, machine)
		if want := "the model judge refused this request: The reason cites no approved post" + finalWords; why != want {
			t.Errorf("the refusal reads %q; want %q", why, want)
		}
		noRetry(t, why)
		if row["verdict"] != requests.JudgedRefused || row["asked"] != true || onlyCall(t, row)["verdict"] != callDenied {
			t.Errorf("the row reads verdict %v, asked %v, calls %v; want refused, the model asked, and its one call denied", row["verdict"], row["asked"], row["calls"])
		}
	})
}

// onlyCall is the one entry of a row's calls, for a request with one judge key.
func onlyCall(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	calls, _ := row["calls"].([]map[string]any)
	if len(calls) != 1 {
		t.Fatalf("the row lists calls %v; want the one call of a one-key request", row["calls"])
	}
	return calls[0]
}

// TestAModelThatGivesNoVerdictHandsTheRequestOver: a model endpoint that fails, an answer that is
// no JSON object, and an answer outside the two words are no verdict at all. Each hands the
// request to its person, once — one row carrying the error, and no refusal — and never grants.
// The row says so: its verdict is handed to the person, and its one call failed, with the error;
// nothing in it reads deny, since nobody refused the request.
func TestAModelThatGivesNoVerdictHandsTheRequestOver(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply string
		setUp func(*modelStandIn)
	}{
		{name: "the model endpoint failing", reply: verdictReply(Grant, "yes"), setUp: func(m *modelStandIn) { m.status = http.StatusServiceUnavailable }},
		{name: "an answer that is no JSON", reply: "I think this is fine, but not in JSON."},
		{name: "an answer outside the two words", reply: verdictReply("refer", "for a person")},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, c.reply), newRequests()
			if c.setUp != nil {
				c.setUp(model)
			}
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
			row := theOneRow(t, machine)
			if _, carries := row["error"].(string); !carries {
				t.Errorf("the row carries error %v; want what the model call failed with", row["error"])
			}
			call := onlyCall(t, row)
			if errText, _ := call["error"].(string); row["verdict"] != requests.JudgedHandedOver || call["verdict"] != callFailed || errText == "" {
				t.Errorf("the row reads verdict %v with call %v; want handed to the person, and the call failed with its error", row["verdict"], call)
			}
		})
	}
}

// TestTheModelReadsEachKeysGuidanceAndWhatTheReasonPointsAt: the whole of what the model is shown,
// for a request for two judge keys whose reason names an issue and cites an ask: in one call for
// each key, that key with its judge seconds and its guidance, read off its tags, the signed
// reason, the issue with the extract of its spec, and the ask with its question and the answer and
// who gave it. A reason that points at nothing costs no Dispatch read and shows no issue and no ask.
func TestTheModelReadsEachKeysGuidanceAndWhatTheReasonPointsAt(t *testing.T) {
	t.Run("a reason naming an issue and citing an ask", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		request := citedPending()
		request.Secrets, request.Decided, request.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)

		var keys []KeyData
		for _, data := range model.everyData(t) {
			keys = append(keys, data.Keys...)
		}
		slices.SortFunc(keys, func(a, b KeyData) int { return strings.Compare(a.Name, b.Name) })
		want := []KeyData{
			{Name: testSecret, JudgeSeconds: 900, Guidance: testGuidance},
			{Name: shortJudgeSecret, JudgeSeconds: shortJudgeSeconds, Guidance: shortGuidance},
		}
		if !slices.Equal(keys, want) {
			t.Errorf("the keys in front of the model, over its calls, are %+v; want %+v, each with its own tags' seconds and guidance", keys, want)
		}
		data := model.data(t)
		if data.Reason != request.Reason {
			t.Errorf("the data's reason is %q; want the request's signed reason", data.Reason)
		}
		switch {
		case data.Issue == nil || data.Issue.Key != testIssue || !data.Issue.Found || !strings.Contains(data.Issue.Spec, "**R1.**"):
			t.Errorf("the issue in front of the model is %+v; want the issue the reason names, with its spec's Requirements", data.Issue)
		case data.Ask == nil || data.Ask.ID != testAsk || data.Ask.Question != testQuestion || data.Ask.AnsweredBy != testApprover ||
			data.Ask.Text != testAnswerText || len(data.Ask.Selected) != 1:
			t.Errorf("the ask in front of the model is %+v; want the cited ask, its question and its answer", data.Ask)
		}
		if asked := machine.policyAsked; len(asked) != 2 {
			t.Errorf("the policy was re-read for %v; want each of the two keys", asked)
		}
	})

	t.Run("a reason pointing at nothing", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		request := pending()
		request.Reason = "export the payroll for the month"
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)

		data := model.data(t)
		if data.Issue != nil || data.Ask != nil {
			t.Errorf("the data carries issue %+v and ask %+v; want neither for a reason that points at nothing", data.Issue, data.Ask)
		}
		if calls := dispatch.got(); len(calls) != 0 {
			t.Errorf("Dispatch got %d calls; want none", len(calls))
		}
		if applied, _ := machine.rows(); len(applied) != 1 {
			t.Errorf("the run applied %d decisions; want the request judged on its guidance alone", len(applied))
		}
	})
}

// TestAKeyGrantedAtOnceBesideAJudgeKeyIsNoKeyTheJudgeDecides: a request for a judge key and a
// key its session gets at once is decided on the judge key alone. Every check passes — the key
// granted at once carries no judge tag and the policy answers automatic for it, neither of which
// is a failure for a key that needs no decision — the model is shown the judge key and nothing
// of the other, and its grant is applied.
func TestAKeyGrantedAtOnceBesideAJudgeKeyIsNoKeyTheJudgeDecides(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.automaticName = agentKey
	request := pending()
	request.Secrets, request.Decided = []string{testSecret, agentKey}, []string{testSecret}
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)

	applied, logged := machine.rows()
	if len(applied) != 1 || len(logged) != 0 || model.asked() != 1 {
		t.Fatalf("the run applied %d grants and logged %d rows, with the model asked %d times; want one grant after one model call", len(applied), len(logged), model.asked())
	}
	if failed := failedCheck(t, applied[0]); failed != "" {
		t.Errorf("the grant's row names %q as the check that failed; want every check passed", failed)
	}
	if data := model.data(t); len(data.Keys) != 1 || data.Keys[0].Name != testSecret {
		t.Errorf("the keys in front of the model are %+v; want the judge key alone", data.Keys)
	}
}

// TestWhatDispatchDoesNotHoldIsShownAsNotFound: an issue key Dispatch holds no issue for, and an
// ask id it holds no ask for, are data for the model like everything else — shown as not found —
// and the model is asked; whether that meets a key's guidance is the model's to say.
func TestWhatDispatchDoesNotHoldIsShownAsNotFound(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Deny, "no such ask")), newRequests()
	dispatch.issueStatus, dispatch.askStatus = http.StatusNotFound, http.StatusNotFound
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), citedPending())

	data := model.data(t)
	if data.Issue == nil || data.Issue.Found || data.Issue.Status != notFound {
		t.Errorf("the issue in front of the model is %+v; want it shown as not found", data.Issue)
	}
	if data.Ask == nil || data.Ask.State != notFound {
		t.Errorf("the ask in front of the model is %+v; want it shown as not found", data.Ask)
	}
	theOneRefusal(t, machine)
}

// TestTheSystemPromptIsBuiltOnGuidance: every model call carries systemPrompt, whole, as its one
// system message, and the guidance of the one key it decides in the user message beside it. A
// request for two judge keys makes two calls, and each holds both: the guidance each key's tags
// give it (testGuidance and shortGuidance, planted by testPolicy) reaches the model as the data the
// system prompt points it at, and the system prompt itself is the constant, never a text built from
// a request.
func TestTheSystemPromptIsBuiltOnGuidance(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	request := pending()
	request.Secrets, request.Decided, request.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)

	bodies := model.callBodies()
	if len(bodies) != 2 {
		t.Fatalf("the model was asked %d times; want one call for each of the two judge keys", len(bodies))
	}
	unseen := map[string]string{testSecret: testGuidance, shortJudgeSecret: shortGuidance}
	for _, body := range bodies {
		data, err := callData(body)
		if err != nil {
			t.Fatalf("%v\n%s", err, body)
		}
		if len(data.Keys) != 1 {
			t.Fatalf("a call's keys are %+v; want the one judge key it decides", data.Keys)
		}
		name := data.Keys[0].Name
		if want, ok := unseen[name]; !ok || data.Keys[0].Guidance != want {
			t.Errorf("the call for %s shows guidance %q; want that key's own, in one call only", name, data.Keys[0].Guidance)
		}
		delete(unseen, name)
		var call struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &call); err != nil {
			t.Fatalf("the model call is no JSON object: %v\n%s", err, body)
		}
		var system []string
		for _, message := range call.Messages {
			if message.Role == "system" {
				system = append(system, contentText(t, message.Content))
			}
		}
		if len(system) != 1 || system[0] != systemPrompt {
			t.Errorf("the call for %s has system messages %q; want systemPrompt alone, whole", name, system)
		}
	}
}

// TestTheModelsWordsAreClampedAndFiltered: an answer of 50 kB is stored as 2,000 runes of raw
// answer, and a reason carrying control and zero-width characters is stored without them. Both
// strings reach the audit row and the broker's log, so neither may carry what a reason of a
// request's own may not (D12).
func TestTheModelsWordsAreClampedAndFiltered(t *testing.T) {
	t.Run("an answer of 50 kB", func(t *testing.T) {
		machine := runAgainstTheModel(t, strings.Repeat("not an object at all. ", 50_000/22))
		row := theOneRow(t, machine)
		raw, ok := row["raw_answer"].(string)
		if !ok {
			t.Fatalf("the row carries raw_answer %v; want the answer that did not parse", row["raw_answer"])
		}
		if runes := len([]rune(raw)); runes != maxRawAnswer {
			t.Errorf("the raw answer is %d runes; want it clamped to %d", runes, maxRawAnswer)
		}
	})

	t.Run("a reason carrying control characters", func(t *testing.T) {
		machine := runAgainstTheModel(t, verdictReply(Grant, "it \u0000is\u200b fine\u2028now\nthen"))
		applied, _ := machine.rows()
		if len(applied) != 1 {
			t.Fatalf("the run applied %d decisions; want one", len(applied))
		}
		if reason := applied[0]["reason"]; reason != "it is finenowthen" {
			t.Errorf("the row's reason is %q; want the refused runes dropped and the rest kept", reason)
		}
	})
}

// TestAGrantTheRequestMachineRefusedStillRecordsItsVerdict: the request was decided, expired or
// handed over while the judge was reading, or the policy moved under it, so ApplyJudgeDecision
// answers a refusal and writes nothing. The verdict is still worth keeping, so it is written on its
// own, saying the grant did not land (D10, D11), and that row hands a request still pending to its
// person. The model's grant stays in the row's one call; the row's verdict is what the row's own
// transaction read the request to be: not pending where it was decided or expired first, handed to
// the person where only the judge's hold had ended.
func TestAGrantTheRequestMachineRefusedStillRecordsItsVerdict(t *testing.T) {
	for _, c := range []struct {
		refusal        error
		state, outcome string
	}{
		{requests.ErrTerminal, "denied", requests.JudgedNotPending},
		{requests.ErrExpired, "expired", requests.JudgedNotPending},
		{requests.ErrJudgeHoldEnded, "pending", requests.JudgedHandedOver},
	} {
		refusal, outcome := c.refusal, c.outcome
		t.Run(refusal.Error(), func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.applyErr = refusal
			machine.onApply = func() { machine.state = c.state }
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())

			applied, logged := machine.rows()
			if len(applied) != 1 || len(logged) != 1 {
				t.Fatalf("the run applied %d decisions and logged %d rows; want one attempt and one row", len(applied), len(logged))
			}
			if _, carries := applied[0]["applied"]; carries {
				t.Errorf("the attempt's row reads applied %v; want the key left to the transaction, which is the only thing that knows what it did", applied[0]["applied"])
			}
			row := logged[0]
			if row["verdict"] != outcome || row["applied"] != false || onlyCall(t, row)["verdict"] != callGranted {
				t.Errorf("the row reads verdict %v, applied %v, calls %v; want %q, the grant recorded as one that did not land, and the model's grant in its call", row["verdict"], row["applied"], row["calls"], outcome)
			}
			if notApplied, _ := row["not_applied"].(string); !strings.Contains(notApplied, refusal.Error()) {
				t.Errorf("the row reads not_applied %q; want the machine's own refusal", row["not_applied"])
			}
		})
	}
}

// TestALostRaceRaisesNoErrorLineAndEveryOtherRefusalDoes: the person decided the request after a
// hand-over, its hold ended, its operator withheld the name, or a profiles roll took the request's
// target out of its profile, so the judge's own grant lands on a request the decision transaction
// refuses. That is the ordinary end of a race the judge is built to lose, and a broker ERROR line
// reports a failure a person must read, so it leaves none and is logged at INFO, and the row it
// writes carries no error either — "error" is the model call's own failure, and nothing failed
// here. A refusal of any other kind is a judge that reached a request it should not have, and that
// does raise one, naming the record a person has to look at.
func TestALostRaceRaisesNoErrorLineAndEveryOtherRefusalDoes(t *testing.T) {
	for _, c := range []struct {
		refusal   error
		wantError bool
	}{
		{requests.ErrTerminal, false},
		{requests.ErrExpired, false},
		{requests.ErrJudgeHoldEnded, false},
		// The withheld guard currentPolicyAdmits makes for the judge alone: the
		// operator took the name back from the session while the model was answering.
		{fmt.Errorf("%w: AIRLOCK_JUDGED_TOKEN is withheld from this session", record.ErrNotApprover), false},
		// The target check an approval makes again (requests.checkTarget): the profiles file
		// rolled while the model was answering, and the target is no longer in the profile.
		{fmt.Errorf("%w: APP_KEY: the target ada/site is outside the profile, which names the account ada", requests.ErrTargetRefused), false},
		// The key's judge tag, which the decision reads live (record.MayJudge): its owner lowered
		// it below the request's lifetime, or took it off, while the model was answering.
		{fmt.Errorf("judge record record-1: %w", record.JudgeTagRefusal{Name: testSecret, Tagged: true, Bound: 300, Lifetime: 600}), false},
		{fmt.Errorf("judge record record-1: %w", record.JudgeTagRefusal{Name: testSecret}), false},
		// A record the judge may never decide whatever its tags say (no signed lifetime) is a
		// judge that reached a request it should not have, though it too is ErrNotJudgeable.
		{fmt.Errorf("judge record record-1: %w: the record asks for no lifetime", record.ErrNotJudgeable), true},
		{errors.New("the grant could not be written"), true},
	} {
		t.Run(c.refusal.Error(), func(t *testing.T) {
			var records logtest.Recorder
			logtest.SetDefault(t, &records)
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.applyErr = c.refusal
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())

			var errorLines []string
			lostRace := false
			for _, r := range records.Records() {
				if r.Level >= slog.LevelError {
					errorLines = append(errorLines, r.Message)
				}
				if r.Level == slog.LevelInfo && strings.Contains(r.Message, "before the judge's grant landed") {
					lostRace = true
				}
			}
			if got := len(errorLines) > 0; got != c.wantError {
				t.Errorf("the run wrote the ERROR lines %q; want any: %v", errorLines, c.wantError)
			}
			if !c.wantError && !lostRace {
				t.Errorf("the run wrote no INFO line saying the judge's grant lost the race; want one")
			}
			_, logged := machine.rows()
			if len(logged) != 1 {
				t.Fatalf("the run logged %d rows; want the verdict kept once", len(logged))
			}
			if _, carries := logged[0]["error"]; carries {
				t.Errorf("the row carries error %v; want none: the model answered, and it was the apply that was refused", logged[0]["error"])
			}
		})
	}
}

// TestARunWhoseContextEndsWritesNothing: the broker stopped serving, or the run's budget went,
// before anything was written. Nothing is read and nothing is written; the hold then runs out,
// and the request is its person's.
func TestARunWhoseContextEndsWritesNothing(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(ended, pending())

	applied, logged := machine.rows()
	if len(applied) != 0 || len(logged) != 0 {
		t.Errorf("the run applied %d decisions and logged %d rows; want neither", len(applied), len(logged))
	}
	if model.asked() != 0 || len(dispatch.got()) != 0 {
		t.Errorf("the model got %d requests and Dispatch %d; want none of either", model.asked(), len(dispatch.got()))
	}
}

// TestAnIssueWithNoSpecIsShownOnItsKeyTitleAndStatus: Dispatch holds the issue but no spec
// document, so the model is asked all the same, and the data object says the spec is absent
// rather than showing it an empty one (D14).
func TestAnIssueWithNoSpecIsShownOnItsKeyTitleAndStatus(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	dispatch.specStatus = http.StatusNotFound
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())

	data := model.data(t)
	if data.Issue == nil || data.Issue.Key != testIssue || data.Issue.Title != "The broker's model judge" || data.Issue.Status != "doing" {
		t.Errorf("the issue in front of the model is %+v; want its key, title and status", data.Issue)
	}
	if data.Issue != nil && (data.Issue.SpecPresent || data.Issue.Spec != "") {
		t.Errorf("the issue reads spec_present %v with spec %q; want the absence said plainly", data.Issue.SpecPresent, data.Issue.Spec)
	}
	if applied, _ := machine.rows(); len(applied) != 1 {
		t.Errorf("the run applied %d decisions; want the request judged on what Dispatch does hold", len(applied))
	}
}

// TestSkipChecksAsksTheModelAboutARequestACheckWouldHaveStopped is the negative control of the
// six checks: with the switch on, a request that fails one still reaches the model, and the row
// still records which check failed.
func TestSkipChecksAsksTheModelAboutARequestACheckWouldHaveStopped(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	options := testOptions(t, dispatch, model, machine)
	options.SkipChecks = true
	request := pending()
	request.LifetimeSeconds = new(3600)
	New(t.Context(), options).consider(t.Context(), request)

	if model.asked() != 1 {
		t.Fatalf("the model got %d requests; want the switch to put the request to it anyway", model.asked())
	}
	applied, logged := machine.rows()
	if len(applied) != 1 || len(logged) != 0 {
		t.Fatalf("the run applied %d decisions and logged %d rows; want the model's grant applied", len(applied), len(logged))
	}
	if failed := failedCheck(t, applied[0]); failed != checkLifetime {
		t.Errorf("the row names %q as the check that failed; want the lifetime check recorded all the same", failed)
	}
}

// TestConsiderRunsTheJudgeOffTheRunnersContext: Consider answers at once and the run happens on
// a goroutine of its own, which is how the request that created the record is never held up by
// a model call.
func TestConsiderRunsTheJudgeOffTheRunnersContext(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	New(t.Context(), testOptions(t, dispatch, model, machine)).Consider(pending())

	testwait.Until(t, "the run Consider started to apply its decision", func() (int, bool) {
		applied, _ := machine.rows()
		return len(applied), len(applied) == 1
	})
}

// TestTheWorstCaseStillWritesItsJudgedRow is the run the three bounds are arithmetic for: the
// Dispatch phase spends what its dispatchBound gives it, the ask read its own, the model call then
// runs out its own modelBound, and the transaction that records the verdict takes two seconds of
// its own. That is the longest a run can be, and its row is still written, because the bounds
// leave the write its seconds. Were they to fill runBudget between them, this run would write
// nothing at all. A model that never answers gives no verdict, so the row hands the request to its
// person. It takes the wall-clock time it says it does and runs beside the rest of the package.
func TestTheWorstCaseStillWritesItsJudgedRow(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	// The run's Dispatch phase is held (holdPhase), so the wall clock does not end it. Its three
	// reads, the project check's and the issue's two GETs, answer a third of the bound apart and
	// the last at the phase's deadline itself, so the phase spends its whole bound. Before, the
	// phase ended on the wall clock, and a read that answered a fixed margin before the deadline
	// still lost the race on a loaded runner: the judge took the answer after the deadline (119 ms
	// at p99 over 225 loaded runs, past 300 ms in 4 of 450), the issue check failed, and the run
	// wrote its row after 7 s, the model unasked. The row holds the deadline instead: the judge
	// gave the phase dispatchBound from when it made it, and the phase's first read saw that same
	// deadline, which a judge that cut the phase before its first read would not show; a cut made
	// later cuts the last read, which answers at the deadline itself, and the model goes unasked.
	// The ask read, under a bound of its own, takes a third of it.
	runner := New(t.Context(), testOptions(t, dispatch, model, machine))
	runner.dispatchPhase = machine.holdPhase
	machine.projectBeforeEnd = 2 * dispatchBound / 3
	dispatch.answerAt = func(earlier int) time.Time {
		return machine.phaseTimes().end.Add(-time.Duration(1-earlier) * dispatchBound / 3)
	}
	dispatch.delay = dispatchBound/3 - 50*time.Millisecond
	// The model never answers, so the call ends on modelBound.
	model.delay = runBudget
	// The row's own transaction, which has to commit inside what is left of the budget.
	machine.writeTakes = 2 * time.Second
	runner.Consider(citedPending())

	testwait.Until(t, "the slowest run there is to write its row", func() (int, bool) {
		_, logged := machine.rows()
		return len(logged), len(logged) == 1
	})
	phase := machine.phaseTimes()
	switch {
	case phase.end.IsZero():
		t.Error("the judge made no Dispatch phase with a deadline")
	case phase.end.Before(phase.before.Add(dispatchBound)) || phase.end.After(phase.after.Add(dispatchBound)):
		t.Errorf("the judge gave its Dispatch phase a deadline %s after it made the phase; want dispatchBound, %s", phase.end.Sub(phase.before), dispatchBound)
	case !phase.seen.Equal(phase.end):
		t.Errorf("the phase's first read saw a deadline %s after the phase was made; want the one the judge gave the phase, %s after", phase.seen.Sub(phase.before), phase.end.Sub(phase.before))
	}
	row := theOneRow(t, machine)
	if row["asked"] != true {
		t.Errorf("the row reads asked %v; want the model asked", row["asked"])
	}
	// The row's record of what ended the model call: agentloop's own time fault, naming the bound
	// it went past, so the call ran out its whole modelBound after the phase had spent its own.
	if fault := fmt.Sprintf("the model run ended in %s: the run went past %s", agentloop.FaultTime, modelBound); !strings.Contains(fmt.Sprint(row["error"]), fault) {
		t.Errorf("the row carries error %v; want the model call's own timeout, %q", row["error"], fault)
	}
	if failed := failedCheck(t, row); failed != "" {
		t.Errorf("the row names %q as a failed check; want every check passed before the model", failed)
	}
}

// TestASlowProjectReadStillWritesItsJudgedRow: the project check reads Dispatch too, so it is
// part of the Dispatch phase and shares dispatchBound with the issue read's two GETs. A read that
// would answer after 9 seconds, inside the project-access client's own 10 s per call, is cut at
// the bound: the project check fails, the request is handed over, the model is never asked and
// the row is written. Were the read on the run's own context, a request citing an ask would spend
// its 9 seconds, the issue read's 5, the ask read's 5 and the model's 20, past runBudget, and the
// run would write nothing at all.
func TestASlowProjectReadStillWritesItsJudgedRow(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.projectTakes = 9 * time.Second
	dispatch.delay = dispatchBound/2 - 50*time.Millisecond
	model.delay = runBudget
	New(t.Context(), testOptions(t, dispatch, model, machine)).Consider(citedPending())

	testwait.Until(t, "the run whose project read was slow to write its row", func() (int, bool) {
		_, logged := machine.rows()
		return len(logged), len(logged) == 1
	})
	row := theOneRow(t, machine)
	if failed := failedCheck(t, row); failed != checkProject {
		t.Fatalf("the row names %q as the check that failed; want %q, the read the bound cut short", failed, checkProject)
	}
	// The row's record of why the check failed: whether the project is private could not be read,
	// the read ended by a deadline. A read that answered, after projectTakes, passes the check (the
	// stand-in answers not private), and one that refused names a private project. The only
	// deadline short of projectTakes is the phase's dispatchBound, so the bound cut the read short.
	if detail := failedDetail(t, row); !strings.Contains(detail, "could not be read: "+context.DeadlineExceeded.Error()) {
		t.Errorf("the project check reads %q; want it to say the read could not finish, cut by a deadline", detail)
	}
	if row["asked"] != false || model.asked() != 0 || len(dispatch.got()) != 0 {
		t.Errorf("the row reads asked %v, the model got %d requests and Dispatch %d; want a hand-over that asked nothing more", row["asked"], model.asked(), len(dispatch.got()))
	}
}

// TestARunEndsWellInsideTheJudgesHold: a request the judge holds is its person's once the hold
// runs out, so a run that could outlast the hold would see its request handed over under it. The
// hold is two whole runs long at least, so only a lost run is ever ended by it.
func TestARunEndsWellInsideTheJudgesHold(t *testing.T) {
	if 2*runBudget > requests.JudgeHold {
		t.Fatalf("runBudget is %s and requests.JudgeHold %s; want the hold to cover two runs", runBudget, requests.JudgeHold)
	}
}

// TestARequestThatIsNoLongerPendingIsNeverPutToTheModel: the run reads the request's state again
// immediately before the model call, and asks nothing about a request that has gone — cancelled
// by its session, decided, or expired while the run was reading Dispatch. The row says so and
// names no failed check: nothing was wrong with the request, there is simply no request left to
// decide. A state that could not be read at all is the same answer, since the model call is what
// a run that guessed wrong would be paying for.
func TestARequestThatIsNoLongerPendingIsNeverPutToTheModel(t *testing.T) {
	for _, c := range []struct {
		name, state string
		err         error
		want        string
	}{
		{name: "its session cancelled it", state: "cancelled", want: "the request is no longer pending: it is cancelled"},
		{name: "it was decided", state: "granted", want: "the request is no longer pending: it is granted"},
		{name: "its pending window passed", state: "expired", want: "the request is no longer pending: it is expired"},
		{
			name: "its state could not be read", err: errors.New("the request is gone"),
			want: "the request's state could not be read: the request is gone",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			machine.state, machine.stateErr = c.state, c.err
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())

			if model.asked() != 0 {
				t.Errorf("the model got %d requests; want none for a request that is no longer pending", model.asked())
			}
			row := theOneRow(t, machine)
			if row["not_pending"] != c.want || row["asked"] != false {
				t.Errorf("the row reads not_pending %q, asked %v; want %q and the model never asked", row["not_pending"], row["asked"], c.want)
			}
			if failed := failedCheck(t, row); failed != "" {
				t.Errorf("the row names %q as a failed check; want every check passed: the request itself was fine", failed)
			}
		})
	}
}

// runAgainstTheModel is one run whose every check passes, against a model answering reply.
func runAgainstTheModel(t *testing.T, reply string) *fakeRequests {
	t.Helper()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, reply), newRequests()
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
	return machine
}
