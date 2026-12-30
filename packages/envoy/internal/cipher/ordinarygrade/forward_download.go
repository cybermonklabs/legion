package ordinarygrade

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var forwardDNSLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidDownloadHost checks whether an exact host can be configured for GitHub download redirects.
func ValidDownloadHost(host string) bool {
	for _, suffix := range []string{".actions.githubusercontent.com", ".blob.core.windows.net"} {
		if label, ok := strings.CutSuffix(host, suffix); ok && forwardDNSLabel.MatchString(label) {
			return true
		}
	}
	return false
}

// FollowDownload follows a single signed download redirect for an authorized
// step log or ZIP. Supply a plain HTTPS round tripper with certificate
// verification, no signing or logging middleware, and no cookie jar. Disable
// redirects on the authenticated GitHub client and pass its redirect directly
// here. The signed URL goes only to the round tripper and is omitted from
// returned responses and errors. The caller owns the original response body.
func (f *Forward) FollowDownload(ctx context.Context, p ForwardPermit, redirect *http.Response, transport http.RoundTripper) (ForwardResponse, error) {
	if p.scope != f.identity || (p.kind != forwardProducer && p.kind != forwardPublisher && p.kind != forwardZIP) ||
		redirect == nil || transport == nil || (redirect.StatusCode != http.StatusFound && redirect.StatusCode != http.StatusTemporaryRedirect) ||
		redirect.Request == nil || redirect.Request.URL == nil || redirect.Request.Method != http.MethodGet ||
		redirect.Request.URL.String() != githubAPI+p.Target() {
		return ForwardResponse{}, ErrForwardDenied
	}
	locations := forwardHeaderValues(redirect.Header, "Location")
	if len(locations) != 1 || !f.validDownloadLocation(locations[0]) {
		return ForwardResponse{}, ErrForwardUnknown
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, locations[0], nil)
	if err != nil {
		return ForwardResponse{}, ErrForwardUnknown
	}
	resp, err := transport.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil || resp == nil || resp.Body == nil {
		return ForwardResponse{}, ErrForwardUnknown
	}
	if p.kind == forwardZIP && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
		return ForwardResponse{Status: resp.StatusCode}, nil
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > p.ResponseLimit() {
		return ForwardResponse{}, ErrForwardUnknown
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, p.ResponseLimit()+1))
	if err != nil || len(body) == 0 || int64(len(body)) > p.ResponseLimit() {
		return ForwardResponse{}, ErrForwardUnknown
	}
	return ForwardResponse{Status: resp.StatusCode, Body: body}, nil
}

func (f *Forward) validDownloadLocation(location string) bool {
	if len(location) > 16384 || !printableForwardASCII(location) || strings.ContainsAny(location, "#\\") {
		return false
	}
	u, err := url.ParseRequestURI(location)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Opaque == "" && u.Host == u.Hostname() &&
		slices.Contains(f.scope.DownloadHosts, u.Host) && strings.HasPrefix(u.Path, "/") && len(u.Path) > 1 && u.RawQuery != ""
}
