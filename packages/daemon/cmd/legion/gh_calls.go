package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

// `legion gh` records each call once (ghCallRecord), and writes it as a line of its call log
// (appendGhCallLog) when the call ends and, in a pod, as JSON lines, `"msg":"legion_gh_calls"`, on
// the container's log (ghContainerLog): one every ghCallReportEvery while gh runs and one when the
// call ends. The agent that ran the call reads none of them; docs/deployment.md names their
// fields. The relay observes upstream attempts and answers before streaming the body; neither
// output stream is read or changed to count requests.

// ghCallReportEvery is how often a call writes its line while gh runs, so a watch or a paged read
// writes one at least every minute. This package's tests set it shorter (TestMain).
var ghCallReportEvery = 50 * time.Second

// ghGuardCountsVar names, to a read a separate `legion gh` makes for a call's guard (the guard's
// own visibility reads, and the shared check's visibility read and fork-parent lookup), the file
// the call that runs the guard reads their counts from (ghCallRecord.openGuardFile).
const ghGuardCountsVar = "LEGION_GH_GUARD_COUNTS"

// ghLogWriteBound bounds a write to the container's log: a log nobody reads takes no line.
const ghLogWriteBound = 2 * time.Second

// ghLineMax is the most a line may be: a write of up to PIPE_BUF bytes to a pipe is never cut
// between two writers, so no other writer's bytes land inside the line. A line another writer to
// the same log left unfinished is still finished by this one.
const ghLineMax = 4096

// ghCallKind is which logs a call writes.
type ghCallKind int

const (
	// ghKindRun is a call gh runs, or one refused before it runs: a line of the call log, and its
	// lines on the container's log.
	ghKindRun ghCallKind = iota
	// ghKindCredential is `legion gh auth git-credential`, git's credential helper: a line of the
	// call log, and a line on the container's log only where it observed a fork read.
	ghKindCredential
	// ghKindGuardRead is a read a separate `legion gh` makes for a call's guard: one of the leak
	// guard's own visibility reads, or the shared check's visibility read or fork-parent lookup.
	// It writes no line of the call log; its counts are handed to the enclosing call's guard
	// counts (handGuardCounts), or, where that call names no file for them, written on a line of
	// its own marked visibility_read. As a relay's kind, it marks the guard's reads made in the
	// call's own process, whose requests count as the guard's (countRequest).
	ghKindGuardRead
	// ghKindPrePush owns the pre-push process's guard and parent reads. It writes no gh call
	// log, and no container line unless it made or refused a request.
	ghKindPrePush
)

// The guard field beside ghCheckedOnlyVisibility and ghNoRulesVisibility, how much of the leak
// guard ran over the call: none for a call no guard read (the rate-limit read, the guard's own
// read, a call refused before the guard), whole, and refused for a call the guard did not clear.
const (
	ghGuardNone    = "none"
	ghGuardWhole   = "whole"
	ghGuardRefused = "refused"
)

// ghCallRecord is the one record of a call. The caller sets its facts before reporting starts;
// relay observations and handed-over counts change under mu. kind is a fact every observation reads
// (countRequest): it is set before reporting starts, and guardReads, the one write after a relay
// may serve, takes mu.
type ghCallRecord struct {
	env    map[string]string
	start  time.Time
	kind   ghCallKind
	budget *ghBudget
	relays *ghRelays

	command, owner, repository, appSlug string
	// guard is how much of the leak guard ran, and guardSource where its visibility answer came
	// from (leakguard.VisibilitySource).
	guard, guardSource string
	// Guard requests stay separate from gh's own attempts, but share its outcome totals/routes.
	guardREST, guardGraphQL         int
	sentGuardREST, sentGuardGraphQL int
	guardFile                       *os.File

	mu sync.Mutex
	gh ghRequests

	// sent is what written lines carried, and unwritten how many lines the log did not take since
	// the last it took. The reporter and end write them, one after the other.
	sent      ghRequests
	unwritten int
	sink      *os.File
	sinkRead  bool
	stop      chan struct{}
	stopped   chan struct{}
}

