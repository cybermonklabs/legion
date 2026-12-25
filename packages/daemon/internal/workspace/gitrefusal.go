package workspace

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/githubrate"
)

// GitTraceVariable names where git writes its trace2 events. A caller that sets it traces git
// itself, and no git refusal record takes its place.
const GitTraceVariable = "GIT_TRACE2_EVENT"

// GitTraceDirVariable names the directory of a git refusal record. Git, given a directory as
// GitTraceVariable, writes each process's trace2 events to a file of its own there: a write to a
// file, which no reader of the record can hold up. `legion git-credential` writes the credential
// it gives git beside them (RecordGitCredential).
const GitTraceDirVariable = "LEGION_GIT_TRACE2_DIR"

// git writes each http.*.proxy setting it reads into its events, its password redacted, so that a
// record leaves out a request the secrets broker's airlock carried: the airlock logs those itself.
const (
	gitTraceParamsVariable = "GIT_TRACE2_CONFIG_PARAMS"
	gitTraceProxyParams    = "http.proxy,http.*.proxy"
)

// git sets it, in each process it starts, to its own session id, the sid of its trace2 events.
const gitTraceParentVariable = "GIT_TRACE2_PARENT_SID"

const gitCredentialRecordPrefix = "legion-credential-"

// GitRefusalSweep is how often a role's record reads what the role's gits wrote.
const GitRefusalSweep = 10 * time.Second

// makeGitTraceDir makes a record's directory under the first of parents where it can ("" is the
// temporary directory). shared lets processes of other users write their files there and read
// none of the others', as a git that a role's setup runs in a user namespace of its own needs.
func makeGitTraceDir(shared bool, parents ...string) (dir string, err error) {
	for _, parent := range parents {
		if dir, err = os.MkdirTemp(parent, "legion-git-"); err != nil {
			continue
		}
		if !shared {
			return dir, nil
		}
		if err = os.Chmod(dir, 0o1733); err == nil {
			return dir, nil
		}
		_ = os.Remove(dir)
	}
	return "", err
}

// gitTraceEnv returns env with git's trace2 events, and the record's directory, set to dir.
func gitTraceEnv(env []string, dir string) []string {
	params := gitTraceProxyParams
	if own := variableIn(env, gitTraceParamsVariable); own != nil && *own != "" {
		params = *own + "," + params
	}
	return append(slices.Clip(env), GitTraceVariable+"="+dir, GitTraceDirVariable+"="+dir, gitTraceParamsVariable+"="+params)
}

// GitCredential is the credential `legion git-credential` gave one git process: the installation
// of the token it answered with, or "" where it knows none.
type GitCredential struct {
	SID          string    `json:"sid"`
	At           time.Time `json:"at"`
	Installation string    `json:"installation,omitempty"`
}

// RecordGitCredential writes into dir, a git refusal record's directory, that the git process this
// credential helper answers was given installation's token. A helper writes it before it answers,
// so the record holds it before git sends the token.
func RecordGitCredential(dir, installation string) error {
	line, err := json.Marshal(GitCredential{SID: os.Getenv(gitTraceParentVariable), At: time.Now(), Installation: installation})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "."+gitCredentialRecordPrefix)
	if err != nil {
		return err
	}
	_, err = file.Write(line)
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), filepath.Join(dir, strings.TrimPrefix(filepath.Base(file.Name()), ".")))
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

// GitRefusalRecord reads a record's directory and writes a github_quota_refusal line for each HTTP
// 429 that GitHub answered one of its gits, in the remote helper that sent the request. Git 2.54 and
// later write one data event http/429-retry-after for each 429, retried or not (http.c,
// handle_curl_result). An older git, such as the worker image's Debian git, writes none and retries
// no 429, so its one error event that names HTTP 429 stands for it. The helper's start event names
// the URL it serves after any insteadOf, and its warning "redirecting to" the URL a redirect moved
// it to.
type GitRefusalRecord struct {
	Dir         string
	Role, Issue string
	Write       func(line []byte)
	traces      map[string]*gitTrace
	credentials map[string][]GitCredential
	read        map[string]string
	unreadable  bool
}

type gitTrace struct {
	read            int64
	sid, remote     string
	proxies         map[string]string
	fills, refusals []time.Time
	refusalErrors   []time.Time
	ended           bool
}

