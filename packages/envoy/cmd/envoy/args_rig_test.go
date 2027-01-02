package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestDoubleDashEndsTheFlags is row D40 of cases13-D (S5, S20): after --, a word that looks like a
// flag is the operand, so envoy topic follow -- -x sends one POST /subscribe that names the topic -x.
func TestDoubleDashEndsTheFlags(t *testing.T) {
	t.Parallel()
	r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
	r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["-x"],"already":[],"refused":[],"warnings":[]}`})
	c := rigEnvoy(t, r, "omp", "", "topic", "follow", "--", "-x")
	if c.exit != 0 {
		t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
	}
	subscribes := r.SocketRequests("/subscribe")
	if len(subscribes) != 1 {
		t.Fatalf("%d POST /subscribe, want 1", len(subscribes))
	}
	var body struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(subscribes[0].Body, &body); err != nil || !slices.Equal(body.Topics, []string{"-x"}) {
		t.Errorf("POST /subscribe body %s (%v), want the topics [-x]", subscribes[0].Body, err)
	}
	expectNothingSent(t, r)
}

// TestStdinIsReadOnce is row E7 of cases13-E (parent R4, parent line 90): - means stdin only on a
// -file flag, and one call reads stdin once. The body reaches envoy through a pipe, which gives its
// bytes to one read to end of file and end of file to every later read, so a call that read stdin
// for each recipient would send an empty body to the second and third. The control gives
// sameBodies the sends of such a call.
func TestStdinIsReadOnce(t *testing.T) {
	t.Parallel()
	const body = "line one\nline two\n"
	t.Run("one body for three recipients", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		scriptMessages(r)
		r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(fixtureSessions(3)...))
		c := rigEnvoy(t, r, "timer", body, "session", "broadcast", "--message-file", "-", "--json")
		if c.exit != 0 {
			t.Fatalf("exit %d, stderr %.500q", c.exit, c.stderr)
		}
		if problem := sameBodies(sentMessages(t, r), body, 3); problem != "" {
			t.Error(problem)
		}
	})
	t.Run("a second attempt after a lost answer", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Receipt: true})
		c := rigEnvoy(t, r, "timer", body, "session", "send", sessionB, "--message-file", "-", "--idempotency-key", "key-e7", "--json")
		if c.exit != 0 {
			t.Fatalf("exit %d, stderr %.500q", c.exit, c.stderr)
		}
		if problem := sameBodies(sentMessages(t, r), body, 2); problem != "" {
			t.Error(problem)
		}
		for _, request := range r.Requests("/v1/messages/send") {
			if key := requestBody(t, request.Body)["idempotency_key"]; key != "key-e7" {
				t.Errorf("an attempt has the key %v, want key-e7", key)
			}
		}
	})
	t.Run("--message - is the text -", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		scriptMessages(r)
		c := runWithOpenStdin(t, r, "session", "send", sessionB, "--message", "-", "--json")
		if c.exit != 0 {
			t.Fatalf("exit %d, stderr %.500q", c.exit, c.stderr)
		}
		if problem := sameBodies(sentMessages(t, r), "-", 1); problem != "" {
			t.Error(problem)
		}
	})
	t.Run("control: a read of stdin for each recipient", func(t *testing.T) {
		t.Parallel()
		if sameBodies([]string{body, "", ""}, body, 3) == "" {
			t.Error("sameBodies passed the sends of a call that read stdin for each recipient")
		}
		if sameBodies([]string{body, body}, body, 3) == "" {
			t.Error("sameBodies passed two sends where three were made")
		}
	})
}

func sentMessages(t *testing.T, r *envoyopstest.Rig) []string {
	t.Helper()
	var messages []string
	for _, request := range r.Requests("/v1/messages/send") {
		message, _ := requestBody(t, request.Body)["message"].(string)
		messages = append(messages, message)
	}
	return messages
}

func sameBodies(sent []string, body string, count int) string {
	if len(sent) != count {
		return fmt.Sprintf("the call made %d sends, want %d", len(sent), count)
	}
	for i, message := range sent {
		if message != body {
			return fmt.Sprintf("send %d carries %q, want %q", i+1, message, body)
		}
	}
	return ""
}

// runWithOpenStdin runs envoy in r's environment with stdin a pipe whose write end stays open and
// receives nothing, so a call that reads stdin waits until the 10 s deadline fails it.
func runWithOpenStdin(t *testing.T, r *envoyopstest.Rig, args ...string) call {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = write.Close(); _ = read.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cmdtest.Build(t, "envoy", "testhooks"), args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + t.TempDir(), "ENVOY_TEST_ANCESTRY=timer", "ENVOY_TEST_SOCKET_TIMEOUT=2s"}
	for name, value := range r.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin = read
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("envoy %q did not exit within 10 s: it read stdin", args)
	}
	result := call{stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		result.exit = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return result
}

// TestTimesPrintAsRFC3339UTC is row E8 of cases13-E (parent R9, parent line 178): with TZ=Asia/Tokyo,
// session list text prints a row's updated_at of 1767225600123 as 2026-01-01T00:00:00Z in its
// last column, and inbox view text prints an at of that instant the same way, in UTC and at each
// offset; an at that is no RFC 3339 time prints as it came. The control gives the checks the forms
// of the old script (bash 409), of local time and with milliseconds.
func TestTimesPrintAsRFC3339UTC(t *testing.T) {
	t.Parallel()
	const want = "2026-01-01T00:00:00Z"
	if _, err := time.LoadLocation("Asia/Tokyo"); err != nil {
		t.Fatalf("UNKNOWN: this machine has no zone Asia/Tokyo (%v), so TZ=Asia/Tokyo could not move a local time", err)
	}
	t.Run("session list", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t)
		r.Env["TZ"] = "Asia/Tokyo"
		row := `[{"session_id":"` + sessionB + `","state":"connected","machine_id":"m","dir":"/w","title":"T","updated_at":1767225600123}]`
		r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}}, Body: row})
		c := rigEnvoy(t, r, "timer", "", "session", "list")
		if c.exit != 0 {
			t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
		}
		if problem := lastColumn(c.stdout, sessionB, want); problem != "" {
			t.Error(problem)
		}
	})
	t.Run("inbox view", func(t *testing.T) {
		t.Parallel()
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
		r.Env["TZ"] = "Asia/Tokyo"
		r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[` +
			`{"id":"m-1","at":"2026-01-01T00:00:00.123Z","from":"agent:` + sessionB + `","topic":"direct","text":"utc","state":"new"},` +
			`{"id":"m-2","at":"2026-01-01T09:00:00.123+09:00","from":"agent:` + sessionB + `","topic":"direct","text":"tokyo","state":"new"},` +
			`{"id":"m-3","at":"yesterday","from":"agent:` + sessionB + `","topic":"direct","text":"unread","state":"new"}]}`})
		c := rigEnvoy(t, r, "omp", "", "inbox", "view")
		if c.exit != 0 {
			t.Fatalf("exit %d, stderr %q", c.exit, c.stderr)
		}
		for _, text := range []string{"utc", "tokyo"} {
			if problem := firstWord(c.stdout, ": "+text, want); problem != "" {
				t.Error(problem)
			}
		}
		if problem := firstWord(c.stdout, ": unread", "yesterday"); problem != "" {
			t.Error(problem)
		}
	})
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		for _, printed := range []string{"2026-01-01 00:00", "2026-01-01 09:00", "2026-01-01T09:00:00+09:00", "2026-01-01T00:00:00.123Z"} {
			if lastColumn(sessionB+"\tconnected\tm\t/w\tT\t"+printed+"\n", sessionB, want) == "" {
				t.Errorf("the session list check passed the time %q", printed)
			}
			if firstWord(printed+" agent:"+sessionB+" direct: utc\n", ": utc", want) == "" {
				t.Errorf("the inbox check passed the time %q", printed)
			}
		}
	})
}

func lastColumn(stdout, session, want string) string {
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, session+"\t") {
			columns := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if got := columns[len(columns)-1]; got != want {
				return fmt.Sprintf("the row of %s ends with %q, want %s: %q", session, got, want, line)
			}
			return ""
		}
	}
	return fmt.Sprintf("no row of %s in %q", session, stdout)
}

func firstWord(stdout, suffix, want string) string {
	for line := range strings.Lines(stdout) {
		if strings.HasSuffix(strings.TrimSuffix(line, "\n"), suffix) {
			if got, _, _ := strings.Cut(line, " "); got != want {
				return fmt.Sprintf("the entry %q starts with %q, want %s", line, got, want)
			}
			return ""
		}
	}
	return fmt.Sprintf("no entry ending %q in %q", suffix, stdout)
}
