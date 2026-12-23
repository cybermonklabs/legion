package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const (
	githubWriteSendBound    = 30 * time.Second
	githubWriteSendFence    = 45 * time.Second
	githubWriteIntentExpiry = 5 * time.Minute
	githubWriteLookupBound  = 10 * time.Second
	githubWriteStoreBound   = 3 * time.Second
	githubWriteUnknown      = "GITHUB_WRITE_OUTCOME_UNKNOWN"
)

var errGitHubRecoveryReadRefused = errors.New("the grant does not allow the GitHub recovery read")

type githubWriteIntentStore interface {
	ClaimGitHubWrite(context.Context, [32]byte, time.Time, time.Time, time.Time) (marker string, send, recoverable bool, err error)
	FinishGitHubWrite(context.Context, [32]byte, string, bool) error
}

type githubWriteIntent struct {
	fingerprint [32]byte
	marker      string
	body        []byte
	recovered   *http.Response
}

// The enrollment stays the same across relay renewals. Include the profile as
// well as the installation so a changed role cannot read another role's write.
func githubWriteFingerprint(r *http.Request, body []byte, enrollment, profile string, account githubAccount) [32]byte {
	h := sha256.New()
	for _, piece := range []string{enrollment, profile, strconv.FormatInt(account.Installation, 10), account.Account,
		r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Content-Type"),
		r.Header.Get("Accept"), r.Header.Get("X-GitHub-Api-Version"), r.Header.Get("If-Match"), r.Header.Get("If-Unmodified-Since")} {
		io.WriteString(h, strconv.Itoa(len(piece)))
		io.WriteString(h, ":")
		io.WriteString(h, piece)
	}
	_, _ = h.Write(body)
	var key [32]byte
	h.Sum(key[:0])
	return key
}

func (s *Server) githubWriteIntent(w http.ResponseWriter, r *http.Request, info connInfo, chosen pair, account githubAccount, gql githubGraphQL, read githubMarkerRead) (*githubWriteIntent, bool) {
	if s.gitHubWriteIntents == nil || info.host != s.gitHubAPIHost || account.Installation <= 0 ||
		info.grant.EnrollmentID == "" || r.Method != http.MethodPost || r.Body == nil || r.Body == http.NoBody {
		return nil, true
	}
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil, true
	}
	root, next := githubRepositoryWritePath(r.URL.Path)
	dispatch := root == "actions" && next == "workflows" && strings.HasSuffix(r.URL.Path, "/dispatches")
	if !dispatch && root != "issues" && root != "pulls" && root != "statuses" && root != "check-runs" &&
		(r.URL.Path != githubGraphQLPath || graphQLOperationRefusal(gql, "mutation") != "") {
		return nil, true
	}
	body, whole := gql.body, gql.body != nil
	if !gql.attempted {
		body, whole = readBoundedBody(r)
	}
	if !whole || len(r.Trailer) != 0 {
		return nil, true
	}
	ctx, cancel := context.WithTimeout(r.Context(), githubWriteLookupBound)
	defer cancel()
	// Preparation may inspect a workflow definition. Use the same budget and
	// allow rules for that read as for a later recovery read.
	marker, prepareErr := prepareGitHubWriteMarker(r.WithContext(ctx), body, gql, read)
	if marker == nil && !dispatch {
		return nil, true
	}
	key := githubWriteFingerprint(r, body, info.grant.EnrollmentID, chosen.name, account)
	now := s.clock.Now()
	storeCtx, endStore := context.WithTimeout(r.Context(), githubWriteStoreBound)
	id, send, recoverable, err := s.gitHubWriteIntents.ClaimGitHubWrite(storeCtx, key, now, now.Add(githubWriteSendFence), now.Add(githubWriteIntentExpiry))
	endStore()
	if err != nil {
		s.refuse(w, r, info.callFor(chosen), http.StatusServiceUnavailable, githubWriteUnknown, "Cipher could not reserve the GitHub write; no write was sent")
		return nil, false
	}
	intent := &githubWriteIntent{fingerprint: key, marker: id}
	wireMarker := id
	if dispatch && len(wireMarker) > 16 {
		// Workflow consumers parse the existing 16-hex run-title suffix.
		wireMarker = wireMarker[:16]
	}
	if send {
		// A workflow can lose its declared marker input while an earlier
		// send is pending. Do not let that change bypass the pending row.
		if marker == nil {
			intent.body = body
			return intent, true
		}
		intent.body, err = marker.body(wireMarker)
		if err == nil {
			return intent, true
		}
		s.finishGitHubWrite(r.Context(), intent, true)
		s.refuse(w, r, info.callFor(chosen), http.StatusBadRequest, githubWriteUnknown, "Cipher could not put the recovery marker in this GitHub write; no write was sent")
		return nil, false
	}
	if recoverable && marker != nil && prepareErr == nil {
		intent.recovered, err = marker.recover(ctx, wireMarker)
		if err == nil && intent.recovered != nil {
			return intent, true
		}
		if intent.recovered != nil {
			_ = intent.recovered.Body.Close()
		}
	}
	s.refuse(w, r, info.callFor(chosen), http.StatusConflict, githubWriteUnknown, "GitHub may have taken this write. Cipher sent no second write. Check the target before starting a new write.")
	return nil, false
}

