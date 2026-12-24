package leakguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func stopBound(t *testing.T, err error) time.Duration {
	t.Helper()
	var stopped *stoppedError
	if !errors.As(err, &stopped) || stopped.cancelled {
		t.Fatalf("the failure %q is no stop of a child by its bound", err)
	}
	return stopped.bound
}

const (
	theRepo   = "invented-org/invented-repo"
	theURL    = githubOrigin + "/" + theRepo + ".git"
	theResets = "-c credential.helper= -c http.extraHeader= -c http." + theURL + ".extraHeader= -c http." + theURL + "//.extraHeader= " +
		"-c http.proactiveAuth=none -c http." + theURL + "//.proactiveAuth=none"
)

var githubAsksForACredential = []string{
	"error: unable to read askpass response from '/usr/bin/false'",
	"fatal: could not read Username for 'https://github.com': terminal prompts disabled",
}

var (
	answersTheRefs     = "printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "\nexit 0\n"
	asksForACredential = printsToStderr(githubAsksForACredential...) + "exit 128\n"
	cannotConnect      = printsToStderr("fatal: unable to access '"+theURL+"/': Could not resolve host: github.com") + "exit 128\n"
)

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func printsToStderr(lines ...string) string {
	quoted := make([]string, len(lines))
	for i, line := range lines {
		quoted[i] = shQuote(line)
	}
	return "printf '%s\\n' " + strings.Join(quoted, " ") + " >&2\n"
}

func printsResponse(status string, headers []string, body string) string {
	lines := append(append([]string{status}, headers...), "")
	quoted := make([]string, len(lines))
	for i, line := range lines {
		quoted[i] = shQuote(line)
	}
	return "printf '%s\\r\\n' " + strings.Join(quoted, " ") + "\nprintf '%s' " + shQuote(body) + "\n"
}

func writeProgram(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := testexec.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func pathWith(dir string) string {
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func spentRateLimit(reset time.Time, reads string) string {
	return "echo read >> " + shQuote(reads) + "\n" +
		printsResponse("HTTP/2.0 403 Forbidden", []string{"Content-Type: application/json; charset=utf-8",
			"X-Ratelimit-Limit: 15000", "X-Ratelimit-Remaining: 0", fmt.Sprintf("X-Ratelimit-Reset: %d", reset.Unix()),
			"X-Ratelimit-Resource: core", "X-Ratelimit-Used: 15000"},
			`{"message":"API rate limit exceeded for installation ID 1.","status":"403"}`) +
		printsToStderr("gh: API rate limit exceeded for installation ID 1. (HTTP 403)") +
		"exit 1\n"
}

func ghStandIn(rest, graphql string) string {
	return "if [ \"$4\" = graphql ]; then\n" + graphql + "fi\n" + rest
}

var graphQLReset = time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)

func graphQLRead(record, status string, remaining int, body, stderr string, exit int) string {
	script := `printf 'argv=%s\tread=%s\thost=%s\tnocolor=%s\tclicolor=%s\n' "$*" "${` + VisibilityReadVar + `-unset}" "${GH_HOST-unset}" ` +
		`"${NO_COLOR-unset}" "${CLICOLOR_FORCE-unset}" >> ` + shQuote(record) + "\n" +
		printsResponse(status, []string{"Content-Type: application/json; charset=utf-8", "X-Ratelimit-Limit: 12500",
			fmt.Sprintf("X-Ratelimit-Remaining: %d", remaining), fmt.Sprintf("X-Ratelimit-Reset: %d", graphQLReset.Unix()),
			"X-Ratelimit-Resource: graphql"}, body)
	if stderr != "" {
		script += printsToStderr(stderr)
	}
	return script + fmt.Sprintf("exit %d\n", exit)
}

func graphQLAnswers(record, visibility string) string {
	return graphQLRead(record, "HTTP/2.0 200 OK", 12221, answerBody(theRepo, visibility), "", 0)
}

func answerBody(nameWithOwner, visibility string) string {
	return `{"data":{"repository":{"nameWithOwner":"` + nameWithOwner + `","visibility":"` + visibility + `"}}}`
}

func graphQLRateLimited(record string) string {
	const message = "API rate limit already exceeded for installation ID 1."
	return graphQLRead(record, "HTTP/2.0 200 OK", 0, `{"errors":[{"type":"RATE_LIMITED","message":"`+message+`"}]}`, "gh: "+message, 1)
}

func graphQLNotFound(record string) string {
	const message = "Could not resolve to a Repository with the name '" + theRepo + "'."
	return graphQLRead(record, "HTTP/2.0 200 OK", 12221,
		`{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"locations":[{"line":1,"column":42}],"message":"`+message+`"}]}`,
		"gh: "+message, 1)
}

func recordsItsCall(record string) string {
	return `printf 'argv=%s\tprompt=%s\taskpass=%s\tnosystem=%s\tglobal=%s\tcount=%s\tkey0=%s\tparameters=%s\tgitdir=%s\tprotocol=%s\tcainfo=%s\tcapath=%s\tproxy=%s\tlang=%s\thome=%s\tnetrc=%s\thomeholds=%s\tdir=%s\tpushcredential=%s\n' ` +
		`"$*" "${GIT_TERMINAL_PROMPT-unset}" "${GIT_ASKPASS-unset}" "${GIT_CONFIG_NOSYSTEM-unset}" ` +
		`"${GIT_CONFIG_GLOBAL-unset}" "${GIT_CONFIG_COUNT-unset}" "${GIT_CONFIG_KEY_0-unset}" ` +
		`"${GIT_CONFIG_PARAMETERS-unset}" "${GIT_DIR-unset}" "${GIT_ALLOW_PROTOCOL-unset}" ` +
		`"${GIT_SSL_CAINFO-unset}" "${GIT_SSL_CAPATH-unset}" "${HTTPS_PROXY-unset}" ` +
		`"${LC_ALL-unset}" "${HOME-unset}" "${NETRC-unset}" "$(ls -A "${HOME-/nonexistent}" 2>&1 | tr '\n' ' ')" ` +
		`"$(pwd -P)" "${` + ghconfig.GitPushCredentialEnv + `-unset}" >> ` + shQuote(record) + "\n"
}

func readCalls(t *testing.T, record string) []map[string]string {
	t.Helper()
	content, err := os.ReadFile(record)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []map[string]string
	for line := range strings.Lines(string(content)) {
		call := map[string]string{}
		for field := range strings.SplitSeq(strings.TrimRight(line, "\n"), "\t") {
			key, value, _ := strings.Cut(field, "=")
			call[key] = value
		}
		calls = append(calls, call)
	}
	return calls
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(content), "\n")
}

