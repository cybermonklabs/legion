package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/sessionmove"
)

func askedOfTheOldPath(t *testing.T, status int, answer string, args ...string) (stdout, stderr, asked string, code int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		asked += r.Method + " " + r.URL.EscapedPath() + " " + string(body) + "\n"
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	var out, errout bytes.Buffer
	at := len(args)
	if at > 3 && args[at-1] == "ses_left" {
		at--
	}
	code = run(t.Context(), slices.Insert(slices.Clone(args), at, "--sign-in-url", server.URL, "--token-file", operatorToken(t)), nil, &out, &errout)
	return out.String(), errout.String(), asked, code
}

func TestTheOperatorsCommandsAboutTheOldPath(t *testing.T) {
	t.Parallel()
	const (
		endRequest    = "POST /v1/nats/sessions/ses_left/end {\"reason\":\"example person says so\"}\n"
		resumeRequest = "PUT /v1/nats/old-path {\"ended\":false}\n"
	)
	end, resume := []string{"session", "end", "ses_left", "--reason", " example person says so "}, []string{"old-path", "resume"}
	for _, tc := range []struct {
		name    string
		args    []string
		status  int
		answer  string
		request string
		code    int
		says    string
	}{
		{"a session ends", end, 200, `{"session":"ses_left","path":"ended","ended_at":"2026-12-31T10:02:12Z"}`, endRequest, sessionmove.ExitDone,
			"ended: ses_left has been off the old path since 2026-12-31T10:02:12Z, and no connection gives it back.\n"},
		{"the session's name comes last", []string{"session", "end", "--reason", "example person says so", "ses_left"}, 409, `{"error":"other_path","message":"secret words","path":"native"}`, endRequest, sessionmove.ExitRefused,
			"refused: other_path: the session is not on the old path. Its path is native.\n"},
		{"a session without a path", end, 404, `{"error":"no_path","path":"none"}`, endRequest, sessionmove.ExitRefused,
			"refused: no_path: the sign-in service stores no path for the session, so there is nothing to end. Its path is none.\n"},
		{"a login that is not the operator's", end, 403, `{"error":"not_operator"}`, endRequest, sessionmove.ExitRefused,
			"refused: not_operator: the login of this command is not the operator's.\n"},
		{"a word of a later release", end, 409, `{"error":"after_lunch"}`, endRequest, sessionmove.ExitRefused,
			"refused: after_lunch: the sign-in service refused the request with a word that this command does not know.\n"},
		{"the end is not stored", end, 503, `{"error":"try_again","message":"secret words"}`, endRequest, sessionmove.ExitOpen,
			"no answer that counts: it answered try_again. Send the same command again.\n"},
		{"the old path goes on", resume, 200, `{"ended":false,"changed_at":"2026-12-31T10:02:12Z","changed_by":"example-operator"}`, resumeRequest, sessionmove.ExitDone,
			"the old path goes on: example-operator took its end back at 2026-12-31T10:02:12Z.\n"},
		{"the old path had not ended", resume, 200, `{"ended":false}`, resumeRequest, sessionmove.ExitDone,
			"the old path goes on: it has never ended on this stack.\n"},
		{"a copy would end the old path again", resume, 409, `{"error":"setting_is_native","message":"secret words"}`, resumeRequest, sessionmove.ExitRefused,
			"refused: setting_is_native: BROKER_NATS_SESSION_PROFILES is native on the copy that answered. Set it to legacy,native on every copy first.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, asked, code := askedOfTheOldPath(t, tc.status, tc.answer, tc.args...)
			if stdout != tc.says || stderr != "" || asked != tc.request || code != tc.code {
				t.Errorf("the command ended with %d, asked\n%sand said\n%s%s\nwant %d, the request\n%sand\n%s", code, asked, stdout, stderr, tc.code, tc.request, tc.says)
			}
		})
	}
}

func TestAWrongCallAboutTheOldPathReachesNobody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		why  string
	}{
		{[]string{"session", "end"}, "name exactly one session"},
		{[]string{"session", "end", "ses_left", "ses_other", "--reason", "x"}, "name exactly one session"},
		{[]string{"session", "end", "ses left", "--reason", "x"}, "name one valid session id"},
		{[]string{"session", "end", "ses_left"}, "--reason is required"},
		{[]string{"session", "end", "ses_left", "--reason", " "}, "--reason is required"},
		{[]string{"session", "end", "ses_left", "--force"}, "a flag or its value cannot be read"},
		{[]string{"old-path", "end"}, "old-path takes resume, and no --reason"},
		{[]string{"old-path", "resume", "now"}, "old-path takes resume, and no --reason"},
		{[]string{"old-path", "resume", "--reason", "x"}, "old-path takes resume, and no --reason"},
	} {
		stdout, stderr, asked, code := askedOfTheOldPath(t, http.StatusOK, `{}`, tc.args...)
		if code != sessionmove.ExitUsage || stdout != "" || asked != "" || !strings.HasPrefix(stderr, "envoy-admin: "+tc.why+"\nusage: envoy-admin session end ") {
			t.Errorf("%q ended with %d, asked %q and said\n%s%s\nwant it refused: %s", tc.args, code, asked, stdout, stderr, tc.why)
		}
	}
	for _, args := range [][]string{{"session", "end", "ses_left", "--reason", "x"}, {"old-path", "resume"}} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), args, nil, &out, &errout); code != sessionmove.ExitUsage || !strings.Contains(errout.String(), "--sign-in-url and --token-file are required") {
			t.Errorf("%q without an address ended with %d and\n%s%s", args, code, out.String(), errout.String())
		}
	}
	for _, args := range [][]string{{"session", "end", "--help"}, {"old-path", "--help"}} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), args, nil, &out, &errout); code != 0 || out.String() != oldPathUsage || errout.Len() != 0 {
			t.Errorf("%q ended with %d and\n%s%s", args, code, out.String(), errout.String())
		}
	}
}
