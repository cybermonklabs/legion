package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

const ghQuotaGapMsg = "legion_gh_quota_gap"

type ghRelayQuota struct {
	token, installation string
	proxied             bool
}

func ghRoutedQuota(environ []string, routed, bundleRoot string) ghRelayQuota {
	// The airlock can replace the outgoing credential; its upstream response belongs to its
	// own producer, not this relay. A caller-supplied token outranks hosts.yml, even if identical.
	if leakguard.NamesAirlock(environ) {
		return ghRelayQuota{proxied: true}
	}
	if envValue(environ, "GH_TOKEN") != "" || envValue(environ, "GITHUB_TOKEN") != "" {
		return ghRelayQuota{}
	}
	root := filepath.Clean(bundleRoot)
	if !filepath.IsAbs(root) || filepath.Clean(envValue(environ, "LEGION_GH_OWNERS_DIR")) != root ||
		filepath.Dir(filepath.Clean(routed)) != root {
		return ghRelayQuota{}
	}
	// A Secret projection's owner directory is itself a link into the same bundle. A link out
	// of the bundle is not installation evidence, even if ordinary gh can read the token there.
	resolvedRoot, rootErr := filepath.EvalSymlinks(root)
	resolvedDir, dirErr := filepath.EvalSymlinks(routed)
	if rootErr != nil || dirErr != nil || !strings.HasPrefix(resolvedDir, resolvedRoot+string(filepath.Separator)) {
		return ghRelayQuota{}
	}
	token, installation := ghconfig.DirInstallation(resolvedDir)
	return ghRelayQuota{token: token, installation: installation}
}

func (q ghRelayQuota) installationOf(header http.Header) string {
	auth := header.Values("Authorization")
	if q.installation == "" || len(auth) != 1 {
		return ""
	}
	scheme, token, ok := strings.Cut(auth[0], " ")
	if !ok || token != q.token || (!strings.EqualFold(scheme, "token") && !strings.EqualFold(scheme, "bearer")) {
		return ""
	}
	return q.installation
}

// roundTrip is the one receipt boundary for gh's own sends, keyed recovery reads and resends.
// Its response has not been passed through any cache or local reply translation.
func (r *ghRelay) roundTrip(request *http.Request) (*http.Response, error) {
	response, err := r.transport.RoundTrip(request)
	if err == nil && response != nil && response.StatusCode != http.StatusNotModified && !r.quota.proxied &&
		strings.EqualFold(request.URL.Hostname(), "api.github.com") && (request.URL.Port() == "" || request.URL.Port() == "443") {
		at := time.Now()
		if call := r.owner.call; call.logSink() != nil {
			installation := r.quota.installationOf(request.Header)
			if response.StatusCode == http.StatusOK && request.Method == http.MethodPost && request.URL.Path == "/graphql" {
				githubrate.ObserveGraphQLQuotaResponse(installation, response, at, call.writeGraphQLQuota)
			} else {
				call.writeQuota(githubrate.ReadQuotaResponse(installation, request.URL.Path, response, at))
			}
		}
	}
	r.owner.call.observe(r.kind, request, response, err)
	return response, err
}

type ghQuotaReceipt struct {
	Msg          string `json:"msg"`
	Source       string `json:"source"`
	Installation string `json:"installation,omitempty"`
	Resource     string `json:"resource"`
	Status       int    `json:"status"`
	At           int64  `json:"observed_timestamp_seconds"`
	Class        string `json:"class,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	*ghQuotaBudget
}

type ghQuotaBudget struct {
	Used      int   `json:"used"`
	Remaining int   `json:"remaining"`
	Limit     int   `json:"limit"`
	Reset     int64 `json:"reset_timestamp_seconds"`
}

func (c *ghCallRecord) writeQuota(answer githubrate.QuotaResponse) {
	if answer.Reset.IsZero() && answer.Kind == githubrate.NoLimit {
		return
	}
	line := ghQuotaReceipt{Msg: "legion_gh_quota_response", Source: "response", Installation: answer.Installation,
		Resource: answer.Resource, Status: answer.Status, At: answer.At.Unix(), RequestID: answer.RequestID}
	if !answer.Reset.IsZero() {
		line.ghQuotaBudget = &ghQuotaBudget{answer.Used, answer.Remaining, answer.Limit, answer.Reset.Unix()}
	}
	switch answer.Kind {
	case githubrate.PrimaryLimit:
		line.Msg, line.Class = githubrate.QuotaRefusalMsg, "primary"
	case githubrate.SecondaryLimit:
		line.Msg, line.Class = githubrate.QuotaRefusalMsg, "secondary"
	}
	data, err := json.Marshal(line)
	if err != nil || len(data) >= ghLineMax || !c.tryQuotaLine(append(data, '\n')) {
		c.quotaUnwritten.Add(1)
	}
}

func (c *ghCallRecord) writeGraphQLQuota(answer githubrate.QuotaResponse, inspected bool) {
	c.writeQuota(answer)
	const gap = `{"msg":"` + ghQuotaGapMsg + `","source":"response","uninspected":1}` + "\n"
	if !inspected && !c.tryQuotaLine([]byte(gap)) {
		c.quotaUnwritten.Add(1)
	}
}

// tryQuotaLine writes one atomic line without waiting for a full container log pipe to drain.
// File.Write would wait (with a deadline for the call's count lines); do not wait on the
// response path. ghOpenPipe opened the descriptor nonblocking.
func (c *ghCallRecord) tryQuotaLine(data []byte) bool {
	fd, err := c.logSink().SyscallConn()
	if err != nil {
		return false
	}
	var n int
	var writeErr error
	err = fd.Control(func(raw uintptr) { n, writeErr = syscall.Write(int(raw), data) })
	return err == nil && writeErr == nil && n == len(data)
}

func (c *ghCallRecord) reportQuotaGap() {
	if n := c.quotaUnwritten.Load(); n != 0 {
		data, err := json.Marshal(struct {
			Msg       string `json:"msg"`
			Source    string `json:"source"`
			Unwritten uint64 `json:"unwritten"`
		}{ghQuotaGapMsg, "response", n})
		if err == nil {
			c.writeLine(append(data, '\n'))
		}
	}
}
