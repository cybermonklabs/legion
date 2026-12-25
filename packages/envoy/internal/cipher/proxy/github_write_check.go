// packages/envoy/internal/cipher/proxy/github_write_check.go
// The leak check of a write to GitHub's API: the body of each POST, PATCH, PUT and DELETE the
// airlock carries to the GitHub API host, but a GraphQL request whose document is queries alone,
// goes to `legion leak-check text` on its standard input before it goes to GitHub. Only a finding
// refuses: legion's exit 3 answers the command 403 and GitHub is sent nothing. Every other answer -
// no legion, a check legion could not finish, a check past its bound, a body the check does not
// read - lets the write go on unchecked to the proxy's other checks and GitHub, with one line that
// says why the check did not finish, and a count.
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
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	// writeUncheckedMessage is the message of the one line a write the check did not finish logs,
	// at WARN, with why it did not. The write then goes on to the proxy's checks after this one,
	// which can still refuse it, and to GitHub.
	writeUncheckedMessage = "airlock proxy: LEAK CHECK DID NOT FINISH, so a GitHub write goes on unchecked"
	// codeLeakCheckRefused is the code of the 403 a write the check refused is answered with.
	codeLeakCheckRefused = "LEAK_CHECK_REFUSED"
	// leakCheckRefused is that refusal's words: never legion's own, which can quote what it found.
	leakCheckRefused = "the shared public leak check refused this write's body: it holds a credential, a customer's name or private code"
	// maxCheckedWriteBody is the largest body the check reads, 4 MiB: an issue, a comment or a pull
	// request body is a few kilobytes, and the check holds the whole body in memory before it goes on.
	maxCheckedWriteBody = 4 << 20
	// writeCheckBound is how long the check may hold a write - the read of its body and legion's run
	// together - before the write goes on unchecked, unless Options.WriteCheckBound names another.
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
		"Writes to the GitHub API host whose body the airlock's proxy on this pod gave the shared public leak check. answer is clean for a write the check passed, refused for one it refused, which GitHub was not sent, and unchecked for one the check did not finish, which goes on unchecked to the proxy's other checks and GitHub. profile is the configured profile or secret name the write was handled for.")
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

