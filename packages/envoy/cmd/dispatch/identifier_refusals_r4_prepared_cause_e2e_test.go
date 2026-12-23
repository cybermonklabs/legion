//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	for _, family := range []githubreads.Read{
		githubreads.DeliveryReconcile,
		githubreads.ArchitectureImport,
		githubreads.CIReconcile,
		githubreads.WebhookRedelivery,
	} {
		for _, branch := range []string{"short", "cut"} {
			registerR4Case(r4Case{
				Name:  "cause/" + string(family) + "/" + branch,
				PRow:  "P09",
				DRows: []string{"D18", "D38"},
				Run: func(t *testing.T, h *identifierRefusalsHarness) {
					r4PreparedRunCause(t, h, family, branch)
				},
			})
		}
	}
	for _, kind := range []string{"held-last-try", "recovered-retry", "shutdown"} {
		registerR4Case(r4Case{
			Name:  "cause/delivery_reconcile/" + kind,
			PRow:  "P09",
			DRows: []string{"D18", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) {
				r4PreparedRunCauseRetry(t, h, kind)
			},
		})
	}
	for _, family := range []githubreads.Read{githubreads.ArchitectureImport, githubreads.CIReconcile, githubreads.WebhookRedelivery} {
		registerR4Case(r4Case{
			Name:  "cause/" + string(family) + "/shutdown",
			PRow:  "P09",
			DRows: []string{"D18", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) {
				r4PreparedRunCauseShutdown(t, h, family)
			},
		})
	}
}

type r4PreparedCauseBodyMode string

const (
	r4PreparedCauseShortLoneCR    r4PreparedCauseBodyMode = "short-lone-cr"
	r4PreparedCauseShortPlain     r4PreparedCauseBodyMode = "short-ordinary"
	r4PreparedCauseShortLF        r4PreparedCauseBodyMode = "short-lf"
	r4PreparedCauseShortCRLF      r4PreparedCauseBodyMode = "short-crlf"
	r4PreparedCauseShortMixed     r4PreparedCauseBodyMode = "short-mixed"
	r4PreparedCauseShortLiteral   r4PreparedCauseBodyMode = "short-literal"
	r4PreparedCauseShortNULLoneCR r4PreparedCauseBodyMode = "short-nul-lone-cr"
	r4PreparedCauseShortNUL       r4PreparedCauseBodyMode = "short-nul"
	r4PreparedCauseCutCRLF        r4PreparedCauseBodyMode = "cut-crlf"
	r4PreparedCauseCutClean       r4PreparedCauseBodyMode = "cut-clean"
)

// r4PreparedCauseLogToken is a part of each mode's response body that the loop's log line of the
// returned error holds as slog's text handler quotes it.
var r4PreparedCauseLogToken = map[r4PreparedCauseBodyMode]string{
	r4PreparedCauseShortLoneCR:    "R4P09CAUSEA",
	r4PreparedCauseShortPlain:     "R4P09PLAINA",
	r4PreparedCauseShortLF:        "R4P09LFA",
	r4PreparedCauseShortCRLF:      "R4P09CRLFA",
	r4PreparedCauseShortMixed:     "R4P09MIXA",
	r4PreparedCauseShortLiteral:   "R4P09LITA",
	r4PreparedCauseShortNULLoneCR: "R4P09NULA",
	r4PreparedCauseShortNUL:       "R4P09NULD",
	r4PreparedCauseCutCRLF:        `€\r\n€`,
	r4PreparedCauseCutClean:       "€XY€",
}

// r4PreparedCauseLogMessage is each loop's own log message for the read it gave up on; a token
// alone also matches other lines that carry the stand-in's answer, such as the rate reading's.
var r4PreparedCauseLogMessage = map[githubreads.Read]string{
	githubreads.WebhookRedelivery:  `msg="webhook redelivery sweep failed"`,
	githubreads.DeliveryReconcile:  `msg="dispatch delivery: GitHub App permission check"`,
	githubreads.ArchitectureImport: `msg="dispatch architecture: sync failed"`,
	githubreads.CIReconcile:        `msg="ci reconcile did not read a head"`,
}

// r4PreparedProducerLines is every line of output whose level and message keep takes, in the order
// the process wrote them, each as slog's text or JSON handler wrote it.
func r4PreparedProducerLines(output string, keep func(level, msg string) bool) []string {
	var lines []string
	for line := range strings.Lines(output) {
		line = strings.TrimRight(line, "\n")
		for _, entry := range parseR4LogEntries([]string{line}, identifierTimeWindow{}) {
			level, _ := entry.Attrs["level"].(string)
			msg, _ := entry.Attrs["msg"].(string)
			if keep(level, msg) {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

func r4PreparedFailureLevel(level string) bool {
	return level == "WARN" || level == "ERROR"
}

// r4PreparedGitHubReadLogged reports whether a line is one a read of GitHub writes at a failure
// whichever loop runs it: the GitHub client's (githubapp's rate limit reads and records) and the
// record of the read's attempt (githubreads.Finish).
func r4PreparedGitHubReadLogged(level, msg string) bool {
	return r4PreparedFailureLevel(level) && (strings.HasPrefix(msg, "dispatch githubapp: ") ||
		strings.HasPrefix(msg, "dispatch: the newest attempt of a GitHub read was not recorded"))
}

// r4PreparedCauseRejectedWrite is the line delivery's pass logs where the database refuses its
// write of last_error (delivery's Reconcile.fail). B's write of a diagnostic holding NUL or invalid
// UTF-8 is refused, and H's, which H makes storable before it writes it (P10), is stored, so it is
// a stream of its own.
const r4PreparedCauseRejectedWrite = "dispatch delivery: record reconcile error"

// r4PreparedCauseLogged is, for each loop, whether a line is one its pass writes: every line of the
// architecture importer and of the redelivery sweep, the failure lines of the delivery reconcile
// and of the CI reconcile, and a GitHub read's own failure lines. A pass of a loop logs nothing
// else that carries what GitHub answered.
var r4PreparedCauseLogged = map[githubreads.Read]func(level, msg string) bool{
	githubreads.WebhookRedelivery: func(level, msg string) bool {
		return strings.HasPrefix(msg, "webhook redelivery ") || r4PreparedGitHubReadLogged(level, msg)
	},
	githubreads.DeliveryReconcile: func(level, msg string) bool {
		return r4PreparedFailureLevel(level) && strings.HasPrefix(msg, "dispatch delivery: ") && msg != r4PreparedCauseRejectedWrite ||
			r4PreparedGitHubReadLogged(level, msg)
	},
	githubreads.ArchitectureImport: func(level, msg string) bool {
		return r4PreparedArchLogged(level, msg) || r4PreparedGitHubReadLogged(level, msg)
	},
	githubreads.CIReconcile: func(level, msg string) bool {
		return r4PreparedFailureLevel(level) && strings.HasPrefix(msg, "ci reconcile ") || r4PreparedGitHubReadLogged(level, msg)
	},
}

// r4PreparedObserveCauseLog adds to obs, under prefix, every line process wrote that family's loop
// writes, a scheduled architecture pass's own lines in the loop stream's scheduled-pass stream
// (r4PreparedObserveProcessLog), and every refused write of last_error in a stream of its own.
func r4PreparedObserveCauseLog(obs *r4Observation, prefix string, process *dispatchProcess, family githubreads.Read) {
	output := process.Output.String()
	r4PreparedObserveProcessLog(obs, prefix+"loop-log", output, r4PreparedCauseLogged[family])
	if family == githubreads.DeliveryReconcile {
		r4PreparedObserveLog(obs, prefix+"rejected-write", r4PreparedProducerLines(output, func(_, msg string) bool { return msg == r4PreparedCauseRejectedWrite }))
	}
}

// r4PreparedCauseLease is the lease each loop's pass runs under (architecture's, delivery's,
// cireconcile's and redeliver's own constants).
var r4PreparedCauseLease = map[githubreads.Read]string{
	githubreads.WebhookRedelivery:  "webhook-redelivery",
	githubreads.DeliveryReconcile:  r4PreparedDeliveryLease,
	githubreads.ArchitectureImport: "architecture-import",
	githubreads.CIReconcile:        "ci-reconcile",
}

// r4PreparedCauseAtStart is the setting that has a loop run a pass as its process starts; the
// redelivery sweep runs one at start whatever its settings (redeliver's Sweeper.run).
var r4PreparedCauseAtStart = map[githubreads.Read]string{
	githubreads.DeliveryReconcile:  "DISPATCH_TEST_RECONCILE_AT_START",
	githubreads.ArchitectureImport: "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START",
	githubreads.CIReconcile:        "DISPATCH_TEST_CI_RECONCILE_AT_START",
}

// r4PreparedCauseRestart adds to obs, under prefix, the lines family's loop wrote in the stack's
// process, and starts the process again so the loop runs one pass as it starts. A pass records its
// lease period served, and a pass at start skips a served period without reading GitHub, so the
// served period is forgotten first. The stack holds the loop's lease meanwhile (holdIdleDuties), so
// no tick of the stopped process serves that period again, and gives it to the launched process
// only once the stopped one has exited (restartForPass). It answers the pass's R4 window, opened
// once the period is forgotten, for the case to close once the stack holds the lease again
// (takeLeaseBack).
func r4PreparedCauseRestart(t *testing.T, obs *r4Observation, prefix string, stack *r4PreparedStack, family githubreads.Read) *identifierR4Window {
	t.Helper()
	r4PreparedObserveCauseLog(obs, prefix, stack.Process, family)
	stack.forgetServedPeriod(t, r4PreparedCauseLease[family])
	var env map[string]string
	if setting := r4PreparedCauseAtStart[family]; setting != "" {
		env = map[string]string{setting: "1"}
	}
	window := beginR4Window(t, stack.Pool, stack.Role+" "+string(family)+" pass")
	stack.restartForPass(t, r4PreparedCauseLease[family], env)
	return window
}

// r4PreparedAwaitCauseLine waits until the stack's process has written family's line holding
// mode's token: a pass logs it before it records its attempt, and the line reaches the harness
// through the process's pipe. The reading names the process and its loop's lease lines.
func r4PreparedAwaitCauseLine(t *testing.T, stack *r4PreparedStack, family githubreads.Read, mode r4PreparedCauseBodyMode) {
	t.Helper()
	r4PreparedPoll(t, fmt.Sprintf("%s %s line of mode %s", stack.Role, family, mode), r4PreparedWait, func() (string, bool) {
		reading := fmt.Sprintf("no line in pid %d (%s)", stack.Process.Cmd.Process.Pid, r4LeaseLines(stack.Process.Output.String(), r4PreparedCauseLease[family]))
		return reading, r4PreparedLogCount(stack, "level=", r4PreparedCauseLogMessage[family], r4PreparedCauseLogToken[mode]) > 0
	})
}

// r4PreparedCausePassIn is the evidence that output, the whole log of the process a restart
// launched for family's pass, is the log of the process launched inside window, the pass's R4
// window: its registration, and, where token is set, its first line of family's pass holding token
// both fall in the window. It fails naming what falls outside.
func r4PreparedCausePassIn(output string, family githubreads.Read, token string, window identifierTimeWindow) (string, error) {
	start := window.Start.Truncate(time.Millisecond)
	in := func(at time.Time) bool { return !at.IsZero() && !at.Before(start) && !at.After(window.End) }
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }
	span := stamp(window.Start) + ".." + stamp(window.End)
	process := identifierStackProcessOf(output)
	if process.Instance == "" || !in(process.Registered) {
		return "", fmt.Errorf("the process (instance %q) registered at %s, outside the pass's window %s", process.Instance, stamp(process.Registered), span)
	}
	evidence := fmt.Sprintf("instance=%s registered=%s window=%s %s", process.Instance, stamp(process.Registered), span, r4LeaseLines(output, r4PreparedCauseLease[family]))
	if token == "" {
		return evidence, nil
	}
	for line := range strings.Lines(output) {
		if !holdsAll(line, "level=", r4PreparedCauseLogMessage[family], token) {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, parseSlogTextLine(line)["time"])
		if !in(at) {
			return "", fmt.Errorf("the process (instance %s) wrote its %s line at %s, outside the pass's window %s", process.Instance, family, stamp(at), span)
		}
		return evidence + " line_at=" + stamp(at), nil
	}
	return "", fmt.Errorf("the process (instance %s) wrote no %s line holding the pass's token", process.Instance, family)
}

// r4PreparedLogCausePass logs which process ran family's pass and the window it ran in
// (r4PreparedCausePassIn), and fails where its log is not that window's.
func r4PreparedLogCausePass(t *testing.T, s *r4PreparedStack, family githubreads.Read, pass, token string, window identifierTimeWindow) {
	t.Helper()
	evidence, err := r4PreparedCausePassIn(s.Process.Output.String(), family, token, window)
	if err != nil {
		t.Errorf("%s %s %s pass (pid %d): %v", s.Role, family, pass, s.Process.Cmd.Process.Pid, err)
		return
	}
	t.Logf("cause-pass: role=%s case=%s family=%s pass=%s pid=%d %s", s.Role, t.Name(), family, pass, s.Process.Cmd.Process.Pid, evidence)
}

type r4PreparedCauseGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	mode   r4PreparedCauseBodyMode
	raws   map[string]string
	// block, when set, holds every request whose path begins with it until its sender gives it
	// up, and signals blocked, so a case can stop a process while one loop's read is in flight.
	block    string
	blocked  chan struct{}
	released chan struct{}
}

func r4PreparedNewCauseGitHub(t *testing.T, mode r4PreparedCauseBodyMode) *r4PreparedCauseGitHub {
	t.Helper()
	g := &r4PreparedCauseGitHub{
		mode:     mode,
		raws:     map[string]string{},
		blocked:  make(chan struct{}, 1),
		released: make(chan struct{}),
	}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		block := g.block
		g.mu.Unlock()
		if block != "" && strings.HasPrefix(r.URL.Path, block) {
			select {
			case g.blocked <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-g.released:
			}
			return
		}
		target := "http://" + r.Host + r.URL.RequestURI()
		prefix := r.Method + " " + githubapp.ShownBody(target) + ": status 503: "
		g.mu.Lock()
		current := g.mode
		body := r4PreparedBuildCauseBody(t, prefix, current)
		raw := r4PreparedLegacyCause(prefix + githubapp.ShownBody(body))
		g.raws[raw] = target
		g.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, body)
	}})
	// A stopped process's connection can outlive it, and the server's close waits for every
	// handler to return.
	t.Cleanup(func() { close(g.released) })
	return g
}

