package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gitHubReadsSigningKey is DISPATCH_SIGNING_KEY for both processes of the check below, which
// serve one database at once: a process refuses to join a live peer whose key set it does not
// share (registry.go).
const gitHubReadsSigningKey = "github-reads-signing-key"

// The check c-health-github (INFRA-4324): the real envoy-dispatch binary, on a database and a NATS
// of its own and a GitHub App whose every call goes to a loopback GitHub, names the CI reconcile
// pass's newest attempt in /healthz's github member. While GitHub answers every request 503 with a
// body of about 4 KiB, the entry reads failed, with its time and its first failure: the client's
// own text of that answer, cut to 1,024 bytes on a rune boundary though a three-byte character
// straddles byte 1,024 of it, and ended with how long it was. The probe still answers 200 with ok
// true, and the two reads that sent nothing (no architecture source, no delivery settings) read
// no_attempt. Once GitHub answers the pass's reads of its one unread head, the entry reads
// succeeded, with no cause and a later time. A process of the same binary on the same database
// with no GitHub App names no read: github is null.
//
// The first pass can meet NATS still connecting and record nothing, so each wait polls. Each
// wait's failure prints the last status and body /healthz answered, which is what the check's
// negative control reads: a build without the member answers 200, ok true and no github at all.
func TestHealthzNamesAFailedGitHubReadAndItsCause(t *testing.T) {
	t.Parallel()
	// Two Dispatch processes at once: the one with no App runs while the App's process starts.
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	withoutApp := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, SigningKey: gitHubReadsSigningKey,
	})

	// While failing holds, GitHub answers every request 503, and texts holds, by its
	// "<METHOD> <URL>: status 503: " start, the failure the client notes for each request so
	// answered (githubapp's failedAnswer), with the body as githubapp.ShownBody shows it: its
	// first 512 runes and its length. Each body is padded so that a three-byte character starts at
	// byte 1,023 of its request's text, and is three-byte characters from there on, so one
	// straddles byte 1,024 and one straddles the cut inside it, wherever the marker's length puts
	// the cut. The pass's first request is whichever its code sends first, so each request carries
	// a body padded for its own text. Once failing ends, GitHub answers as the CI reconcile's tests'
	// stand-in does.
	var failing atomic.Bool
	failing.Store(true)
	var base atomic.Pointer[string]
	var texts sync.Map
	answered := ciReconcileGitHub(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !failing.Load() {
			answered(w, r)
			return
		}
		prefix := r.Method + " " + *base.Load() + r.URL.RequestURI() + ": status 503: "
		pad := strings.Repeat("x", (1023-len(prefix))%3)
		body := pad + strings.Repeat("€", (4096-len(pad))/3)
		text := prefix + githubapp.ShownBody(body)
		if utf8.RuneStart(text[1024]) {
			t.Errorf("byte 1,024 of the failure's text of %s %s starts a character; want one straddling it", r.Method, r.URL)
		}
		texts.Store(prefix, text)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, body)
	}})
	base.Store(&github.URL)

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	// Shorten the wait for the next pass from the production interval, and take the first at start.
	env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "100ms"
	env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
	// The process with no App took the bus first, and the harness provisioned the stream for it.
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: gitHubReadsSigningKey, Env: env,
	})
	process.waitHealthy(t)

	failed := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		return failedOn503(answer, githubreads.CIReconcile)
	})
	t.Logf("/healthz with the CI reconcile failed: %d %s", failed.status, failed.body)
	if failed.status != http.StatusOK || !failed.OK {
		t.Fatalf("/healthz with a failed GitHub read = %d %s, want 200 with ok true", failed.status, failed.body)
	}
	failedAt := attemptTime(t, failed, githubreads.CIReconcile)
	cause := *failed.reads[string(githubreads.CIReconcile)].Cause
	var text string
	texts.Range(func(prefix, noted any) bool {
		if strings.HasPrefix(cause, prefix.(string)) {
			text = noted.(string)
			return false
		}
		return true
	})
	if text == "" {
		t.Fatalf("cause %q starts with no request GitHub answered 503", cause)
	}
	marker := " … (cut from " + strconv.Itoa(len(text)) + " bytes)"
	if len(cause) > githubreads.CauseLimit || !utf8.ValidString(cause) || !strings.HasSuffix(cause, marker) {
		t.Fatalf("cause %q is %d bytes, valid UTF-8 %t; want at most %d bytes of valid UTF-8 of %q, ending %q",
			cause, len(cause), utf8.ValidString(cause), githubreads.CauseLimit, text, marker)
	}
	for _, read := range []githubreads.Read{githubreads.ArchitectureImport, githubreads.DeliveryReconcile} {
		if entry := failed.reads[string(read)]; entry.State != "no_attempt" || entry.At != nil || entry.Cause != nil {
			t.Errorf("%s of a read that sent nothing is not no_attempt with at and cause null: %s", read, failed.body)
		}
	}

	failing.Store(false)
	succeeded := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		entry := answer.reads[string(githubreads.CIReconcile)]
		if entry.State != "succeeded" || entry.At == nil || entry.Cause != nil {
			return fmt.Sprintf("%s is %q, not succeeded with cause null", githubreads.CIReconcile, entry.State)
		}
		if at, err := time.Parse(time.RFC3339Nano, *entry.At); err != nil || !at.After(failedAt) {
			return fmt.Sprintf("%s succeeded at %s, not after the failed attempt at %s", githubreads.CIReconcile, *entry.At, failedAt.Format(time.RFC3339Nano))
		}
		return ""
	})
	t.Logf("/healthz with the CI reconcile succeeded: %d %s", succeeded.status, succeeded.body)
	if succeeded.status != http.StatusOK || !succeeded.OK {
		t.Fatalf("/healthz with every GitHub read answered = %d %s, want 200 with ok true", succeeded.status, succeeded.body)
	}

	withoutApp.waitHealthy(t)
	answer := withoutApp.readHealthz(t, testwait.Context(t))
	t.Logf("/healthz of the process with no GitHub App: %d %s", answer.status, answer.body)
	if answer.status != http.StatusOK || !answer.OK || string(answer.GitHub) != "null" {
		t.Fatalf("/healthz of a process with no GitHub App = %d %s, want 200 with ok true and github null", answer.status, answer.body)
	}
}

