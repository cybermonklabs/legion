package githubrate

import "net/http"

// ObserveWireResponse observes a paid reply without reading ahead of its consumer.
// A caller that does not read to EOF must close the response body.
func (q *QuotaObserver) ObserveWireResponse(installation, method, path string, response *http.Response) {
	if response == nil {
		return
	}
	at := q.now()
	if method == http.MethodPost && path == "/graphql" {
		ObserveGraphQLQuotaResponse(installation, response, at, q.recordWireQuota)
		return
	}
	ObserveHTTPQuotaResponse(installation, path, response, at, q.recordWireQuota)
}

func (q *QuotaObserver) recordWireQuota(answer QuotaResponse, inspected bool) {
	if answer.Installation != "" && !answer.Reset.IsZero() {
		q.storeWindow(answer.QuotaSource, Bucket{Used: answer.Used, Limit: answer.Limit, Reset: answer.Reset}, answer.Remaining, answer.At)
	}
	q.recordObservation(answer, inspected)
}
