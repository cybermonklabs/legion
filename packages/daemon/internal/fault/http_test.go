package fault_test

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/steprecord"
	"google.golang.org/api/googleapi"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

func httpFixture(t *testing.T, boundary, name string) (*http.Response, []byte) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", boundary, name+".http"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	// curl prints HTTP/2, while ReadResponse expects an explicit minor.
	line = strings.Replace(line, "HTTP/2 ", "HTTP/2.0 ", 1)
	response, err := http.ReadResponse(bufio.NewReader(io.MultiReader(strings.NewReader(line), reader)), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return response, body
}

func TestTheDispatchPolicySortsEachAnswerItsFixturesHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fixture string
		op      fault.Op
		class   fault.Class
		code    string
	}{
		{"missing-issue", fault.DispatchDesignGates, fault.Permanent, "ISSUE_NOT_FOUND"},
		{"missing-issue", fault.DispatchRead, fault.Gone, "ISSUE_NOT_FOUND"},
		{"precondition-failed", fault.DispatchStatus, fault.Permanent, "PRECONDITION_FAILED"},
		{"precondition-failed", fault.DispatchUploadOver, fault.CallerFault, "PRECONDITION_FAILED"},
		{"precondition-failed", fault.DispatchCloseWait, fault.Transient, "PRECONDITION_FAILED"},
		{"invalid", fault.DispatchStatus, fault.Permanent, "INVALID_QUERY"},
		{"unavailable", fault.DispatchReach, fault.Transient, "503"},
	} {
		t.Run(row.fixture+"/"+string(row.op), func(t *testing.T) {
			response, body := httpFixture(t, "dispatch", row.fixture)
			err := &dispatch.Error{Status: response.StatusCode, Message: string(body)}
			var answer struct {
				Code  string
				Error string
			}
			if json.Unmarshal(body, &answer) == nil && answer.Error != "" {
				err.Code, err.Message = answer.Code, answer.Error
			}
			checkFault(t, fault.Dispatch(row.op, err), fault.DispatchBoundary, row.op, row.class, row.code, err)
		})
	}
	for _, row := range []struct {
		err  error
		want bool
	}{
		{&dispatch.Error{Status: 404, Message: "not found"}, true},
		{&dispatch.Error{Status: 408, Code: "TIMEOUT"}, true},
		{&dispatch.Error{Status: 429, Code: "RATE_LIMITED"}, true},
		{&dispatch.Error{Status: 401, Code: "UNAUTHORIZED"}, true},
		{&dispatch.Error{Status: 403, Code: "FORBIDDEN"}, true},
		{&dispatch.Error{Status: 409, Code: "PARENT_CONTENDED"}, true},
		{&dispatch.Error{Status: 409, Code: dispatch.IdempotencyKeyInFlight}, true},
		{&dispatch.Error{Status: 409, Code: "ISSUE_CLOSED"}, false},
		{&dispatch.Error{Status: 404, Code: "NOT_FOUND"}, false},
		{&dispatch.Error{Status: 400, Code: "BAD_REQUEST"}, false},
		{&dispatch.TransientError{Err: errors.New("connection refused")}, true},
		{errors.New("decode 2xx response: unexpected end of JSON input"), false},
		{errors.Join(&dispatch.TransientError{Err: errors.New("connection refused")}, http.ErrSchemeMismatch), false},
	} {
		if got := dispatch.Unreachable(row.err); got != row.want {
			t.Errorf("Unreachable(%v) = %t, want %t", row.err, got, row.want)
		}
	}
	for _, row := range []struct {
		op            fault.Op
		status        int
		code, message string
		want          fault.Class
	}{
		{fault.DispatchStatus, 409, "PARENT_CONTENDED", "retry", fault.Transient},
		{fault.DispatchStatus, 409, "ISSUE_CHANGED", "retry", fault.Transient},
		{fault.DispatchStatusAt, 409, "ISSUE_CHANGED", "read again", fault.CallerFault},
		{fault.DispatchStatusAt, 409, "PARENT_CONTENDED", "retry", fault.Permanent},
		{fault.DispatchStatusAt, 400, "ISSUE_CHANGED", "not a conflict", fault.Permanent},
		{fault.DispatchStatus, 409, "ISSUE_CLOSED", "closed", fault.Permanent},
		{fault.DispatchStatus, 400, "INVALID_JSON", `unknown field "labels_add"`, fault.Transient},
		{fault.DispatchStatus, 400, "INVALID_JSON", `unknown field "expected_sequence"`, fault.Transient},
		{fault.DispatchStatus, 400, "INVALID_JSON", `unknown field "other"`, fault.Permanent},
		{fault.DispatchStatus, 409, dispatch.IdempotencyKeyInFlight, "the key's first request runs", fault.Transient},
		{fault.DispatchMessage, 409, dispatch.IdempotencyKeyInFlight, "the key's first request runs", fault.Transient},
		{fault.DispatchMessage, 409, dispatch.IdempotencyKeyCommitted, "the key's request committed", fault.Transient},
		{fault.DispatchMessage, 422, dispatch.IdempotencyKeyReused, "the key names another request", fault.Permanent},
		{fault.DispatchMessage, 400, dispatch.IdempotencyKeyInFlight, "not a conflict", fault.Permanent},
		{fault.DispatchStatus, 401, "UNAUTHORIZED", "denied", fault.Transient},
		{fault.DispatchRecord, 403, steprecord.CodeWriter, "denied", fault.Permanent},
		{fault.DispatchStatus, 403, steprecord.CodeWriter, "denied", fault.Transient},
		{fault.DispatchRecord, 409, steprecord.CodeOtherIssue, "wrong issue", fault.Permanent},
		{fault.DispatchRecord, 409, steprecord.CodePlanOtherIssue, "wrong issue", fault.Permanent},
		{fault.DispatchDesignGates, 404, "NOT_FOUND", "no route for PUT", fault.Transient},
		{fault.DispatchRoute, 404, "NOT_FOUND", "no route for PUT", fault.Gone},
		{fault.DispatchRoute, 404, "NOT_FOUND", "no such document version", fault.Transient},
		{fault.DispatchRoute, 404, "NO_ROUTE", "no route for PUT", fault.Gone},
		{fault.DispatchRoute, 404, "NO_ROUTE", "no such issue", fault.Transient},
		{fault.DispatchRouteAtV2, 404, "NO_ROUTE", "", fault.Gone},
		{fault.DispatchRouteAtV2, 404, "ISSUE_NOT_FOUND", "no route for POST", fault.Transient},
		{fault.DispatchRouteAtV2, 404, "NOT_FOUND", "no route for POST", fault.Transient},
		{fault.DispatchRouteAtV2, 400, "NO_ROUTE", "", fault.Transient},
		{fault.DispatchListedEvents, 500, "INTERNAL", "internal server error", fault.Transient},
		{fault.DispatchListedEvents, 400, "QUERY_INVALID", "bad query", fault.Transient},
		{fault.DispatchRoleHolders, 400, "INVALID_ROLE_HOLDER", "malformed", fault.Permanent},
		{fault.DispatchRoleHolders, 400, "", "proxy", fault.Transient},
		{fault.DispatchClaimHeld, 409, "ISSUE_CLAIMED", "held", fault.Transient},
		{fault.DispatchClaimContended, 409, "CLAIM_CONTENDED", "contended", fault.Transient},
		{fault.DispatchChanges, 405, "", "method not allowed", fault.Transient},
		{fault.DispatchChanges, 404, "NO_ROUTE", "no route for GET", fault.Transient},
		{fault.DispatchChanges, 404, "ARTIFACT_NOT_FOUND", "deleted", fault.Gone},
		{fault.DispatchReviews, 404, "ARTIFACT_NOT_FOUND", "deleted", fault.Gone},
		{fault.DispatchArtifactToken, 404, "ARTIFACT_NOT_FOUND", "never written", fault.Gone},
		{fault.DispatchArtifactToken, 404, "NOT_FOUND", "no route for GET", fault.Transient},
		{fault.DispatchUploadOver, 409, "ISSUE_CLOSED", "closed", fault.Transient},
		{fault.DispatchCloseWait, 409, "ISSUE_CLOSED", "closed", fault.Permanent},
		{fault.DispatchCloseWait, 413, "CAP_EXCEEDED", "a markdown document is at most 1 MiB", fault.Permanent},
		{fault.DispatchCloseWait, 503, "UNAVAILABLE", "Dispatch is down", fault.Transient},
		{fault.DispatchCatchUp, 408, "TIMEOUT", "come back later", fault.Transient},
		{fault.DispatchCatchUp, 429, "RATE_LIMITED", "slow down", fault.Transient},
	} {
		err := &dispatch.Error{Status: row.status, Code: row.code, Message: row.message}
		if got := fault.Dispatch(row.op, err); got.Class != row.want {
			t.Errorf("%s: %v, want %s", row.op, got, row.want)
		}
	}
	unknown := errors.New("decode error")
	checkFault(t, fault.Dispatch(fault.DispatchStatus, unknown), fault.DispatchBoundary, fault.DispatchStatus, fault.Transient, fault.UnknownCode, unknown)
	checkFault(t, fault.Dispatch(fault.DispatchStatusAt, unknown), fault.DispatchBoundary, fault.DispatchStatusAt, fault.Transient, fault.UnknownCode, unknown)
}