// writes reports whether r is a write to the GitHub API host the check reads: a POST, a PATCH, a
// PUT or a DELETE, which can carry a body too (the contents API deletes a file with a commit
// message in one).
func writes(r *http.Request, host, apiHost string) bool {
	if host != apiHost {
		return false
	}
	switch r.Method {
	case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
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

// writeRefused checks the body of r, a write to the GitHub API host handled for chosen, and answers
// whether it refused it, which it has then answered. A write it did not refuse goes on with its
// body as the command sent it, byte for byte, whether the check read that body or not. A write with
// no body, as most DELETEs are, or an empty one, gives the check nothing to read and counts as
// nothing. The check can hold the write for up to its bound after the request read its grants, so a
// write whose body it read is held to those grants again before it goes on (carriedStill): one
// whose grant stopped carrying it meanwhile is refused as the watch of a carried call would end it.
func (s *Server) writeRefused(w http.ResponseWriter, r *http.Request, presented requests.AirlockConnection, info connInfo, chosen pair) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	c := info.callFor(chosen)
	started := s.clock.Now()
	ctx, cancel := context.WithTimeout(r.Context(), s.writeCheck.bound)
	defer cancel()
	body, why := readCheckedBody(ctx, r, s.writeCheck.maxBody)
	if why == "" && len(body) != 0 && graphQLRead(r, body) {
		return false
	}
	result := writeUnchecked
	switch {
	case why == "" && len(body) == 0:
		result = ""
	case why == "":
		result, why = s.writeCheck.run(ctx, body)
	}
	if result != "" {
		s.writeCheck.count(result, c.chosen.name, s.clock.Now().Sub(started))
	}
	if result == writeRefused {
		s.refuse(w, r, c, http.StatusForbidden, codeLeakCheckRefused, leakCheckRefused)
		return true
	}
	if cut := s.carriedStill(r.Context(), presented, info, chosen); cut != nil {
		s.refuse(w, r, c, cut.status, cut.code, cut.why)
		return true
	}
	if result == writeUnchecked {
		s.log.Warn(writeUncheckedMessage, answer.ClipFields([]any{
			"answer_id", answerOf(w).ID(), "grant", c.grant.GrantID, "secret", c.chosen.name,
			"host", c.host, "method", r.Method, "path", r.URL.Path, "route", c.route, "why", why,
		})...)
	}
	return false
}

// carriedStill is why the grants behind a write the check held no longer carry it, and nil while
// they do: one read of each grant the write depends on, made now, judged as the watch judges a
// carried call at each of its reads (readCarried, carryRefusal). presented is what the write's own
// request read of its connection's grant, and info.grant the grant it is handled for.
func (s *Server) carriedStill(ctx context.Context, presented requests.AirlockConnection, info connInfo, chosen pair) *cutCall {
	presentedReading := s.readCarried(ctx, info.password, presented.Operator, info.handledBy == "")
	handledReading := presentedReading
	if info.handledBy != "" {
		handledReading = s.readCarried(ctx, info.handledBy, info.grant.Operator, true)
	}
	return s.carryRefusal(s.clock.Now(), info, chosen, presentedReading, handledReading)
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

// readCheckedBody reads r's body, which r has, for the check, until ctx ends, and puts it back on r
// for the call to send on, byte for byte and in its own framing: r's ContentLength is left as the
// command sent it, so a chunked body stays chunked and keeps its trailers. It answers the body and
// "" where it was read whole within limit bytes before ctx ended, and else why the check does not
// read it: a body that is compressed, longer than limit, failed to read, or had not all arrived when
// ctx ended. Such a body goes on whole, the bytes read before the stop in front of the rest, which a
// reader of the body's own (bodyRead) goes on reading as the call sends it, and the error the reads
// ended with, if they have, after them.
func readCheckedBody(ctx context.Context, r *http.Request, limit int) ([]byte, string) {
	if len(r.Header.Values("Content-Encoding")) != 0 {
		return nil, "the body carries a Content-Encoding, which the check does not decode"
	}
	reading := newBodyRead(r.Context(), r.Body)
	var body []byte
	for {
		select {
		case chunk := <-reading.chunks:
			body = append(body, chunk.bytes...)
			reading.failed = chunk.err
			switch {
			case len(body) > limit:
				r.Body = reading.after(body)
				return nil, "the body is larger than " + strconv.Itoa(limit) + " bytes, the most the check reads"
			case errors.Is(chunk.err, io.EOF):
				r.Body = io.NopCloser(bytes.NewReader(body))
				return body, ""
			case chunk.err != nil:
				r.Body = reading.after(body)
				return nil, "the body could not be read"
			}
		case <-ctx.Done():
			r.Body = reading.after(body)
			return nil, "the body did not arrive within the check's bound"
		}
	}
}

// bodyChunk is one read of a body: the bytes it read and the error it ended with.
type bodyChunk struct {
	bytes []byte
	err   error
}

// bodyRead reads a request's body on a goroutine of its own and hands each read over, so the check
// can stop waiting for a body at its bound while a read is still blocked on the command. Once the
// check stops, the call sends on what the goroutine goes on to read (after). The goroutine ends at
// the body's end or error, when the call closes the body, or when the request's handler returns.
type bodyRead struct {
	body   io.ReadCloser
	chunks chan bodyChunk
	closed chan struct{}
	once   sync.Once
	// pending is what the call has not yet read of the last chunk, and failed the error the reads
	// ended with, once one has.
	pending []byte
	failed  error
}

func newBodyRead(request context.Context, body io.ReadCloser) *bodyRead {
	b := &bodyRead{body: body, chunks: make(chan bodyChunk), closed: make(chan struct{})}
	go func() {
		for {
			buffer := make([]byte, 32<<10)
			n, err := body.Read(buffer)
			if n == 0 && err == nil {
				continue
			}
			select {
			case b.chunks <- bodyChunk{buffer[:n], err}:
			case <-b.closed:
				return
			case <-request.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return b
}

// after is the body the call sends on once the check has stopped reading it: read, the bytes the
// check read, then the rest as the goroutine reads it.
func (b *bodyRead) after(read []byte) io.ReadCloser {
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), b), b}
}

func (b *bodyRead) Read(p []byte) (int, error) {
	for len(b.pending) == 0 {
		if b.failed != nil {
			return 0, b.failed
		}
		select {
		case chunk := <-b.chunks:
			b.pending, b.failed = chunk.bytes, chunk.err
		case <-b.closed:
			return 0, http.ErrBodyReadAfterClose
		}
	}
	n := copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}

// Close ends the goroutine's wait to hand a read over and closes the body under it.
func (b *bodyRead) Close() error {
	b.once.Do(func() { close(b.closed) })
	return b.body.Close()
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