// setBlock sets the path prefix whose requests are held, "" for none, and forgets an earlier
// signal.
func (g *r4PreparedCauseGitHub) setBlock(prefix string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.block = prefix
	select {
	case <-g.blocked:
	default:
	}
}

func (g *r4PreparedCauseGitHub) setMode(mode r4PreparedCauseBodyMode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mode = mode
	g.raws = map[string]string{}
}

func (g *r4PreparedCauseGitHub) matchesRawOrPrepared(cause string) (raw string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for candidate := range g.raws {
		if cause == candidate || cause == r4PreparedLineFeeds(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// r4PreparedLegacyCause reproduces B's pre-enforcement githubreads.Cause so the stand-in can place
// a CRLF pair across byte 1,024 without depending on H's runtime Cause implementation.
func r4PreparedLegacyCause(value string) string {
	value = text.StorableReplacement(value)
	if len(value) <= githubreads.CauseLimit {
		return value
	}
	marker := " … (cut from " + strconv.Itoa(len(value)) + " bytes)"
	head, _ := text.HeadBytes(value, githubreads.CauseLimit-len(marker))
	return head + marker
}

func r4PreparedBuildCauseBody(t *testing.T, prefix string, mode r4PreparedCauseBodyMode) string {
	t.Helper()
	switch mode {
	case r4PreparedCauseShortLoneCR:
		return "R4P09CAUSEA\rR4P09CAUSEB"
	case r4PreparedCauseShortPlain:
		return "R4P09PLAINA-clean-R4P09PLAINB"
	case r4PreparedCauseShortLF:
		return "R4P09LFA\nR4P09LFB"
	case r4PreparedCauseShortCRLF:
		return "R4P09CRLFA\r\nR4P09CRLFB"
	case r4PreparedCauseShortMixed:
		return "R4P09MIXA\r\r\nR4P09MIXB"
	case r4PreparedCauseShortLiteral:
		return `R4P09LITA\rR4P09LITB`
	case r4PreparedCauseShortNULLoneCR:
		return "R4P09NULA\x00\xffR4P09NULB\rR4P09NULC"
	case r4PreparedCauseShortNUL:
		return "R4P09NULD\x00\xffR4P09NULE"
	case r4PreparedCauseCutCRLF, r4PreparedCauseCutClean:
		sep := "\r\n"
		if mode == r4PreparedCauseCutClean {
			sep = "XY"
		}
		for euros := 200; euros <= 360; euros++ {
			for pad := range 6 {
				head := strings.Repeat("a", pad) + strings.Repeat("€", euros)
				body := head + sep + strings.Repeat("€", 100)
				full := prefix + githubapp.ShownBody(body)
				cut := r4PreparedLegacyCause(full)
				marker := " … (cut from " + strconv.Itoa(len(full)) + " bytes)"
				if !strings.HasSuffix(cut, marker) {
					continue
				}
				kept := strings.TrimSuffix(cut, marker)
				if mode == r4PreparedCauseCutCRLF {
					if strings.HasSuffix(kept, "\r") && !strings.HasSuffix(kept, "\r\n") && strings.HasPrefix(full[len(kept):], "\n") {
						return body
					}
				} else if strings.HasSuffix(kept, "X") && strings.HasPrefix(full[len(kept):], "Y") {
					return body
				}
			}
		}
		t.Fatalf("could not place %s across the %d-byte cause cut for prefix len=%d", mode, githubreads.CauseLimit, len(prefix))
	}
	t.Fatalf("unknown cause body mode %q", mode)
	return ""
}

func r4PreparedSeedCauseFamily(t *testing.T, s *r4PreparedStack, family githubreads.Read) {
	t.Helper()
	ctx := context.Background()
	switch family {
	case githubreads.WebhookRedelivery:
	case githubreads.DeliveryReconcile:
		if _, err := s.Pool.Exec(ctx, `
			insert into delivery_settings (
				singleton, deploy_repo, deploy_workflow_path, production_job_names,
				pr_checks_workflow_path, population_authors, excluded_repos, updated_by
			) values (
				true, 'acme/deploy', '.github/workflows/deploy.yaml', array['production'],
				'.github/workflows/pr.yaml', '{}', '{}', '{"kind":"user","id":"ada@example.test"}'
			)
			on conflict (singleton) do nothing
		`); err != nil {
			t.Fatalf("%s seed delivery_settings: %v", s.Role, err)
		}
	case githubreads.ArchitectureImport:
		// The project's project_rank_orders row is the one every release's create inserts
		// (r4PreparedSeedArchSource).
		if _, err := s.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('R4ARCH', 'R4ARCH', 'ada@example.test')
			on conflict (key) do nothing;
			insert into project_rank_orders (project_key) values ('R4ARCH') on conflict do nothing;
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('R4ARCH', 'acme/r4arch', 'main', 1, '{"kind":"session","id":"0195d1a0-3242-7000-8000-00000000e2e1"}')
			on conflict do nothing;
		`); err != nil {
			t.Fatalf("%s seed architecture_sources: %v", s.Role, err)
		}
		r4PreparedAwaitRankCutover(t, s)
	case githubreads.CIReconcile:
		makeCIStateBucket(t, s.NATSURL)
		if identifierRunsWarning(s.harness) && s.Input.DispatchCommit == s.harness.Inputs.Warning.DispatchCommit {
			r4PreparedSeedWarningCIHead(t, s)
		} else {
			seedCIReconcileHead(t, s.storeOf(t))
		}
	default:
		t.Fatalf("unknown read family %q", family)
	}
}

// r4PreparedSeedWarningCIHead stores seedCIReconcileHead's head row on W's database as W's own
// delivery.UpsertPullRequestHead writes a first row (6cece6d2, delivery/pull_request_heads.go
// upsertHeadQuery), since W's pull_request_heads has no attribution_complete column for the
// helper's write. With no delivery in its context the write claims no effect, an open head records
// no attribution event and seeds no branch, and its link-read unpark finds no parked read, so the
// row is its whole effect; attribution_rule is W's AttributionRuleVersion (delivery/attribution.go).
func r4PreparedSeedWarningCIHead(t *testing.T, s *r4PreparedStack) {
	t.Helper()
	eventAt, read := time.Now().Add(-time.Hour), time.Now()
	if _, err := s.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at)
		values ($1, 7, $2, 'topic', 'main', 'open', null, 'none', 'the work', $3, $4, $5, 12, '', null)`,
		ciReconcileRepository, ciReconcileHeadSHA, "https://github.com/"+ciReconcileRepository+"/pull/7", eventAt, read); err != nil {
		t.Fatalf("%s store the head row of %s#7 as W writes it: %v", s.Role, ciReconcileRepository, err)
	}
}

// r4PreparedCauseEnv gives family's loop an interval no case outlasts. The architecture importer,
// whose five minutes no setting changes, and the delivery reconcile still tick first at any moment
// within one interval of their process's start (duty.RunJittered), so the stack holds the loop's
// lease in every process (holdIdleDuties) but for the pass a restart runs at start
// (r4PreparedCauseRestart), which is then the loop's one pass in the case.
func r4PreparedCauseEnv(t *testing.T, family githubreads.Read) map[string]string {
	t.Helper()
	env := map[string]string{"DISPATCH_TEST_HOOKS": "1"}
	switch family {
	case githubreads.WebhookRedelivery:
		env["DISPATCH_TEST_REDELIVERY_INTERVAL"] = "1h"
	case githubreads.DeliveryReconcile:
		env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1h"
	case githubreads.CIReconcile:
		env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1h"
		env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	}
	return env
}

// r4PreparedAwaitCause waits until family's attempt row, written after after, holds a cause from the
// current mode and s's GET /healthz names that cause as the read's failure, and answers both, the
// raw text the cause came from, the attempt's time, and that /healthz answer with when it ended.
func r4PreparedAwaitCause(t *testing.T, s *r4PreparedStack, gh *r4PreparedCauseGitHub, family githubreads.Read, after time.Time) (dbCause, healthCause, matchedRaw string, recordedAt time.Time, healthz httpAnswer, healthzEnd time.Time) {
	t.Helper()
	ctx := context.Background()
	r4PreparedPoll(t, fmt.Sprintf("%s %s cause in DB and /healthz", s.Role, family), r4PreparedWait, func() (string, bool) {
		var succeeded bool
		var cause string
		var at time.Time
		err := s.Pool.QueryRow(ctx, `select at, succeeded, coalesce(cause, '') from github_read_attempts where read = $1`, string(family)).Scan(&at, &succeeded, &cause)
		if err != nil {
			return fmt.Sprintf("db err=%v", err), false
		}
		if succeeded || !at.After(after) {
			return fmt.Sprintf("db succeeded=%t at=%s want after %s", succeeded, at.UTC().Format(time.RFC3339Nano), after.UTC().Format(time.RFC3339Nano)), false
		}
		raw, ok := gh.matchesRawOrPrepared(cause)
		if !ok {
			return fmt.Sprintf("db cause not from current mode (%s)", r4PreparedShape(cause)), false
		}
		ans := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url("/healthz"), "", http.Header{}, "")
		end := time.Now()
		var read struct {
			GitHub map[string]struct {
				State string  `json:"state"`
				Cause *string `json:"cause"`
			} `json:"github"`
		}
		if err := json.Unmarshal(ans.body, &read); err != nil {
			return fmt.Sprintf("healthz status=%d decode: %v", ans.status, err), false
		}
		entry, exists := read.GitHub[string(family)]
		if !exists || entry.State != "failed" || entry.Cause == nil {
			return fmt.Sprintf("healthz %s state=%q", family, entry.State), false
		}
		if *entry.Cause != cause {
			return fmt.Sprintf("healthz cause sha=%s != db cause sha=%s", r4PreparedDigest(*entry.Cause), r4PreparedDigest(cause)), false
		}
		dbCause, healthCause, matchedRaw, recordedAt, healthz, healthzEnd = cause, *entry.Cause, raw, at, ans, end
		return "", true
	})
	return dbCause, healthCause, matchedRaw, recordedAt, healthz, healthzEnd
}

// r4PreparedCausePrepared names the modes whose recorded cause carries a lone CR on B.
func r4PreparedCausePrepared(mode r4PreparedCauseBodyMode) bool {
	switch mode {
	case r4PreparedCauseShortLoneCR, r4PreparedCauseShortMixed, r4PreparedCauseShortNULLoneCR, r4PreparedCauseCutCRLF:
		return true
	}
	return false
}

// r4PreparedCauseCopies is the permissions of each copy, in left's windows, of the cause left
// stored for one mode, which table observed at key once r4PreparedAwaitCause matched it to the
// stand-in's prepared body: the failed pass's rows in its own window (the read's attempt, a
// source's or the delivery settings' last_error, a sync_failed event's error) and their images the
// next window found before it, with each as the source of its notification's copy
// (r4AddEffectCopies). At each, B's value must be B's stored cause and H's value H's stored cause,
// which must be B's with its lone CRs written as LF; any other value fails.
func r4PreparedCauseCopies(left, right r4Observation, table, key string) ([]r4TablePermission, []r4EffectCopySource) {
	stored := func(obs r4Observation) string {
		for _, row := range obs.Tables[table] {
			if row.Key == key {
				cause, _ := row.Columns["cause"].(string)
				return cause
			}
		}
		return ""
	}
	bStored, hStored := stored(left), stored(right)
	transform := func(bVal string) (string, error) {
		if bVal != bStored {
			return "", fmt.Errorf("B's value is not B's stored cause of %s (b_sha=%s)", table, sha256HexString(bVal)[:16])
		}
		if want, err := computeR4Expected(r4PermittedTransform{Kind: r4TransformLoneCRToLF}, bStored); err != nil || want != hStored {
			return "", fmt.Errorf("H's stored cause of %s is not B's with its lone CRs written as LF (h_sha=%s)", table, sha256HexString(hStored)[:16])
		}
		return hStored, nil
	}
	var permissions []r4TablePermission
	var sources []r4EffectCopySource
	for _, permit := range r4PreparedPermitCopies("P09-cause", &left, bStored) {
		if permit.Location.Kind != r4LocTableColumn || permit.Location.Answer == "" {
			continue
		}
		permissions = append(permissions, r4TablePermission{RuleID: permit.RuleID, Location: permit.Location, Check: r4NativeExactStringPerm(permit.RuleID, "", transform).Check})
		sources = append(sources, r4EffectCopySource{RuleID: permit.RuleID, Stored: permit.Location, Transform: transform})
	}
	return permissions, sources
}

// r4PreparedPassCopies is the permissions of each copy, in left's windows, of the text left stored
// at column of table's row key, as the case observed it after its pass, which prints that pass's
// times: rule's lone CRs written as LF. The window's binding of a text that prints its pass's
// times (identifierFragmentBinding) hands a permission B's copy with each time put for H's; that
// must be B's stored text with H's times put, H's copy must be H's stored text, and H's text must be
// B's with its lone CRs written as LF; any other value fails.
func r4PreparedPassCopies(left, right r4Observation, rule, table, key, column string) []r4TablePermission {
	stored := func(obs r4Observation) string {
		for _, row := range obs.Tables[table] {
			if row.Key == key {
				text, _ := row.Columns[column].(string)
				return text
			}
		}
		return ""
	}
	bStored, hStored := stored(left), stored(right)
	check := func(lv, rv any) error {
		bound, _ := lv.(string)
		h, _ := rv.(string)
		want, err := identifierFragmentBoundsReplaced(bStored, hStored)
		switch {
		case err != nil:
			return err
		case h != hStored:
			return fmt.Errorf("H's copy is not H's stored %s.%s", table, column)
		case bound != want:
			return fmt.Errorf("B's copy is not B's stored %s.%s", table, column)
		}
		if lf, err := computeR4Expected(r4PermittedTransform{Kind: r4TransformLoneCRToLF}, bound); err != nil || lf != h {
			return fmt.Errorf("H's %s.%s is not B's with its lone CRs written as LF", table, column)
		}
		return nil
	}
	var permissions []r4TablePermission
	for _, permit := range r4PreparedPermitCopies(rule, &left, bStored) {
		if permit.Location.Kind == r4LocTableColumn && permit.Location.Answer != "" {
			permissions = append(permissions, r4TablePermission{RuleID: rule, Location: permit.Location, Check: check})
		}
	}
	return permissions
}

func r4PreparedRunCause(t *testing.T, h *identifierRefusalsHarness, family githubreads.Read, branch string) {
	roles := r4PreparedRolesOf(h)
	expectsRaw := r4ExpectsRaw(h)
	modes := []r4PreparedCauseBodyMode{
		r4PreparedCauseShortLoneCR,
		r4PreparedCauseShortPlain,
		r4PreparedCauseShortLF,
		r4PreparedCauseShortCRLF,
		r4PreparedCauseShortMixed,
		r4PreparedCauseShortLiteral,
		r4PreparedCauseShortNULLoneCR,
		r4PreparedCauseShortNUL,
	}
	if branch == "cut" {
		modes = []r4PreparedCauseBodyMode{r4PreparedCauseCutCRLF, r4PreparedCauseCutClean}
	}
	key := "read=" + string(family)
	cursorAt := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)

	gh := r4PreparedNewCauseGitHub(t, modes[0])
	// collectRole answers, for the delivery reconcile, the modes whose pass stored its last_error;
	// for the head it records too each such pass's diagnostic, which the pass's window is held to
	// where B's database refused the write (r4PreparedNewlyStoredDiagnostic).
	diagnostics := map[r4PreparedCauseBodyMode]r4PreparedStoredDiagnostic{}
	var collectRole func(role r4PreparedRole, obs *r4Observation, runModes []r4PreparedCauseBodyMode) map[r4PreparedCauseBodyMode]bool
	collectRole = func(role r4PreparedRole, obs *r4Observation, runModes []r4PreparedCauseBodyMode) map[r4PreparedCauseBodyMode]bool {
		if family == githubreads.CIReconcile && len(runModes) > 1 {
			// A head whose read failed is held back from the next passes, so a later mode on the
			// same stack is never read; each mode gets a stack of its own.
			out := map[r4PreparedCauseBodyMode]bool{}
			for _, mode := range runModes {
				maps.Copy(out, collectRole(role, obs, []r4PreparedCauseBodyMode{mode}))
			}
			return out
		}
		gh.setMode(runModes[0])
		stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{
			GitHubURL: gh.server.URL,
			Env:       r4PreparedCauseEnv(t, family),
			Label:     string(family) + "-" + branch,
			NoNATS:    family == githubreads.WebhookRedelivery,
		})
		defer stack.stop(t)
		r4PreparedSeedCauseFamily(t, stack, family)
		// Each mode's pass runs in a process of its own, started once the mode is set, and that
		// process's lines are taken as the next one starts. The process that boots runs no pass:
		// the stack holds the loop's lease but for the pass each restart gives it to.
		outgoing := string(runModes[0]) + "|boot|"
		var observeCursor func(string)
		var window *identifierR4Window
		if family == githubreads.WebhookRedelivery {
			// The cursor's restart, with NATS, is the first mode's process: its sweep runs at
			// start.
			r4PreparedObserveCauseLog(obs, outgoing, stack.Process, family)
			observeCursor, window = r4PreparedSeedRedeliveryCursor(t, obs, stack, cursorAt)
		}
		written := map[r4PreparedCauseBodyMode]bool{}
		var prevAt time.Time
		for index, mode := range runModes {
			prior := r4PreparedCauseLastError(t, stack, family)
			if index > 0 || family != githubreads.WebhookRedelivery {
				gh.setMode(mode)
				window = r4PreparedCauseRestart(t, obs, outgoing, stack, family)
			}
			prefix := string(mode) + "|"
			outgoing = prefix
			dbCause, healthCause, raw, at, healthz, healthzEnd := r4PreparedAwaitCause(t, stack, gh, family, prevAt)
			prevAt = at
			r4PreparedAwaitCauseLine(t, stack, family, mode)
			stack.takeLeaseBack(t, r4PreparedCauseLease[family])
			delta := window.end(t)
			r4PreparedLogCausePass(t, stack, family, string(mode), r4PreparedCauseLogToken[mode], delta.Window)
			r4ObserveWindow(obs, prefix+"pass", delta)
			stored := r4PreparedCauseLastError(t, stack, family)
			if stored != nil && (prior == nil || *stored != *prior) {
				written[mode] = true
			}
			// In the rehearsal a last_error the head stores where B's database refused it is a kept
			// protection, so no head diagnostic is set aside.
			if stored != nil && role.Name == roles.Head.Name && !expectsRaw {
				_, failed := r4PreparedReconcileFailures(t, stack.Process)
				var previous any
				if prior != nil {
					previous = *prior
				}
				diagnostics[mode] = r4PreparedStoredDiagnostic{Raw: failed, Stored: *stored, Previous: previous}
			}
			if dbCause != healthCause {
				t.Errorf("%s %s (%s): /healthz cause differs from github_read_attempts.cause", role.Name, family, mode)
			}
			if len(dbCause) > githubreads.CauseLimit {
				t.Errorf("%s %s (%s): cause length %d exceeds %d", role.Name, family, mode, len(dbCause), githubreads.CauseLimit)
			}
			if branch == "cut" && !strings.Contains(dbCause, " … (cut from ") {
				t.Errorf("%s %s (%s): cut branch did not reach the truncation marker (%s)", role.Name, family, mode, r4PreparedShape(dbCause))
			}
			if mode == r4PreparedCauseShortNULLoneCR || mode == r4PreparedCauseShortNUL {
				if !utf8.ValidString(dbCause) || strings.IndexByte(dbCause, 0) >= 0 || !strings.Contains(dbCause, "\uFFFD\uFFFD") {
					t.Errorf("%s %s (%s): the cause did not keep Cause's storable replacement of NUL and invalid UTF-8 (%s)", role.Name, family, mode, r4PreparedShape(dbCause))
				}
			}
			if roles.Base == nil && role.Name == roles.Head.Name && dbCause != r4PreparedLineFeeds(raw) {
				t.Errorf("%s %s (%s): the cause is not the legacy bounded text with its lone CRs written as LF (%s)", role.Name, family, mode, r4PreparedShape(dbCause))
			}
			r4PreparedObserveRow(obs, prefix+"github_read_attempts", key, map[string]any{
				"at": at.UTC().Format(time.RFC3339Nano), "succeeded": false, "cause": dbCause,
			})
			// A later mode's pass rewrites the read's one attempt row before the source catalog is
			// read, so the stored at is recorded as r4PreparedAwaitCause read it.
			attempt := map[string]any{"read": string(family), "at": at.UTC().Format(time.RFC3339Nano)}
			r4PreparedRememberSource(obs, "table:"+prefix+"github_read_attempts["+key+"].at", r4PreparedSource{
				Value:  attempt["at"],
				Source: r4PreparedSourceCatalog{"github_read_attempts": {attempt}}.identity("github_read_attempts", attempt) + ".at",
				Clock:  true,
			})
			r4PreparedObserveHealthzAnswer(t, obs, prefix+"healthz", stack, healthz, healthzEnd)
			if observeCursor != nil {
				wantPrefix := "list webhook deliveries since " + cursorAt.Add(-2*time.Minute).Format(time.RFC3339) + ": "
				lines := stack.Process.logLines("level=", r4PreparedCauseLogMessage[family], r4PreparedCauseLogToken[mode])
				if !strings.HasPrefix(parseSlogTextLine(lines[len(lines)-1])["error"], wantPrefix) {
					t.Errorf("%s %s (%s): the loop error does not use its captured cursor cutoff", role.Name, family, mode)
				}
			}
			r4PreparedEvidence(t, []string{"D18", "D38"}, fmt.Sprintf("role=%s family=%s mode=%s", role.Name, family, mode), r4PreparedShape(dbCause))
			if observeCursor != nil {
				observeCursor(prefix)
			}
			r4PreparedObserveSources(t, obs, stack)
		}
		r4PreparedObserveCauseLog(obs, outgoing, stack.Process, family)
		return written
	}

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = r4PreparedNewObservation(roles.Warning.Name)
		collectRole(*roles.Warning, wObs, modes)
	}
	if roles.Base != nil {
		bObs = r4PreparedNewObservation(roles.Base.Name)
		collectRole(*roles.Base, bObs, modes)
	}
	hObs := r4PreparedNewObservation(roles.Head.Name)
	hWritten := collectRole(roles.Head, hObs, modes)

	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	var permitted []r4PermittedTransform
	var copied []r4TablePermission
	var sources []r4EffectCopySource
	for _, mode := range modes {
		prefix := string(mode) + "|"
		if r4PreparedCausePrepared(mode) {
			permitted = append(permitted,
				r4PreparedLineFeedsAt("P09-cause", r4TableLocation(prefix+"github_read_attempts", key, "cause")),
				r4PreparedLineFeedsAt("P09-cause-healthz", r4JSONLocation(prefix+"healthz", "$.github."+string(family)+".cause")))
			permissions, copies := r4PreparedCauseCopies(*left, *hObs, prefix+"github_read_attempts", key)
			copied, sources = append(copied, permissions...), append(sources, copies...)
		}
		permitted = append(permitted, r4PreparedOtherCausesLineFeeds(*left, prefix+"healthz", family)...)
	}
	bToH := r4ComparisonConfig{Permitted: permitted, TablePermissions: copied}
	r4AddEffectCopies(t, &bToH, *left, *hObs, sources, r4EventPayloadError)
	passes := map[string]r4PreparedStoredDiagnostic{}
	for mode, d := range diagnostics {
		stream := string(mode) + "|rejected-write"
		d.LeftRejected, d.RightRejected = len(left.Logs[stream]) > 0, len(hObs.Logs[stream]) > 0
		passes["window:"+string(mode)+"|pass"] = d
	}
	head := r4PreparedWithoutNewlyStoredDiagnostics(t, left, hObs, passes)
	var wToB r4ComparisonConfig
	if bObs == nil {
		// Production mode runs no B: the head is compared with W, as H's contract expects W's
		// observation.
		if wObs != nil {
			wObs = r4PreparedCauseRejectedView(t, wObs, hObs, hWritten, modes)
		}
		r4PreparedCompare(t, fmt.Sprintf("cause/%s/%s", family, branch), wObs, nil, nil, head, wToB, bToH)
		return
	}
	baseline := bObs
	if !expectsRaw {
		baseline = r4PreparedCauseRejectedView(t, bObs, hObs, hWritten, modes)
	}
	r4PreparedCompareFor(t, h, fmt.Sprintf("cause/%s/%s", family, branch), wObs, bObs, baseline, head, wToB, bToH)
}

