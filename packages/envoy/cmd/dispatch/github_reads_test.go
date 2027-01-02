package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const gitHubReadsSigningKey = "github-reads-signing-key"

func TestHealthzNamesAFailedGitHubReadAndItsCause(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	_, natsURL := testnats.Start(t)
	withoutApp := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, SigningKey: gitHubReadsSigningKey,
	})

	var failure atomic.Pointer[string]
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries" {
			if body := failure.Load(); body != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, *body)
				return
			}
			_, _ = io.WriteString(w, "[]")
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
	prefix := "GET " + github.URL + "/app/hook/deliveries?per_page=100: status 503: "
	pad := strings.Repeat("x", (1023-len(prefix))%3)
	body := pad + strings.Repeat("€", (4096-len(pad))/3)
	text := prefix + githubapp.ShownBody(body)
	if utf8.RuneStart(text[1024]) {
		t.Fatalf("byte 1,024 of the failure's text starts a character; want one straddling it")
	}
	failure.Store(&body)
	marker := " … (cut from " + strconv.Itoa(len(text)) + " bytes)"

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "100ms"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: gitHubReadsSigningKey, Env: env,
	})
	process.waitHealthy(t)

	failed := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		return failedOn503(answer, githubreads.WebhookRedelivery)
	})
	t.Logf("/healthz with the sweep failed: %d %s", failed.status, failed.body)
	if failed.status != http.StatusOK || !failed.OK {
		t.Fatalf("/healthz with a failed GitHub read = %d %s, want 200 with ok true", failed.status, failed.body)
	}
	failedAt := attemptTime(t, failed, githubreads.WebhookRedelivery)
	if strings.Contains(failed.body, github.URL) || strings.Contains(failed.body, "€") {
		t.Errorf("/healthz gives words of the failure: %s", failed.body)
	}
	cause := process.failedReadLogged(t, githubreads.WebhookRedelivery)
	if len(cause) > githubreads.CauseLimit || !utf8.ValidString(cause) || !strings.HasPrefix(cause, prefix) || !strings.HasSuffix(cause, marker) {
		t.Fatalf("cause %q is %d bytes, valid UTF-8 %t; want at most %d bytes of valid UTF-8 starting %q and ending %q",
			cause, len(cause), utf8.ValidString(cause), githubreads.CauseLimit, prefix, marker)
	}
	for _, read := range []githubreads.Read{githubreads.ArchitectureImport, githubreads.DeliveryReconcile} {
		if entry := failed.reads[string(read)]; entry.State != "no_attempt" || entry.At != nil || entry.Cause != nil {
			t.Errorf("%s of a read that sent nothing is not no_attempt with at and cause null: %s", read, failed.body)
		}
	}
	if entry := failed.reads[string(githubreads.CIReconcile)]; entry.State != "off" {
		t.Errorf("%s, which is disabled in event serving, is not off: %s", githubreads.CIReconcile, failed.body)
	}

	failure.Store(nil)
	succeeded := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		entry := answer.reads[string(githubreads.WebhookRedelivery)]
		if entry.State != "succeeded" || entry.At == nil || entry.Cause != nil {
			return fmt.Sprintf("%s is %q, not succeeded with cause null", githubreads.WebhookRedelivery, entry.State)
		}
		if at, err := time.Parse(time.RFC3339Nano, *entry.At); err != nil || !at.After(failedAt) {
			return fmt.Sprintf("%s succeeded at %s, not after the failed attempt at %s", githubreads.WebhookRedelivery, *entry.At, failedAt.Format(time.RFC3339Nano))
		}
		return ""
	})
	t.Logf("/healthz with the sweep succeeded: %d %s", succeeded.status, succeeded.body)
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

