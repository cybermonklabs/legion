// packages/envoy/internal/cipher/proxy/github_write_check.go
// The leak check of a write to GitHub's API: the body of each POST, PATCH and PUT the airlock
// carries to the GitHub API host, but a GraphQL request whose document is queries alone, goes to
// `legion leak-check text` on its standard input before it goes to GitHub. Only a finding
// refuses: legion's exit 3 answers the command 403 and GitHub is sent nothing. Every other answer -
// no legion, a check legion could not finish, a check past its bound, a body the check does not
// read - sends the write, with one line that says it went out unchecked and why, and a count.
package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	// writeUncheckedMessage is the message of the one line a write the check did not finish logs,
	// at WARN, with why it did not.
	writeUncheckedMessage = "airlock proxy: LEAK CHECK DID NOT FINISH, so a GitHub write went out unchecked"
	// codeLeakCheckRefused is the code of the 403 a write the check refused is answered with.
	codeLeakCheckRefused = "LEAK_CHECK_REFUSED"
	// leakCheckRefused is that refusal's words: never legion's own, which can quote what it found.
	leakCheckRefused = "the shared public leak check refused this write's body: it holds a credential, a customer's name or private code"
	// maxCheckedWriteBody is the largest body the check reads, 4 MiB: an issue, a comment or a pull
	// request body is a few kilobytes, and the check holds the whole body in memory before it goes on.
	maxCheckedWriteBody = 4 << 20
	// writeCheckBound is how long a check may run before its write goes out unchecked, unless
	// Options.WriteCheckBound names another.
	writeCheckBound = 10 * time.Second
	// writeCheckKind is the kind legion's check is named by in what legion prints.
	writeCheckKind = "github write"
	// legionUnfinishedPrefix starts the line legion prints when its own check did not finish.
	legionUnfinishedPrefix = "LEAK CHECK DID NOT FINISH: "
	// maxLegionOutput is how much of what legion prints the check keeps.
	maxLegionOutput = 64 << 10
)

// The answers a check counts under.
const (
	writeClean     = "clean"
	writeRefused   = "refused"
	writeUnchecked = "unchecked"
)

// NewGitHubWriteChecks registers broker_airlock_github_write_checks_total on r, the counter
// Options.WriteChecks takes.
func NewGitHubWriteChecks(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_airlock_github_write_checks_total",
		"Writes to the GitHub API host whose body the airlock's proxy on this pod gave the shared public leak check. answer is clean for a write the check passed, refused for one it refused, which GitHub was not sent, and unchecked for one the check did not finish, which went out unchecked. profile is the configured profile or secret name the write was handled for.")
}

// NewGitHubWriteCheckSeconds registers broker_airlock_github_write_check_seconds on r, the
// histogram Options.WriteCheckSeconds takes.
func NewGitHubWriteCheckSeconds(r *metrics.Registry) *metrics.Histogram {
	return r.NewHistogram("broker_airlock_github_write_check_seconds",
		"How long the airlock's proxy on this pod held a write to the GitHub API host for the shared public leak check, by the check's answer.",
		[]float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30})
}

// writeCheck is the check Options.WriteCheckLegion turns on, nil while it names no legion.
type writeCheck struct {
	legion  string
	bound   time.Duration
	maxBody int
	checks  *metrics.Counter
	seconds *metrics.Histogram
}

// newWriteCheck is the check of o, nil for an o that names no legion.
func newWriteCheck(o Options) *writeCheck {
	if o.WriteCheckLegion == "" {
		return nil
	}
	c := &writeCheck{legion: o.WriteCheckLegion, bound: o.WriteCheckBound, maxBody: o.WriteCheckMaxBody, checks: o.WriteChecks, seconds: o.WriteCheckSeconds}
	if c.bound <= 0 {
		c.bound = writeCheckBound
	}
	if c.maxBody <= 0 {
		c.maxBody = maxCheckedWriteBody
	}
	return c
}

// writes reports whether r is a write to the GitHub API host the check reads: a POST, a PATCH or a
// PUT.
func writes(r *http.Request, host, apiHost string) bool {
	return host == apiHost && (r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodPut)
}

// graphQLRead reports whether body is a GraphQL request whose document is queries alone, which
// writes nothing.
func graphQLRead(r *http.Request, body []byte) bool {
	if r.URL.Path != githubGraphQLPath {
		return false
	}
	graphql := parseGitHubGraphQL(body)
	if !graphql.read {
		return false
	}
	operations := graphQLOperationTypes(graphql.tokens)
	for _, operation := range operations {
		if operation != "query" {
			return false
		}
	}
	return len(operations) > 0
}

// writeRefused checks the body of r, a write to the GitHub API host, and answers whether it
// refused it, which it has then answered. A write it did not refuse goes on with its body as the
// command sent it, byte for byte, whether the check read that body or not.
func (s *Server) writeRefused(w http.ResponseWriter, r *http.Request, c call) bool {
	started := s.clock.Now()
	body, why := readCheckedBody(r, s.writeCheck.maxBody)
	if why == "" && graphQLRead(r, body) {
		return false
	}
	result := writeUnchecked
	if why == "" {
		result, why = s.writeCheck.run(r.Context(), body)
	}
	s.writeCheck.count(result, c.chosen.name, s.clock.Now().Sub(started))
	switch result {
	case writeRefused:
		s.refuse(w, r, c, http.StatusForbidden, codeLeakCheckRefused, leakCheckRefused)
		return true
	case writeUnchecked:
		s.log.Warn(writeUncheckedMessage, answer.ClipFields([]any{
			"answer_id", answerOf(w).ID(), "grant", c.grant.GrantID, "secret", c.chosen.name,
			"host", c.host, "method", r.Method, "path", r.URL.Path, "route", c.route, "why", why,
		})...)
	}
	return false
}