// r4PreparedCauseRejectedView is B's observation as H's contract expects it where the database
// refused B's write of a mode's last_error and stored H's, made storable before it was written
// (P10): B's line naming the refused write is left out of that mode's stream, and nothing else
// changes. Every other mode keeps it, so a refused write H logs too, or one H logs and B does not,
// still differs.
func r4PreparedCauseRejectedView(t *testing.T, b, h *r4Observation, hWritten map[r4PreparedCauseBodyMode]bool, modes []r4PreparedCauseBodyMode) *r4Observation {
	t.Helper()
	view := *b
	view.Logs = maps.Clone(b.Logs)
	for _, mode := range modes {
		stream := string(mode) + "|rejected-write"
		if len(b.Logs[stream]) == 1 && len(h.Logs[stream]) == 0 && hWritten[mode] {
			view.Logs[stream] = []r4LogEntry{}
			r4PreparedEvidence(t, []string{"D18", "D38"}, "mode="+string(mode), "B's refused write of last_error is left out of log:"+stream+": H stored its corrected last_error (P10)")
		}
	}
	return &view
}

// r4PreparedOtherCausesLineFeeds permits P09 at the cause of each GitHub read other than family
// that left's /healthz answer name reports holding a lone CR: the stand-in fails every read the
// stack's start and passes make, not only family's, so another read's stored cause can hold one in
// the same answer, and H writes it as LF there as in family's.
func r4PreparedOtherCausesLineFeeds(left r4Observation, answer string, family githubreads.Read) []r4PermittedTransform {
	body, err := decodeStrictJSON(left.Answers[answer].Body)
	if err != nil {
		return nil
	}
	reads, _ := identifierJSONPathValue(body, "$.github")
	members, _ := reads.(map[string]any)
	var out []r4PermittedTransform
	for _, read := range slices.Sorted(maps.Keys(members)) {
		if read == string(family) {
			continue
		}
		path := "$.github." + read + ".cause"
		cause, _ := identifierJSONPathValue(body, path)
		if text, ok := cause.(string); ok && r4StringHoldsLoneCR(text) {
			out = append(out, r4PreparedLineFeedsAt("P09-cause-healthz", r4JSONLocation(answer, path)))
		}
	}
	return out
}