// ghCallLine is the line, one JSON object. Each count is what the call made since its previous
// line, so a sum of every line of a span counts each request once; final is the last line, the
// only one with status.
type ghCallLine struct {
	Msg            string `json:"msg"`
	Time           string `json:"time"`
	Started        string `json:"started"`
	PID            int    `json:"pid"`
	Final          bool   `json:"final"`
	AppSlug        string `json:"app_slug,omitempty"`
	Role           string `json:"role"`
	Issue          string `json:"issue"`
	Session        string `json:"session,omitempty"`
	Owner          string `json:"owner,omitempty"`
	Repository     string `json:"repository,omitempty"`
	Command        string `json:"command"`
	VisibilityRead bool   `json:"visibility_read,omitempty"`
	Counted        bool   `json:"counted"`
	ghRequests
	Guard        string  `json:"guard,omitempty"`
	GuardSource  string  `json:"guard_source,omitempty"`
	GuardREST    int     `json:"guard_rest,omitempty"`
	GuardGraphQL int     `json:"guard_graphql,omitempty"`
	Unwritten    int     `json:"unwritten,omitempty"`
	Seconds      float64 `json:"seconds"`
	Status       *int    `json:"status,omitempty"`
}

// ghRequests is shared by the line and the guard hand-over file. Totals never depend on routes.
// REST includes unanswered upstream attempts, not locally refused requests.
type ghRequests struct {
	REST        int                      `json:"rest"`
	GraphQL     int                      `json:"graphql"`
	OtherHosts  int                      `json:"other_hosts"`
	Charged     int                      `json:"charged"`
	Revalidated int                      `json:"revalidated"`
	Refused     int                      `json:"refused"`
	CacheErrors int                      `json:"cache_errors"`
	RESTPaths   map[string]ghRouteCounts `json:"rest_paths,omitempty"`
	// ImmutableReads identifies the call's first ghImmutableListed immutable reads
	// (ghCallRecord.immutableRead), in order; ImmutableUnlisted counts its others.
	ImmutableReads    []string `json:"immutable_reads,omitempty"`
	ImmutableUnlisted int      `json:"immutable_unlisted,omitempty"`
}

type ghRouteCounts struct {
	Charged     int `json:"charged,omitempty"`
	Revalidated int `json:"revalidated,omitempty"`
	Refused     int `json:"refused,omitempty"`
}

func (r ghRouteCounts) plus(other ghRouteCounts) ghRouteCounts {
	return ghRouteCounts{r.Charged + other.Charged, r.Revalidated + other.Revalidated, r.Refused + other.Refused}
}

func (r ghRouteCounts) minus(other ghRouteCounts) ghRouteCounts {
	return ghRouteCounts{r.Charged - other.Charged, r.Revalidated - other.Revalidated, r.Refused - other.Refused}
}

const (
	ghRESTKeys   = 16
	ghRESTOther  = "(other)"
	ghRESTKeyMax = 64
)

// ghImmutableListed bounds the identities a call lists, which keeps its line within one write
// (ghLineMax) beside every other field at its longest, and its record's memory bounded where no
// line is ever written. An identity is ghImmutableIDBytes of a digest, in hexadecimal.
const (
	ghImmutableListed  = 16
	ghImmutableIDBytes = 8
)

func (r *ghRequests) addRoute(key string, counts ghRouteCounts) {
	if counts == (ghRouteCounts{}) {
		return
	}
	if r.RESTPaths == nil {
		r.RESTPaths = make(map[string]ghRouteCounts)
	}
	if len(key) > ghRESTKeyMax {
		key = key[:ghRESTKeyMax]
	}
	named := len(r.RESTPaths)
	if _, ok := r.RESTPaths[ghRESTOther]; ok {
		named--
	}
	if _, ok := r.RESTPaths[key]; !ok && named >= ghRESTKeys {
		key = ghRESTOther
	}
	r.RESTPaths[key] = r.RESTPaths[key].plus(counts)
}

// addImmutable lists id while fewer than ghImmutableListed are listed, and counts it past them. An
// id of another length, which only a damaged hand-over file holds, is counted, never listed.
func (r *ghRequests) addImmutable(id string) {
	if len(r.ImmutableReads) < ghImmutableListed && len(id) == 2*ghImmutableIDBytes {
		r.ImmutableReads = append(r.ImmutableReads, id)
		return
	}
	r.ImmutableUnlisted++
}

