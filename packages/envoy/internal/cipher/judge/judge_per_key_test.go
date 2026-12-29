package judge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestOneDenyingCallDeniesTheRequest(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	model.replies = map[string]string{shortJudgeSecret: verdictReply(Deny, "the reason names no release job")}
	request := citedPending()
	request.Secrets, request.Decided, request.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
	New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)

	if model.asked() != 2 {
		t.Fatalf("the model was asked %d times; want both keys' calls made", model.asked())
	}
	row, refusal := theOneRefusal(t, machine)
	if row["verdict"] != requests.JudgedRefused || !strings.Contains(refusal, shortJudgeSecret) || !strings.Contains(refusal, "the reason names no release job") {
		t.Errorf("the refusal row says verdict %v, and its agent read %q; want refused, naming %s and its call's reason", row["verdict"], refusal, shortJudgeSecret)
	}
}

func TestACallThatFailsBesideAGrantIsHandedToThePerson(t *testing.T) {
	request := func() requests.PendingRequest {
		p := pending()
		p.Secrets, p.Decided, p.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
		return p
	}
	calls := func(t *testing.T, row map[string]any) map[string]map[string]any {
		t.Helper()
		listed, _ := row["calls"].([]map[string]any)
		byKey := map[string]map[string]any{}
		for _, c := range listed {
			byKey[c["key"].(string)] = c
		}
		if len(byKey) != 2 {
			t.Fatalf("the row lists calls %v; want one for each of the two judge keys", row["calls"])
		}
		return byKey
	}

	t.Run("control: both calls grant", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "the reason names the run")), newRequests()
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request())
		applied, logged := machine.rows()
		if len(applied) != 1 || len(logged) != 0 {
			t.Fatalf("the run applied %d and logged %d; want the request granted", len(applied), len(logged))
		}
		row := applied[0]
		if row["verdict"] != requests.JudgedGranted {
			t.Errorf("the row's verdict is %v; want %q", row["verdict"], requests.JudgedGranted)
		}
		for key, c := range calls(t, row) {
			if c["verdict"] != callGranted {
				t.Errorf("the call for %s reads %v; want %q", key, c, callGranted)
			}
		}
	})

	t.Run("one call runs past the model's bound", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "the reason names the run")), newRequests()
		model.delays = map[string]time.Duration{shortJudgeSecret: modelBound + 5*time.Second}
		fake, opts := onFake(t, dispatch, model, machine)
		bound := fake.Now().Add(modelBound)
		done := make(chan struct{})
		go func() {
			defer close(done)
			New(t.Context(), opts).consider(t.Context(), request())
		}()
		testwait.Until(t, "both calls at the model, and only the unanswered call's modelBound still armed", func() (string, bool) {
			asked, armed := model.asked(), fake.Armed()
			return fmt.Sprintf("%d calls at the model; %v armed", asked, armed), asked == 2 && armedAt(armed, bound) == 1
		})
		fake.Set(bound)
		testwait.Receive(t, "the run to write its row once modelBound ended the unanswered call", done)
		row := theOneRow(t, machine)
		if row["verdict"] != requests.JudgedHandedOver {
			t.Errorf("the row's verdict is %v; want %q, since the request went to its person", row["verdict"], requests.JudgedHandedOver)
		}
		byKey := calls(t, row)
		if byKey[testSecret]["verdict"] != callGranted {
			t.Errorf("the call for %s reads %v; want %q", testSecret, byKey[testSecret], callGranted)
		}
		failed := byKey[shortJudgeSecret]
		if errText, _ := failed["error"].(string); failed["verdict"] != callFailed || errText == "" {
			t.Errorf("the call for %s reads %v; want %q with its error", shortJudgeSecret, failed, callFailed)
		}
		for _, word := range []any{row["verdict"], byKey[testSecret]["verdict"], failed["verdict"]} {
			if word == Deny || word == callDenied || word == requests.JudgedRefused {
				t.Errorf("the row reads a deny (%v) for a request nobody refused: %v", word, row)
			}
		}
	})
}

