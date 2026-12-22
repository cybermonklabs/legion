package githubrate

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"net/http"
	"time"
)

// ObserveWireResponse observes a paid reply without reading ahead of its consumer.
// A caller that does not read to EOF must close the response body.
func (q *QuotaObserver) ObserveWireResponse(installation, method, path string, response *http.Response) {
	if response == nil {
		return
	}
	at := q.now()
	if method == http.MethodPost && path == "/graphql" && response.StatusCode == http.StatusOK {
		ObserveGraphQLQuotaResponse(installation, response, at, q.recordWireQuota)
		return
	}
	ObserveHTTPQuotaResponse(installation, path, response, at, q.recordWireQuota)
}

// ObserveDecodedGraphQL records a decoded upstream envelope without parsing its data again.
// Capture at when the response headers arrive, not after decoding the body.
func (q *QuotaObserver) ObserveDecodedGraphQL(installation string, response *http.Response, at time.Time, providerErrors []byte, inspected bool) {
	answer := quotaResponseHeaders(installation, "/graphql", response, at)
	var kind LimitKind
	if inspected && len(providerErrors) != 0 {
		kind, inspected = readGraphQLQuotaErrors(jsontext.NewDecoder(bytes.NewReader(providerErrors), jsontext.AllowDuplicateNames(true)))
	}
	if inspected && kind != NoLimit {
		answer.Kind = kind
		answer.RequestID = quotaRequestID(response.Header)
		if answer.Resource == "unknown" {
			answer.Resource = GraphQL
		}
	}
	q.recordWireQuota(answer, inspected)
}

func (q *QuotaObserver) recordWireQuota(answer QuotaResponse, inspected bool) {
	if answer.Installation != "" && !answer.Reset.IsZero() {
		q.storeWindow(answer.QuotaSource, Bucket{Used: answer.Used, Limit: answer.Limit, Reset: answer.Reset}, answer.Remaining, answer.At)
	}
	q.recordRefusal(answer.QuotaSource, answer.Kind, answer.At, answer.RequestID)
	if !inspected {
		log := q.log
		if log == nil {
			log = slog.Default()
		}
		log.LogAttrs(context.Background(), slog.LevelWarn, "github_quota_inspection_gap",
			slog.String("resource", answer.Resource), slog.Int64("observed_timestamp_seconds", answer.At.Unix()))
	}
}
