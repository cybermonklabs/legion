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

const (
	WriteActingSession     = "ses_write_actor"
	WriteControllerSession = "ses_write_controller"
	WriteIssueTitled       = BrokerTestProject + "-1"
	WriteIssueOwnP0        = BrokerTestProject + "-2"
	WriteIssuePriorityTwo  = BrokerTestProject + "-3"
	WriteIssueControlled   = BrokerTestProject + "-4"
	WriteIssueKeyed        = BrokerTestProject + "-5"
	WriteIssuePrivate      = PrivateTestProject + "-1"
	WriteCommentPrefix     = "cafe0001"
	WriteCommentPrivate    = "c0ffee00-0000-4000-8000-000000000001"
)

type CredentialClass struct {
	Name    string
	Session string
	Acting  bool
	Request func(t *testing.T, method, path string, body any) *http.Request
}

func (class CredentialClass) Actor() any {
	if !class.Acting {
		return nil
	}
	return map[string]any{"kind": "session", "id": WriteActingSession}
}

func CredentialClassNamed(t *testing.T, classes []CredentialClass, name string) CredentialClass {
	t.Helper()
	for _, class := range classes {
		if class.Name == name {
			return class
		}
	}
	t.Fatalf("no credential class %s", name)
	return CredentialClass{}
}

const AbsentRowsStatement = `select coalesce(array_agg(named.id), '{}') from unnest($1::text[]) as named (id)
	where not exists (select from issues where key = named.id)
		and not exists (select from projects where key = named.id)
		and not exists (select from artifacts where id::text = named.id)
		and not exists (select from asks where id::text = named.id)
		and not exists (select from comments where id::text = named.id)
		and not exists (select from messages where id::text = named.id)
		and not exists (select from check_results where id::text = named.id)
		and not exists (select from graph_nodes where id = named.id)`

type CallResult struct {
	Status       int
	Code         string
	Body         string
	Method, Path string
}

// CallWant is what a write answers: taken, refused with Code, or, where it holds both, either of
// them. Status narrows the answer to one, whose code is any where Code is empty. The zero value
// says only that the server does not fail.
type CallWant struct {
	Taken         bool
	Status        int
	Code, Message string
	// NoRoute is of a caller whom the command gives no route, so there is no call to make.
	NoRoute bool
}

func CallTaken() CallWant { return CallWant{Taken: true} }

func CallRefused(code string) CallWant { return CallWant{Code: code} }

func CallTakenOr(code string) CallWant { return CallWant{Taken: true, Code: code} }

func CallAnswers(status int, code string) CallWant { return CallWant{Status: status, Code: code} }

func (want CallWant) String() string {
	var said []string
	if want.Taken {
		said = append(said, "the write taken")
	}
	if want.Status != 0 || want.Code != "" {
		said = append(said, strings.TrimSpace(fmt.Sprintf("the refusal or status %d %s %s", want.Status, want.Code, want.Message)))
	}
	if len(said) == 0 {
		return "an answer that is no failure of the server"
	}
	return strings.Join(said, " or ")
}

func (want CallWant) holds(call CallResult) bool {
	taken := call.Status >= http.StatusOK && call.Status < http.StatusMultipleChoices
	refused := call.Status >= http.StatusBadRequest && call.Status < http.StatusInternalServerError
	if want.Taken && taken {
		return true
	}
	if want.Status == 0 && want.Code == "" {
		return !want.Taken && (taken || refused)
	}
	var refusal RefusalAnswer
	_ = json.Unmarshal([]byte(call.Body), &refusal)
	return (want.Status == call.Status || want.Status == 0 && refused) && (want.Code == "" || call.Code == want.Code) && strings.Contains(refusal.Error, want.Message)
}

func RequireCall(t *testing.T, what string, call CallResult, want CallWant) {
	t.Helper()
	if !want.holds(call) {
		t.Errorf("%s: %s %s answered %d %.600s, want %s", what, call.Method, call.Path, call.Status, call.Body, want)
	}
}

func TestName(test func(*testing.T)) string {
	name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}
