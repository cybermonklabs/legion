package workspace

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

type gitRefusalReceipt struct {
	Msg          string `json:"msg"`
	Source       string `json:"source"`
	Installation string `json:"installation,omitempty"`
	Resource     string `json:"resource"`
	Status       int    `json:"status"`
	At           int64  `json:"observed_timestamp_seconds"`
	Class        string `json:"class"`
	Owner        string `json:"owner,omitempty"`
	Repository   string `json:"repository,omitempty"`
}

// GitRefusalReceipt is the github_quota_refusal line, newline included, for an HTTP 429 that
// GitHub answered git. installation is that of the token git sent, or "" where unknown.
func GitRefusalReceipt(refusal githubrate.GitTransportRefusal, at time.Time, installation string) []byte {
	line, _ := json.Marshal(gitRefusalReceipt{Msg: githubrate.QuotaRefusalMsg, Source: "git", Installation: installation,
		Resource: "git", Status: http.StatusTooManyRequests, At: at.Unix(), Class: githubrate.GitTransportClass,
		Owner: refusal.Owner, Repository: refusal.Repository})
	return append(line, '\n')
}

func recordGitRefusals(log io.Writer, argv []string, stderr []byte) {
	if (argv[0] != "git" && argv[0] != "jj") || namesARemoteBesideGitHub(argv) {
		return
	}
	at := time.Now()
	for _, refusal := range githubrate.GitTransportRefusals(stderr) {
		_, _ = log.Write(GitRefusalReceipt(refusal, at, ""))
	}
}

// namesARemoteBesideGitHub reports a command given the URL of a remote that is not GitHub's, such
// as the git cache: a 429 message that names no URL is then that remote's.
func namesARemoteBesideGitHub(argv []string) bool {
	for _, arg := range argv[1:] {
		if remote, err := url.Parse(arg); err == nil && (remote.Scheme == "https" || remote.Scheme == "http") &&
			!strings.EqualFold(remote.Hostname(), "github.com") {
			return true
		}
	}
	return false
}
