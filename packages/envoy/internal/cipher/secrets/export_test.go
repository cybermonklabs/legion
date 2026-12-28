package secrets

import "net/http"

func TraceTransportForTest(transport *http.Transport) { tracedTransports.Store(transport, struct{}{}) }

func OwnClientTracesConnectionsForTest() (own, callers bool) {
	return tracesConnections(ownClient), tracesConnections(&http.Client{Transport: &http.Transport{}})
}

// MintRateLimitedForTest is whether the mint's classifier (rateLimited) reads who's answer of
// status, header and the whole body as a rate limit.
func MintRateLimitedForTest(who string, status int, header http.Header, body []byte) bool {
	return rateLimited(who, &http.Response{StatusCode: status, Header: header}, body)
}

var (
	ValidUserDataPerson = validUserDataPerson
	UserDataCondition   = userDataCondition
	UserDataBoundary    = userDataBoundary
)
