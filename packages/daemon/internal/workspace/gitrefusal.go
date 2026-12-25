package workspace

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// GitCredentialMarkVariable, set to "1", has a credential helper of Legion's say on its standard
// error which credential it answers git with, where that standard error is a pipe: the reader of a
// git's standard error then knows the credential of the request git sends next.
const GitCredentialMarkVariable = "LEGION_GIT_CREDENTIAL_MARK"

const gitCredentialMarkPrefix = "legion-git-credential:"

// The credential a receipt names where it names no installation: the workspace's provisioning
// token, no credential, or one no helper of Legion's gave.
const (
	ProvisioningCredential = "provisioning"
	gitCredentialAnonymous = "anonymous"
	gitCredentialUnknown   = "unknown"
)

// GitCredentialMark is the line a credential helper of Legion's writes for the credential it
// answers git's request for host and path with: the token of installation, or of credential where
// it knows no installation.
func GitCredentialMark(installation, credential, host, path string) string {
	fields := []string{gitCredentialMarkPrefix}
	for _, field := range [][2]string{{"installation", installation}, {"credential", credential}, {"host", host}, {"path", path}} {
		if value := strings.Join(strings.Fields(field[1]), ""); value != "" {
			fields = append(fields, field[0]+"="+value)
		}
	}
	return strings.Join(fields, " ")
}

// WantsGitCredentialMark answers whether this process, a credential helper, writes its mark: its
// reader asked for it, and its standard error is a pipe, as that reader's is, not a person's
// terminal or a file a caller keeps.
func WantsGitCredentialMark() bool {
	if os.Getenv(GitCredentialMarkVariable) != "1" {
		return false
	}
	info, err := os.Stderr.Stat()
	return err == nil && info.Mode()&os.ModeNamedPipe != 0
}

type gitCredentialMark struct{ installation, credential, host, path string }

func parseGitCredentialMark(line []byte) (gitCredentialMark, bool) {
	rest, ok := bytes.CutPrefix(line, []byte(gitCredentialMarkPrefix))
	if !ok {
		return gitCredentialMark{}, false
	}
	var mark gitCredentialMark
	for _, field := range strings.Fields(string(rest)) {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "installation":
			mark.installation = value
		case "credential":
			mark.credential = value
		case "host":
			mark.host = value
		case "path":
			mark.path = value
		}
	}
	return mark, true
}

// GitRefusalReader reads a git's standard error a line at a time and writes a github_quota_refusal
// receipt for each HTTP 429 that GitHub answered that git with, in git's own words
// (githubrate.GitTransportRefusalIn). The receipt names the owner and repository of the URL the
// words name, else of the request of the last credential mark, else of the first URL in Argv,
// and the installation of the last mark before the words, else Unmarked.
type GitRefusalReader struct {
	Argv        []string
	Role, Issue string
	// Unmarked is the credential of a refusal no mark came before: anonymous where the git's
	// configuration names no credential but the helpers that mark, unknown elsewhere.
	Unmarked string
	// Write writes one line and answers whether it was written; a line it drops is counted in the
	// gap line Finish writes.
	Write   func(line []byte) bool
	given   *gitCredentialMark
	dropped int
}

// Line reads one line of git's standard error, without its newline, and answers whether it is a
// line of git's own: a credential helper's mark is no line for git's reader.
func (r *GitRefusalReader) Line(line []byte) (own bool) {
	if mark, ok := parseGitCredentialMark(line); ok {
		r.given = &mark
		return false
	}
	named, refused := githubrate.GitTransportRefusalIn(line)
	if !refused {
		return true
	}
	remote := named
	if remote == "" {
		remote = r.requested()
	}
	if remote == "" {
		r.write(r.gap("unnamed", "a 429 from a remote git named none"))
		return true
	}
	parsed, err := url.Parse(remote)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return true
	}
	owner, rest, _ := strings.Cut(strings.Trim(parsed.Path, "/"), "/")
	repository, _, _ := strings.Cut(rest, "/")
	receipt := gitRefusalReceipt{Msg: githubrate.QuotaRefusalMsg, Source: "git", Resource: "git", Status: http.StatusTooManyRequests,
		At: time.Now().Unix(), Class: githubrate.GitTransportClass, Owner: owner, Repository: strings.TrimSuffix(repository, ".git"),
		Role: r.Role, Issue: r.Issue}
	switch {
	case r.given == nil && r.Unmarked != "":
		receipt.Credential = r.Unmarked
	case r.given == nil:
		receipt.Credential = gitCredentialUnknown
	case r.given.installation != "":
		receipt.Installation = r.given.installation
	case r.given.credential != "":
		receipt.Credential = r.given.credential
	default:
		receipt.Credential = gitCredentialUnknown
	}
	if data, err := json.Marshal(receipt); err == nil {
		r.write(append(data, '\n'))
	}
	return true
}

