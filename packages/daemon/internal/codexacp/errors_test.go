package codexacp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestTurnErrorReadsTheFailuresThePinnedAdapterSent(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "errors-"+Pinned+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the failures recorded from codex-acp %s: %v", Pinned, err)
	}
	var recorded []struct {
		HTTPStatus int `json:"httpStatus"`
		Error      struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	want := map[int]*shimwire.PromptError{
		529: {Message: "Codex reported a provider error (HTTP 529)", HTTPStatus: 529, Retryable: true},
		429: {Message: "Codex reported a provider error (HTTP 429)", HTTPStatus: 429, Retryable: true},
		400: nil,
		401: {Message: "Codex reported a provider error: Authentication required"},
	}
	got := map[int]*shimwire.PromptError{}
	for _, failure := range recorded {
		got[failure.HTTPStatus] = TurnError(failure.Error.Code, failure.Error.Message, failure.Error.Data)
	}
	for status, wanted := range want {
		read, ok := got[status]
		if !ok {
			t.Errorf("%s holds no answer to a model's HTTP %d", path, status)
			continue
		}
		if !reflect.DeepEqual(read, wanted) {
			t.Errorf("the answer to a model's HTTP %d reads as %+v, want %+v", status, read, wanted)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s holds answers to %d statuses, want %d", path, len(got), len(want))
	}
}

func TestTurnErrorJudgesWhatCodexNames(t *testing.T) {
	t.Parallel()
	failedTurn := &shimwire.PromptError{Message: "Codex reported a failed turn"}
	for _, tc := range []struct {
		name, info string
		want       *shimwire.PromptError
	}{
		{"a cyber policy refusal", `"cyberPolicy"`, &shimwire.PromptError{Message: "Codex reported a failed turn", Code: "cyber_policy"}},
		{"a usage limit", `"usageLimitExceeded"`, failedTurn},
		{"a rate limit", `"rateLimitExceeded"`, failedTurn},
		{"no flex capacity", `"flexUnavailable"`, failedTurn},
		{"an overloaded server", `"serverOverloaded"`, failedTurn},
		{"a model not found", `"modelNotFound"`, failedTurn},
		{"no policy capacity", `"policyCapacityUnavailable"`, failedTurn},
		{"a server error", `"internalServerError"`, failedTurn},
		{"an unauthorized request", `"unauthorized"`, failedTurn},
		{"a bad request", `"badRequest"`, failedTurn},
		{"a failure of Codex's own sandbox", `"sandboxError"`, nil},
		{"an unknown bare kind", `"aKindOfALaterCodex"`, nil},

		{"a failed connection", `{"httpConnectionFailed":{"httpStatusCode":503}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 503)", HTTPStatus: 503, Retryable: true}},
		{"a response stream that did not open", `{"responseStreamConnectionFailed":{"httpStatusCode":500}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 500)", HTTPStatus: 500, Retryable: true}},
		{"a response stream that broke", `{"responseStreamDisconnected":{"httpStatusCode":429}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 429)", HTTPStatus: 429, Retryable: true}},
		{"the lowest error status", `{"responseTooManyFailedAttempts":{"httpStatusCode":400}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 400)", HTTPStatus: 400}},
		{"the highest error status", `{"httpConnectionFailed":{"httpStatusCode":599}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 599)", HTTPStatus: 599, Retryable: true}},
		{"no status", `{"responseStreamDisconnected":{"httpStatusCode":null}}`, failedTurn},
		{"status 0", `{"httpConnectionFailed":{"httpStatusCode":0}}`, nil},
		{"status 399", `{"httpConnectionFailed":{"httpStatusCode":399}}`, nil},
		{"status 600", `{"httpConnectionFailed":{"httpStatusCode":600}}`, nil},
		{"a status that is no number", `{"httpConnectionFailed":{"httpStatusCode":"503"}}`, nil},
		{"a kind with no body", `{"httpConnectionFailed":null}`, nil},
		{"an unknown object kind", `{"activeTurnNotSteerable":{"turnKind":"review"}}`, nil},
		{"two kinds in one object", `{"httpConnectionFailed":{"httpStatusCode":503},"responseStreamDisconnected":{"httpStatusCode":503}}`, nil},
		{"no kind in the object", `{}`, nil},
		{"a null kind", `null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := json.RawMessage(`{"message":"Codex turn failed.","codexErrorInfo":` + tc.info + `}`)
			if got := TurnError(-32603, "Internal error", data); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("TurnError of %s = %+v, want %+v", tc.info, got, tc.want)
			}
		})
	}
}

func TestTurnErrorReadsAnExhaustedQuotaFromItsCode(t *testing.T) {
	t.Parallel()
	want := &shimwire.PromptError{Message: "Codex reported a provider error: Project spend cap reached"}
	for name, data := range map[string]string{
		"with the pool that is empty": `{"poolId":"codex","meterId":"primary","resetsAt":"2026-12-28T00:00:00.000Z"}`,
		"with no data":                ``,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := TurnError(-32003, "Project spend cap reached", json.RawMessage(data)); !reflect.DeepEqual(got, want) {
				t.Errorf("TurnError = %+v, want %+v", got, want)
			}
		})
	}
}

func TestTurnErrorIsNilWhereTheAnswerNamesNoFailureOfTheModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, message, data string
		code                int
	}{
		{"a failure whose kind the adapter withholds", "Internal error", `{"message":"Codex turn failed."}`, -32603},
		{"no data", "Internal error", ``, -32603},
		{"null data", "Internal error", `null`, -32603},
		{"data that is no object", "Internal error", `"Codex turn failed."`, -32603},
		{"malformed data", "Internal error", `{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}}`, -32603},
		{"an unknown session", "Session s1 not found", `{"sessionId":"s1"}`, -32002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := TurnError(tc.code, tc.message, json.RawMessage(tc.data)); got != nil {
				t.Errorf("TurnError(%d, %q, %s) = %+v, want nil", tc.code, tc.message, tc.data, got)
			}
		})
	}
}
