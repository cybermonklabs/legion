package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const finalWords = ". This request will not be granted. Tell whoever gave you this work."

func noRetry(t *testing.T, sentence string) {
	t.Helper()
	for _, said := range []string{"again", "retry", "without citing", "broker page"} {
		if strings.Contains(sentence, said) {
			t.Errorf("the refusal reads %q; want nothing in it that says %q", sentence, said)
		}
	}
}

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

func onlyCall(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	calls, _ := row["calls"].([]map[string]any)
	if len(calls) != 1 {
		t.Fatalf("the row lists calls %v; want the one call of a one-key request", row["calls"])
	}
	return calls[0]
}

func TestAModelThatGivesNoVerdictHandsTheRequestOver(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply string
		setUp func(*modelStandIn)
		pause time.Duration
	}{
		{name: "the model endpoint failing", reply: verdictReply(Grant, "yes"), setUp: func(m *modelStandIn) {
			m.status, m.retryAfter = http.StatusServiceUnavailable, "3"
		}, pause: 3 * time.Second},
		{name: "an answer that is no JSON", reply: "I think this is fine, but not in JSON."},
		{name: "an answer outside the two words", reply: verdictReply("refer", "for a person")},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, c.reply), newRequests()
			if c.setUp != nil {
				c.setUp(model)
			}
			if c.pause == 0 {
				New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
			} else {
				fake, opts := onFake(t, dispatch, model, machine)
				done := make(chan struct{})
				go func() {
					defer close(done)
					New(t.Context(), opts).consider(t.Context(), pending())
				}()
				pause := fake.Now().Add(c.pause)
				fake.AwaitArmedAt(t, "the model call's retry pause, the wait its 503's Retry-After names", pause)
				fake.Set(pause)
				testwait.Receive(t, "the run to write its row after the retry's own 503", done)
			}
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

func TestTheJudgeShowsAnUnseenAskAsMissingWithAPublicIssue(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			dispatch := newDispatch(t, "doing", testSpec)
			dispatch.askStatus = status
			model := newModel(t, verdictReply(Deny, "the ask does not authorize release"))
			machine := newRequests()
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), citedPending())
			data := model.data(t)
			if data.Issue == nil || !data.Issue.Found || data.Issue.Key != testIssue {
				t.Fatalf("the model saw issue %+v; want the public issue", data.Issue)
			}
			if data.Ask == nil || data.Ask.ID != testAsk {
				t.Fatalf("the model saw ask %+v; want the cited UUID", data.Ask)
			}
			if status == http.StatusOK {
				if data.Ask.Question != testQuestion || data.Ask.Text != testAnswerText {
					t.Fatalf("the control did not carry the ask's question and answer: %+v", data.Ask)
				}
			} else if data.Ask.State != notFound || data.Ask.Question != "" || data.Ask.Text != "" || data.Ask.AnsweredBy != "" || len(data.Ask.Options) != 0 || len(data.Ask.Selected) != 0 {
				t.Fatalf("the model saw a missing ask as %+v; want only the UUID and missing status", data.Ask)
			}
		})
	}
}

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

