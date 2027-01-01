package ordinarygrade

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/transportclass"
)

// GitHub sends artifact, job-log and step-log downloads to one of the Actions results storage
// accounts that its meta API lists in domains.actions (https://api.github.com/meta, described at
// https://docs.github.com/en/rest/meta/meta), under the actions-results container. On 2026-12-31
// the list held productionresultssa0 to 19, 30 to 49 and 100 to 199; GitHub announced the last two
// ranges in https://github.blog/changelog/2026-10-22-meta-api-endpoints-updated-for-actions-blob-storage/.
// The pattern admits exactly those numbers, written without a leading zero. A redirect anywhere
// else is refused, so the read stays unknown until the list here is updated.
var forwardDownloadHost = regexp.MustCompile(`^productionresultssa(?:1?[0-9]|[34][0-9]|1[0-9]{2})\.blob\.core\.windows\.net$`)

const forwardDownloadContainer = "/actions-results/"

// FollowDownload follows a single signed download redirect for an authorized
// step log or ZIP. Supply a plain HTTPS round tripper with certificate
// verification, no signing or logging middleware, and no cookie jar. Disable
// redirects on the authenticated GitHub client and pass its redirect directly
// here. The signed URL goes only to the round tripper and is omitted from
// returned responses and errors. The caller owns the original response body.
// A failed storage request, an answer the transport did not give, and a failed
// read of the answer are unknown evidence that names the step, by the GitHub
// path that redirected, and the failure's class alone (transportclass.Of).
func (f *Forward) FollowDownload(ctx context.Context, p ForwardPermit, redirect *http.Response, transport http.RoundTripper) (ForwardResponse, error) {
	if p.scope != f.identity || (p.kind != forwardProducer && p.kind != forwardPublisher && p.kind != forwardZIP) ||
		redirect == nil || transport == nil || (redirect.StatusCode != http.StatusFound && redirect.StatusCode != http.StatusTemporaryRedirect) ||
		redirect.Request == nil || redirect.Request.URL == nil || redirect.Request.Method != http.MethodGet ||
		redirect.Request.URL.String() != githubAPI+p.Target() {
		return ForwardResponse{}, ErrForwardDenied
	}
	locations := forwardHeaderValues(redirect.Header, "Location")
	if len(locations) != 1 || !validDownloadLocation(locations[0]) {
		return ForwardResponse{}, ErrForwardUnknown
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, locations[0], nil)
	if err != nil {
		return ForwardResponse{}, ErrForwardUnknown
	}
	step := "read the download that GitHub's " + redirect.Request.URL.Path + " redirected to"
	resp, err := transport.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	switch {
	case err != nil:
		return ForwardResponse{}, UnknownEvidence(step, errors.New(transportclass.Of(ctx, err)))
	case resp == nil:
		return ForwardResponse{}, UnknownEvidence(step+": the transport gave no answer", nil)
	case resp.Body == nil:
		return ForwardResponse{}, UnknownEvidence(step+": the answer has no body", nil)
	}
	if p.kind == forwardZIP && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
		return ForwardResponse{Status: resp.StatusCode}, nil
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > p.ResponseLimit() {
		return ForwardResponse{}, ErrForwardUnknown
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, p.ResponseLimit()+1))
	if err != nil {
		return ForwardResponse{}, UnknownEvidence(step+": read the answer", errors.New(transportclass.Of(ctx, err)))
	}
	if len(body) == 0 || int64(len(body)) > p.ResponseLimit() {
		return ForwardResponse{}, ErrForwardUnknown
	}
	return ForwardResponse{Status: resp.StatusCode, Body: body}, nil
}

// validDownloadLocation accepts an https URL with no userinfo or port, on a GitHub results
// storage account, inside the actions-results container, with no dot segment, and signed by a query.
func validDownloadLocation(location string) bool {
	if len(location) > 16384 || !printableForwardASCII(location) || strings.ContainsAny(location, "#\\") {
		return false
	}
	u, err := url.ParseRequestURI(location)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Opaque == "" && u.Host == u.Hostname() &&
		forwardDownloadHost.MatchString(u.Host) && strings.HasPrefix(u.Path, forwardDownloadContainer) &&
		len(u.Path) > len(forwardDownloadContainer) && path.Clean(u.Path) == u.Path && u.RawQuery != ""
}
