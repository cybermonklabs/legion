package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

var ghCallReportEvery = 50 * time.Second

const ghGuardCountsVar = "LEGION_GH_GUARD_COUNTS"

const ghLogWriteBound = 2 * time.Second

const ghLineMax = 4096

type ghCallKind int

const (
	ghKindRun ghCallKind = iota
	ghKindCredential
	ghKindGuardRead
	ghKindPrePush
)

const (
	ghGuardNone    = "none"
	ghGuardWhole   = "whole"
	ghGuardRefused = "refused"
)

type ghCallRecord struct {
	env    map[string]string
	start  time.Time
	kind   ghCallKind
	relays *ghRelays

	command, owner, repository, appSlug string
	guard, guardSource                  string
	guardREST, guardGraphQL             int
	sentGuardREST, sentGuardGraphQL     int
	guardFile                           *os.File

	mu sync.Mutex
	gh ghRequests

	sent           ghRequests
	unwritten      int
	quotaUnwritten atomic.Uint64
	sink           *os.File
	sinkRoot       string
	sinkOnce       sync.Once
	stop           chan struct{}
	stopped        chan struct{}
}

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

type ghRequests struct {
	REST        int                      `json:"rest"`
	GraphQL     int                      `json:"graphql"`
	OtherHosts  int                      `json:"other_hosts"`
	Charged     int                      `json:"charged"`
	Revalidated int                      `json:"revalidated"`
	Refused     int                      `json:"refused"`
	CacheErrors int                      `json:"cache_errors"`
	RESTPaths   map[string]ghRouteCounts `json:"rest_paths,omitempty"`
}

type ghRouteCounts struct {
	Charged     int `json:"charged,omitempty"`
	Revalidated int `json:"revalidated,omitempty"`
	First       int `json:"first,omitempty"`
	Repeated    int `json:"repeated,omitempty"`
}

func (r ghRouteCounts) plus(other ghRouteCounts) ghRouteCounts {
	return ghRouteCounts{r.Charged + other.Charged, r.Revalidated + other.Revalidated, r.First + other.First, r.Repeated + other.Repeated}
}

func (r ghRouteCounts) minus(other ghRouteCounts) ghRouteCounts {
	return ghRouteCounts{r.Charged - other.Charged, r.Revalidated - other.Revalidated, r.First - other.First, r.Repeated - other.Repeated}
}

const (
	ghRESTKeys   = 16
	ghRESTOther  = "(other)"
	ghRESTKeyMax = 64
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

func (r ghRequests) plus(other ghRequests) ghRequests {
	sum := ghRequests{
		REST: r.REST + other.REST, GraphQL: r.GraphQL + other.GraphQL, OtherHosts: r.OtherHosts + other.OtherHosts,
		Charged: r.Charged + other.Charged, Revalidated: r.Revalidated + other.Revalidated,
		CacheErrors: r.CacheErrors + other.CacheErrors,
	}
	for key, counts := range r.RESTPaths {
		sum.addRoute(key, counts)
	}
	for key, counts := range other.RESTPaths {
		sum.addRoute(key, counts)
	}
	return sum
}

func (r ghRequests) minus(sent ghRequests) ghRequests {
	d := ghRequests{
		REST: r.REST - sent.REST, GraphQL: r.GraphQL - sent.GraphQL, OtherHosts: r.OtherHosts - sent.OtherHosts,
		Charged: r.Charged - sent.Charged, Revalidated: r.Revalidated - sent.Revalidated,
		CacheErrors: r.CacheErrors - sent.CacheErrors,
	}
	for key, counts := range r.RESTPaths {
		d.addRoute(key, counts.minus(sent.RESTPaths[key]))
	}
	return d
}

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

func newGhCall(env map[string]string, stderr io.Writer) *ghCallRecord {
	ghRelayPlatformStart()
	call := &ghCallRecord{env: env, start: time.Now(), guard: ghGuardNone}
	if ghroute.CallerToken(env) == "" {
		call.appSlug = ghAppSlug(env)
	}
	call.relays = newGhRelays(stderr, call)
	return call
}

func (c *ghCallRecord) observe(kind ghCallKind, request *http.Request, response *http.Response, err error) {
	status := 0
	if err == nil && response != nil {
		status = response.StatusCode
	}
	read := c.relays.cache.finishedRead(request, status, c.cacheError)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !strings.EqualFold(request.URL.Hostname(), "api.github.com"):
		c.gh.OtherHosts++
	case request.URL.Path == "/graphql":
		c.countRequest(kind, true)
	default:
		c.observeREST(kind, request.Method, request.URL.Path, status, read)
	}
}

func (c *ghCallRecord) observeREST(kind ghCallKind, method, path string, status int, read ghRouteCounts) {
	c.countRequest(kind, false)
	if status == http.StatusNotModified {
		c.gh.Revalidated++
		read.Revalidated = 1
	} else if status != 0 && (method != http.MethodGet || path != "/rate_limit") {
		c.gh.Charged++
		read.Charged = 1
	}
	c.gh.addRoute(ghRESTKey(path), read)
}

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