// TestTheJudgeWritesNoPieceOfACredentialTheModelQuotes: the judge reads each text it writes
// through the credential detector whole, as given, with the runes record.Sanitize deletes gone and
// with up to three levels of escapes read, and finds every credential before it replaces any or
// cleans and cuts the text. So neither the row it logs, nor its refusal, nor its log line holds 8
// bytes of a credential, and the grant log's read of the row hides nothing more. The texts: a
// Stripe live key on the line after DENY in an answer that did not parse, which deleting the line
// break joins to DENY, where the key's rule no longer finds it; the same key with an invisible
// rune (U+200B) in its body; the same key on the line after DENY with U+200B inside its prefix
// sk_, which only the two reads together find; that last in an answer of escaped JSON that did not
// parse, which the error quotes, escapes and all, once more; a Tailscale key with U+200B after its
// first characters, where the piece before the rune is already a whole token of its known form
// (tskey-); a GitHub token given whole as the verdict, whose first 20 characters, as much of a
// verdict as the judge's error quotes, no rule finds (read where the judge reads the model's
// answer, verdictOf); an OpenAI project key and the Stripe key split in its prefix on the line
// after the words of a reason, where the verdict stays as the model gave it, a refusal for a deny
// and a grant for a grant; and the split key in the error of a policy that could not be re-read,
// which the failed check quotes, and of a state that could not be read. The controls: a deny whose
// reason is readable words; a deny of two names, each with a reason of readable words; and a
// policy's denial: each refusal holds the words as they were given. (The keys are fixtures.)
func TestTheJudgeWritesNoPieceOfACredentialTheModelQuotes(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, logging.NewCloudHandler(logs))
	stripe, openAI := credentialstest.SecretOf("a Stripe live key"), credentialstest.SecretOf("an OpenAI project key")
	github, tailscale := credentialstest.SecretOf("a GitHub token"), credentialstest.SecretOf("a Tailscale auth key")
	splitPrefix := stripe[:3] + "\u200b" + stripe[3:]
	pieceOf := func(text, secret string) string {
		for i := 0; i+8 <= len(secret); i++ {
			if strings.Contains(text, secret[i:i+8]) {
				return secret[i : i+8]
			}
		}
		return ""
	}
	holdsNone := func(t *testing.T, what, text, secret string) {
		t.Helper()
		if piece := pieceOf(text, secret); piece != "" {
			t.Errorf("%s holds %q of the key: %s", what, piece, text)
		} else if !strings.Contains(text, "[redacted]") {
			t.Errorf("%s holds no [redacted] in the key's place: %s", what, text)
		}
	}
	// rowHoldsNone reads the row as the judge hands it to be written, and as the grant log
	// answers it (requests.RedactedGrantLogEvent), which must find nothing the write left.
	rowHoldsNone := func(t *testing.T, what string, row map[string]any, secret string) {
		t.Helper()
		data, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		holdsNone(t, what, string(data), secret)
		if read := requests.RedactedGrantLogEvent(store.GrantLogEvent{Raw: data}); read.Redacted {
			t.Errorf("the grant log hides text in %s that its write left: %s, answered as %s", what, data, read.Raw)
		}
	}
	callError := func(t *testing.T, row map[string]any) string {
		t.Helper()
		calls, _ := row["calls"].([]map[string]any)
		if len(calls) != 1 {
			t.Fatalf("the row lists calls %v; want the one call", row["calls"])
		}
		text, _ := calls[0]["error"].(string)
		return text
	}
	t.Run("an answer that did not parse, with a Stripe key on the line after DENY", func(t *testing.T) {
		rowHoldsNone(t, "the logged row", theOneRow(t, runAgainstTheModel(t, "DENY\n"+stripe)), stripe)
	})
	t.Run("an answer that did not parse, with a Stripe key an invisible rune splits", func(t *testing.T) {
		rowHoldsNone(t, "the logged row", theOneRow(t, runAgainstTheModel(t, "DENY "+stripe[:16]+"\u200b"+stripe[16:])), stripe)
	})
	t.Run("an answer that did not parse, with a Stripe key on the line after DENY split in its prefix", func(t *testing.T) {
		rowHoldsNone(t, "the logged row", theOneRow(t, runAgainstTheModel(t, "DENY\n"+splitPrefix)), stripe)
	})
	t.Run("an answer of escaped JSON that did not parse, which the error quotes again", func(t *testing.T) {
		row := theOneRow(t, runAgainstTheModel(t, `{"reason":"DENY\n`+stripe[:3]+`\u200b`+stripe[3:]))
		rowHoldsNone(t, "the logged row", row, stripe)
		if text := callError(t, row); !strings.Contains(text, `DENY\\n[redacted]`) {
			t.Errorf("the call's error is %q; want the answer quoted with its escapes escaped again, the key's place redacted", text)
		}
	})
	t.Run("an answer that did not parse, with a Tailscale key whose known form an invisible rune cuts", func(t *testing.T) {
		rowHoldsNone(t, "the logged row", theOneRow(t, runAgainstTheModel(t, "DENY "+tailscale[:14]+"\u200b"+tailscale[14:])), tailscale)
	})
	t.Run("a GitHub token given whole as the verdict", func(t *testing.T) {
		verdict, raw, err := verdictOf(json.RawMessage(verdictReply(github, "it is fine")))
		if err == nil || verdict.Word != Deny {
			t.Fatalf("the answer reads as %v, %v; want a deny and an error for a verdict that is neither grant nor deny", verdict, err)
		}
		holdsNone(t, "the error", err.Error(), github)
		holdsNone(t, "the answer as the row holds it", raw, github)
	})
	t.Run("a deny whose reason has an OpenAI key on its next line", func(t *testing.T) {
		denied, refusal := theOneRefusal(t, runAgainstTheModel(t, verdictReply(Deny, "it quotes\n"+openAI)))
		holdsNone(t, "the refusal", refusal, openAI)
		rowHoldsNone(t, "the refused row", denied, openAI)
	})
	t.Run("a deny whose reason has the Stripe key split in its prefix on its next line", func(t *testing.T) {
		denied, refusal := theOneRefusal(t, runAgainstTheModel(t, verdictReply(Deny, "it quotes\n"+splitPrefix)))
		holdsNone(t, "the refusal", refusal, stripe)
		rowHoldsNone(t, "the refused row", denied, stripe)
	})
	t.Run("a grant whose reason has an OpenAI key on its next line", func(t *testing.T) {
		applied, _ := runAgainstTheModel(t, verdictReply(Grant, "it is fine\n"+openAI)).rows()
		if len(applied) != 1 {
			t.Fatalf("the run applied %d decisions; want the model's grant", len(applied))
		}
		rowHoldsNone(t, "the applied row", applied[0], openAI)
	})
	t.Run("a policy that could not be re-read, with an error that quotes the split key", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		machine.policyErr = errors.New("the store answered\n" + splitPrefix)
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
		row := theOneRow(t, machine)
		if failed := failedCheck(t, row); failed != checkPolicy {
			t.Fatalf("the row names %q as the check that failed; want %q", failed, checkPolicy)
		}
		holdsNone(t, "the failed check", failedDetail(t, row), stripe)
		rowHoldsNone(t, "the logged row", row, stripe)
	})
	t.Run("a request whose state could not be read, with an error that quotes the split key", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		machine.stateErr = errors.New("the store answered\n" + splitPrefix)
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
		row := theOneRow(t, machine)
		holdsNone(t, "the row's not_pending", fmt.Sprint(row["not_pending"]), stripe)
		rowHoldsNone(t, "the logged row", row, stripe)
	})
	t.Run("a deny whose reason is readable words", func(t *testing.T) {
		const reason = "the reason names no task, so the key is not needed"
		if _, refusal := theOneRefusal(t, runAgainstTheModel(t, verdictReply(Deny, reason))); refusal != "the model judge refused this request: "+reason+finalWords {
			t.Errorf("the refusal is %q; want the reason as the model gave it", refusal)
		}
	})
	t.Run("a deny of two names, each with a reason of readable words", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		model.replies = map[string]string{
			testSecret:       verdictReply(Deny, "the reason names no task"),
			shortJudgeSecret: verdictReply(Deny, "the reason names no release job"),
		}
		request := citedPending()
		request.Secrets, request.Decided, request.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)
		row, refusal := theOneRefusal(t, machine)
		said := []string{testSecret + ": the reason names no task", shortJudgeSecret + ": the reason names no release job"}
		if !slices.ContainsFunc(said, func(s string) bool { return refusal == "the model judge refused this request: "+s+finalWords }) {
			t.Errorf("the refusal is %q; want one name and its reason as the model gave it, one of %q", refusal, said)
		}
		if reason := fmt.Sprint(row["reason"]); !slices.Contains(said, reason) {
			t.Errorf("the row's reason is %q; want one name and its reason as the model gave it, one of %q", reason, said)
		}
	})
	t.Run("a policy's denial", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		machine.decision.Outcome = policy.Deny
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
		row, refusal := theOneRefusal(t, machine)
		const words = "the policy denies " + testSecret + " to this session now"
		if refusal != "the model judge refused this request: "+words+finalWords || failedDetail(t, row) != words {
			t.Errorf("the refusal is %q and the failed check reads %q; want both to say %q as the check wrote it", refusal, failedDetail(t, row), words)
		}
	})
	written := logs.String()
	if !strings.Contains(written, "model_err") || !strings.Contains(written, "failed_detail") || !strings.Contains(written, "not_pending") {
		t.Fatalf("the judge's log lines hold no model_err, failed_detail or not_pending, so this read of them sees nothing: %s", written)
	}
	for _, secret := range []string{stripe, openAI, github, tailscale} {
		if piece := pieceOf(written, secret); piece != "" {
			t.Errorf("the judge's log lines hold %q of a key: %s", piece, logs.Lines(piece))
		}
	}
}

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

