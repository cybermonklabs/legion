package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const ghQuotaGapMsg = "legion_gh_quota_gap"
const ghQuotaHost = "api.github.com"

type ghRelayQuota struct {
	token, installation string
	viaAirlock          bool
}

func ghRoutedQuota(environ []string, routed, bundleRoot string, transport *http.Transport) ghRelayQuota {
	proxy, _ := transport.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: ghQuotaHost}})
	if proxy != nil && proxy.User.Username() == cipheraddr.AirlockProxyUser {
		return ghRelayQuota{viaAirlock: true}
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
	if envValue(r.environ, "GH_TOKEN") != "" || envValue(r.environ, "GITHUB_TOKEN") != "" {
		return false
	}
	dir := ghOwnerBundleDir(r.owner.call.env["LEGION_GH_OWNERS_DIR"], envValue(r.environ, "GH_CONFIG_DIR"))
	if dir == "" {
		return false
	}
	token, err := ghconfig.DirToken(dir)
	return err == nil && ghAuthUsesToken(request.Header, token)
}

func ghCipherDialFailed(ctx context.Context, raw string) bool {
	origin, err := url.Parse(raw)
	if err != nil || origin.Hostname() == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" {
		return false
	}
	port := origin.Port()
	switch origin.Scheme {
	case "https":
		if port == "" {
			port = "443"
		}
	case "http":
		if port == "" {
			port = "80"
		}
	default:
		return false
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(origin.Hostname(), port))
	if err == nil {
		_ = conn.Close()
		return false
	}
	var op *net.OpError
	return ctx.Err() == nil && errors.As(err, &op) && op.Op == "dial"
}

func (r *ghRelay) cipherRoundTrip(request *http.Request) (*http.Response, error) {
	if len(request.Header.Values("Authorization")) != 0 && !r.usesOwnerToken(request) {
		return nil, nil
	}
	if origin, err := os.ReadFile(filepath.Join(r.cipherDir, shimwire.GitHubCipherUnreachableFile)); err == nil &&
		ghCipherDialFailed(request.Context(), string(origin)) {
		if (request.URL.Host == ghQuotaHost || request.URL.Host == "uploads.github.com") && r.usesOwnerToken(request) {
			return nil, nil
		}
		return nil, errors.New("Cipher is unreachable and this request has no owner-scoped fallback")
	}
	proxied := request.Clone(request.Context())
	proxied.URL.Scheme = "http"
	proxied.Host = request.URL.Host
	proxied.Header.Del("Authorization")
	githubAPI := request.URL.Host == ghQuotaHost || request.URL.Host == "uploads.github.com"
	if githubAPI {
		marker, err := ghconfig.DirToken(r.cipherDir)
		if err != nil || marker == "" {
			return nil, errors.New("the agent's Cipher GitHub session has no credential marker")
		}
		proxied.Header.Set("Authorization", "Bearer "+marker)
	}
	response, err := r.cipher.RoundTrip(proxied)
	if err != nil {
		return nil, err
	}
	unreachable := response.StatusCode == http.StatusBadGateway && response.Header.Get(ghCipherUnavailableHeader) == "1"
	response.Header.Del(ghCipherUnavailableHeader)
	if !unreachable || !githubAPI || !r.usesOwnerToken(request) {
		return response, nil
	}
	if request.Body != nil && request.Body != http.NoBody {
		if request.GetBody == nil {
			return response, nil
		}
		body, err := request.GetBody()
		if err != nil {
			response.Body.Close()
			return nil, err
		}
		request.Body = body
	}
	response.Body.Close()
	return nil, nil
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
			if request.Method == http.MethodPost && request.URL.Path == "/graphql" {
				githubrate.ObserveGraphQLQuotaResponse(installation, response, at, call.writeObservedQuota)
			} else {
				githubrate.ObserveHTTPQuotaResponse(installation, request.URL.Path, response, at, call.writeObservedQuota)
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
	Uninspected  int    `json:"uninspected,omitempty"`
	*ghQuotaBudget
}

type ghQuotaBudget struct {
	Used      int   `json:"used"`
	Remaining int   `json:"remaining"`
	Limit     int   `json:"limit"`
	Reset     int64 `json:"reset_timestamp_seconds"`
}

func (c *ghCallRecord) writeObservedQuota(answer githubrate.QuotaResponse, inspected bool) {
	hasQuota := !answer.Reset.IsZero() || answer.Kind != githubrate.NoLimit
	if !hasQuota && inspected {
		return
	}
	base := ghQuotaReceipt{Source: "response", Installation: answer.Installation,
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