func (s *Server) finishGitHubWrite(ctx context.Context, intent *githubWriteIntent, settled bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubWriteStoreBound)
	defer cancel()
	if err := s.gitHubWriteIntents.FinishGitHubWrite(ctx, intent.fingerprint, intent.marker, settled); err != nil {
		s.log.Warn("airlock proxy: could not settle a GitHub write intent")
	}
}

func githubWriteDefinitelyRejected(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}

// Recovery calls use a fixed URL on the original bound host and installation.
// Treat them as new calls for policy and audit, not as reads of a response cache.
func (s *Server) githubWriteReader(base http.RoundTripper, upstream url.URL, host string, rules proxyrules.Rules,
	grant proxyrules.Grant, token string, policyRequest *proxyrules.Request, info connInfo, chosen pair, account githubAccount, answerID string) githubMarkerRead {
	return func(ctx context.Context, method, path string, query url.Values, body []byte) (*http.Response, error) {
		u := upstream
		u.Path, u.RawPath, u.RawQuery = path, "", query.Encode()
		req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Host = host
		req.Header.Set("Authorization", "token "+grant.Placeholder)
		req.Header.Set("Accept", "application/vnd.github+json")
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		check := *policyRequest
		check.Method, check.Path, check.RawPath, check.Query, check.Headers = method, path, u.EscapedPath(), u.RawQuery, headersOf(req.Header)
		if method != http.MethodGet && (method != http.MethodPost || path != githubGraphQLPath ||
			graphQLOperationRefusal(parseGitHubGraphQL(body), "query") != "") {
			return nil, errGitHubRecoveryReadRefused
		}
		rewrite := proxyrules.Rewrite(rules, grant, token, &check)
		if rewrite == nil {
			return nil, errGitHubRecoveryReadRefused
		}
		if operation := proxyrules.Operation(rules, grant, &check); operation != "" &&
			graphQLOperationRefusal(parseGitHubGraphQL(body), operation) != "" {
			return nil, errGitHubRecoveryReadRefused
		}
		req.Header = headerOf(rewrite.Headers)
		resp, err := base.RoundTrip(req)
		call := info.callFor(chosen)
		call.route = githubRoute(method, path, parseGitHubGraphQL(body))
		var status int
		if resp != nil {
			status = resp.StatusCode
		}
		fields := append(s.callFields(answerID, call, req, status, ""), account.callFields()...)
		fields = append(fields, "github_write_recovery", true, "cache", "none")
		if resp != nil {
			fields = append(fields, "upstream_status", status)
			fields = append(fields, githubRateOf(resp.Header).fields()...)
		}
		s.log.Info(callMessage, answer.ClipFields(fields)...)
		return resp, err
	}
}

type githubRecoveredWriteTransport struct{ response *http.Response }

func (t githubRecoveredWriteTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return t.response, nil
}