func TestAnIssueWithNoSpecIsShownOnItsKeyTitleAndStatus(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	dispatch.spec = documents()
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

func TestConsiderRunsTheJudgeOffTheRunnersContext(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	fake, opts := onFake(t, dispatch, model, machine)
	model.delay = 2 * time.Second
	answer := fake.Now().Add(model.delay)
	returned := make(chan struct{})
	go func() {
		New(t.Context(), opts).Consider(pending())
		close(returned)
	}()
	testwait.Receive(t, "Consider to return while its run's model call is held", returned)
	fake.AwaitArmedAt(t, "the held model call's answer", answer)
	if applied, logged := machine.rows(); len(applied)+len(logged) != 0 {
		t.Fatalf("the run applied %d decisions and logged %d rows before the model answered; want none", len(applied), len(logged))
	}
	fake.Set(answer)
	testwait.Until(t, "the run Consider started to apply its decision", func() (int, bool) {
		applied, _ := machine.rows()
		return len(applied), len(applied) == 1
	})
}

type shownDeadline struct {
	context.Context
	at time.Time
}

func (s shownDeadline) Deadline() (time.Time, bool) { return s.at, true }

func TestARunnerWhoseOwnDeadlineComesFirstEndsItsRunsThere(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	fake, opts := onFake(t, dispatch, model, machine)
	start := fake.Now()
	machine.projectTakes = 900 * time.Millisecond
	deadline := start.Add(requests.JudgeRowReserve + 300*time.Millisecond)
	phaseEnd := deadline.Add(-requests.JudgeRowReserve)
	serving, cancel := fake.WithDeadline(shownDeadline{Context: t.Context(), at: deadline}, deadline)
	defer cancel()
	New(serving, opts).Consider(citedPending())

	if armed := fake.AwaitArmedAt(t, "the project read's answer", start.Add(machine.projectTakes)); armedAt(armed, phaseEnd) != 1 {
		t.Fatalf("the project read's answer was armed beside %v; want the phase's end at %s, JudgeRowReserve before the runner's own deadline", armed, phaseEnd)
	}
	fake.Set(phaseEnd)
	testwait.Until(t, "the run Consider started to write its row", func() (int, bool) {
		applied, logged := machine.rows()
		return len(applied) + len(logged), len(applied)+len(logged) > 0
	})
	row := theOneRow(t, machine)
	if failed := failedCheck(t, row); failed != checkProject {
		t.Fatalf("the row names %q as the check that failed; want %q, the read the phase cut short JudgeRowReserve before the runner's own deadline", failed, checkProject)
	}
	if detail := failedDetail(t, row); !strings.Contains(detail, "could not be read: "+context.DeadlineExceeded.Error()) {
		t.Errorf("the project check reads %q; want it to say the read could not finish, cut by a deadline", detail)
	}
	if row["asked"] != false || model.asked() != 0 {
		t.Errorf("the row reads asked %v and the model got %d requests; want a hand-over that asked the model nothing", row["asked"], model.asked())
	}
}

func TestTheWorstCaseStillWritesItsJudgedRow(t *testing.T) {
	t.Parallel()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	fake, opts := onFake(t, dispatch, model, machine)
	start := fake.Now()
	var (
		projectRead = start.Add(dispatchBound / 3)
		issueRead   = start.Add(2 * dispatchBound / 3)
		specRead    = start.Add(dispatchBound - time.Nanosecond)
		askRead     = specRead.Add(dispatchBound / 3)
		modelEnd    = askRead.Add(modelBound)
		rowWritten  = modelEnd.Add(2 * time.Second)
	)
	machine.projectTakes = dispatchBound / 3
	dispatch.answerAt = func(earlier int) time.Time {
		if earlier == 0 {
			return issueRead
		}
		return specRead
	}
	dispatch.delay = dispatchBound / 3
	model.delay = runBudget
	machine.writeTakes = 2 * time.Second
	New(t.Context(), opts).Consider(citedPending())

	fake.AwaitArmedAt(t, "the project read's answer", projectRead)
	phase := []time.Time{start.Add(dispatchBound), start.Add(runBudget)}
	if read := machine.phaseRead(); !read.now.Equal(start) || !slices.EqualFunc(read.armed, phase, time.Time.Equal) {
		t.Fatalf("the phase's first read saw the fake at %s with %v armed; want the run's start, %s, with only the phase's dispatchBound and the run's runBudget from then armed, %v", read.now, read.armed, start, phase)
	}
	fake.Set(projectRead)
	fake.AwaitArmedAt(t, "the issue GET's answer, which comes only after a project read that was not cut", issueRead)
	fake.Set(issueRead)
	fake.AwaitArmedAt(t, "the spec GET's answer", specRead)
	fake.Set(specRead)
	askBound := specRead.Add(dispatchBound)
	if armed := fake.AwaitArmedAt(t, "the ask read's answer, which comes only after a spec GET that was not cut", askRead); !slices.ContainsFunc(armed, askBound.Equal) {
		t.Fatalf("the ask read's answer was armed beside %v; want the read's own dispatchBound from its start, %s, among them", armed, askBound)
	}
	fake.Set(askRead)
	fake.AwaitArmedAt(t, "the model call's modelBound", modelEnd)
	fake.Set(modelEnd)
	budgetEnd := start.Add(runBudget)
	if armed := fake.AwaitArmedAt(t, "the row's two-second write", rowWritten); armedAt(armed, budgetEnd) != 2 {
		t.Fatalf("the row's write was armed beside %v; want two deadlines at the run's end, %s: the run's own, and that of the context the row is written on", armed, budgetEnd)
	}
	fake.Set(rowWritten)

	testwait.Until(t, "the slowest run there is to write its row", func() (int, bool) {
		_, logged := machine.rows()
		return len(logged), len(logged) == 1
	})
	row := theOneRow(t, machine)
	if row["asked"] != true {
		t.Errorf("the row reads asked %v; want the model asked", row["asked"])
	}
	if fault := fmt.Sprintf("the model run ended in %s: the run went past %s", agentloop.FaultTime, modelBound); !strings.Contains(fmt.Sprint(row["error"]), fault) {
		t.Errorf("the row carries error %v; want the model call's own timeout, %q", row["error"], fault)
	}
	if failed := failedCheck(t, row); failed != "" {
		t.Errorf("the row names %q as a failed check; want every check passed before the model", failed)
	}
}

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

func runAgainstTheModel(t *testing.T, reply string) *fakeRequests {
	t.Helper()
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, reply), newRequests()
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())
	return machine
}