func (r ghRequests) plus(other ghRequests) ghRequests {
	sum := ghRequests{
		REST: r.REST + other.REST, GraphQL: r.GraphQL + other.GraphQL, OtherHosts: r.OtherHosts + other.OtherHosts,
		Charged: r.Charged + other.Charged, Revalidated: r.Revalidated + other.Revalidated,
		Refused: r.Refused + other.Refused, CacheErrors: r.CacheErrors + other.CacheErrors,
	}
	for key, counts := range r.RESTPaths {
		sum.addRoute(key, counts)
	}
	for key, counts := range other.RESTPaths {
		sum.addRoute(key, counts)
	}
	sum.ImmutableUnlisted = r.ImmutableUnlisted + other.ImmutableUnlisted
	for _, id := range r.ImmutableReads {
		sum.addImmutable(id)
	}
	for _, id := range other.ImmutableReads {
		sum.addImmutable(id)
	}
	return sum
}

// minus is what r counted beyond sent, which earlier successful writes carried.
func (r ghRequests) minus(sent ghRequests) ghRequests {
	d := ghRequests{
		REST: r.REST - sent.REST, GraphQL: r.GraphQL - sent.GraphQL, OtherHosts: r.OtherHosts - sent.OtherHosts,
		Charged: r.Charged - sent.Charged, Revalidated: r.Revalidated - sent.Revalidated,
		Refused: r.Refused - sent.Refused, CacheErrors: r.CacheErrors - sent.CacheErrors,
	}
	for key, counts := range r.RESTPaths {
		d.addRoute(key, counts.minus(sent.RESTPaths[key]))
	}
	// A call only appends identities, so sent's are the first of r's.
	d.ImmutableReads = slices.Clone(r.ImmutableReads[min(len(sent.ImmutableReads), len(r.ImmutableReads)):])
	d.ImmutableUnlisted = r.ImmutableUnlisted - sent.ImmutableUnlisted
	return d
}

// ghRESTKey names a REST request by its path after the repository, at most four segments,
// or the first two segments outside a repository. Digit-bearing segments become *.
func ghRESTKey(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	prefix, keep := "/", 2
	if len(segments) >= 3 && segments[0] == "repos" {
		segments, prefix, keep = segments[3:], "", 4
		if len(segments) == 0 {
			return "repo"
		}
	}
	segments = segments[:min(keep, len(segments))]
	for i, segment := range segments {
		if strings.ContainsAny(segment, "0123456789") {
			segments[i] = "*"
		}
	}
	key := prefix + strings.Join(segments, "/")
	if len(key) > ghRESTKeyMax {
		key = key[:ghRESTKeyMax]
	}
	return key
}

// ghImmutablePath says whether path names a resource whose content never changes: a job's log
// (each run attempt's jobs have ids of their own), a run attempt's log, an artifact's zip archive
// or a git blob. A run's latest log, which a rerun changes, is none.
func ghImmutablePath(path string) bool {
	var s [9]string
	n := 0
	for segment := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		if n == len(s) {
			return false
		}
		s[n] = segment
		n++
	}
	if n < 6 || s[0] != "repos" || s[1] == "" || s[2] == "" {
		return false
	}
	id := func(segment string) bool { return segment != "" && strings.Trim(segment, "0123456789") == "" }
	switch n {
	case 6:
		blob := s[5]
		return s[3] == "git" && s[4] == "blobs" && (len(blob) == 40 || len(blob) == 64) &&
			strings.Trim(blob, "0123456789abcdefABCDEF") == ""
	case 7:
		return s[3] == "actions" && id(s[5]) && ((s[4] == "jobs" && s[6] == "logs") || (s[4] == "artifacts" && s[6] == "zip"))
	case 9:
		return s[3] == "actions" && s[4] == "runs" && id(s[5]) && s[6] == "attempts" && id(s[7]) && s[8] == "logs"
	}
	return false
}