func TestDispatchHandlesNilAndTransportErrors(t *testing.T) {
	t.Parallel()
	unknown := errors.New("decode error")
	noAnswer := &dispatch.TransientError{Err: errors.New("connection refused")}
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable}
	tlsErrors := []error{
		&tls.CertificateVerificationError{Err: errors.New("untrusted certificate")},
		tls.RecordHeaderError{Msg: "not a TLS record"},
		tls.AlertError(40),
		http.ErrSchemeMismatch,
	}
	for _, op := range fault.Operations() {
		if op.Boundary != fault.DispatchBoundary {
			continue
		}
		t.Run(string(op.Op), func(t *testing.T) {
			checkFault(t, fault.Dispatch(op.Op, nil), op.Boundary, op.Op, fault.NoFault, "", nil)
			checkFault(t, fault.Dispatch(op.Op, unknown), op.Boundary, op.Op, fault.Transient, fault.UnknownCode, unknown)
			code := fault.UnknownCode
			if op.Op == fault.DispatchReach {
				code = "no_answer"
			}
			checkFault(t, fault.Dispatch(op.Op, noAnswer), op.Boundary, op.Op, fault.Transient, code, noAnswer)
			for _, tlsErr := range tlsErrors {
				if op.Op == fault.DispatchTransport || op.Op == fault.DispatchReach {
					err := errors.Join(outage, noAnswer, tlsErr)
					checkFault(t, fault.Dispatch(op.Op, err), op.Boundary, op.Op, fault.Permanent, "tls_configuration", err)
				} else {
					err := errors.Join(noAnswer, tlsErr)
					checkFault(t, fault.Dispatch(op.Op, err), op.Boundary, op.Op, fault.Transient, fault.UnknownCode, err)
				}
			}
		})
	}
	checkFault(t, fault.Dispatch(fault.DispatchTransport, outage), fault.DispatchBoundary, fault.DispatchTransport, fault.Transient, fault.UnknownCode, outage)
}