// TestPreparedOtherCausesLineFeedsPermitEachLoneCRCause holds the P09 permissions at a /healthz's
// other reads (r4PreparedOtherCausesLineFeeds): they name each cause of a read other than the case's
// that holds a lone CR, and no other; H holding that cause with its lone CR as LF compares equal,
// and H keeping the lone CR, or changing anything else of it, differs.
func TestPreparedOtherCausesLineFeedsPermitEachLoneCRCause(t *testing.T) {
	healthz := func(redelivery string) []byte {
		return []byte(fmt.Sprintf(`{"github":{"ci_reconcile":{"cause":"ci\rcut"},"webhook_redelivery":{"cause":%q},"delivery_reconcile":{"cause":"clean"}}}`, redelivery))
	}
	observe := func(role string, body []byte) r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Answers["cut|healthz"] = identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: body}
		return *obs
	}
	b := observe("B", healthz("hook\rcut"))
	permits := r4PreparedOtherCausesLineFeeds(b, "cut|healthz", githubreads.CIReconcile)
	if len(permits) != 1 || permits[0].Location.Path != "$.github.webhook_redelivery.cause" {
		t.Fatalf("permissions %+v, want the one at $.github.webhook_redelivery.cause", permits)
	}
	for name, c := range map[string]struct {
		cause string
		equal bool
	}{
		"lone-cr-as-lf":  {"hook\ncut", true},
		"lone-cr-kept":   {"hook\rcut", false},
		"another-change": {"hook\ncuT", false},
	} {
		res := compareR4BToH(b, observe("H", healthz(c.cause)), r4Control(r4ComparisonConfig{Permitted: permits}))
		if res.Equal != c.equal {
			t.Errorf("%s: equal=%t, want %t: %v", name, res.Equal, c.equal, res.Differences)
		}
	}
}

// r4PreparedCauseLastError is the delivery settings' last_error, which the delivery reconcile's
// failed pass writes, nil for another loop's case or where none is stored.
func r4PreparedCauseLastError(t *testing.T, s *r4PreparedStack, family githubreads.Read) *string {
	t.Helper()
	if family != githubreads.DeliveryReconcile {
		return nil
	}
	_, lastError := r4PreparedReadDeliveryFreshness(t, s)
	return lastError
}

// r4PreparedHeldTryBody is the 502 body the search page's nth try of a pass gets.
func r4PreparedHeldTryBody(try int) []byte {
	return []byte(fmt.Sprintf("R4P09HELD%dA\rR4P09HELD%dB", try, try))
}

// r4PreparedObserveDeliveryPassLog adds to obs, under prefix, the delivery reconcile's lines of the
// stack's process once its one pass has ended: duty.Exclusive's line for the pass follows every
// line the pass logs on the process's one output pipe.
func r4PreparedObserveDeliveryPassLog(t *testing.T, obs *r4Observation, prefix string, s *r4PreparedStack) {
	t.Helper()
	r4PreparedPoll(t, s.Role+" the delivery reconcile pass's duty line", r4PreparedWait, func() (string, bool) {
		return "no duty line", r4PreparedLogCount(s, "dispatch duty: leased pass", "lease=delivery-reconcile") > 0
	})
	r4PreparedObserveCauseLog(obs, prefix, s.Process, githubreads.DeliveryReconcile)
}

