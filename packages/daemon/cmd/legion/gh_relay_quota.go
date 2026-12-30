package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherwire"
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
	if filepath.Clean(envValue(environ, "LEGION_GH_OWNERS_DIR")) != filepath.Clean(bundleRoot) {
		return ghRelayQuota{}
	}
	resolvedDir := ghOwnerBundleDir(bundleRoot, routed)
	if resolvedDir == "" {
		return ghRelayQuota{}
	}
	token, installation := ghconfig.DirInstallation(resolvedDir)
	return ghRelayQuota{token: token, installation: installation}
}

func ghOwnerBundleDir(root, dir string) string {
	root, dir = filepath.Clean(root), filepath.Clean(dir)
	if !filepath.IsAbs(root) || filepath.Dir(dir) != root {
		return ""
	}
	resolvedRoot, rootErr := filepath.EvalSymlinks(root)
	resolvedDir, dirErr := filepath.EvalSymlinks(dir)
	if rootErr != nil || dirErr != nil || !strings.HasPrefix(resolvedDir, resolvedRoot+string(filepath.Separator)) {
		return ""
	}
	return resolvedDir
}

func (q ghRelayQuota) installationOf(header http.Header) string {
	if !ghAuthUsesToken(header, q.token) {
		return ""
	}
	return q.installation
}

func ghAuthUsesToken(header http.Header, ownerToken string) bool {
	auth := header.Values("Authorization")
	if ownerToken == "" || len(auth) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(auth[0], " ")
	return ok && token == ownerToken && (strings.EqualFold(scheme, "token") || strings.EqualFold(scheme, "bearer"))
}

func (r *ghRelay) usesOwnerToken(request *http.Request) bool {
	if ghAuthUsesToken(request.Header, r.ownerToken) {
		return true
	}
	if r.ownerDir == "" {
		return false
	}
	token, err := ghconfig.DirToken(r.ownerDir)
	return err == nil && ghAuthUsesToken(request.Header, token)
}

func (r *ghRelay) cipherRoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host != ghQuotaHost && request.URL.Host != "uploads.github.com" {
		return nil, nil
	}
	if request.ContentLength > ghRelayReplayBound ||
		(request.Body != nil && request.Body != http.NoBody && request.GetBody == nil) {
		return nil, nil
	}
	auth := request.Header.Values("Authorization")
	if r.kind == ghKindRun && len(auth) == 1 && auth[0] != "" &&
		auth[0] == r.owner.explicitAuthorization && !r.usesOwnerToken(request) {
		return nil, nil
	}
	marker, err := ghconfig.DirToken(r.cipherDir)
	if err != nil || marker == "" {
		return nil, errors.New("the agent's Cipher GitHub session has no credential marker")
	}
	proxied := request.Clone(request.Context())
	proxied.URL.Scheme = "http"
	proxied.Host = request.URL.Host
	proxied.Header.Set("Authorization", "Bearer "+marker)
	if request.GetBody != nil {
		proxied.Body, err = request.GetBody()
		if err != nil {
			return nil, fmt.Errorf("copy request body for Cipher: %w", err)
		}
	}
	response, err := r.cipher.RoundTrip(proxied)
	if err != nil {
		return nil, fmt.Errorf("Cipher GitHub session: %w", err)
	}
	if response.StatusCode == http.StatusBadGateway && response.Header.Get(ghCipherUnavailableHeader) == "1" {
		response.Body.Close()
		return nil, errors.New("Cipher is unreachable")
	}
	if response.StatusCode == http.StatusBadRequest && response.Header.Get(cipherwire.HeaderGitHubOwnerRoute) == "1" {
		response.Body.Close()
		return nil, nil
	}
	response.Header.Del(ghCipherUnavailableHeader)
	return response, nil
}

func (r *ghRelay) roundTrip(request *http.Request) (*http.Response, error) {
	if r.cipher != nil {
		response, err := r.cipherRoundTrip(request)
		if err != nil || response != nil {
			r.owner.call.observe(r.kind, request, response, err)
			return response, err
		}
	}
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
	if !hasQuota && inspected {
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