func TestHTTPPoliciesLeaveUnlistedOperationsTransient(t *testing.T) {
	t.Parallel()
	const op fault.Op = "unlisted_op"
	const status = http.StatusBadRequest
	for _, row := range []struct {
		boundary fault.Boundary
		got      fault.Class
	}{
		{fault.BrokerBoundary, fault.Broker(op, status, "", "")},
		{fault.BucketBoundary, fault.Bucket(op, status)},
		{fault.DaemonAPIBoundary, fault.DaemonAPI(op, status, "")},
		{fault.GitHubBoundary, fault.GitHub(op, status, nil, "")},
	} {
		if row.got != fault.Transient {
			t.Errorf("%s/%s: %s, want %s", row.boundary, op, row.got, fault.Transient)
		}
	}
	if got := fault.GitHubBranchRefused(op, http.StatusForbidden); got != "" {
		t.Errorf("%s/%s: branch refusal %q, want none", fault.GitHubBoundary, op, got)
	}
	if got := fault.GitHubBranchGraphQLRefused(op, "FORBIDDEN"); got != "" {
		t.Errorf("%s/%s: GraphQL branch refusal %q, want none", fault.GitHubBoundary, op, got)
	}
	answer := &dispatch.Error{Status: status, Code: "BAD_REQUEST"}
	checkFault(t, fault.Dispatch(op, answer), fault.DispatchBoundary, op, fault.Transient, fault.UnknownCode, answer)
}

