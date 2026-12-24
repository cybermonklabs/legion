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

// GitRefusalReceipts returns a github_quota_refusal line, newline included, for each HTTP 429
// that git's standard error shows GitHub answered. installation, when not nil, names the
// installation whose token git sent for an owner's repository, or "" where it cannot tell.
func GitRefusalReceipts(stderr []byte, at time.Time, installation func(owner, repository string) string) [][]byte {
	var lines [][]byte
	for _, refusal := range githubrate.GitTransportRefusals(stderr) {
		receipt := gitRefusalReceipt{Msg: githubrate.QuotaRefusalMsg, Source: "git", Resource: "git",
			Status: http.StatusTooManyRequests, At: at.Unix(), Class: githubrate.GitTransportClass,
			Owner: refusal.Owner, Repository: refusal.Repository}
		if installation != nil && refusal.Owner != "" {
			receipt.Installation = installation(refusal.Owner, refusal.Repository)
		}
		if line, err := json.Marshal(receipt); err == nil {
			lines = append(lines, append(line, '\n'))
		}
	}
	return lines
}

func recordGitRefusals(log io.Writer, argv []string, stderr []byte) {
	if (argv[0] != "git" && argv[0] != "jj") || namesARemoteBesideGitHub(argv) {
		return
	}
	for _, line := range GitRefusalReceipts(stderr, time.Now(), nil) {
		_, _ = log.Write(line)
	}
}

// namesARemoteBesideGitHub reports a command given the URL of a remote that is not GitHub's, such
// as the git cache: a 429 line that names no URL is then that remote's.
func namesARemoteBesideGitHub(argv []string) bool {
	for _, arg := range argv[1:] {
		if remote, err := url.Parse(arg); err == nil && (remote.Scheme == "https" || remote.Scheme == "http") &&
			!strings.EqualFold(remote.Hostname(), "github.com") {
			return true
		}
	}
	return false
}