func TestHealthzNamesEachGitHubReadThroughTheServersWiring(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	seedDeliverySettings(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('ARCH', 'ARCH', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}');
	`); err != nil {
		t.Fatalf("seed the architecture source: %v", err)
	}
	_, natsURL := testnats.Start(t)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"message":"Service Unavailable"}`)
	}})

	env := githubAppEnv(t, github.URL)
	env["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "1s"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)

	var check string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_constraintdef(c.oid) from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and c.conkey = array[a.attnum]
		where c.conrelid = 'github_read_attempts'::regclass and c.contype = 'c' and a.attname = 'read'`).Scan(&check); err != nil {
		t.Fatalf("read the check on the reads the attempts table records: %v", err)
	}
	var reads []string
	for _, match := range regexp.MustCompile(`'([^']+)'::text`).FindAllStringSubmatch(check, -1) {
		reads = append(reads, match[1])
	}
	if len(reads) == 0 {
		t.Fatalf("the check on the attempts table's read names no read: %s", check)
	}
	slices.Sort(reads)
	answer := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		if named := slices.Sorted(maps.Keys(answer.reads)); !slices.Equal(named, reads) {
			return fmt.Sprintf("/healthz names the GitHub reads %q, want the %q the attempts table records", named, reads)
		}
		var missing []string
		for _, name := range reads {
			read := githubreads.Read(name)
			if read == githubreads.CIReconcile {
				if entry := answer.reads[string(read)]; entry.State != "off" {
					missing = append(missing, fmt.Sprintf("%s is %q, not off", read, entry.State))
				}
				continue
			}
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
	source := logLine("dispatch architecture: read a source", "repo", "acme/arch")
	process.awaitLoggedLine(t, source)
	process.awaitLinesQueuedSoFar(t)
	lines := process.linesMatching(source)
	// GitHub answers every request 503, so the read records a failure on the source's row: stored is
	// true, and answered is false, since GitHub gave the read no answer.
	var read struct {
		Project  string `json:"project"`
		Requests int    `json:"github_requests"`
		Stored   bool   `json:"stored"`
		Answered *bool  `json:"answered"`
	}
	if len(lines) == 0 || json.Unmarshal([]byte(lines[0].Raw), &read) != nil || read.Project != "ARCH" || read.Requests != 1 || !read.Stored || read.Answered == nil || *read.Answered {
		t.Fatalf("Dispatch logged %v for the architecture read; want a structured read line for ARCH with one GitHub request that GitHub did not answer and a recorded failure", rawLines(lines))
	}
	names := map[githubreads.Read][]string{
		githubreads.WebhookRedelivery:  {"/app/hook/deliveries"},
		githubreads.ArchitectureImport: {"acme/arch", "/app/installations/1/access_tokens"},
		githubreads.DeliveryReconcile:  {"acme/deploy", "/app/installations"},
	}
	for read, want := range names {
		cause := process.failedReadLogged(t, read)
		if !slices.ContainsFunc(want, func(name string) bool { return strings.Contains(strings.ToLower(cause), strings.ToLower(name)) }) {
			t.Errorf("%s's cause names no request of its own loop, want one naming any of %q: %s", read, want, cause)
		}
	}
}

type healthzAnswer struct {
	status      int
	body        string
	OK          bool            `json:"ok"`
	Commit      *string         `json:"commit"`
	FleetCommit *string         `json:"fleet_commit"`
	GitHub      json.RawMessage `json:"github"`
	reads       map[string]gitHubReadAnswer
}

type gitHubReadAnswer struct {
	State string  `json:"state"`
	At    *string `json:"at"`
	Cause *string `json:"cause"`
}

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

func failedOn503(answer healthzAnswer, read githubreads.Read) string {
	entry := answer.reads[string(read)]
	if entry.State == "failed" && entry.Cause != nil && *entry.Cause == (githubreads.Failure{Kind: githubreads.NoAnswer}).Public() {
		return ""
	}
	return fmt.Sprintf("%s is %q, not failed for want of an answer", read, entry.State)
}

func (p *dispatchProcess) failedReadLogged(t *testing.T, read githubreads.Read) (cause string) {
	t.Helper()
	failed := logLine("dispatch: a GitHub read failed", "read", string(read), "kind", string(githubreads.NoAnswer))
	p.awaitLoggedLine(t, failed)
	line := p.linesMatching(failed)[0]
	cause, held := line.Field("cause")
	if !held {
		t.Fatalf("the log's line of the failed %s holds no cause: %s", read, line.Raw)
	}
	return cause
}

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
