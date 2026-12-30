//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

type MatrixWant struct {
	Verdict, Code, Reason, Gap, Message, Input string
	CallCode                                   string
	Status                                     int
	Writable                                   bool
}

func WantAllowed() MatrixWant           { return MatrixWant{Verdict: "allowed"} }
func WantDenied(code string) MatrixWant { return MatrixWant{Verdict: "denied", Code: code} }
func WantRuleAtCall(code string) MatrixWant {
	return MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: code}
}

func WantRuleAtCallAnswering(code string, status int) MatrixWant {
	want := WantRuleAtCall(code)
	want.Status = status
	return want
}

func (want MatrixWant) String() string {
	if want.Gap != "" {
		return "a " + want.Gap + " gap"
	}
	verdict := strings.TrimSpace(want.Verdict + " " + want.Reason + " " + want.Code)
	if want.Status != 0 {
		verdict += fmt.Sprintf(" whose call answers %d", want.Status)
	}
	return verdict
}

func RequireStepAsCall(t *testing.T, what string, step CapabilityStepForTest, call CallResult, want MatrixWant) {
	t.Helper()
	switch step.Verdict {
	case "allowed":
		if call.Status < http.StatusOK || call.Status >= http.StatusMultipleChoices {
			t.Errorf("%s: the step is allowed, and its call answered %d %s", what, call.Status, call.Body)
		}
	case "denied":
		var refusal RefusalAnswer
		_ = json.Unmarshal([]byte(call.Body), &refusal)
		if call.Status < http.StatusBadRequest || call.Status >= http.StatusInternalServerError || call.Code != step.Code || refusal.Error != step.Message {
			t.Errorf("%s: the step is denied %s %q, and its call answered %d %s", what, step.Code, step.Message, call.Status, call.Body)
		}
	case "at-call":
		succeeded := call.Status >= http.StatusOK && call.Status < http.StatusMultipleChoices
		if step.Reason == "TARGET_NOT_READABLE" && !want.Writable && call.Status != http.StatusNotFound && !succeeded {
			t.Errorf("%s: the step is at-call TARGET_NOT_READABLE, and its call answered %d %s", what, call.Status, call.Body)
		}
		refused := call.Status >= http.StatusBadRequest && call.Status < http.StatusInternalServerError
		if step.Reason == "INPUT_REFUSED" {
			var refusal RefusalAnswer
			_ = json.Unmarshal([]byte(call.Body), &refusal)
			if !refused || call.Code != step.Code || refusal.Error != step.Message {
				t.Errorf("%s: the input refusal is %s %q, and its call answered %d %s", what, step.Code, step.Message, call.Status, call.Body)
			}
		}
		if want.Status != 0 && (call.Status != want.Status || (refused && call.Code != "" && step.Code != "" && call.Code != step.Code)) {
			t.Errorf("%s: the step is at-call %s %s, and its call answered %d %s, want %d", what, step.Reason, step.Code, call.Status, call.Body, want.Status)
		}
		if want.CallCode != "" && call.Code != want.CallCode {
			t.Errorf("%s: the step is at-call %s, and its call answered %d %s, want the code %s", what, step.Reason, call.Status, call.Body, want.CallCode)
		}
	}
}

func TestName(test func(*testing.T)) string {
	name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}