type gitTraceEvent struct {
	Event    string          `json:"event"`
	Sid      string          `json:"sid"`
	Time     string          `json:"time"`
	Argv     []string        `json:"argv"`
	UseShell bool            `json:"use_shell"`
	Msg      string          `json:"msg"`
	Category string          `json:"category"`
	Key      string          `json:"key"`
	Param    string          `json:"param"`
	Value    json.RawMessage `json:"value"`
}

// gitTraceLineMost is the longest event a record reads; it skips a longer one whole.
const gitTraceLineMost = 64 << 10

// Sweep reads what the record's gits wrote since the last sweep. It writes the receipts of each
// process whose last event it read and removes that process's file; final takes every process as
// ended, as once the last git of the record has exited.
func (r *GitRefusalRecord) Sweep(final bool) {
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		if !r.unreadable {
			r.Write(gitWatchGap("read git's trace2 events: "+err.Error(), r.Role, r.Issue))
		}
		r.unreadable = true
		return
	}
	r.unreadable = false
	var ended []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, gitCredentialRecordPrefix) {
			continue
		}
		if r.traces == nil {
			r.traces = map[string]*gitTrace{}
		}
		trace := r.traces[name]
		if trace == nil {
			trace = &gitTrace{}
			r.traces[name] = trace
		}
		r.readTrace(name, trace)
		if trace.ended || final {
			ended = append(ended, name)
		}
	}
	if len(ended) == 0 {
		return
	}
	// A helper's credential is in place before git can send it, and so before that git's last
	// event: a listing made after reading that event holds it.
	r.readCredentials()
	for _, name := range ended {
		trace := r.traces[name]
		r.finish(trace)
		delete(r.traces, name)
		_ = os.Remove(filepath.Join(r.Dir, name))
		for record, sid := range r.read {
			if sid == trace.sid {
				_ = os.Remove(filepath.Join(r.Dir, record))
				delete(r.read, record)
			}
		}
		delete(r.credentials, trace.sid)
	}
}

func (r *GitRefusalRecord) readTrace(name string, trace *gitTrace) {
	file, err := os.Open(filepath.Join(r.Dir, name))
	if err != nil {
		return
	}
	defer file.Close()
	if _, err := file.Seek(trace.read, io.SeekStart); err != nil {
		return
	}
	events := bufio.NewReaderSize(file, gitTraceLineMost)
	for {
		line, err := events.ReadSlice('\n')
		overlong := false
		for err == bufio.ErrBufferFull {
			trace.read += int64(len(line))
			overlong = true
			line, err = events.ReadSlice('\n')
		}
		if err != nil {
			// The rest is an event git has not finished writing: the next sweep reads it whole.
			return
		}
		trace.read += int64(len(line))
		if !overlong {
			trace.event(line)
		}
	}
}

func (t *gitTrace) event(line []byte) {
	var event gitTraceEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if t.sid == "" {
		t.sid = event.Sid
	}
	switch event.Event {
	case "start":
		if len(event.Argv) >= 3 && strings.HasPrefix(filepath.Base(event.Argv[0]), "git-remote-http") {
			t.remote = event.Argv[2]
		}
	case "def_param":
		var value string
		if json.Unmarshal(event.Value, &value) == nil {
			if t.proxies == nil {
				t.proxies = map[string]string{}
			}
			t.proxies[event.Param] = value
		}
	case "child_start":
		// git runs each credential helper through the shell, with the operation after it
		// (credential.c, run_credential_helper).
		if event.UseShell && len(event.Argv) == 1 && strings.HasSuffix(event.Argv[0], " get") {
			t.fills = append(t.fills, eventTime(event.Time))
		}
	case "error":
		if to, ok := strings.CutPrefix(event.Msg, "redirecting to "); ok && t.remote != "" {
			t.remote = to
		} else if gitHTTP429.MatchString(event.Msg) {
			t.refusalErrors = append(t.refusalErrors, eventTime(event.Time))
		}
	case "data":
		if event.Category == "http" && event.Key == "http/429-retry-after" {
			t.refusals = append(t.refusals, eventTime(event.Time))
		}
	case "atexit":
		t.ended = true
	}
}

// gitHTTP429 matches an older git's words for a 429 (remote-curl.c): "unable to access '<url>': The
// requested URL returned error: 429", or "RPC failed; HTTP 429 curl 22 …" for a request of a pack.
var gitHTTP429 = regexp.MustCompile(`(?:HTTP|returned error:) 429\b`)