func whenWritten(ctx context.Context, path string, then func()) {
	go func() {
		for {
			if _, err := os.Stat(path); err == nil {
				then()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
}

type heldGhBound struct {
	made   chan struct{}
	bound  time.Duration
	madeAt time.Time
	pass   func(cause error)
}

func holdGhReadBound(rig *transportRig) *heldGhBound {
	held := &heldGhBound{made: make(chan struct{})}
	var taken atomic.Bool
	rig.guard.ghReadDeadline = func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		if !taken.CompareAndSwap(false, true) {
			return context.WithTimeout(parent, bound)
		}
		ctx, pass, cancel := testwait.StandInDeadline(parent)
		held.bound, held.madeAt, held.pass = bound, time.Now(), pass
		close(held.made)
		return ctx, cancel
	}
	return held
}

func (h *heldGhBound) isMade() bool {
	select {
	case <-h.made:
		return true
	default:
		return false
	}
}

type heldRead struct {
	bound            time.Duration
	madeAt, passedAt time.Time
	visibility       Visibility
	err              error
}

func readHeld(t *testing.T, rig *transportRig, passAt, fact string, read func() (Visibility, error)) heldRead {
	t.Helper()
	held := holdGhReadBound(rig)
	var r heldRead
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.visibility, r.err = read()
	}()
	waitBeforeAnswer := func(what string, so func() bool) {
		testwait.Eventually(t, what, func() bool {
			select {
			case <-done:
				if !so() {
					t.Fatalf("the read answered %q, %v before %s", r.visibility, r.err, what)
				}
				return true
			default:
				return so()
			}
		})
	}
	waitBeforeAnswer("the guard's bound on gh's REST read", held.isMade)
	r.bound, r.madeAt = held.bound, held.madeAt
	if passAt != "" {
		waitBeforeAnswer(fact, func() bool {
			_, err := os.Stat(passAt)
			return err == nil
		})
		r.passedAt = time.Now()
		held.pass(nil)
	}
	testwait.Receive(t, "the visibility read's answer", done)
	return r
}

func readWhole(t *testing.T, rig *transportRig, passAt, fact string, read func() (Visibility, error)) heldRead {
	t.Helper()
	r := readHeld(t, rig, passAt, fact, read)
	if r.bound != ghReadBound {
		t.Errorf("the guard bounded gh's read at %s, want its whole ghReadBound, %s", r.bound, ghReadBound)
	}
	return r
}

type ghReadHold int

const (
	heldWhole ghReadHold = iota + 1
	noneMade
)

func readHolding(t *testing.T, rig *transportRig, hold ghReadHold, passAt, fact string, read func() (Visibility, error)) (Visibility, error) {
	t.Helper()
	if hold == heldWhole {
		r := readWhole(t, rig, passAt, fact, read)
		return r.visibility, r.err
	}
	var held *heldGhBound
	if hold == noneMade {
		held = holdGhReadBound(rig)
	}
	var visibility Visibility
	var err error
	answered(t, "the visibility read's answer", func() { visibility, err = read() })
	if held != nil && held.isMade() {
		t.Errorf("the guard bounded gh's read at %s, want no bound of its own", held.bound)
	}
	return visibility, err
}

type deadlineOnceStarted struct {
	context.Context
	done chan struct{}
}

func (c *deadlineOnceStarted) Done() <-chan struct{} { return c.done }

func (c *deadlineOnceStarted) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