// newGhCall sets platform trust before any child or TLS work. Relays open sockets only on demand.
// Even on a budget error, the record owns its relays so the caller can end it normally.
func newGhCall(env map[string]string, stderr io.Writer) (*ghCallRecord, error) {
	ghRelayPlatformStart()
	call := &ghCallRecord{env: env, start: time.Now(), guard: ghGuardNone}
	if ghroute.CallerToken(env) == "" {
		call.appSlug = ghAppSlug(env)
	}
	var err error
	call.budget, err = newGhBudget(env, stderr)
	call.relays = newGhRelays(stderr, call)
	return call, err
}

func (c *ghCallRecord) observe(kind ghCallKind, request *http.Request, response *http.Response, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !strings.EqualFold(request.URL.Hostname(), "api.github.com"):
		c.gh.OtherHosts++
	case request.URL.Path == "/graphql":
		c.countRequest(kind, true)
	default:
		status := 0
		if err == nil && response != nil {
			status = response.StatusCode
		}
		c.observeREST(kind, request.Method, request.URL.Path, status)
		if id := c.immutableRead(request, status); id != "" {
			c.gh.addImmutable(id)
		}
	}
}

// immutableRead is the identity of a GET of a resource whose content never changes
// (ghImmutablePath), answered with that content (2xx) or a redirect to it (302), and "" for any
// other request. A redirect counts as a read, not as proof that its job finished. The identity is
// a digest of the exact path and the access context: for a call that runs as an App (appSlug),
// that App and its installation owner, which the App's hourly new token keeps; for any other call,
// a digest of the token its request carried, so two callers' tokens never share an identity.
// c.mu is held.
func (c *ghCallRecord) immutableRead(request *http.Request, status int) string {
	answered := status == http.StatusFound || (status >= 200 && status < 300)
	// The path is checked before the App and the owner are read: a guard's visibility read sets
	// them while its relay may serve (guardRepository), and reads no immutable resource.
	if request.Method != http.MethodGet || !answered || !ghImmutablePath(request.URL.Path) {
		return ""
	}
	digest := sha256.New()
	ghCacheKeyField(digest, "legion-gh immutable read v1")
	if c.appSlug != "" {
		ghCacheKeyField(digest, "app")
		ghCacheKeyField(digest, c.appSlug)
		ghCacheKeyField(digest, c.owner)
	} else {
		token := sha256.Sum256([]byte(request.Header.Get("Authorization")))
		ghCacheKeyField(digest, "token")
		_, _ = digest.Write(token[:])
	}
	ghCacheKeyField(digest, request.URL.Path)
	return hex.EncodeToString(digest.Sum(nil)[:ghImmutableIDBytes])
}

// observeREST counts one attempted REST request and the HTTP status actually received, if any.
// c.mu is held. A body interrupted after its headers still received that status.
func (c *ghCallRecord) observeREST(kind ghCallKind, method, path string, status int) {
	c.countRequest(kind, false)
	var outcome ghRouteCounts
	if status == http.StatusNotModified {
		c.gh.Revalidated++
		outcome.Revalidated = 1
	} else if status != 0 && (method != http.MethodGet || path != "/rate_limit") {
		c.gh.Charged++
		outcome.Charged = 1
	}
	c.gh.addRoute(ghRESTKey(path), outcome)
}

// countRequest assigns visibility attempts to the guard unless this record is the read itself.
// A pre-push's later parent reads belong to its own requests, after visibility has answered.
// c.mu is held.
func (c *ghCallRecord) countRequest(kind ghCallKind, graphql bool) {
	guard := c.kind != ghKindGuardRead &&
		(kind == ghKindGuardRead || (kind == ghKindPrePush && c.guardSource == ""))
	switch {
	case guard && graphql:
		c.guardGraphQL++
	case guard:
		c.guardREST++
	case graphql:
		c.gh.GraphQL++
	default:
		c.gh.REST++
	}
}