// startup_github_loops.go and startup_delivery.go give each of the three loops that read GitHub under a lease its recorder, and each its
// own read's name: the real binary, with NATS, the App's settings and a loopback GitHub that
// answers every request 503, and a database holding what makes each loop send a request (an open
// pull request's head no CI pass has taken up and the CI state bucket, the delivery settings, and
// one enabled architecture source), names all three failed, each with a cause that names a request
// of its own loop. A loop left without its recorder leaves its entry no_attempt, and two loops
// given each other's names put a cause under the wrong key; either fails naming the entry.
//
// The test settings shorten the CI reconcile's interval and make the CI reconcile, delivery
// reconcile and architecture import tick at startup.
func TestHealthzNamesEachGitHubReadThroughTheServersWiring(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	seedDeliverySettings(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('ARCH', 'ARCH', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}');
	`); err != nil {
		t.Fatalf("seed the architecture source: %v", err)
	}
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"message":"Service Unavailable"}`)
	}})

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1s"
	env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	env["DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)

	answer := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		var missing []string
		for _, read := range githubreads.Reads() {
			if lack := failedOn503(answer, read); lack != "" {
				missing = append(missing, lack)
			}
		}
		return strings.Join(missing, "; ")
	})
	t.Logf("/healthz with every GitHub read failed: %d %s", answer.status, answer.body)
	if answer.status != http.StatusOK || !answer.OK {
		t.Fatalf("/healthz with every GitHub read failed = %d %s, want 200 with ok true", answer.status, answer.body)
	}
	lines := testwait.Until(t, "Dispatch to log the scheduled architecture source as JSON", func() ([]string, bool) {
		lines := process.logLines(`"msg":"dispatch architecture: scheduled source"`, `"repo":"acme/arch"`)
		return lines, slices.ContainsFunc(lines, func(line string) bool { return json.Valid([]byte(line)) })
	})
	var scheduled struct {
		PassAt   time.Time `json:"pass_at"`
		Project  string    `json:"project"`
		Requests int       `json:"github_requests"`
	}
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &scheduled) != nil ||
		scheduled.PassAt.IsZero() || scheduled.Project != "ARCH" || scheduled.Requests != 1 {
		t.Fatalf("Dispatch logged %v for the architecture pass; want one structured source line for ARCH with one GitHub request", lines)
	}
	// What a request of each loop names: the repository of the CI reconcile's unread head, the
	// delivery settings' deploy repository, and the architecture source's repository or its
	// installation's token mint, whichever the import's resolve sends first.
	names := map[githubreads.Read][]string{
		githubreads.ArchitectureImport: {"acme/arch", "/app/installations/1/access_tokens"},
		githubreads.DeliveryReconcile:  {"acme/deploy"},
		githubreads.CIReconcile:        {ciReconcileRepository},
	}
	for _, read := range githubreads.Reads() {
		cause := *answer.reads[string(read)].Cause
		if !slices.ContainsFunc(names[read], func(name string) bool { return strings.Contains(strings.ToLower(cause), strings.ToLower(name)) }) {
			t.Errorf("%s's cause names no request of its own loop, want one naming any of %q: %s", read, names[read], cause)
		}
	}
}