func TestDispatchRecordsTheCodeOfTheOperationThatMatched(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		op            fault.Op
		status        int
		code, message string
		wantClass     fault.Class
		wantCode      string
	}{
		{fault.DispatchChanges, 404, "NOT_FOUND", "no route for GET", fault.Transient, fault.DispatchRouteUnserved},
		{fault.DispatchChanges, 405, "", "", fault.Transient, fault.DispatchRouteUnserved},
		{fault.DispatchChanges, 404, "NOT_FOUND", "no such document version", fault.Transient, "NOT_FOUND"},
		{fault.DispatchChanges, 404, "NO_ROUTE", "no route for GET", fault.Transient, fault.DispatchRouteUnserved},
		{fault.DispatchReviews, 404, "NOT_FOUND", "no route for GET", fault.Transient, "NOT_FOUND"},
		{fault.DispatchDesignGates, 404, "ISSUE_NOT_FOUND", "", fault.Permanent, "ISSUE_NOT_FOUND"},
		{fault.DispatchRoleHolders, 404, "ISSUE_NOT_FOUND", "", fault.Permanent, "ISSUE_NOT_FOUND"},
		{fault.DispatchRoleHolders, 404, "NOT_FOUND", "no route for PUT", fault.Transient, "NOT_FOUND"},
		{fault.DispatchClaimHeld, 409, "ISSUE_CLAIMED", "", fault.Transient, fault.DispatchClaimHeldCode},
		{fault.DispatchClaimHeld, 503, "ISSUE_CLAIMED", "", fault.Transient, fault.UnknownCode},
		{fault.DispatchClaimContended, 409, "CLAIM_CONTENDED", "", fault.Transient, fault.DispatchClaimContendedResult},
		{fault.DispatchClaimContended, 409, "ISSUE_CLAIMED", "", fault.Transient, fault.UnknownCode},
		{fault.DispatchIssueRow, 503, "", "", fault.Transient, "503"},
		{fault.DispatchIssueRow, 503, fault.UnknownCode, "", fault.Transient, fault.UnknownCode},
		{fault.DispatchRead, 503, fault.UnknownCode, "", fault.Transient, "503"},
		{fault.DispatchStatus, 409, "WRITE_ID_TAKEN", "", fault.Permanent, fault.DispatchWriteIDTaken},
		{fault.DispatchStatus, 503, "WRITE_ID_TAKEN", "", fault.Transient, fault.DispatchWriteIDTaken},
		{fault.DispatchStatus, 400, "ISSUE_CHANGED", "", fault.Transient, fault.DispatchIssueChanged},
		{fault.DispatchRouteAtV2, 404, "NO_ROUTE", "no route for POST", fault.Gone, "NO_ROUTE"},
		{fault.DispatchListedEvents, 500, "INTERNAL", "", fault.Transient, fault.DispatchLeftOutOfListing},
		{fault.DispatchListedEvents, 503, "", "", fault.Transient, fault.DispatchLeftOutOfListing},
		{fault.DispatchListedEvents, 599, "", "", fault.Transient, fault.DispatchLeftOutOfListing},
		{fault.DispatchListedEvents, 429, "RATE_LIMITED", "", fault.Transient, "RATE_LIMITED"},
		{fault.DispatchListedEvents, 408, "", "", fault.Transient, "408"},
		{fault.DispatchListedEvents, 404, "ISSUE_NOT_FOUND", "", fault.Transient, "ISSUE_NOT_FOUND"},
		{fault.DispatchKeyReused, 422, dispatch.IdempotencyKeyReused, "", fault.Transient, fault.DispatchKeyReusedCode},
		{fault.DispatchKeyReused, 409, "ISSUE_CLOSED", "", fault.Transient, fault.UnknownCode},
		{fault.DispatchKeyReused, 422, "", "", fault.Transient, fault.UnknownCode},
	} {
		err := &dispatch.Error{Status: row.status, Code: row.code, Message: row.message}
		checkFault(t, fault.Dispatch(row.op, err), fault.DispatchBoundary, row.op, row.wantClass, row.wantCode, err)
	}
}

// `legion rank-readers` reads the body of a 200 alone: any other answer, another 2xx among them,
// is no admission-block list it reads, and the command reports UNKNOWN.
func TestDispatchAdmissionBlocksAnswerTakesOnlyA200(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		want   fault.Class
	}{
		{http.StatusOK, fault.NoFault},
		{http.StatusCreated, fault.Transient},
		{http.StatusNoContent, fault.Transient},
		{http.StatusFound, fault.Transient},
		{http.StatusUnauthorized, fault.Transient},
		{http.StatusNotFound, fault.Transient},
		{http.StatusServiceUnavailable, fault.Transient},
	} {
		if got := fault.DispatchAdmissionBlocksAnswer(row.status); got != row.want {
			t.Errorf("%s %d: %s, want %s", fault.DispatchAdmissionBlocks, row.status, got, row.want)
		}
	}
}

func TestDispatchChildStatusRefusalRequiresConflictAndRecognizedCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		code   string
		class  fault.Class
		record string
	}{
		{http.StatusConflict, fault.DispatchForeignChildOpen, fault.Permanent, fault.DispatchForeignChildOpen},
		{http.StatusConflict, fault.DispatchParentStatusConflict, fault.Permanent, fault.DispatchParentStatusConflict},
		{http.StatusBadRequest, fault.DispatchForeignChildOpen, fault.Transient, fault.UnknownCode},
		{http.StatusBadRequest, fault.DispatchParentStatusConflict, fault.Transient, fault.UnknownCode},
		{http.StatusConflict, fault.DispatchIssueChanged, fault.Transient, fault.UnknownCode},
	} {
		err := errors.Join(errors.New("write refused"), &dispatch.Error{Status: row.status, Code: row.code})
		checkFault(t, fault.Dispatch(fault.DispatchChildStatusRefusal, err), fault.DispatchBoundary, fault.DispatchChildStatusRefusal, row.class, row.record, err)
	}
}