// r4PreparedRunCauseRetry drives the delivery reconcile's merged-pull-request search, whose page
// read asks again on a 502 within one pass, each try in a held scope of the pass's attempt
// (delivery/github_pages.go askGitHubPage, githubreads.Hold). The process's interval keeps it to
// the pass a restart runs at start, so the stand-in's counts are that one pass's reads.
func r4PreparedRunCauseRetry(t *testing.T, h *identifierRefusalsHarness, kind string) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	type outcome struct {
		cause     string
		lastError *string
		target    string
		served502 int64
		served200 int64
	}
	run := func(role r4PreparedRole) (*r4Observation, outcome) {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartHeldDeliveryStack(t, h, role, gh, "cause-"+kind, "1h")
		defer stack.stop(t)
		// The pass the case drives is the third process's, and its lines are the case's: the
		// first process's pass at start runs only where it takes the reconcile's lease before the
		// stack does, before r4PreparedStartDeliveryStackDriving stores the settings or after, and
		// the second's reads from the progress that pass left.
		clean := r4PreparedRestartReconcile(t, stack, gh)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		cleanAt, _, _, found := r4PreparedReadDeliveryCause(t, stack)
		if !found {
			t.Fatalf("%s cause/%s: the clean pass recorded no attempt", role.Name, kind)
		}
		gh.resetCounts()
		switch kind {
		case "held-last-try":
			gh.setSequence("graphql", func(n int) *r4PreparedReconcileOverride {
				return &r4PreparedReconcileOverride{Status: http.StatusBadGateway, Body: r4PreparedHeldTryBody((n-1)%3 + 1)}
			})
		case "recovered-retry":
			gh.setSequence("graphql", func(n int) *r4PreparedReconcileOverride {
				if n%2 == 1 {
					return &r4PreparedReconcileOverride{Status: http.StatusBadGateway, Body: r4PreparedHeldTryBody(1)}
				}
				return nil
			})
		case "shutdown":
			gh.setOverride("graphql", &r4PreparedReconcileOverride{Block: true})
		}
		pass, window := r4PreparedRestartReconcileWindowed(t, stack, gh)
		identifierObservePass(t, obs, "", pass)
		var got outcome
		if kind == "shutdown" {
			select {
			case <-gh.blocked:
			case <-time.After(r4PreparedWait):
				t.Fatalf("%s cause/shutdown: the pass never sent its search read", role.Name)
			}
			r4PreparedObserveCauseLog(obs, "", stack.Process, githubreads.DeliveryReconcile)
			stack.Process.Terminate(t)
			stack.Process.WaitExit(t, "stop "+role.Name+" during its search read")
			at, succeeded, cause, _ := r4PreparedReadDeliveryCause(t, stack)
			if at == nil || !at.Equal(*cleanAt) || !succeeded || cause != "" {
				t.Errorf("%s cause/shutdown: a pass this process's shutdown cut short recorded an attempt (at %v, clean pass at %v, succeeded=%t)",
					role.Name, at, cleanAt, succeeded)
			}
		} else {
			r4PreparedPoll(t, role.Name+" the restarted pass's attempt", r4PreparedWait, func() (string, bool) {
				at, _, _, found := r4PreparedReadDeliveryCause(t, stack)
				return fmt.Sprintf("found=%t at=%v clean=%v", found, at, cleanAt), found && at.After(*cleanAt)
			})
			r4PreparedObserveDeliveryPassLog(t, obs, "", stack)
		}
		r4ObserveWindow(obs, "pass", r4PreparedEndReconcileWindow(t, stack, window, kind))
		identifierObservePassWindow(t, obs, "window:pass", pass, map[string]*identifierPassRecord{"": clean})
		_, got.lastError = r4PreparedReadDeliveryFreshness(t, stack)
		_, _, got.cause, _ = r4PreparedReadDeliveryCause(t, stack)
		got.target = gh.targetOf("graphql")
		r4PreparedObserveDelivery(t, obs, "", stack)
		gh.observeServed(obs, "")
		got.served502 = obs.Probes["github graphql 502"]
		got.served200 = obs.Probes["github graphql 200"]
		if kind == "held-last-try" && r4PreparedLogCount(stack, "level=ERROR", "dispatch delivery: reconcile merged pull requests") == 0 {
			t.Errorf("%s cause/held-last-try: the pass logged no failed search step", role.Name)
		}
		r4PreparedObserveSources(t, obs, stack)
		r4PreparedEvidence(t, []string{"D18", "D38"}, fmt.Sprintf("role=%s kind=%s graphql502=%d graphql200=%d", role.Name, kind, got.served502, got.served200),
			"cause="+r4PreparedShape(got.cause))
		return obs, got
	}

	var wObs, bObs *r4Observation
	var bGot outcome
	if roles.Warning != nil {
		wObs, _ = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs, bGot = run(*roles.Base)
	}
	hObs, hGot := run(roles.Head)

	check := func(role string, got outcome, prepare func(string) string) {
		switch kind {
		case "held-last-try":
			// Only the last try's scope is kept, and in it the client's note of the 502 comes
			// before the step's own wrapping note, so the cause is that note of the third body.
			want := prepare(r4PreparedLegacyCause("POST " + githubapp.ShownBody(got.target) + ": " + githubapp.StatusText(http.StatusBadGateway, r4PreparedHeldTryBody(3))))
			if got.cause != want {
				t.Errorf("%s cause/held-last-try: the cause is not the client's note of the last try (cause %s; want %s)", role, r4PreparedShape(got.cause), r4PreparedShape(want))
			}
			if got.served502 == 0 || got.served502%3 != 0 || got.served200 != 0 {
				t.Errorf("%s cause/held-last-try: the search was answered 502 %d times and 200 %d times, want three tries for each page", role, got.served502, got.served200)
			}
		case "recovered-retry":
			if got.cause != "" || got.lastError != nil {
				t.Errorf("%s cause/recovered-retry: a page that read on its second try left a failure (cause %s)", role, r4PreparedShape(got.cause))
			}
			if got.served502 == 0 || got.served502 != got.served200 {
				t.Errorf("%s cause/recovered-retry: the search was answered 502 %d times and 200 %d times, want one retry for each page", role, got.served502, got.served200)
			}
		}
	}
	if bObs != nil {
		check("B", bGot, func(s string) string { return s })
	} else {
		check(roles.Head.Name, hGot, r4PreparedLineFeeds)
	}

	var bToH r4ComparisonConfig
	if kind == "held-last-try" {
		bToH.Permitted = []r4PermittedTransform{
			r4PreparedLineFeedsAt("P09-cause", r4TableLocation("github_read_attempts", "read=delivery_reconcile", "cause")),
			r4PreparedLineFeedsAt("P10-last-error", r4TableLocation("delivery_settings", "singleton=true", "last_error")),
		}
		left := bObs
		if left == nil {
			left = wObs
		}
		bToH.TablePermissions = append(r4PreparedPassCopies(*left, *hObs, "P09-cause", "github_read_attempts", "read=delivery_reconcile", "cause"),
			r4PreparedPassCopies(*left, *hObs, "P10-last-error", "delivery_settings", "singleton=true", "last_error")...)
	}
	var wToB r4ComparisonConfig
	r4PreparedCompareWitnessedFor(t, h, "cause/delivery_reconcile/"+kind, wObs, nil, bObs, hObs, wToB, bToH)
}

// r4PreparedCauseReadPaths is the path of the first GitHub read each loop's pass sends.
var r4PreparedCauseReadPaths = map[githubreads.Read]string{
	githubreads.ArchitectureImport: "/repos/acme/r4arch/",
	githubreads.CIReconcile:        "/repos/" + ciReconcileRepository + "/",
	githubreads.WebhookRedelivery:  "/app/hook/deliveries",
}

// r4PreparedRunCauseShutdown stops a process while its loop's pass waits on a GitHub read. Each
// loop records its attempt on the context the pass was handed, so a pass this process's shutdown
// cut short records nothing (architecture/ticker.go syncAllLeased, cireconcile/pass.go Pass,
// redeliver/sweep.go sweepAndReport): the attempt row stays the one an earlier failed pass left,
// or absent where the cut pass is the first. A ci_reconcile head whose read failed is held back
// from the next passes, so its cut pass is the first.
func r4PreparedRunCauseShutdown(t *testing.T, h *identifierRefusalsHarness, family githubreads.Read) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewCauseGitHub(t, r4PreparedCauseShortLoneCR)
	key := "read=" + string(family)
	cursorAt := time.Now().UTC().Truncate(time.Second).Add(-6 * time.Hour)
	run := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		gh.setBlock("")
		gh.setMode(r4PreparedCauseShortLoneCR)
		stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{
			GitHubURL: gh.server.URL, Env: r4PreparedCauseEnv(t, family), Label: string(family) + "-shutdown",
			NoNATS: family == githubreads.WebhookRedelivery,
		})
		defer stack.stop(t)
		r4PreparedSeedCauseFamily(t, stack, family)
		// The process that boots runs no pass: the stack holds the loop's lease but for the pass
		// each restart gives it to. The failed pass before the cut one, where the case runs one,
		// and the cut pass each run at the start of a process of their own, and each process's
		// lines are taken as the next one starts.
		outgoing := "boot|"
		var observeCursor func(string)
		var failedWindow *identifierR4Window
		if family == githubreads.WebhookRedelivery {
			// The cursor's restart, with NATS, runs the sweep that fails before the cut one.
			r4PreparedObserveCauseLog(obs, outgoing, stack.Process, family)
			observeCursor, failedWindow = r4PreparedSeedRedeliveryCursor(t, obs, stack, cursorAt)
			outgoing = "failed|"
		}
		if family == githubreads.ArchitectureImport {
			failedWindow = r4PreparedCauseRestart(t, obs, outgoing, stack, family)
			outgoing = "failed|"
		}
		if outgoing == "failed|" {
			r4PreparedAwaitCause(t, stack, gh, family, time.Time{})
			r4PreparedAwaitCauseLine(t, stack, family, r4PreparedCauseShortLoneCR)
			stack.takeLeaseBack(t, r4PreparedCauseLease[family])
			delta := failedWindow.end(t)
			r4PreparedLogCausePass(t, stack, family, "failed", r4PreparedCauseLogToken[r4PreparedCauseShortLoneCR], delta.Window)
			r4ObserveWindow(obs, "failed pass", delta)
		}
		gh.setBlock(r4PreparedCauseReadPaths[family])
		cutWindow := r4PreparedCauseRestart(t, obs, outgoing, stack, family)
		select {
		case <-gh.blocked:
		case <-time.After(r4PreparedWait):
			t.Fatalf("%s cause/%s/shutdown: the pass never sent its read", role.Name, family)
		}
		// One loop runs its passes one after another, so with this pass held the row holds what
		// the passes before it recorded, and the process's lines are all it wrote before the held
		// read.
		beforeAt, beforeSucceeded, beforeCause, beforeFound := r4PreparedReadCause(t, stack, string(family))
		r4PreparedObserveCauseLog(obs, "cut|", stack.Process, family)
		stack.Process.Terminate(t)
		stack.Process.WaitExit(t, "stop "+role.Name+" during its "+string(family)+" read")
		cutDelta := cutWindow.end(t)
		r4PreparedLogCausePass(t, stack, family, "cut", "", cutDelta.Window)
		r4ObserveWindow(obs, "cut pass", cutDelta)
		at, succeeded, cause, found := r4PreparedReadCause(t, stack, string(family))
		if found != beforeFound || !at.Equal(beforeAt) || succeeded != beforeSucceeded || cause != beforeCause {
			t.Errorf("%s cause/%s/shutdown: a pass this process's shutdown cut short recorded an attempt (found %t -> %t, at %s -> %s, succeeded %t -> %t)",
				role.Name, family, beforeFound, found, beforeAt.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), beforeSucceeded, succeeded)
		}
		if family != githubreads.CIReconcile && !found {
			t.Errorf("%s cause/%s/shutdown: the failed pass before the cut one recorded no attempt", role.Name, family)
		}
		if found {
			r4PreparedObserveRow(obs, "github_read_attempts", key, map[string]any{
				"at": at.UTC().Format(time.RFC3339Nano), "succeeded": succeeded, "cause": cause,
			})
		}
		if observeCursor != nil {
			observeCursor("after|")
		}
		r4PreparedObserveSources(t, obs, stack)
		r4PreparedEvidence(t, []string{"D18", "D38"}, fmt.Sprintf("role=%s family=%s kind=shutdown attempt_found=%t", role.Name, family, found), "cause="+r4PreparedShape(cause))
		return obs
	}

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs = run(*roles.Base)
	}
	hObs := run(roles.Head)
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	var permitted []r4PermittedTransform
	var copied []r4TablePermission
	var sources []r4EffectCopySource
	for _, row := range left.Tables["github_read_attempts"] {
		if cause, _ := row.Columns["cause"].(string); r4PreparedHoldsLoneCR(cause) {
			permitted = append(permitted, r4PreparedLineFeedsAt("P09-cause", r4TableLocation("github_read_attempts", key, "cause")))
			copied, sources = r4PreparedCauseCopies(*left, *hObs, "github_read_attempts", key)
		}
	}
	bToH := r4ComparisonConfig{Permitted: permitted, TablePermissions: copied}
	r4AddEffectCopies(t, &bToH, *left, *hObs, sources, r4EventPayloadError)
	var wToB r4ComparisonConfig
	r4PreparedCompareFor(t, h, "cause/"+string(family)+"/shutdown", wObs, nil, bObs, hObs, wToB, bToH)
}