// requested is the URL of the request git met a 429 for where its words name none: the host and
// path the last credential mark names, which are those git sent after any insteadOf, else a URL in
// Argv on that host, else the first URL in Argv where no mark names a host.
func (r *GitRefusalReader) requested() string {
	argv := firstURL(r.Argv)
	if r.given == nil || r.given.host == "" {
		return argv
	}
	if r.given.path != "" {
		return "https://" + r.given.host + "/" + strings.TrimPrefix(r.given.path, "/")
	}
	if parsed, err := url.Parse(argv); err == nil && strings.EqualFold(parsed.Hostname(), r.given.host) {
		return argv
	}
	return "https://" + r.given.host + "/"
}

// Finish writes a gap line for each receipt Write dropped.
func (r *GitRefusalReader) Finish() {
	if r.dropped == 0 {
		return
	}
	line, _ := json.Marshal(struct {
		Msg       string `json:"msg"`
		Source    string `json:"source"`
		Unwritten int    `json:"unwritten"`
		Role      string `json:"role,omitempty"`
		Issue     string `json:"issue,omitempty"`
	}{"legion_gh_quota_gap", "git", r.dropped, r.Role, r.Issue})
	if r.Write(append(line, '\n')) {
		r.dropped = 0
	}
}

func (r *GitRefusalReader) write(line []byte) {
	if !r.Write(line) {
		r.dropped++
	}
}

func (r *GitRefusalReader) gap(count, why string) []byte {
	return GitRefusalGap(count, why, r.Role, r.Issue)
}

// GitRefusalGap is the line that counts one git 429, or one git, whose refusals no receipt
// records: count names which, why says why.
func GitRefusalGap(count, why, role, issue string) []byte {
	gap := map[string]any{"msg": "legion_gh_quota_gap", "source": "git", count: 1, "why": why}
	for key, value := range map[string]string{"role": role, "issue": issue} {
		if value != "" {
			gap[key] = value
		}
	}
	line, _ := json.Marshal(gap)
	return append(line, '\n')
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

func firstURL(argv []string) string {
	for _, arg := range argv {
		if parsed, err := url.Parse(arg); err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" {
			return arg
		}
	}
	return ""
}

// recordGitRefusals reads the standard error a pod runner's git or jj wrote and writes a receipt
// for each 429 GitHub answered it, and answers that standard error without the credential marks
// the runner asked its helpers for.
func (r execRunner) recordGitRefusals(command Command, stderr string) string {
	if r.refusals == nil || (command.Argv[0] != "git" && command.Argv[0] != "jj") {
		return stderr
	}
	reader := &GitRefusalReader{Argv: command.Argv, Unmarked: gitCredentialAnonymous,
		Write: func(line []byte) bool { _, err := r.refusals.Write(line); return err == nil }}
	env := r.environ
	if env == nil {
		env = os.Environ()
	}
	if role := variableIn(env, "LEGION_ROLE"); role != nil {
		reader.Role = *role
	}
	if issue := variableIn(env, "LEGION_ISSUE"); issue != nil {
		reader.Issue = *issue
	}
	var own strings.Builder
	for line := range strings.Lines(stderr) {
		if reader.Line([]byte(strings.TrimSuffix(line, "\n"))) {
			own.WriteString(line)
		}
	}
	reader.Finish()
	return own.String()
}

func variableIn(env []string, name string) *string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return &value
		}
	}
	return nil
}
