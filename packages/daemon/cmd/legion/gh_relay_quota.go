package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

const ghQuotaGapMsg = "legion_gh_quota_gap"
const ghQuotaHost = "api.github.com"

type ghRelayQuota struct {
	token, installation string
	viaAirlock          bool
}

func ghRoutedQuota(environ []string, routed, bundleRoot string, transport *http.Transport) ghRelayQuota {
	proxy, _ := transport.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: ghQuotaHost}})
	if proxy != nil {
		if _, _, _, ok := cipheraddr.AirlockProxyCaller(proxy.User.Username()); ok {
			return ghRelayQuota{viaAirlock: true}
		}
	}
	if envValue(environ, "GH_TOKEN") != "" || envValue(environ, "GITHUB_TOKEN") != "" {
		return ghRelayQuota{}
	}
	root := filepath.Clean(bundleRoot)
	if !filepath.IsAbs(root) || filepath.Clean(envValue(environ, "LEGION_GH_OWNERS_DIR")) != root ||
		filepath.Dir(filepath.Clean(routed)) != root {
		return ghRelayQuota{}
	}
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

func (r *ghRelay) roundTrip(request *http.Request) (*http.Response, error) {
	response, err := r.upstream().RoundTrip(request)
	if err == nil && response != nil && response.StatusCode != http.StatusNotModified && !r.quota.viaAirlock &&
		strings.EqualFold(request.URL.Hostname(), ghQuotaHost) && (request.URL.Port() == "" || request.URL.Port() == "443") {
		at := time.Now()
		if call := r.owner.call; call.logSink() != nil {
			installation := r.quota.installationOf(request.Header)
			caller := r.quotaCaller()
			method := ghLineValue(request.Method)
			observe := func(answer githubrate.QuotaResponse, inspected bool) {
				call.writeObservedQuota(caller, method, answer, inspected)
			}
			if request.Method == http.MethodPost && request.URL.Path == "/graphql" {
				githubrate.ObserveGraphQLQuotaResponse(installation, response, at, observe)
			} else {
				githubrate.ObserveHTTPQuotaResponse(installation, request.URL.Path, response, at, observe)
			}
		}
	}
	r.owner.call.observe(r.kind, request, response, err)
	return response, err
}

func (r *ghRelay) quotaCaller() string {
	switch r.kind {
	case ghKindGuardRead:
		return "legion_gh:guard_read"
	case ghKindCredential:
		return "legion_gh:git_credential"
	case ghKindPrePush:
		return "legion_gh:pre_push"
	}
	call := r.owner.call
	call.mu.Lock()
	command := call.command
	call.mu.Unlock()
	if command != "" {
		return "legion_gh:" + ghLineValue(command)
	}
	return "legion_gh"
}

type ghQuotaReceipt struct {
	Msg          string `json:"msg"`
	Source       string `json:"source"`
	Caller       string `json:"caller"`
	Method       string `json:"method"`
	Installation string `json:"installation,omitempty"`
	Resource     string `json:"resource"`
	Status       int    `json:"status"`
	At           int64  `json:"observed_timestamp_seconds"`
	Class        string `json:"class,omitempty"`
	Kind         string `json:"kind,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	Uninspected  int    `json:"uninspected,omitempty"`
	*ghQuotaBudget
}

type ghQuotaBudget struct {
	Used      int   `json:"used"`
	Remaining int   `json:"remaining"`
	Limit     int   `json:"limit"`
	Reset     int64 `json:"reset_timestamp_seconds"`
}

func (c *ghCallRecord) writeObservedQuota(caller, method string, answer githubrate.QuotaResponse, inspected bool) {
	hasQuota := !answer.Reset.IsZero() || answer.Kind != githubrate.NoLimit
	if !hasQuota && answer.NonRate == "" && inspected {
		return
	}
	base := ghQuotaReceipt{Source: "response", Caller: caller, Method: method, Installation: answer.Installation,
		Resource: answer.Resource, Status: answer.Status, At: answer.At.Unix()}
	if hasQuota {
		line := base
		line.Msg, line.RequestID = "legion_gh_quota_response", answer.RequestID
		if !answer.Reset.IsZero() {
			line.ghQuotaBudget = &ghQuotaBudget{answer.Used, answer.Remaining, answer.Limit, answer.Reset.Unix()}
		}
		if class := answer.Kind.RefusalClass(); class != "" {
			line.Msg, line.Class = githubrate.QuotaRefusalMsg, class
		}
		c.writeQuotaReceipt(line)
	}
	if answer.NonRate != "" {
		line := base
		line.Msg, line.Kind, line.RequestID = githubrate.QuotaNonRateRefusalMsg, answer.NonRate, answer.RequestID
		c.writeQuotaReceipt(line)
	}
	if !inspected {
		base.Msg, base.Uninspected = ghQuotaGapMsg, 1
		c.writeQuotaReceipt(base)
	}
}

func (c *ghCallRecord) writeQuotaReceipt(line ghQuotaReceipt) {
	data, err := json.Marshal(line)
	if err != nil || len(data) >= ghLineMax || !c.tryQuotaLine(append(data, '\n')) {
		c.quotaUnwritten.Add(1)
	}
}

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
