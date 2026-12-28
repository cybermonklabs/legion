package secrets

import "net/http"

func TraceTransportForTest(transport *http.Transport) { tracedTransports.Store(transport, struct{}{}) }

func OwnClientTracesConnectionsForTest() (own, callers bool) {
	return tracesConnections(ownClient), tracesConnections(&http.Client{Transport: &http.Transport{}})
}

var (
	ValidUserDataPerson = validUserDataPerson
	UserDataCondition   = userDataCondition
	UserDataBoundary    = userDataBoundary
)