// r4PreparedSeedRedeliveryCursor writes the native redelivery cursor and starts the process again
// with NATS, whose sweep runs at start under the lease the stack gives it (restartForPass). It
// answers the read of the cursor the case makes after each pass, and the R4 window of that first
// sweep, opened before the restart.
func r4PreparedSeedRedeliveryCursor(t *testing.T, obs *r4Observation, stack *r4PreparedStack, at time.Time) (func(string), *identifierR4Window) {
	t.Helper()
	if !stack.noNATS {
		t.Fatal("redelivery cursor must be written before the NATS-enabled process starts")
	}
	js, err := stack.Probes.NATSConn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	state, err := redeliver.OpenState(context.Background(), stack.Probes.NATSConn, js, 1)
	if err != nil {
		t.Fatalf("%s open the native redelivery state: %v", stack.Role, err)
	}
	value := fmt.Sprintf(`{"at":%q,"indexed":true}`, at.Format(time.RFC3339Nano))
	revision, err := state.Put("cursor", []byte(value))
	if err != nil {
		t.Fatalf("%s seed the native redelivery cursor: %v", stack.Role, err)
	}
	observe := func(prefix string) {
		entry, err := state.Get("cursor")
		if err != nil {
			t.Fatalf("%s read the native redelivery cursor: %v", stack.Role, err)
		}
		if entry.Revision() != revision || string(entry.Value()) != value {
			t.Errorf("%s a failed/interrupted redelivery pass changed its captured cursor", stack.Role)
		}
		decoded, err := decodeStrictJSON(entry.Value())
		if err != nil {
			t.Fatalf("%s decode the native redelivery cursor: %v", stack.Role, err)
		}
		r4PreparedObserveRow(obs, prefix+"redelivery_cursor", "key=cursor", map[string]any{
			"bucket": bus.WebhookRedeliveryBucket, "revision": json.Number(strconv.FormatUint(entry.Revision(), 10)), "value": decoded,
		})
	}
	observe("seed|")
	stack.noNATS = false
	stack.releaseNoNATS()
	window := beginR4Window(t, stack.Pool, stack.Role+" redelivery sweep")
	stack.restartForPass(t, r4PreparedCauseLease[githubreads.WebhookRedelivery], nil)
	return observe, window
}

func TestPreparedFamilyLogsRejectChangedLines(t *testing.T) {
	t.Parallel()
	at := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	stamp := func(seconds int) string { return at.Add(time.Duration(seconds) * time.Second).Format(time.RFC3339Nano) }
	const (
		archFailed   = "dispatch architecture: sync failed"
		permission   = "dispatch delivery: GitHub App permission check"
		ciRead       = "dispatch delivery: read a CI-results run"
		installRead  = "ci reconcile did not read the App's installations"
		sweepFailed  = "webhook redelivery sweep failed"
		rateUnread   = "dispatch githubapp: the shared GitHub rate limit was not read; the request is sent"
		attemptLost  = "dispatch: the newest attempt of a GitHub read was not recorded; GET /healthz names the one before it"
		storeFailure = "dispatch: store architecture component display trees failed"
	)
	output := strings.Join([]string{
		`time=` + stamp(1) + ` level=WARN msg="` + archFailed + `" project=R4AF repo=acme/arch-a error="read tree: status 500: R4AFERR1\rR4AFERR2"`,
		`time=` + stamp(2) + ` level=INFO msg="dispatch duty: leased pass ran" lease=architecture-import`,
		`time=` + stamp(3) + ` level=ERROR msg="` + permission + `" error="status 503"`,
		`time=` + stamp(4) + ` level=ERROR msg="` + r4PreparedCauseRejectedWrite + `" error="invalid byte sequence"`,
		`time=` + stamp(5) + ` level=INFO msg="dispatch delivery: delivery is not configured — its steps are idle and the pull request head pass has run"`,
		`time=` + stamp(6) + ` level=INFO msg="` + ciRead + `" repo=acme/widgets run_id=7101 attempt=1 project=R4CI outcome=refused results=0 code=ARTIFACT_EXPIRED`,
		`time=` + stamp(7) + ` level=INFO msg="ci reconcile pass" heads=0 ci_results_runs_refused=6`,
		`time=` + stamp(8) + ` level=WARN msg="` + installRead + `" error="list installations (page 1): status 404"`,
		`{"time":"` + stamp(9) + `","level":"WARN","msg":"` + sweepFailed + `","error":"status 503"}`,
		`time=` + stamp(10) + ` level=WARN msg="` + rateUnread + `" scope=installation:1 error="closed pool"`,
		`time=` + stamp(11) + ` level=INFO msg="dispatch: request" method=GET path=/api/v1/projects/R4CI/results`,
		`time=` + stamp(12) + ` level=ERROR msg="` + attemptLost + `" read=ci_reconcile error="closed pool"`,
		`time=` + stamp(13) + ` level=WARN msg="` + storeFailure + `" project=R4AT error="closed pool"`,
		`time=` + stamp(14) + ` level=INFO msg="webhook redelivery sweep" since=` + stamp(0) + ` complete=true`,
	}, "\n") + "\n"
	messages := func(lines []string) []string {
		var out []string
		for _, entry := range parseR4LogEntries(lines, identifierTimeWindow{}) {
			msg, _ := entry.Attrs["msg"].(string)
			out = append(out, msg)
		}
		return out
	}
	for name, selection := range map[string]struct {
		keep func(level, msg string) bool
		want []string
	}{
		"architecture-importer":             {r4PreparedArchLogged, []string{archFailed, storeFailure}},
		"architecture_import-loop":          {r4PreparedCauseLogged[githubreads.ArchitectureImport], []string{archFailed, rateUnread, attemptLost, storeFailure}},
		"delivery_reconcile-loop":           {r4PreparedCauseLogged[githubreads.DeliveryReconcile], []string{permission, rateUnread, attemptLost}},
		"webhook_redelivery-loop":           {r4PreparedCauseLogged[githubreads.WebhookRedelivery], []string{sweepFailed, rateUnread, attemptLost, "webhook redelivery sweep"}},
		"ci_reconcile-loop":                 {r4PreparedCauseLogged[githubreads.CIReconcile], []string{installRead, rateUnread, attemptLost}},
		"ci-results-read":                   {r4PreparedCILogged, []string{permission, r4PreparedCauseRejectedWrite, ciRead, installRead, rateUnread, attemptLost}},
		"delivery-refused-last-error-write": {func(_, msg string) bool { return msg == r4PreparedCauseRejectedWrite }, []string{r4PreparedCauseRejectedWrite}},
	} {
		if got := messages(r4PreparedProducerLines(output, selection.keep)); !slices.Equal(got, selection.want) {
			t.Errorf("%s selected %q, want %q", name, got, selection.want)
		}
	}

	window := identifierTimeWindow{Start: at, End: at.Add(time.Minute)}
	observe := func(role string, lines []string) *r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Window = window
		if lines != nil {
			r4PreparedObserveLog(obs, r4PreparedArchLogStream, lines)
		}
		t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
		return obs
	}
	compare := func(left, right *r4Observation) identifierComparisonResult {
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			return identifierComparisonResult{Differences: []string{err.Error()}}
		}
		return compareR4BToH(*left, *right, cfg)
	}
	b := r4PreparedProducerLines(output, r4PreparedArchLogged)
	// H's lines are B's at other times of the observed window.
	h := []string{strings.Replace(b[0], stamp(1), stamp(20), 1), strings.Replace(b[1], stamp(13), stamp(21), 1)}
	if result := compare(observe("B family logs", b), observe("H family logs", h)); !result.Equal {
		t.Fatalf("the same lines at times inside the observed window did not compare: %v", result.Differences)
	}
	for name, changed := range map[string][]string{
		"error-differs-by-a-byte": {strings.Replace(h[0], "R4AFERR2", "R4AFERR3", 1), h[1]},
		"repo-differs":            {strings.Replace(h[0], "repo=acme/arch-a", "repo=acme/arch-b", 1), h[1]},
		"line-missing":            {h[0]},
		"line-added":              {h[0], h[1], h[1]},
		"lines-reordered":         {h[1], h[0]},
		"attribute-added":         {h[0] + " extra=1", h[1]},
		"time-before-the-window":  {strings.Replace(h[0], stamp(20), at.Add(-time.Second).Format(time.RFC3339Nano), 1), h[1]},
		"stream-absent":           nil,
	} {
		t.Run(name, func(t *testing.T) {
			if result := compare(observe("B family logs "+name, b), observe("H family logs "+name, changed)); result.Equal {
				t.Fatal("a changed log stream compared equal")
			}
		})
	}
}