func TestDispatchKeyedAnswerClassifiesOnlyAnswersForTheRequestKey(t *testing.T) {
	t.Parallel()
	keys := fault.DispatchKeyedCodes{
		Reused:    dispatch.IdempotencyKeyReused,
		InFlight:  dispatch.IdempotencyKeyInFlight,
		Committed: dispatch.IdempotencyKeyCommitted,
	}
	for _, row := range []struct {
		status           int
		code             string
		echoed, replayed bool
		want             fault.DispatchKeyedVerdict
	}{
		{0, keys.Committed, true, true, fault.DispatchKeyUnsettled},
		{http.StatusOK, "", false, true, fault.DispatchKeyUnsettled},
		{http.StatusOK, "", true, true, fault.DispatchKeyLanded},
		{http.StatusTemporaryRedirect, keys.Committed, true, true, fault.DispatchKeyUnsettled},
		{http.StatusUnauthorized, keys.Committed, true, true, fault.DispatchKeyUnsettled},
		{http.StatusRequestTimeout, "", true, true, fault.DispatchKeyUnsettled},
		{http.StatusTooManyRequests, "", true, true, fault.DispatchKeyUnsettled},
		{http.StatusBadGateway, "", true, true, fault.DispatchKeyUnsettled},
		{http.StatusConflict, keys.InFlight, true, true, fault.DispatchKeyUnsettled},
		{http.StatusConflict, keys.Committed, false, true, fault.DispatchKeyUnsettled},
		{http.StatusConflict, keys.Committed, true, true, fault.DispatchKeyCommitted},
		{http.StatusUnprocessableEntity, keys.Reused, true, false, fault.DispatchKeyRefused},
		{http.StatusBadRequest, keys.InFlight, true, false, fault.DispatchKeyUnsettled},
		{http.StatusBadRequest, keys.InFlight, true, true, fault.DispatchKeyRefused},
		{http.StatusForbidden, "", true, false, fault.DispatchKeyRefused},
		{http.StatusContinue, "", true, false, fault.DispatchKeyUnsettled},
		{http.StatusContinue, "", true, true, fault.DispatchKeyRefused},
	} {
		if got := fault.DispatchKeyedAnswer(row.status, row.code, row.echoed, row.replayed, keys); got != row.want {
			t.Errorf("DispatchKeyedAnswer(%d, %q, echoed %t, replayed %t) = %d, want %d", row.status, row.code, row.echoed, row.replayed, got, row.want)
		}
	}
}

func TestTheGitHubPolicySortsEachAnswerItsFixturesHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fixture string
		op      fault.Op
		class   fault.Class
	}{
		{"rate-limit-ok", fault.GitHubREST, fault.NoFault},
		{"no-repository", fault.GitHubRepository, fault.Gone},
		{"unauthenticated", fault.GitHubReviewBody, fault.CallerFault},
		{"rate-limited", fault.GitHubRateLimit, fault.Transient},
		{"invalid", fault.GitHubExchange, fault.CallerFault},
		{"conflict", fault.GitHubREST, fault.Permanent},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			answer, body := httpFixture(t, "github", row.fixture)
			if got := fault.GitHub(row.op, answer.StatusCode, answer.Header, string(body)); got != row.class {
				t.Fatalf("class = %q, want %q", got, row.class)
			}
			if got := fault.GitHub(fault.ReviewsAtCompletion, answer.StatusCode, answer.Header, string(body)); row.class != fault.NoFault && got != fault.Transient {
				t.Fatalf("completion review: %s", got)
			}
		})
	}
	for _, row := range []struct {
		status int
		want   fault.Class
	}{
		{408, fault.Transient}, {429, fault.Transient}, {599, fault.Transient}, {600, fault.Permanent},
	} {
		if got := fault.GitHubTransfer(row.status); got != row.want {
			t.Errorf("git's status %d = %s, want %s", row.status, got, row.want)
		}
	}
}

