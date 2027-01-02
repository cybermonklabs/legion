package platform

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchops/deployment"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// RUMIntakePath is the path of every RUM intake, which the browser's RUM library names in ddforward.
const RUMIntakePath = "/api/v2/rum"

var rumClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// RUMBatch is a batch that the browser's RUM library sent, with the address at the intake that it goes
// on to.
type RUMBatch struct {
	target      url.URL
	contentType string
	body        []byte
}

// ReadRUMBatch reads the batch of r for intake, or answers the refusal of a request that carries none.
func ReadRUMBatch(r *http.Request, intake url.URL) (RUMBatch, error) {
	if intake.Host == "" {
		return RUMBatch{}, core.Errorf(apicode.RUMDisabled, "RUM is not configured")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	forward := query["ddforward"]
	if err != nil || len(forward) != 1 {
		return RUMBatch{}, errRUMTarget
	}
	target, err := url.Parse(forward[0])
	if err != nil || target.IsAbs() || target.Host != "" || target.User != nil ||
		target.EscapedPath() != RUMIntakePath || strings.Contains(forward[0], "#") {
		return RUMBatch{}, errRUMTarget
	}
	intake.RawQuery, intake.ForceQuery = target.RawQuery, target.ForceQuery
	if r.ContentLength > deployment.RUMBatchLimit.Bytes {
		return RUMBatch{}, core.BodyLimitRefusal(deployment.RUMBatchLimit)
	}
	body, err := core.ReadBounded(r, deployment.RUMBatchLimit)
	if err != nil {
		return RUMBatch{}, err
	}
	return RUMBatch{target: intake, contentType: r.Header.Get("Content-Type"), body: body}, nil
}

var errRUMTarget = core.InputErrorf("ddforward", apicode.InvalidQuery, "ddforward must name "+RUMIntakePath+" exactly once, with no origin or fragment")

// Forward sends the batch to the intake and answers the intake's status, or the refusal of a batch that
// the intake refused or did not answer.
func (batch RUMBatch) Forward(ctx context.Context) (int, error) {
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, batch.target.String(), bytes.NewReader(batch.body))
	if err != nil {
		return 0, errRUMIntakeUnreached
	}
	if batch.contentType != "" {
		out.Header.Set("Content-Type", batch.contentType)
	}
	// arch: sends id=dispatch-rum in="Dispatch server" to="Other outside services" via="HTTPS Datadog intake" crosses="Browser performance and error telemetry forwarded to Datadog" direction="two-way" when="DISPATCH_RUM_APPLICATION_ID"
	response, err := rumClient.Do(out)
	if err != nil {
		return 0, errRUMIntakeUnreached
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= http.StatusBadRequest {
		return 0, &apicode.Refused{Code: apicode.RUMIntakeRefused, StatusOverride: response.StatusCode, Message: "the RUM intake refused the batch"}
	}
	return response.StatusCode, nil
}

var errRUMIntakeUnreached = core.Errorf(apicode.RUMIntakeUnavailable, "could not reach RUM intake")
