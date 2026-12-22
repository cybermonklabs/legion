//go:build e2e

package daemon

import (
	"net/http"
	"sync"
	"sync/atomic"
)

// bootProxyObserver keeps HTTP status provenance apart from transport failures.
// Its callbacks capture only in memory; a snapshot owns its maps for encoding after unlock.
type bootProxyObserver struct {
	mu                       sync.Mutex
	diagnostics              *bootDiagnostics
	errorHandler502          map[string]int
	forwardedUpstreamHTTP502 int
	dispatchTransportErrors  map[string]int
}

type bootProxyClassCounts struct {
	Total   int            `json:"total"`
	ByClass map[string]int `json:"by_class"`
}

type bootProxyCounts struct {
	Total                            int                  `json:"total"`
	ErrorHandler502                  bootProxyClassCounts `json:"error_handler_502s"`
	ForwardedUpstreamHTTP502         int                  `json:"forwarded_upstream_http_502s"`
	DispatchTransportRoundTripErrors bootProxyClassCounts `json:"dispatch_transport_round_trip_failures"`
}

func (o *bootProxyObserver) modifyResponse(response *http.Response) error {
	if response.StatusCode == http.StatusBadGateway {
		o.mu.Lock()
		o.forwardedUpstreamHTTP502++
		o.mu.Unlock()
	}
	return nil
}

func (o *bootProxyObserver) errorHandler(w http.ResponseWriter, request *http.Request, err error) {
	w.WriteHeader(http.StatusBadGateway)
	class := bootDescribeError(err).Class
	o.mu.Lock()
	if o.errorHandler502 == nil {
		o.errorHandler502 = map[string]int{}
	}
	o.errorHandler502[class]++
	o.mu.Unlock()
	var id int64
	if requestID, ok := request.Context().Value(bootDiagnosticRequestIDKey{}).(*atomic.Int64); ok {
		id = requestID.Load()
	}
	side := bootDiagnosticErrorSide(request.Context(), err, "dispatch")
	o.diagnostics.record(bootDiagnostic{Component: "dispatch-proxy", Operation: "upstream", Side: side,
		Direction: "dispatch-to-broker", RequestID: id, Context: bootDiagnosticContext(request.Context())}, err)
}

func (o *bootProxyObserver) recordTransportError(err error) {
	class := bootDescribeError(err).Class
	o.mu.Lock()
	if o.dispatchTransportErrors == nil {
		o.dispatchTransportErrors = map[string]int{}
	}
	o.dispatchTransportErrors[class]++
	o.mu.Unlock()
}

func (o *bootProxyObserver) snapshot() bootProxyCounts {
	o.mu.Lock()
	defer o.mu.Unlock()
	copyCounts := func(source map[string]int) bootProxyClassCounts {
		counts := bootProxyClassCounts{ByClass: map[string]int{}}
		for class, count := range source {
			counts.ByClass[class] = count
			counts.Total += count
		}
		return counts
	}
	counts := bootProxyCounts{ErrorHandler502: copyCounts(o.errorHandler502),
		ForwardedUpstreamHTTP502: o.forwardedUpstreamHTTP502, DispatchTransportRoundTripErrors: copyCounts(o.dispatchTransportErrors)}
	counts.Total = counts.ErrorHandler502.Total + counts.ForwardedUpstreamHTTP502
	return counts
}