func TestTheGitHubPolicyMatchesWhatTheCallerDoes(t *testing.T) {
	for _, row := range []struct {
		name   string
		op     fault.Op
		status int
		header http.Header
		body   string
		want   fault.Class
	}{
		{"missing base stays unread", fault.GitHubBaseRules, 404, nil, `{}`, fault.Gone},
		{"plan has no rules", fault.GitHubBaseRules, 403, nil, `{"message":"make this repository public to enable this feature"}`, fault.NoFault},
		{"completion applies unread", fault.GitHubHandoffPullRequest, 403, nil, `{}`, fault.NoFault},
		{"completion also applies unread after a 408", fault.GitHubHandoffPullRequest, 408, nil, `{}`, fault.NoFault},
		{"completion hits rate limit", fault.GitHubHandoffPullRequest, 429, nil, `{}`, fault.Transient},
		{"pull request read waits again", fault.GitHubPullRequest, 403, nil, `{}`, fault.Transient},
		{"linked pull request read finds none in a 404", fault.GitHubLinkedPullRequest, 404, nil, `{"message":"Not Found"}`, fault.Gone},
		{"linked pull request read finds none in a 404 that carries rate-limit evidence", fault.GitHubLinkedPullRequest, 404,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"60"}}, `{"message":"You have exceeded a secondary rate limit."}`, fault.Gone},
		{"linked pull request read retries any other refusal", fault.GitHubLinkedPullRequest, 403, nil, `{}`, fault.Transient},
		{"linked pull request read takes the pull request", fault.GitHubLinkedPullRequest, 200, nil, `{}`, fault.NoFault},
		{"review body is redelivered", fault.GitHubReviewBody, 403, nil, `{}`, fault.Transient},
		{"review body waits for a working token", fault.GitHubReviewBody, 401, nil, `{}`, fault.CallerFault},
		{"branch creation is retried", fault.GitHubBranchCreate, 401, nil, `{}`, fault.Transient},
		{"branch write ends on a refusal it meets again", fault.GitHubBranchCreate, 403, nil, `{}`, fault.Permanent},
		{"branch write leaves a rate-limited 403 to its retry", fault.GitHubBranchCreate, 403, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{}`, fault.Transient},
		{"branch move ends on a missing GraphQL endpoint", fault.GitHubBranchMove, 404, nil, `{}`, fault.Permanent},
		{"branch move retries a 422 the REST create would end on", fault.GitHubBranchMove, 422, nil, `{}`, fault.Transient},
		{"branch read finds no branch in a 404", fault.GitHubBranchRead, 404, nil, `{"message":"Not Found"}`, fault.Gone},
		{"branch read ends on a 403", fault.GitHubBranchRead, 403, nil, `{}`, fault.Permanent},
		{"branch read leaves a rate-limited 403 to its retry", fault.GitHubBranchRead, 403, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{}`, fault.Transient},
		{"branch read retries an outage", fault.GitHubBranchRead, 503, nil, `{}`, fault.Transient},
		{"branch read takes the ref", fault.GitHubBranchRead, 200, nil, `{}`, fault.NoFault},
		{"fork read takes a repository answer", fault.GitHubForkRepository, 200, nil, `{}`, fault.NoFault},
		{"fork read rejects other 2xx", fault.GitHubForkRepository, 201, nil, `{}`, fault.Permanent},
		{"relay cache stores a 200", fault.GitHubCacheStore, 200, nil, `{}`, fault.NoFault},
		{"relay cache stores no 201", fault.GitHubCacheStore, 201, nil, `{}`, fault.Transient},
		{"relay cache stores no 204", fault.GitHubCacheStore, 204, nil, `{}`, fault.Transient},
		{"relay cache stores no 304", fault.GitHubCacheStore, 304, nil, `{}`, fault.Transient},
		{"installation lookup remints on refusal", fault.GitHubInstallationRepositories, 401, nil, `{}`, fault.CallerFault},
		{"REST call waits out an outage", fault.GitHubREST, 503, nil, `{}`, fault.Transient},
		{"REST call ends on a 404", fault.GitHubREST, 404, nil, `{"message":"Not Found"}`, fault.Permanent},
		{"role file read finds no file in a 404", fault.GitHubRoleFile, 404, nil, `{"message":"Not Found"}`, fault.Gone},
		{"role file read keeps its copy on a 403", fault.GitHubRoleFile, 403, nil, `{}`, fault.Permanent},
		{"role file read keeps its copy on a rate-limited 403", fault.GitHubRoleFile, 403, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{}`, fault.Transient},
		{"role file read keeps its copy on an outage", fault.GitHubRoleFile, 502, nil, `{}`, fault.Transient},
		{"role file read takes the file", fault.GitHubRoleFile, 200, nil, `{}`, fault.NoFault},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := fault.GitHub(row.op, row.status, row.header, row.body); got != row.want {
				t.Errorf("%s: class = %v (%d), want %v (%d)", row.op, got, got, row.want, row.want)
			}
		})
	}
}

// A branch read's 404 is no such branch only where it is no rate limit. Whether an answer is
// GitHub's rate limit is read from its own headers and body (githubrest.Answer.RateLimited), and
// Answer.Fault, which ghbranch's ref read calls, makes a rate-limited answer Transient whatever
// its status.
func TestABranchReadOfA404IsGoneOnlyWhereItIsNoRateLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		limited bool
		want    fault.Class
	}{{false, fault.Gone}, {true, fault.Transient}} {
		answer := &githubrest.Answer{Method: http.MethodGet, Path: "/git/ref/heads/legion/LEGION-5", Status: http.StatusNotFound,
			Body: `{"message":"Not Found"}`, RateLimited: row.limited}
		if got := answer.Fault(fault.GitHubBranchRead).Class; got != row.want {
			t.Errorf("a branch read's 404, rate limited %t = %s, want %s", row.limited, got, row.want)
		}
	}
}

func TestGitHubMergeReadsTheOutcome(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status  int
		header  http.Header
		outcome fault.GitHubMergeResult
		class   fault.Class
	}{
		{http.StatusCreated, nil, fault.GitHubMergeJoined, fault.NoFault},
		{http.StatusNoContent, nil, fault.GitHubMergeNothing, fault.NoFault},
		{http.StatusConflict, nil, fault.GitHubMergeConflict, fault.NoFault},
		{http.StatusOK, nil, "", fault.Permanent},
		{http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, "", fault.Transient},
		{http.StatusServiceUnavailable, nil, "", fault.Transient},
		{http.StatusNotFound, nil, "", fault.Permanent},
	} {
		if got := fault.GitHubMerge(row.status); got != row.outcome {
			t.Errorf("merge status %d = %q, want %q", row.status, got, row.outcome)
		}
		if got := fault.GitHub(fault.GitHubBranchMerge, row.status, row.header, ""); got != row.class {
			t.Errorf("merge status %d has class %d, want %d", row.status, got, row.class)
		}
	}
}

// A branch move's rules read one error a GraphQL answer lists by its type alone: FORBIDDEN and
// INSUFFICIENT_SCOPES are the GraphQL API's forbidden refusal and NOT_FOUND its not-found one. An
// error of no type, of a type the move does not list, or of another branch operation names none.
func TestGitHubBranchGraphQLRefusedReadsTheErrorType(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		op        fault.Op
		errorType string
		want      fault.GitHubBranchRefusal
	}{
		{fault.GitHubBranchMove, "FORBIDDEN", fault.GitHubBranchGraphQLForbidden},
		{fault.GitHubBranchMove, "INSUFFICIENT_SCOPES", fault.GitHubBranchGraphQLForbidden},
		{fault.GitHubBranchMove, "NOT_FOUND", fault.GitHubBranchGraphQLNotFound},
		{fault.GitHubBranchMove, "", ""},
		{fault.GitHubBranchMove, "RATE_LIMITED", ""},
		{fault.GitHubBranchMove, "UNPROCESSABLE", ""},
		{fault.GitHubBranchMove, "forbidden", ""},
		{fault.GitHubBranchCreate, "FORBIDDEN", ""},
	} {
		if got := fault.GitHubBranchGraphQLRefused(row.op, row.errorType); got != row.want {
			t.Errorf("%s: GraphQL error of type %q = %q, want %q", row.op, row.errorType, got, row.want)
		}
	}
}

func TestGitHubNoContentSkipsOnlyNoContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		want   bool
	}{
		{http.StatusNoContent, true},
		{http.StatusResetContent, false},
		{http.StatusOK, false},
	} {
		if got := fault.GitHubNoContent(row.status); got != row.want {
			t.Errorf("bodyless status %d = %t, want %t", row.status, got, row.want)
		}
	}
}

func TestTheBrokerPolicySortsEachAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		op            fault.Op
		status        int
		code, message string
		want          fault.Class
	}{
		{fault.BrokerRefusal, 0, "NO_MACHINE_CREDENTIAL", "", fault.Transient},
		{fault.BrokerRefusal, 403, "POD_REGISTRAR_NOT_LISTED", "", fault.Transient},
		{fault.BrokerRefusal, 401, "POD_TOKEN_EXPIRED", "", fault.Transient},
		{fault.BrokerRefusal, 403, "DENIED", "", fault.Permanent},
		{fault.BrokerRefusal, 404, "NOT_FOUND", "", fault.Permanent},
		{fault.BrokerRoute, 405, "", "", fault.Gone},
		{fault.BrokerLogin, 408, "", "", fault.Transient},
		{fault.BrokerLogin, 429, "", "", fault.Transient},
		{fault.BrokerLogin, 503, "", "", fault.Transient},
		{fault.BrokerEnroll, 400, "INVALID_ENROLLMENT", "unknown field", fault.Transient},
		{fault.BrokerEnroll, 401, "POD_TOKEN_EXPIRED", "", fault.Transient},
		{fault.BrokerEnroll, 403, "POD_REGISTRAR_NOT_LISTED", "", fault.Transient},
		{fault.BrokerEnroll, 200, "", "", fault.NoFault},
		{fault.BrokerEnroll, 201, "", "", fault.NoFault},
		{fault.BrokerRevoke, 404, "", "", fault.Gone},
		{fault.BrokerRegisterPodSession, 401, "POD_TOKEN_EXPIRED", "", fault.Transient},
		{fault.BrokerRegisterPodSession, 403, "POD_REGISTRAR_NOT_LISTED", "", fault.Transient},
		{fault.BrokerReleasePodSessions, 404, "NOT_FOUND", "", fault.Transient},
		{fault.BrokerReleasePodSessions, 405, "", "", fault.Transient},
		{fault.BrokerProof, 401, "", "", fault.Transient},
		{fault.BrokerRateLimit, 429, "", "", fault.Transient},
		{fault.BrokerRateLimit, 503, "", "", fault.NoFault},
		{fault.BrokerRouteUnavailable, 503, "", "", fault.Transient},
		{fault.BrokerRouteUnavailable, 429, "", "", fault.NoFault},
	} {
		if got := fault.Broker(row.op, row.status, row.code, row.message); got != row.want {
			t.Errorf("%s %d %s: %s, want %s", row.op, row.status, row.code, got, row.want)
		}
	}
}

func TestBrokerTradeKeepsTheRefusalCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		cause error
		class fault.Class
		code  string
	}{
		{&cipherclient.RefusedError{Status: http.StatusForbidden, Code: "invalid_grant"}, fault.Permanent, "invalid_grant"},
		{&cipherclient.RefusedError{Status: http.StatusForbidden}, fault.Permanent, ""},
		{&cipherclient.RefusedError{Status: http.StatusServiceUnavailable, Code: "server_error"}, fault.Transient, fault.UnknownCode},
		{errors.New("exchange failed"), fault.Transient, fault.UnknownCode},
	} {
		err := errors.Join(errors.New("trade"), row.cause)
		checkFault(t, fault.BrokerTrade(err), fault.BrokerBoundary, fault.BrokerTradeOp, row.class, row.code, err)
	}
}

func TestTheBucketPolicySortsEachAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		op       fault.Op
		status   int
		metadata bool
		want     fault.Class
	}{
		{fault.BucketPackRead, 200, true, fault.NoFault},
		{fault.BucketPackRead, 404, false, fault.Gone},
		{fault.BucketPackRead, 404, true, fault.Permanent},
		{fault.BucketPackRead, 503, false, fault.Transient},
		{fault.BucketRead, 200, false, fault.NoFault},
		{fault.BucketRead, 202, false, fault.Permanent},
		{fault.BucketCacheIdentity, 401, false, fault.CallerFault},
		{fault.BucketCacheIdentity, 404, false, fault.NoFault},
		{fault.BucketCreate, 412, false, fault.CallerFault},
	} {
		var got fault.Class
		if row.op == fault.BucketPackRead {
			got = fault.BucketPackManifest(row.status, row.metadata)
		} else {
			got = fault.Bucket(row.op, row.status)
		}
		if got != row.want {
			t.Errorf("%s %d: %s, want %s", row.op, row.status, got, row.want)
		}
	}
	if got := fault.BucketUpload(&googleapi.Error{Code: http.StatusPreconditionFailed}); got != fault.CallerFault {
		t.Errorf("conditional upload 412 = %s, want caller fault", got)
	}
}

func TestTheDaemonAPIPolicySortsEachAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		op      fault.Op
		status  int
		message string
		want    fault.Class
	}{
		{fault.DaemonSuccess, 200, "", fault.NoFault},
		{fault.DaemonSuccess, 202, "", fault.NoFault},
		{fault.DaemonSuccess, 503, "", fault.Transient},
		{fault.DaemonRead, 202, "", fault.Permanent},
		{fault.DaemonSuspend, 202, "", fault.Transient},
		{fault.DaemonControllerSecret, 400, `unknown field "pluginContract"`, fault.CallerFault},
		{fault.DaemonControllerSecret, 400, `unknown field "other"`, fault.Permanent},
		{fault.DaemonControllerSecret, 403, "", fault.Permanent},
		{fault.DaemonOperatorToken, 403, "", fault.CallerFault},
	} {
		if got := fault.DaemonAPI(row.op, row.status, row.message); got != row.want {
			t.Errorf("%s %d: %s, want %s", row.op, row.status, got, row.want)
		}
	}
}
