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
		400: {Message: "Codex reported a failed turn (other)"},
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
	failed := func(kind string) *shimwire.PromptError {
		return &shimwire.PromptError{Message: "Codex reported a failed turn" + kind}
	}
	for _, tc := range []struct {
		name, info string
		want       *shimwire.PromptError
	}{
		{"a cyber policy refusal", `"cyberPolicy"`, &shimwire.PromptError{Message: "Codex reported a failed turn (cyberPolicy)", Code: "cyber_policy"}},
		{"a conversation too long for the model", `"contextWindowExceeded"`, failed(" (contextWindowExceeded)")},
		{"a kind of a later Codex", `"aKindOfALaterCodex"`, failed(" (aKindOfALaterCodex)")},
		{"a kind that is no name", `"a line\nof text"`, failed("")},

		{"a failed connection", `{"httpConnectionFailed":{"httpStatusCode":503}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 503)", HTTPStatus: 503, Retryable: true}},
		{"a response stream that broke", `{"responseStreamDisconnected":{"httpStatusCode":429}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 429)", HTTPStatus: 429, Retryable: true}},
		{"the lowest error status", `{"responseTooManyFailedAttempts":{"httpStatusCode":400}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 400)", HTTPStatus: 400}},
		{"the highest error status", `{"httpConnectionFailed":{"httpStatusCode":599}}`,
			&shimwire.PromptError{Message: "Codex reported a provider error (HTTP 599)", HTTPStatus: 599, Retryable: true}},
		{"no status", `{"responseStreamDisconnected":{"httpStatusCode":null}}`, failed(" (responseStreamDisconnected)")},
		{"status 0", `{"httpConnectionFailed":{"httpStatusCode":0}}`, failed(" (httpConnectionFailed)")},
		{"status 399", `{"httpConnectionFailed":{"httpStatusCode":399}}`, failed(" (httpConnectionFailed)")},
		{"status 600", `{"httpConnectionFailed":{"httpStatusCode":600}}`, failed(" (httpConnectionFailed)")},
		{"a status that is no number", `{"httpConnectionFailed":{"httpStatusCode":"503"}}`, failed("")},
		{"a kind with no body", `{"httpConnectionFailed":null}`, failed(" (httpConnectionFailed)")},
		{"two kinds in one object", `{"httpConnectionFailed":{"httpStatusCode":503},"responseStreamDisconnected":{"httpStatusCode":503}}`, failed("")},
		{"no kind in the object", `{}`, failed("")},
		{"a null kind", `null`, failed("")},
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

func TestTurnErrorKnowsAFailedTurnWithoutItsReason(t *testing.T) {
	t.Parallel()
	want := &shimwire.PromptError{Message: "Codex reported a failed turn"}
	for name, data := range map[string]string{
		"a failure whose kind the adapter withholds": `{"message":"Codex turn failed."}`,
		"no data":                "",
		"null data":              `null`,
		"data that is no object": `"Codex turn failed."`,
		"malformed data":         `{"codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}}`,
	} {
		if got := TurnError(-32603, "Internal error", json.RawMessage(data)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s reads as %+v, want %+v", name, got, want)
		}
	}
}

func TestTurnErrorIsNilWhereNoTurnEnded(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]int{
		"Codex died": 1001, "an unknown session": -32002, "a request the adapter refused": -32602, "a method it does not serve": -32601,
	} {
		if got := TurnError(code, "refused", json.RawMessage(`{"codexErrorInfo":"other"}`)); got != nil {
			t.Errorf("%s reads as the failed turn %+v", name, got)
		}
	}
}