// curlRead is the guard's request hook, shared by visibility, parent and credential reads.
// The completion counts only a started child and the HTTP status its output actually contains.
func (c *ghCallRecord) curlRead(kind ghCallKind) func(context.Context, string) (func(leakguard.CurlResponse, error), error) {
	return func(ctx context.Context, path string) (func(leakguard.CurlResponse, error), error) {
		var reservation *ghBudgetReservation
		if c.budget != nil {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/"+path, nil)
			if err != nil {
				return nil, err
			}
			reservation, err = c.budget.reserve(request)
			if err != nil {
				if ghBudgetRefused(err) {
					c.refuse(request)
				}
				return nil, err
			}
		}
		return func(response leakguard.CurlResponse, _ error) {
			status, _ := response.Status()
			if response.Exit < 0 {
				status = 0
			}
			reservation.finish(status)
			if response.Exit < 0 {
				return
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			c.observeREST(kind, http.MethodGet, "/"+path, status)
		}, nil
	}
}

// refuse counts a REST request that the local budget did not send upstream. In particular,
// do not also observe the synthetic 429 as a GitHub answer.
func (c *ghCallRecord) refuse(request *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gh.Refused++
	c.gh.addRoute(ghRESTKey(request.URL.Path), ghRouteCounts{Refused: 1})
}

func (c *ghCallRecord) cacheError() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gh.CacheErrors++
}

// guardAnswered records only the answer's source. Curl attempts and outcomes come from curlRead,
// never from a successful visibility callback.
func (c *ghCallRecord) guardAnswered(source leakguard.VisibilitySource) {
	c.guardSource = string(source)
}

// guardRan notes how much of the guard ran over a call it answered with read and err.
func (c *ghCallRecord) guardRan(read leakguard.GhRead, err error) {
	switch {
	case err != nil:
		c.guard = ghGuardRefused
	case read == leakguard.GhReadCheckedOnly:
		c.guard = ghCheckedOnlyVisibility
	case read == leakguard.GhReadNoRules:
		c.guard = ghNoRulesVisibility
	default:
		c.guard = ghGuardWhole
	}
}

// visibility is the call log's visibility field: checked-only or no-rules where the guard read
// none, else the source of the answer it read.
func (c *ghCallRecord) visibility() string {
	if c.guard == ghCheckedOnlyVisibility || c.guard == ghNoRulesVisibility {
		return c.guard
	}
	return c.guardSource
}

// forkReads carries the credential helper's repository/owner attribution through ctx.
func (c *ghCallRecord) forkReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, ghForkReadKey{}, c)
}

// ghForkReadKey is the context key of ghCallRecord.forkReads.
type ghForkReadKey struct{}

func ghForkReadRecord(ctx context.Context) *ghCallRecord {
	call, _ := ctx.Value(ghForkReadKey{}).(*ghCallRecord)
	return call
}

// openGuardFile makes the file the guard's visibility reads hand their counts to, under the role's
// state home (xdgstate.StateHome), the one its call log is kept under (appendGhCallLog), and
// answers the environment the guard's children start from, environ with the file named in it.
// Where it cannot be made the reads write lines of their own, and the guard starts from this
// process's environment (nil).
func (c *ghCallRecord) openGuardFile(environ []string) []string {
	state := xdgstate.StateHome(func(name string) string { return c.env[name] })
	if state == "" {
		return nil
	}
	dir := filepath.Join(state, "legion-gh")
	if !ghStateDir(dir, os.Getuid()) {
		return nil
	}
	file, err := os.CreateTemp(dir, "guard-reads-")
	if err != nil {
		return nil
	}
	c.guardFile = file
	return append(environ, ghGuardCountsVar+"="+file.Name())
}

// readGuardFile adds what the guard's visibility reads handed back to the call's counts, and
// removes the file.
func (c *ghCallRecord) readGuardFile() {
	file := c.guardFile
	if file == nil {
		return
	}
	c.guardFile = nil
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var counts ghRequests
		if len(line) > 0 && json.Unmarshal(line, &counts) == nil {
			c.mu.Lock()
			c.guardREST += counts.REST
			c.guardGraphQL += counts.GraphQL
			counts.REST, counts.GraphQL = 0, 0
			c.gh = c.gh.plus(counts)
			c.mu.Unlock()
		}
	}
}