func TestPreparedCauseCopiesHoldEachSideToItsStoredCause(t *testing.T) {
	t.Parallel()
	const (
		table  = "short-lone-cr|github_read_attempts"
		key    = "read=architecture_import"
		source = "project_key=R4ARCH,id=1"
		failed = "window:short-lone-cr|pass"
		next   = "window:short-ordinary|pass"
		prefix = "GET http://127.0.0.1:1/repos/acme/r4arch/installation: status 503: "
		bCause = prefix + "R4P09CAUSEA\rR4P09CAUSEB"
		hCause = prefix + "R4P09CAUSEA\nR4P09CAUSEB"
		other  = prefix + "R4P09CAUSEA R4P09CAUSEB"
		plain  = prefix + "R4P09PLAINA-clean-R4P09PLAINB"
	)
	changed := func(column string, before, after any) map[string]any {
		return map[string]any{"operation": "changed", "before": map[string]any{column: before}, "after": map[string]any{column: after}}
	}
	window := func(rows map[string][]r4TableRow, calls map[string][]map[string]any) identifierObservedAnswer {
		return identifierObservedAnswer{RequestEffects: &identifierRequestEffectDelta{Tables: rows, Probes: map[string]int64{}, Calls: calls}}
	}
	notification := func(text string) map[string]any {
		event, err := json.Marshal(map[string]any{"type": "architecture.sync_failed", "payload": map[string]any{"error": text}})
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.Marshal(map[string]any{"payload": string(event)})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"subject": "notifications.dispatch.project.R4ARCH.architecture.sync_failed", "data": identifierEffectPayload(envelope)}
	}
	// observe is one side's observation: the cause it stored, the failed pass's window rows
	// holding copied and its notification notified, and the next window's image of the source's
	// row before it, prior. Only a side with notified carries the notification.
	observe := func(role, stored, copied, prior, notified string) r4Observation {
		calls := map[string][]map[string]any{}
		if notified != "" {
			calls["nats"] = []map[string]any{notification(notified)}
		}
		return r4Observation{Role: role, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{table: {{Key: key, Columns: map[string]any{"cause": stored}}}},
			Answers: map[string]identifierObservedAnswer{
				failed: window(map[string][]r4TableRow{
					"architecture_sources": {{Key: source, Columns: changed("last_error", nil, copied)}},
					"github_read_attempts": {{Key: key, Columns: changed("cause", nil, copied)}},
				}, calls),
				next: window(map[string][]r4TableRow{
					"architecture_sources": {{Key: source, Columns: changed("last_error", prior, plain)}},
				}, map[string][]map[string]any{}),
			}}
	}
	config := func(b, h r4Observation) r4ComparisonConfig {
		permissions, _ := r4PreparedCauseCopies(b, h, table, key)
		return r4ComparisonConfig{
			Permitted:        []r4PermittedTransform{r4PreparedLineFeedsAt("P09-cause", r4TableLocation(table, key, "cause"))},
			TablePermissions: permissions,
		}
	}
	compare := func(b, h r4Observation) identifierComparisonResult {
		return compareR4BToH(b, h, config(b, h))
	}
	b := observe("B", bCause, bCause, bCause, "")
	if result := compare(b, observe("H", hCause, hCause, hCause, "")); !result.Equal {
		t.Fatalf("each side's copies of its own stored cause did not compare equal: %s", strings.Join(result.Differences, "; "))
	}
	// The rehearsal compares under none of the case's permissions: a head holding B's cause
	// compares, and one holding H's conversion fails as the protection it kept.
	kept := observe("Rehearsal", bCause, bCause, bCause, "")
	if result := compareR4Raw(b, kept, config(b, kept)); !result.Equal {
		t.Errorf("a rehearsal head holding B's cause did not compare raw: %s", strings.Join(result.Differences, "; "))
	}
	converted := observe("Rehearsal", hCause, hCause, hCause, "")
	if result := compareR4Raw(b, converted, config(b, converted)); result.Equal || !slices.ContainsFunc(result.Differences, func(d string) bool {
		return strings.HasPrefix(d, "kept protection (R4 rules P09-cause): ")
	}) {
		t.Errorf("a rehearsal head holding H's converted cause did not fail as the kept P09-cause protection: %s", strings.Join(result.Differences, "; "))
	}
	for name, h := range map[string]r4Observation{
		"another-value-at-a-permitted-row":                 observe("H", hCause, other, hCause, ""),
		"H's-row-holding-B's-value":                        observe("H", hCause, bCause, hCause, ""),
		"a-before-image-that-is-not-H's-earlier-write":     observe("H", hCause, hCause, other, ""),
		"H's-stored-cause-not-B's-with-its-lone-CRs-as-LF": observe("H", other, other, other, ""),
	} {
		if compare(b, h).Equal {
			t.Errorf("%s: compared equal", name)
		}
	}
	if compare(observe("B", bCause, prefix+"R4P09OTHERA\rR4P09OTHERB", bCause, ""), observe("H", hCause, prefix+"R4P09OTHERA\nR4P09OTHERB", hCause, "")).Equal {
		t.Error("a row whose B value is not B's stored cause took the cause's permission")
	}

	copiesOf := func(b, h r4Observation) ([]r4EffectCopyPermission, error) {
		_, sources := r4PreparedCauseCopies(b, h, table, key)
		sources = slices.DeleteFunc(sources, func(s r4EffectCopySource) bool { return s.Stored.Answer != failed })
		return r4EffectCopiesOf(b, h, failed, sources, r4EventPayloadError)
	}
	bNotified := observe("B", bCause, bCause, bCause, bCause)
	copies, err := copiesOf(bNotified, observe("H", hCause, hCause, hCause, hCause))
	if err != nil || len(copies) != 1 {
		t.Fatalf("the notification's copy of each side's stored cause: %d permissions, %v", len(copies), err)
	}
	if err := copies[0].Check(bCause, hCause); err != nil {
		t.Errorf("each side's stored cause failed its notification's check: %v", err)
	}
	if copies[0].Check(bCause, other) == nil || copies[0].Check(prefix+"R4P09OTHERA\rR4P09OTHERB", prefix+"R4P09OTHERA\nR4P09OTHERB") == nil {
		t.Error("a notification value that is not its side's stored cause passed its check")
	}
	for name, h := range map[string]r4Observation{
		"another-value": observe("H", hCause, hCause, hCause, other),
		"B's-raw-value": observe("H", hCause, hCause, hCause, bCause),
	} {
		if _, err := copiesOf(bNotified, h); err == nil {
			t.Errorf("H's notification carrying %s took the cause's copy", name)
		}
	}
}

func TestPreparedPassCopiesHoldEachSideToItsStoredText(t *testing.T) {
	t.Parallel()
	const (
		key    = "read=delivery_reconcile"
		target = "POST http://127.0.0.1:1/graphql: status 502: "
		bCause = target + "R4P09HELD3A\rR4P09HELD3B"
		hCause = target + "R4P09HELD3A\nR4P09HELD3B"
		other  = target + "R4P09HELD3A R4P09HELD3B"
	)
	// observe is one side's observation: the text it stored at table's row key column, and the
	// window's row of that table holding copied.
	observe := func(role, table, key, column, stored, copied string) r4Observation {
		return r4Observation{Role: role, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{table: {{Key: key, Columns: map[string]any{column: stored}}}},
			Answers: map[string]identifierObservedAnswer{"window:pass": {RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{table: {{Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{column: copied}}}}},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
			}}}}
	}
	cause := func(role, stored, copied string) r4Observation {
		return observe(role, "github_read_attempts", key, "cause", stored, copied)
	}
	compare := func(b, h r4Observation) identifierComparisonResult {
		return compareR4BToH(b, h, r4ComparisonConfig{
			Permitted:        []r4PermittedTransform{r4PreparedLineFeedsAt("P09-cause", r4TableLocation("github_read_attempts", key, "cause"))},
			TablePermissions: r4PreparedPassCopies(b, h, "P09-cause", "github_read_attempts", key, "cause"),
		})
	}
	b := cause("B", bCause, bCause)
	if result := compare(b, cause("H", hCause, hCause)); !result.Equal {
		t.Fatalf("each side's copy of its own stored text did not compare equal: %s", strings.Join(result.Differences, "; "))
	}
	for name, h := range map[string]r4Observation{
		"another-value-at-a-permitted-row":       cause("H", hCause, other),
		"H's-row-holding-B's-value":              cause("H", hCause, bCause),
		"H's-copy-differing-from-its-stored-one": cause("H", hCause, target+"R4P09HELD2A\nR4P09HELD2B"),
	} {
		if compare(b, h).Equal {
			t.Errorf("%s: compared equal", name)
		}
	}
	if compare(cause("B", bCause, target+"R4P09HELD2A\rR4P09HELD2B"), cause("H", hCause, target+"R4P09HELD2A\nR4P09HELD2B")).Equal {
		t.Error("B's copy differing from its stored text took the stored text's permission")
	}

	// A text that prints its pass's times reaches the permission with B's times put for H's by the
	// window's binding (identifierFragmentBinding).
	const (
		bText = "reconcile merged pull requests: search merged PRs for acme/deploy in [2026-12-15T14:07:57Z, 2026-12-15T15:07:59Z]: status 502: A\rB"
		hText = "reconcile merged pull requests: search merged PRs for acme/deploy in [2026-12-15T14:08:06Z, 2026-12-15T15:08:08Z]: status 502: A\nB"
	)
	settings := func(role, stored string) r4Observation {
		return observe(role, "delivery_settings", "singleton=true", "last_error", stored, stored)
	}
	permissions := r4PreparedPassCopies(settings("B", bText), settings("H", hText), "P10-last-error", "delivery_settings", "singleton=true", "last_error")
	if len(permissions) != 1 {
		t.Fatalf("permitted %d copies of the stored last_error, want the window's one", len(permissions))
	}
	bound, err := identifierFragmentBoundsReplaced(bText, hText)
	if err != nil {
		t.Fatal(err)
	}
	check := permissions[0].Check
	if err := check(bound, hText); err != nil {
		t.Fatalf("B's stored text with H's times put, and H's stored text, failed: %v", err)
	}
	for name, pair := range map[string][2]string{
		"H's-copy-other-than-its-stored-text":       {bound, strings.Replace(hText, "A\nB", "A\nC", 1)},
		"B's-copy-keeping-its-own-times":            {bText, hText},
		"B's-copy-other-than-its-stored-text":       {strings.Replace(bound, "A\rB", "A\rC", 1), hText},
		"H's-copy-keeping-B's-lone-carriage-return": {bound, strings.Replace(hText, "A\nB", "A\rB", 1)},
	} {
		if check(pair[0], pair[1]) == nil {
			t.Errorf("%s: passed the permission", name)
		}
	}
}

// r4PreparedDiffersAt reports whether result holds a difference at path.
func r4PreparedDiffersAt(result identifierComparisonResult, path string) bool {
	for _, difference := range result.Differences {
		if strings.HasPrefix(difference, path+" ") {
			return true
		}
	}
	return false
}