// count records one check's answer and how long it held its write.
func (c *writeCheck) count(result, profile string, took time.Duration) {
	if c.checks != nil {
		c.checks.Inc([2]string{"answer", result}, [2]string{"profile", profile})
	}
	if c.seconds != nil {
		c.seconds.Observe(took.Seconds(), [2]string{"answer", result})
	}
}

// readCheckedBody reads r's body for the check and puts it back on r for the call to send on, byte
// for byte: the body and "" where it was read whole within limit bytes, and else why the check
// does not read it, which r still sends on whole.
func readCheckedBody(r *http.Request, limit int) ([]byte, string) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, ""
	}
	if len(r.Header.Values("Content-Encoding")) != 0 {
		return nil, "the body carries a Content-Encoding, which the check does not decode"
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err == nil && len(body) <= limit {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		return body, ""
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	if err != nil {
		return nil, "the body could not be read"
	}
	return nil, "the body is larger than " + strconv.Itoa(limit) + " bytes, the most the check reads"
}

const (
	// writeCheckGrace is how long legion has, once the bound asks it to stop, to stop what it
	// started before its process group is killed: Legion runs the shared check in a process group
	// of its own, which a kill of legion's group does not reach, and stops it on SIGTERM.
	writeCheckGrace = 3 * time.Second
	// manifestVariable pins the shared check legion runs. Without it a Legion that finds no shared
	// check answers exit 0 having scanned nothing, so an exit 0 is no evidence of a scan.
	manifestVariable = "LEGION_LEAK_CHECKER_MANIFEST_SHA256"
)

// run gives body to legion leak-check text and answers what legion made of it: writeRefused for
// exit 3, writeClean for exit 0 under a pinned shared check, and writeUnchecked, with why, for
// every other end: a legion path that is not absolute, which is not run, an exit 0 with no pin,
// and the bound's. At the bound legion's process group is sent SIGTERM, on which Legion stops the
// shared check it started, and is killed writeCheckGrace later.
func (c *writeCheck) run(ctx context.Context, body []byte) (result, why string) {
	if !filepath.IsAbs(c.legion) {
		return writeUnchecked, "BROKER_GITHUB_WRITE_CHECK_LEGION names no absolute path"
	}
	ctx, cancel := context.WithTimeout(ctx, c.bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.legion, "leak-check", "text", writeCheckKind)
	cmd.Env = writeCheckEnv(os.Environ(), c.bound)
	cmd.Stdin = bytes.NewReader(body)
	output := &cappedBuffer{limit: maxLegionOutput}
	cmd.Stdout, cmd.Stderr = io.Discard, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = writeCheckGrace
	err := cmd.Run()
	if ctx.Err() != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var exit *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return writeUnchecked, "the check ran out of its bound of " + c.bound.String()
	case err == nil:
		if why, said := legionUnfinished(output.String()); said {
			return writeUnchecked, why
		}
		if os.Getenv(manifestVariable) == "" {
			return writeUnchecked, manifestVariable + " is unset, so legion's exit 0 does not show the shared check ran"
		}
		return writeClean, ""
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		return writeRefused, ""
	case errors.As(err, &exit):
		return writeUnchecked, "legion answered exit " + strconv.Itoa(exit.ExitCode())
	}
	return writeUnchecked, "legion could not be started: " + err.Error()
}

// legionUnfinished is the why of the line legion prints when its own check did not finish, which
// is legion's own words and never the write's bytes, and whether it printed one.
func legionUnfinished(printed string) (string, bool) {
	for line := range strings.Lines(printed) {
		said, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), legionUnfinishedPrefix)
		if !ok {
			continue
		}
		if at := strings.LastIndex(said, ". This "); at >= 0 {
			said = said[:at]
		}
		return "legion: " + strings.TrimSuffix(strings.TrimSpace(said), "."), true
	}
	return "", false
}

// writeCheckEnv is the environment legion runs the check in: the broker's PATH, HOME, TMPDIR and
// XDG_STATE_HOME, and its settings of the shared check (PUBLIC_LEAK_CHECK*, LEGION_LEAK_CHECK*),
// and no other variable of the broker's, its credentials and the retired private-name rule file
// among them; and LEGION_LEAK_CHECK_DEADLINE, the check's bound in seconds, for a Legion whose
// guard reads it. The bound holds whether or not Legion reads it.
func writeCheckEnv(environ []string, bound time.Duration) []string {
	var env []string
	for _, variable := range environ {
		name, _, _ := strings.Cut(variable, "=")
		switch {
		case name == "PATH", name == "HOME", name == "TMPDIR", name == "XDG_STATE_HOME",
			strings.HasPrefix(name, "PUBLIC_LEAK_CHECK"), strings.HasPrefix(name, "LEGION_LEAK_CHECK"):
			env = append(env, variable)
		}
	}
	return append(env, "LEGION_LEAK_CHECK_DEADLINE="+strconv.FormatFloat(bound.Seconds(), 'f', -1, 64))
}

// cappedBuffer keeps the first limit bytes written to it and drops the rest, and never fails a
// write, so a process that prints more than the check keeps is not stopped by it.
type cappedBuffer struct {
	kept  bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.kept.Len(); room > 0 {
		b.kept.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.kept.String() }