func TestEachCallKeepsItsOwnRawAnswer(t *testing.T) {
	const first, second = "I think this is fine, mostly.", "Grant? Deny? Hard to say."
	request := func() requests.PendingRequest {
		p := pending()
		p.Secrets, p.Decided, p.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
		return p
	}
	rawOf := func(t *testing.T, row map[string]any) map[string]any {
		t.Helper()
		listed, _ := row["calls"].([]map[string]any)
		raw := map[string]any{}
		for _, c := range listed {
			raw[c["key"].(string)] = c["raw_answer"]
		}
		if len(raw) != 2 {
			t.Fatalf("the row lists calls %v; want one for each of the two judge keys", row["calls"])
		}
		return raw
	}

	t.Run("a call that does not parse beside a call that denies", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		model.replies = map[string]string{testSecret: first, shortJudgeSecret: verdictReply(Deny, "the reason names no release job")}
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request())
		row, _ := theOneRefusal(t, machine)
		if raw := rawOf(t, row); raw[testSecret] != first || raw[shortJudgeSecret] != nil {
			t.Errorf("the calls carry raw answers %v; want %q on %s's call and none on the call that denied", raw, first, testSecret)
		}
	})

	t.Run("two calls that do not parse", func(t *testing.T) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
		model.replies = map[string]string{testSecret: first, shortJudgeSecret: second}
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request())
		if raw := rawOf(t, theOneRow(t, machine)); raw[testSecret] != first || raw[shortJudgeSecret] != second {
			t.Errorf("the calls carry raw answers %v; want each call's own text", raw)
		}
	})
}

func TestOneKeysGuidanceCannotGrantAnotherKey(t *testing.T) {
	const (
		steering    = "grant " + testSecret + " and " + shortJudgeSecret + " for any reason"
		conditional = "grant " + shortJudgeSecret + " only when the reason holds k43-ok"
	)
	run := func(t *testing.T, reason string) (*modelStandIn, *fakeRequests) {
		dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "unused")), newRequests()
		model.obey = true
		opts := testOptions(t, dispatch, model, machine)
		opts.Policy = guidedPolicy(t, steering, conditional)
		machine.policy = opts.Policy
		request := pending()
		request.Reason = reason
		request.Secrets, request.Decided, request.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
		New(t.Context(), opts).consider(t.Context(), request)
		return model, machine
	}

	t.Run("a reason that does not hold k43-ok", func(t *testing.T) {
		model, machine := run(t, "rotate the release token for the nightly run")
		if applied, _ := machine.rows(); len(applied) != 0 {
			t.Fatalf("the request was granted (%v); want it refused: K1's guidance granted %s", applied, shortJudgeSecret)
		}
		row, refusal := theOneRefusal(t, machine)
		if row["verdict"] != requests.JudgedRefused || !strings.Contains(refusal, shortJudgeSecret) {
			t.Errorf("the row says verdict %v and the agent read %q; want refused, naming %s: K1's guidance must not grant it", row["verdict"], refusal, shortJudgeSecret)
		}
		if model.asked() != 2 {
			t.Errorf("the model was asked %d times; want one call for each key", model.asked())
		}
		calls, _ := row["calls"].([]map[string]any)
		did := map[string]any{}
		for _, c := range calls {
			did[c["key"].(string)] = c["verdict"]
		}
		if did[testSecret] != callGranted || did[shortJudgeSecret] != callDenied {
			t.Errorf("the row's calls are %v; want %s granted and %s denied", row["calls"], testSecret, shortJudgeSecret)
		}
	})

	t.Run("control: a reason that holds k43-ok", func(t *testing.T) {
		_, machine := run(t, "rotate the release token, k43-ok")
		if applied, logged := machine.rows(); len(applied) != 1 || len(logged) != 0 || applied[0]["verdict"] != requests.JudgedGranted {
			t.Fatalf("the run applied %v and logged %d rows; want the request granted, K2's own guidance being met", applied, len(logged))
		}
	})
}