// TestPreparedLastErrorPassCopiesHoldEachWindowCopyToItsSidesStoredText holds the last-error cases'
// window copies of a pass's stored cause and last_error (r4PreparedLastErrorPassCopies) to each
// side's own stored text: in a hub-verdict step, whose case observes no attempt row and whose cause
// is the text last_error stores, and in a sub-case that observes both. Without them the windows'
// images of the stored texts differ, and with them a copy that is the other side's text, one
// changed beyond the lone-CR repair, B's copy of a text B did not store, and H's text that is not
// B's repaired each still fail at that copy.
func TestPreparedLastErrorPassCopiesHoldEachWindowCopyToItsSidesStoredText(t *testing.T) {
	t.Parallel()
	const (
		singleton       = "singleton=true"
		key             = "read=delivery_reconcile"
		target          = "GET http://127.0.0.1:1/repos/acme/deploy/installation: status 422: "
		clean           = "R4P10CLEAN"
		firstLastError  = "answer:window:first: table:delivery_settings[singleton=true].after.last_error"
		secondLastError = "answer:window:second: table:delivery_settings[singleton=true].after.last_error"
		secondCause     = "answer:window:second: table:github_read_attempts[read=delivery_reconcile].before.cause"
	)
	type texts struct{ first, second, firstCause, secondCause string }
	// observe is one side's observation of a first and a second failed pass, each run in a window of
	// its own: the texts each stored, the case's rows of them (an attempt row only where attempts is
	// set), and each window's delivery_settings and attempt rows, override giving the value of the
	// image named "<answer> <table> <before|after>".
	observe := func(role string, s texts, attempts bool, override map[string]string) r4Observation {
		image := func(answer, table, side, value string) string {
			if v, ok := override[answer+" "+table+" "+side]; ok {
				return v
			}
			return value
		}
		changed := func(answer, table, key, column, before, after string) []r4TableRow {
			return []r4TableRow{{Key: key, Columns: map[string]any{"operation": "changed",
				"before": map[string]any{column: image(answer, table, "before", before)},
				"after":  map[string]any{column: image(answer, table, "after", after)}}}}
		}
		window := func(answer, lastBefore, lastAfter, causeBefore, causeAfter string) identifierObservedAnswer {
			return identifierObservedAnswer{RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{
					"delivery_settings":    changed(answer, "delivery_settings", singleton, "last_error", lastBefore, lastAfter),
					"github_read_attempts": changed(answer, "github_read_attempts", key, "cause", causeBefore, causeAfter),
				},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
			}}
		}
		tables := map[string][]r4TableRow{
			"first|delivery_settings":  {{Key: singleton, Columns: map[string]any{"last_error": s.first}}},
			"second|delivery_settings": {{Key: singleton, Columns: map[string]any{"last_error": s.second}}},
		}
		if attempts {
			tables["first|github_read_attempts"] = []r4TableRow{{Key: key, Columns: map[string]any{"cause": s.firstCause}}}
			tables["second|github_read_attempts"] = []r4TableRow{{Key: key, Columns: map[string]any{"cause": s.secondCause}}}
		}
		return r4Observation{Role: role, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}, Tables: tables,
			Answers: map[string]identifierObservedAnswer{
				"window:first":  window("window:first", clean, s.first, clean, s.firstCause),
				"window:second": window("window:second", s.first, s.second, s.firstCause, s.secondCause),
			}}
	}
	// compare holds each observed row to the lone-CR rule, as the cases do, and the windows' rows to
	// copies alone.
	compare := func(b, h r4Observation, copies []r4TablePermission) identifierComparisonResult {
		var permitted []r4PermittedTransform
		for table, rows := range b.Tables {
			for column, rule := range map[string]string{"last_error": "P10-last-error", "cause": "P09-cause"} {
				if _, ok := rows[0].Columns[column]; ok {
					permitted = append(permitted, r4PreparedLineFeedsAt(rule, r4TableLocation(table, rows[0].Key, column)))
				}
			}
		}
		return compareR4BToH(b, h, r4ComparisonConfig{Permitted: permitted, TablePermissions: copies})
	}
	copied := func(b, h r4Observation) identifierComparisonResult {
		return compare(b, h, r4PreparedLastErrorPassCopies(&b, &h, "first|", "second|"))
	}
	for _, shape := range []struct {
		name     string
		b        texts
		attempts bool
	}{
		{"hub-verdict", texts{target + "R4P10VERDA:X\rY", target + "R4P10VERDB:X\rY", target + "R4P10VERDA:X\rY", target + "R4P10VERDB:X\rY"}, false},
		{"sub-case", texts{"reconcile merged pull requests: " + target + "R4P10A:X\rY", "reconcile merged pull requests: " + target + "R4P10B:X\rY",
			target + "R4P10A:X\rY", target + "R4P10B:X\rY"}, true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			bTexts := shape.b
			hTexts := texts{r4PreparedLineFeeds(bTexts.first), r4PreparedLineFeeds(bTexts.second), r4PreparedLineFeeds(bTexts.firstCause), r4PreparedLineFeeds(bTexts.secondCause)}
			b, h := observe("B", bTexts, shape.attempts, nil), observe("H", hTexts, shape.attempts, nil)
			if result := copied(b, h); !result.Equal {
				t.Fatalf("each side's window copies of its own stored texts did not compare equal: %s", strings.Join(result.Differences, "; "))
			}
			without := compare(b, h, nil)
			for _, path := range []string{firstLastError, secondCause} {
				if !r4PreparedDiffersAt(without, path) {
					t.Fatalf("without the window copies' permissions %s compared equal, so this controls nothing: %s", path, strings.Join(without.Differences, "; "))
				}
			}
			unrepaired := texts{strings.ReplaceAll(bTexts.first, "\r", " "), strings.ReplaceAll(bTexts.second, "\r", " "),
				strings.ReplaceAll(bTexts.firstCause, "\r", " "), strings.ReplaceAll(bTexts.secondCause, "\r", " ")}
			for name, c := range map[string]struct {
				h                    texts
				bOverride, hOverride map[string]string
				at                   string
			}{
				"H's-copy-holding-B's-text":       {hTexts, nil, map[string]string{"window:first delivery_settings after": bTexts.first}, firstLastError},
				"H's-cause-copy-holding-B's-text": {hTexts, nil, map[string]string{"window:second github_read_attempts before": bTexts.firstCause}, secondCause},
				"H's-copy-changed-beyond-the-lone-CR-repair": {hTexts, nil,
					map[string]string{"window:second delivery_settings after": strings.Replace(hTexts.second, "X\nY", "X\nZ", 1)}, secondLastError},
				"B's-copy-of-a-text-B-did-not-store": {hTexts, map[string]string{"window:first delivery_settings after": target + "R4P10OTHER:X\rY"},
					map[string]string{"window:first delivery_settings after": target + "R4P10OTHER:X\nY"}, firstLastError},
				"H's-stored-text-not-B's-repaired": {unrepaired, nil, nil, firstLastError},
			} {
				if result := copied(observe("B", bTexts, shape.attempts, c.bOverride), observe("H", c.h, shape.attempts, c.hOverride)); !r4PreparedDiffersAt(result, c.at) {
					t.Errorf("%s: no difference at %s: %v", name, c.at, result.Differences)
				}
			}
		})
	}
}

// TestPreparedSafetyCopiesHoldTheNextWindowsImageToEachSidesReconstruction holds the store-safety
// text in the image the next sub-case's calibration window found before it
// (r4PreparedPermitSafetyCopies given that window) to each side's own reconstruction: B's
// calibration text, which its refused write left, and H's P10 preparation of the pass's text.
// Without that window the image differs, and with it H's image holding B's text, one keeping B's
// lone CR, one with another byte, and B's image of a text B did not store each still fail there.
func TestPreparedSafetyCopiesHoldTheNextWindowsImageToEachSidesReconstruction(t *testing.T) {
	t.Parallel()
	const (
		prefix      = "uncut-nul|"
		next        = "window:uncut-invalid-utf8|calibration pass"
		singleton   = "singleton=true"
		target      = "GET http://127.0.0.1:1/repos/acme/deploy/installation: status 422: "
		bStored     = target + "R4P10CAL0RETAINEDINVALID"
		calibration = target + "R4P10CAL0RETAINEDINVALID:next"
		image       = "answer:" + next + ": table:delivery_settings[singleton=true].before.last_error"
	)
	hStored := r4PreparedPreparedLastError(target + "R4P10NUL:A\x00B\rC")
	// observe is one side's observation: the last_error the sub-case's pass left stored, and the
	// next window's delivery_settings row, before holding the image it found.
	observe := func(role, stored, before string) r4Observation {
		return r4Observation{Role: role, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{prefix + "delivery_settings": {{Key: singleton, Columns: map[string]any{"last_error": stored}}}},
			Answers: map[string]identifierObservedAnswer{next: {RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"delivery_settings": {{Key: singleton, Columns: map[string]any{"operation": "changed",
					"before": map[string]any{"last_error": before}, "after": map[string]any{"last_error": calibration}}}}},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
			}}}}
	}
	compare := func(b, h r4Observation, window string) identifierComparisonResult {
		var cfg r4ComparisonConfig
		r4PreparedPermitSafetyCopies(&cfg, &b, prefix, window, bStored, hStored)
		return compareR4BToH(b, h, cfg)
	}
	b, h := observe("B", bStored, bStored), observe("H", hStored, hStored)
	if result := compare(b, h, next); !result.Equal {
		t.Fatalf("each side's image of its own stored text did not compare equal: %s", strings.Join(result.Differences, "; "))
	}
	if without := compare(b, h, ""); !r4PreparedDiffersAt(without, image) {
		t.Fatalf("without the next window %s compared equal, so this controls nothing: %s", image, strings.Join(without.Differences, "; "))
	}
	for name, images := range map[string][2]string{
		"H's-image-holding-B's-text":          {bStored, bStored},
		"H's-image-keeping-B's-lone-CR":       {bStored, strings.Replace(hStored, "B\nC", "B\rC", 1)},
		"H's-image-with-another-byte":         {bStored, hStored + "D"},
		"B's-image-of-a-text-B-did-not-store": {bStored + ":other", hStored},
	} {
		if result := compare(observe("B", bStored, images[0]), observe("H", hStored, images[1]), next); !r4PreparedDiffersAt(result, image) {
			t.Errorf("%s: no difference at %s: %v", name, image, result.Differences)
		}
	}
}

// TestPreparedCausePassInHoldsThePassToTheProcessItsWindowLaunched holds the evidence of a cause
// case's pass (r4PreparedCausePassIn) to the process a restart launched inside the pass's window: a
// log whose process registered and wrote its mode's line in the window passes, the line before the
// registration included, as a pass at start writes it; a log whose process registered before the
// window, one with no line holding the token, and one whose line falls past the window's close
// each fail naming it; a cut pass, which writes no line, is held to its registration alone.
func TestPreparedCausePassInHoldsThePassToTheProcessItsWindowLaunched(t *testing.T) {
	t.Parallel()
	open := time.Date(2026, 12, 20, 8, 9, 32, 0, time.UTC)
	window := identifierTimeWindow{Start: open, End: open.Add(5 * time.Second)}
	at := func(offset time.Duration) string { return open.Add(offset).Format("2006-01-02T15:04:05.000Z07:00") }
	registered := func(offset time.Duration) string {
		return "time=" + at(offset) + ` level=INFO msg="dispatch: registered this server process" instance=0195d1a0-3242-7000-8000-00000000c0de` + "\n"
	}
	failed := func(offset time.Duration) string {
		return "time=" + at(offset) + ` level=WARN msg="dispatch architecture: sync failed" project=R4ARCH repo=acme/r4arch error="GET http://127.0.0.1:1/repos/acme/r4arch/installation: status 503: R4P09CAUSEA\rR4P09CAUSEB"` + "\n"
	}
	ran := "time=" + at(1500*time.Millisecond) + ` level=INFO msg="dispatch duty: leased pass ran" lease=architecture-import` + "\n"
	token := r4PreparedCauseLogToken[r4PreparedCauseShortLoneCR]

	evidence, err := r4PreparedCausePassIn(failed(time.Second)+ran+registered(2*time.Second), githubreads.ArchitectureImport, token, window)
	if err != nil || !strings.Contains(evidence, "instance=0195d1a0-3242-7000-8000-00000000c0de") || !strings.Contains(evidence, "line_at="+open.Add(time.Second).Format(time.RFC3339Nano)) ||
		!strings.Contains(evidence, "architecture-import passes ran=1 cut_short=0 skipped=0") {
		t.Errorf("a pass of the process the window launched must pass naming its instance, line and lease lines, got %q (%v)", evidence, err)
	}
	if evidence, err := r4PreparedCausePassIn(registered(2*time.Second), githubreads.ArchitectureImport, "", window); err != nil || strings.Contains(evidence, "line_at=") {
		t.Errorf("a cut pass must be held to its process's registration alone, got %q (%v)", evidence, err)
	}
	for name, c := range map[string]struct {
		output string
		want   string
	}{
		"registered before the window": {registered(-time.Second) + failed(time.Second), "registered at 2026-12-20T08:09:31Z, outside the pass's window"},
		"no line holding the token":    {registered(2*time.Second) + ran, "wrote no architecture_import line holding the pass's token"},
		"a line past the window":       {registered(2*time.Second) + failed(6*time.Second), "wrote its architecture_import line at 2026-12-20T08:09:38Z, outside the pass's window"},
	} {
		_, err := r4PreparedCausePassIn(c.output, githubreads.ArchitectureImport, token, window)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the reading must fail naming %q, got %v", name, c.want, err)
		}
		t.Logf("%s: %v", name, err)
	}
}