// handGuardCounts is a visibility read's hand-over of its counts to the call that ran the guard,
// and whether the file ghGuardCountsVar names took them: a regular file of this user's alone,
// which is no link. It hands over what no line of its own carried: a read that ran past
// ghCallReportEvery wrote one with what it had made by then.
func (c *ghCallRecord) handGuardCounts() bool {
	path := c.env[ghGuardCountsVar]
	if path == "" {
		return false
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() || !ghPrivate(info, os.Getuid()) {
		return false
	}
	c.mu.Lock()
	left := c.gh.minus(c.sent)
	left.REST += c.guardREST - c.sentGuardREST
	left.GraphQL += c.guardGraphQL - c.sentGuardGraphQL
	c.mu.Unlock()
	line, err := json.Marshal(left)
	if err != nil {
		return false
	}
	_, err = file.Write(append(line, '\n'))
	return err == nil
}

// startReporting starts the reporter, which writes the call's line every ghCallReportEvery until
// end. runGhChild starts it with gh, once every fact of the call is set.
func (c *ghCallRecord) startReporting() {
	c.stop, c.stopped = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(c.stopped)
		ticker := time.NewTicker(ghCallReportEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.report(false, 0)
			case <-c.stop:
				return
			}
		}
	}()
}

// end writes the call's logs, by its kind, with the status it exits with, and closes the
// container's log where a line of the call opened it (writeLine), whichever path it ends on.
func (c *ghCallRecord) end(status int) {
	c.relays.close()
	defer func() {
		if c.sink != nil {
			_ = c.sink.Close()
		}
	}()
	if c.stop != nil {
		close(c.stop)
		<-c.stopped
	}
	switch c.kind {
	case ghKindRun:
		appendGhCallLog(c.env, c.repository, c.command, c.visibility(), status)
	case ghKindCredential:
		appendGhCallLog(c.env, c.repository, c.command, c.visibility(), status)
		c.mu.Lock()
		made := c.gh.REST + c.gh.Refused
		c.mu.Unlock()
		if made == 0 {
			return
		}
	case ghKindGuardRead:
		if c.handGuardCounts() {
			return
		}
	case ghKindPrePush:
		c.mu.Lock()
		made := c.gh.REST + c.gh.GraphQL + c.gh.Refused + c.guardREST + c.guardGraphQL
		c.mu.Unlock()
		if made == 0 {
			return
		}
	}
	c.report(true, status)
}

// report writes the call's line: what it made since its last line that was written.
func (c *ghCallRecord) report(final bool, status int) {
	c.mu.Lock()
	gh := c.gh
	gh.RESTPaths = maps.Clone(c.gh.RESTPaths)
	gh.ImmutableReads = slices.Clone(c.gh.ImmutableReads)
	guardREST, guardGraphQL := c.guardREST, c.guardGraphQL
	c.mu.Unlock()
	line := ghCallLine{
		Msg: "legion_gh_calls", Time: time.Now().UTC().Format(time.RFC3339Nano), Started: c.start.UTC().Format(time.RFC3339Nano),
		PID: os.Getpid(), Final: final, AppSlug: ghLineValue(c.appSlug),
		Role: ghLineValue(c.env["LEGION_ROLE"]), Issue: ghLineValue(c.env["LEGION_ISSUE"]), Session: agentSession(c.env),
		Owner: ghLineValue(c.owner), Repository: ghLineValue(c.repository), Command: ghLineValue(c.command),
		VisibilityRead: c.kind == ghKindGuardRead, Counted: true, ghRequests: gh.minus(c.sent),
		Guard: c.guard, GuardSource: c.guardSource, Unwritten: c.unwritten,
		GuardREST: guardREST - c.sentGuardREST, GuardGraphQL: guardGraphQL - c.sentGuardGraphQL,
		Seconds: time.Since(c.start).Seconds(),
	}
	if final {
		line.Status = &status
	}
	data, err := json.Marshal(line)
	for err == nil && len(data) >= ghLineMax && len(line.RESTPaths) > 0 {
		// Escaped route text or large counters can exceed the usual bound. Fold routes into
		// (other), never discard them; sent still records the original cumulative counters.
		key := ""
		for route := range line.RESTPaths {
			if route != ghRESTOther && route > key {
				key = route
			}
		}
		if key == "" {
			break
		}
		line.RESTPaths[ghRESTOther] = line.RESTPaths[ghRESTOther].plus(line.RESTPaths[key])
		delete(line.RESTPaths, key)
		data, err = json.Marshal(line)
	}
	if err == nil && len(data) < ghLineMax && c.writeLine(append(data, '\n')) {
		c.sent, c.sentGuardREST, c.sentGuardGraphQL, c.unwritten = gh, guardREST, guardGraphQL, 0
	} else if c.sink != nil {
		c.unwritten++
	}
}