// healthzAnswer is one /healthz answer as the GitHub read tests read it: its status and its body
// as written, which every failure prints; ok; github as written, nil when absent and `null` when
// null; and github's entries by read, where it is an object.
type healthzAnswer struct {
	status int
	body   string
	OK     bool            `json:"ok"`
	GitHub json.RawMessage `json:"github"`
	reads  map[string]gitHubReadAnswer
}

// gitHubReadAnswer is one entry of github as written.
type gitHubReadAnswer struct {
	State string  `json:"state"`
	At    *string `json:"at"`
	Cause *string `json:"cause"`
}

// readHealthz reads the process's /healthz once, under ctx: the shared wait's (testwait.Context),
// so a probe that hangs fails the test near the binary's deadline. A wait that reads it on every
// attempt makes ctx once, before the wait.
func (p *dispatchProcess) readHealthz(t *testing.T, ctx context.Context) healthzAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		t.Fatalf("build the /healthz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read /healthz: %v", err)
	}
	answer := healthzAnswer{status: response.StatusCode, body: string(body)}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode /healthz %d %s: %v", answer.status, body, err)
	}
	if len(answer.GitHub) > 0 && string(answer.GitHub) != "null" {
		if err := json.Unmarshal(answer.GitHub, &answer.reads); err != nil {
			t.Fatalf("decode /healthz's github %s: %v", answer.GitHub, err)
		}
	}
	return answer
}

// waitForGitHubReads reads /healthz through the shared wait until missing finds nothing lacking in
// an answer ("") and returns that answer. The wait's failure prints what missing last found
// lacking, the last status and body /healthz answered, and the process's output.
func (p *dispatchProcess) waitForGitHubReads(t *testing.T, missing func(healthzAnswer) string) healthzAnswer {
	t.Helper()
	reading := testwait.Context(t)
	var last healthzAnswer
	testwait.Until(t, "/healthz to report the GitHub reads", func() (withOutput[string], bool) {
		last = p.readHealthz(t, reading)
		lack := missing(last)
		return readWith(fmt.Sprintf("%s; last %d %s", lack, last.status, last.body), p.Output), lack == ""
	})
	return last
}

// failedOn503 is what keeps read's entry in answer from being a failed attempt whose cause holds
// GitHub's 503, "" when nothing does.
func failedOn503(answer healthzAnswer, read githubreads.Read) string {
	entry := answer.reads[string(read)]
	if entry.State == "failed" && entry.Cause != nil && strings.Contains(*entry.Cause, "status 503") {
		return ""
	}
	return fmt.Sprintf("%s is %q, not failed with a cause holding status 503", read, entry.State)
}

// attemptTime is the time read's entry in answer names, which must be RFC 3339 in UTC.
func attemptTime(t *testing.T, answer healthzAnswer, read githubreads.Read) time.Time {
	t.Helper()
	entry := answer.reads[string(read)]
	if entry.At == nil {
		t.Fatalf("%s names no time: %s", read, answer.body)
	}
	at, err := time.Parse(time.RFC3339Nano, *entry.At)
	if err != nil || !strings.HasSuffix(*entry.At, "Z") {
		t.Fatalf("%s's at %q is not RFC 3339 in UTC (%v): %s", read, *entry.At, err, answer.body)
	}
	return at
}