func (c *ghCallRecord) curlRead(kind ghCallKind) func(string, leakguard.CurlResponse) {
	return func(path string, response leakguard.CurlResponse) {
		if response.Exit < 0 {
			return
		}
		status, _ := response.Status()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.observeREST(kind, http.MethodGet, "/"+path, status, ghRouteCounts{})
	}
}

func (c *ghCallRecord) cacheError() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gh.CacheErrors++
}

func (c *ghCallRecord) guardAnswered(source leakguard.VisibilitySource) {
	c.guardSource = string(source)
}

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

func (c *ghCallRecord) visibility() string {
	if c.guard == ghCheckedOnlyVisibility || c.guard == ghNoRulesVisibility {
		return c.guard
	}
	return c.guardSource
}

func (c *ghCallRecord) forkReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, ghForkReadKey{}, c)
}

type ghForkReadKey struct{}

func ghForkReadRecord(ctx context.Context) *ghCallRecord {
	call, _ := ctx.Value(ghForkReadKey{}).(*ghCallRecord)
	return call
}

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
	c.reportQuotaGap()
	switch c.kind {
	case ghKindRun:
		appendGhCallLog(c.env, c.repository, c.command, c.visibility(), status)
	case ghKindCredential:
		appendGhCallLog(c.env, c.repository, c.command, c.visibility(), status)
		c.mu.Lock()
		made := c.gh.REST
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
		made := c.gh.REST + c.gh.GraphQL + c.guardREST + c.guardGraphQL
		c.mu.Unlock()
		if made == 0 {
			return
		}
	}
	c.report(true, status)
}

func (c *ghCallRecord) report(final bool, status int) {
	c.mu.Lock()
	gh := c.gh
	gh.RESTPaths = maps.Clone(c.gh.RESTPaths)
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
	} else if c.logSink() != nil {
		c.unwritten++
	}
}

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

func (c *ghCallRecord) logSink() *os.File {
	c.sinkOnce.Do(func() { c.sink, c.sinkRoot = ghContainerLog(c.env) })
	return c.sink
}

func (c *ghCallRecord) writeLine(data []byte) bool {
	sink := c.logSink()
	if sink == nil {
		return false
	}
	if err := sink.SetWriteDeadline(time.Now().Add(ghLogWriteBound)); err != nil {
		return false
	}
	_, err := sink.Write(data)
	return err == nil
}

const ghCallLogBytes = 1 << 20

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

const ghShimSearch = 64

var ghIsShim = ghRoleShim

func ghRoleShim(env map[string]string, _ int) bool {
	return env["LEGION_ROLE"] != ""
}

// ghContainerLog opens the receipts input of the role's shim this process runs under, and answers
// the gh directories that shim routes from.
func ghContainerLog(env map[string]string) (log *os.File, bundleRoot string) {
	pid := os.Getppid()
	for range ghShimSearch {
		if pid <= 1 {
			return nil, ""
		}
		proc := "/proc/" + strconv.Itoa(pid)
		argv, err := os.ReadFile(proc + "/cmdline")
		if err != nil {
			return nil, ""
		}
		if args := strings.Split(string(argv), "\x00"); len(args) > 1 && args[1] == "worker-shim" {
			if !ghIsShim(env, pid) {
				return nil, ""
			}
			shimEnv := ghShimEnviron(proc)
			fd, err := strconv.Atoi(shimEnv[shimwire.ReceiptsFDVariable])
			if err != nil || fd <= 2 {
				return nil, ""
			}
			log := ghOpenPipe(proc + "/fd/" + strconv.Itoa(fd))
			if log == nil {
				return nil, ""
			}
			return log, shimEnv["LEGION_GH_OWNERS_DIR"]
		}
		if pid = ghParentOf(proc); pid < 0 {
			return nil, ""
		}
	}
	return nil, ""
}

func ghShimEnviron(proc string) map[string]string {
	environ, err := os.ReadFile(proc + "/environ")
	if err != nil {
		return nil
	}
	env := map[string]string{}
	for pair := range bytes.SplitSeq(environ, []byte{0}) {
		if name, value, ok := bytes.Cut(pair, []byte("=")); ok {
			env[string(name)] = string(value)
		}
	}
	return env
}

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

func ghCallOwner(env map[string]string, dir, named string) string {
	owners := env["LEGION_GH_OWNERS_DIR"]
	if ghroute.CallerToken(env) == "" && owners != "" && dir != "" && filepath.Dir(filepath.Clean(dir)) == filepath.Clean(owners) {
		return filepath.Base(dir)
	}
	return named
}

func ghAppSlug(env map[string]string) string {
	if name := env["GIT_AUTHOR_NAME"]; strings.HasSuffix(name, "[bot]") {
		return strings.TrimSuffix(name, "[bot]")
	}
	return ""
}