// ghLineValue bounds a metadata field to 256 JSON bytes, including escapes. Together with route
// folding this keeps every line within one atomic pipe write even for control-heavy input.
func ghLineValue(value string) string {
	size := 0
	for i := 0; i < len(value); {
		r, width := utf8.DecodeRuneInString(value[i:])
		n := width
		switch r {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n = 2
		case '<', '>', '&', '\u2028', '\u2029':
			n = 6
		default:
			if r < 0x20 || (r == utf8.RuneError && width == 1) {
				n = 6
			}
		}
		if size+n > 256 {
			return value[:i]
		}
		size += n
		i += width
	}
	return value
}

// writeLine writes data, one line, on the container's log (ghContainerLog), and says whether it
// was written. A call with no such log writes nothing.
func (c *ghCallRecord) writeLine(data []byte) bool {
	if !c.sinkRead {
		c.sinkRead = true
		c.sink = ghContainerLog(c.env)
	}
	if c.sink == nil {
		return false
	}
	if err := c.sink.SetWriteDeadline(time.Now().Add(ghLogWriteBound)); err != nil {
		return false
	}
	_, err := c.sink.Write(data)
	return err == nil
}

const ghCallLogBytes = 1 << 20

// appendGhCallLog appends one line for this call to the role's call log, under the state home of
// the environment the call ran in (xdgstate.StateHome): a pane told no XDG_STATE_HOME, or a
// relative one, keeps its log under the operator's own `.local/state`, and only a call told
// neither an absolute XDG_STATE_HOME nor a HOME writes nothing.
func appendGhCallLog(env map[string]string, repo, commandPath, visibility string, status int) {
	state := xdgstate.StateHome(func(name string) string { return env[name] })
	if state == "" {
		return
	}
	dir := filepath.Join(state, "legion-gh")
	if !ghStateDir(dir, os.Getuid()) {
		return
	}
	lock, err := os.OpenFile(filepath.Join(dir, "calls.log.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if err := lock.Chmod(0o600); err != nil {
		return
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()

	path := filepath.Join(dir, "calls.log")
	log, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	if err := log.Chmod(0o600); err == nil {
		_, _ = fmt.Fprintf(log, "time=%s role=%s issue=%s repository=%s path=%s visibility=%s status=%d\n",
			time.Now().UTC().Format(time.RFC3339Nano),
			ghCallLogValue(env["LEGION_ROLE"]),
			ghCallLogValue(env["LEGION_ISSUE"]),
			ghCallLogValue(repo),
			ghCallLogValue(commandPath),
			ghCallLogValue(visibility),
			status,
		)
	}
	_ = log.Close()
	trimGhCallLog(path)
}

func ghCallLogValue(value string) string {
	return strconv.Quote(ghCallLogCut(value))
}

// ghCallLogCut limits each call-log field to its first 256 bytes.
func ghCallLogCut(value string) string {
	const max = 256
	if len(value) > max {
		value = value[:max]
	}
	return value
}

func trimGhCallLog(path string) {
	log, err := os.Open(path)
	if err != nil {
		return
	}
	defer log.Close()
	info, err := log.Stat()
	if err != nil || info.Size() <= ghCallLogBytes {
		return
	}
	if _, err := log.Seek(info.Size()-ghCallLogBytes, io.SeekStart); err != nil {
		return
	}
	kept, err := io.ReadAll(io.LimitReader(log, ghCallLogBytes))
	if err != nil {
		return
	}
	if cut := bytes.IndexByte(kept, '\n'); cut >= 0 {
		kept = kept[cut+1:]
	}
	ghReplaceFile(path, ".calls-", kept)
}

// ghShimSearch bounds the walk up the process tree to the role's shim.
const ghShimSearch = 64

// ghIsShim says whether the `worker-shim` process at pid, above a call under env, is the role's
// shim whose standard error is the container's log (ghRoleShim). This package's tests replace it
// (TestMain), so that the `legion gh` they run writes only on a stand-in shim they name, and never
// on the log of a role's pod the tests run in.
var ghIsShim = ghRoleShim

// ghRoleShim takes a `worker-shim` above a role's process, one whose environment names its role
// (LEGION_ROLE, which a role's launch sets), as the role's shim, and none above any other.
func ghRoleShim(env map[string]string, _ int) bool {
	return env["LEGION_ROLE"] != ""
}

// ghContainerLog opens the container's log for a line: the standard error of the role's `legion
// worker-shim`, the nearest process above this one whose argv[1] is `worker-shim`, where ghIsShim
// takes it and that standard error is a pipe. In a pod that pipe is the role's stream of the
// `roles` container's log, which the launcher writes behind the role's prefix (internal/launcher's
// roleLog); the agent's tool calls read pipes of their own. In a tmux pane it is the pane's
// terminal, which is no pipe. The shim runs in the role's own user namespace as the role's user
// (internal/launcher's roleinit_linux.go), so this process may open /proc/<pid>/fd/2; it opens it
// without blocking, so a write the log does not take within ghLogWriteBound is given up.
func ghContainerLog(env map[string]string) *os.File {
	pid := os.Getppid()
	for range ghShimSearch {
		if pid <= 1 {
			return nil
		}
		proc := "/proc/" + strconv.Itoa(pid)
		argv, err := os.ReadFile(proc + "/cmdline")
		if err != nil {
			return nil
		}
		if args := strings.Split(string(argv), "\x00"); len(args) > 1 && args[1] == "worker-shim" {
			if !ghIsShim(env, pid) {
				return nil
			}
			return ghOpenPipe(proc + "/fd/2")
		}
		if pid = ghParentOf(proc); pid < 0 {
			return nil
		}
	}
	return nil
}

// ghParentOf is the parent pid /proc/<pid>/stat names, after the command's name in parentheses,
// which may hold any byte, and -1 where it cannot be read.
func ghParentOf(proc string) int {
	stat, err := os.ReadFile(proc + "/stat")
	if err != nil {
		return -1
	}
	at := bytes.LastIndexByte(stat, ')')
	if at < 0 {
		return -1
	}
	fields := strings.Fields(string(stat[at+1:]))
	if len(fields) < 2 {
		return -1
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return -1
	}
	return parent
}

// ghOpenPipe opens path for writing where it is a pipe, and nil otherwise: a terminal or a file is
// never opened.
func ghOpenPipe(path string) *os.File {
	if info, err := os.Stat(path); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return nil
	}
	file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil
	}
	if info, err := file.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		_ = file.Close()
		return nil
	}
	return file
}