func eventTime(value string) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at
	}
	return time.Now()
}

func (r *GitRefusalRecord) readCredentials() {
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if _, known := r.read[name]; known || !strings.HasPrefix(name, gitCredentialRecordPrefix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(r.Dir, name))
		var credential GitCredential
		if err != nil || json.Unmarshal(data, &credential) != nil {
			continue
		}
		if r.read == nil {
			r.read, r.credentials = map[string]string{}, map[string][]GitCredential{}
		}
		r.read[name] = credential.SID
		r.credentials[credential.SID] = append(r.credentials[credential.SID], credential)
	}
}

// The credential a receipt names where it names no installation: none was sent, or one this
// record cannot name was.
const (
	gitCredentialAnonymous = "anonymous"
	gitCredentialUnknown   = "unknown"
)

func (r *GitRefusalRecord) finish(trace *gitTrace) {
	refusals := trace.refusals
	if trace.remote == "" {
		for range refusals {
			r.Write(gitWatchGap("a 429 from a git whose remote no event named", r.Role, r.Issue))
		}
		return
	}
	if len(refusals) == 0 {
		refusals = trace.refusalErrors
	}
	if len(refusals) == 0 {
		return
	}
	remote, err := url.Parse(trace.remote)
	if err != nil || !strings.EqualFold(remote.Hostname(), "github.com") || trace.viaAirlock(remote) {
		return
	}
	owner, rest, _ := strings.Cut(strings.Trim(remote.Path, "/"), "/")
	repository, _, _ := strings.Cut(rest, "/")
	for _, at := range refusals {
		receipt := gitRefusalReceipt{Msg: githubrate.QuotaRefusalMsg, Source: "git", Resource: "git",
			Status: http.StatusTooManyRequests, At: at.Unix(), Class: githubrate.GitTransportClass,
			Owner: owner, Repository: strings.TrimSuffix(repository, ".git"), Role: r.Role, Issue: r.Issue}
		switch given, ok := r.credentialAt(trace.sid, at); {
		case ok && given.Installation != "":
			receipt.Installation = given.Installation
		case ok || slices.ContainsFunc(trace.fills, func(fill time.Time) bool { return !fill.After(at) }):
			receipt.Credential = gitCredentialUnknown
		default:
			receipt.Credential = gitCredentialAnonymous
		}
		if line, err := json.Marshal(receipt); err == nil {
			r.Write(append(line, '\n'))
		}
	}
}

// credentialAt is the last credential the record's helper gave the process sid by the time at.
func (r *GitRefusalRecord) credentialAt(sid string, at time.Time) (GitCredential, bool) {
	var last GitCredential
	found := false
	for _, given := range r.credentials[sid] {
		if !given.At.After(at) && (!found || given.At.After(last.At)) {
			last, found = given, true
		}
	}
	return last, found
}

// viaAirlock reports whether the proxy git used for remote, the http.<url>.proxy that matches it
// most closely or else http.proxy, is the secrets broker's airlock. Cipher names the airlock there
// for each host whose calls it carries and logs (cmd/cipher, gitProxyPairs).
func (t *gitTrace) viaAirlock(remote *url.URL) bool {
	best, proxy := -1, ""
	for param, value := range t.proxies {
		rest, ok := strings.CutPrefix(param, "http.")
		if !ok {
			continue
		}
		matched := 0
		switch {
		case rest == "proxy":
		case strings.HasSuffix(rest, ".proxy"):
			if matched = gitURLMatch(strings.TrimSuffix(rest, ".proxy"), remote); matched < 0 {
				continue
			}
		default:
			continue
		}
		if matched > best {
			best, proxy = matched, value
		}
	}
	return best >= 0 && cipheraddr.NamesAirlockProxy(strings.Replace(proxy, ":<REDACTED>@", ":redacted@", 1))
}

// gitURLMatch is how closely scope, the URL of an http.<url>.* setting, matches remote as git
// matches it (urlmatch.c), simplified to scheme, host, port and path prefix; -1 where it does not.
func gitURLMatch(scope string, remote *url.URL) int {
	parsed, err := url.Parse(scope)
	if err != nil || !strings.EqualFold(parsed.Scheme, remote.Scheme) || !strings.EqualFold(parsed.Hostname(), remote.Hostname()) ||
		parsed.Port() != remote.Port() {
		return -1
	}
	prefix := strings.TrimSuffix(parsed.Path, "/")
	if path := strings.TrimSuffix(remote.Path, "/"); path != prefix && !strings.HasPrefix(path, prefix+"/") {
		return -1
	}
	return len(scope)
}