// ghCallOwner is the owner whose installation's token the call runs with: the owner of the bundle's
// directory dir is, where it is one of LEGION_GH_OWNERS_DIR's, which a repository a configured
// rename moved is answered from too; else the owner the call names, as under a caller's token.
// leakCheckPrePush hands this the environment of the guard's visibility read (ghGuardReadEnviron)
// and the directory ghroute.DirFor routes the pushed repository to, else GH_CONFIG_DIR.
func ghCallOwner(env map[string]string, dir, named string) string {
	owners := env["LEGION_GH_OWNERS_DIR"]
	if ghroute.CallerToken(env) == "" && owners != "" && dir != "" && filepath.Dir(filepath.Clean(dir)) == filepath.Clean(owners) {
		return filepath.Base(dir)
	}
	return named
}

// ghAppSlug is the app_slug of a call's line: env's GIT_AUTHOR_NAME less its "[bot]" suffix, the
// GitHub App a role's commits are authored as (runtime's identity environment), and "" where the
// name does not end in it. A line names it only where gh is handed no caller's token, and each
// caller reads it from the environment that decides the line's owner (ghCallOwner), so the two
// travel together.
func ghAppSlug(env map[string]string) string {
	if name := env["GIT_AUTHOR_NAME"]; strings.HasSuffix(name, "[bot]") {
		return strings.TrimSuffix(name, "[bot]")
	}
	return ""
}