type gitRefusalReceipt struct {
	Msg          string `json:"msg"`
	Source       string `json:"source"`
	Installation string `json:"installation,omitempty"`
	Credential   string `json:"credential,omitempty"`
	Resource     string `json:"resource"`
	Status       int    `json:"status"`
	At           int64  `json:"observed_timestamp_seconds"`
	Class        string `json:"class"`
	Owner        string `json:"owner,omitempty"`
	Repository   string `json:"repository,omitempty"`
	Role         string `json:"role,omitempty"`
	Issue        string `json:"issue,omitempty"`
}

// GitWatchGap is the line a process writes where it ran a git whose refusals it meant to record
// and cannot, so that a count of git's refusals reads that git as unknown, not as refused nothing.
func GitWatchGap(why string) []byte { return gitWatchGap(why, "", "") }

func gitWatchGap(why, role, issue string) []byte {
	line, _ := json.Marshal(struct {
		Msg       string `json:"msg"`
		Source    string `json:"source"`
		Unwatched int    `json:"unwatched"`
		Why       string `json:"why"`
		Role      string `json:"role,omitempty"`
		Issue     string `json:"issue,omitempty"`
	}{"legion_gh_quota_gap", "git", 1, why, role, issue})
	return append(line, '\n')
}

func newGitRefusalRecord(dir string, env []string, write func(line []byte)) *GitRefusalRecord {
	record := &GitRefusalRecord{Dir: dir, Write: write}
	if role := variableIn(env, "LEGION_ROLE"); role != nil {
		record.Role = *role
	}
	if issue := variableIn(env, "LEGION_ISSUE"); issue != nil {
		record.Issue = *issue
	}
	return record
}

// StartGitRefusals has every git that env reaches, the processes of a role, write its trace2
// events to a record of the role's, and reads that record every GitRefusalSweep, writing each
// receipt to log. stop reads the record a last time and removes it. Where env traces git itself,
// it returns env unchanged; where no record can be made, it also writes a gap.
func StartGitRefusals(env []string, log io.Writer) (traced []string, stop func()) {
	write := func(line []byte) { _, _ = log.Write(line) }
	if variableIn(env, GitTraceVariable) != nil {
		return env, func() {}
	}
	parents := []string{"", "/tmp"}
	if tmp := variableIn(env, "TMPDIR"); tmp != nil && *tmp != "" {
		parents = append([]string{*tmp}, parents...)
	}
	dir, err := makeGitTraceDir(false, parents...)
	record := newGitRefusalRecord(dir, env, write)
	if err != nil {
		write(gitWatchGap(err.Error(), record.Role, record.Issue))
		return env, func() {}
	}
	traced = gitTraceEnv(env, dir)
	done, swept := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(swept)
		ticks := time.NewTicker(GitRefusalSweep)
		defer ticks.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticks.C:
				record.Sweep(false)
			}
		}
	}()
	return traced, func() {
		close(done)
		<-swept
		record.Sweep(true)
		_ = os.RemoveAll(dir)
	}
}

// recordGitRefusals has a git or jj of a pod's runner write its trace2 events to a record of its
// own, and returns the function that writes that record's receipts to the runner's log once the
// command has exited.
func (r execRunner) recordGitRefusals(tool string, env *[]string) (finish func()) {
	if r.refusals == nil || (tool != "git" && tool != "jj") || variableIn(*env, GitTraceVariable) != nil {
		return func() {}
	}
	dir, err := makeGitTraceDir(true, "", "/tmp")
	if err != nil {
		_, _ = r.refusals.Write(GitWatchGap(err.Error()))
		return func() {}
	}
	*env = gitTraceEnv(*env, dir)
	record := newGitRefusalRecord(dir, *env, func(line []byte) { _, _ = r.refusals.Write(line) })
	return func() {
		record.Sweep(true)
		_ = os.RemoveAll(dir)
	}
}

func variableIn(env []string, name string) *string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return &value
		}
	}
	return nil
}
