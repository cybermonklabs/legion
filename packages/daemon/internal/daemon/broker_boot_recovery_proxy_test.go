package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// The test's outer transport delegates to a real HTTP transport and invokes the same
// failure callback that bootTransport installs, only when that RoundTrip fails.
type bootProxyTestTransport struct {
	base     http.RoundTripper
	observer *bootProxyObserver
}

func (t bootProxyTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		t.observer.recordTransportError(err)
	}
	return response, err
}

func TestBootProxyCountsForwardedHTTP502ApartFromTransportFailures(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fixture-Provenance", "upstream-http")
		if r.URL.Path == "/bad-gateway" {
			w.WriteHeader(http.StatusBadGateway)
		}
		_, _ = io.WriteString(w, "upstream response")
	}))
	defer upstream.Close()
	var output bytes.Buffer
	d := newBootDiagnostics(&output, "candidate", "all")
	observer := &bootProxyObserver{diagnostics: d}
	upstreamTransport := &http.Transport{Proxy: nil}
	defer upstreamTransport.CloseIdleConnections()
	clientTransport := &http.Transport{Proxy: nil}
	defer clientTransport.CloseIdleConnections()
	client := &http.Client{Transport: clientTransport}
	for _, row := range []struct {
		name, target, path string
		status, forwarded  int
		generated          int
	}{
		{name: "healthy", target: upstream.URL, path: "/healthy", status: http.StatusOK},
		{name: "forwarded HTTP 502", target: upstream.URL, path: "/bad-gateway", status: http.StatusBadGateway, forwarded: 1},
		{name: "refused upstream", target: "http://" + testport.Refused(t), status: http.StatusBadGateway, forwarded: 1, generated: 1},
	} {
		target, err := url.Parse(row.target)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = bootProxyTestTransport{base: upstreamTransport, observer: observer}
		proxy.ModifyResponse, proxy.ErrorHandler = observer.modifyResponse, observer.errorHandler
		front := httptest.NewServer(proxy)
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, front.URL+row.path, nil)
		if err != nil {
			front.Close()
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			front.Close()
			t.Fatal(err)
		}
		body, readError := io.ReadAll(response.Body)
		_ = response.Body.Close()
		front.Close()
		if readError != nil || response.StatusCode != row.status {
			t.Fatalf("%s: status %d, body read %v, want %d", row.name, response.StatusCode, readError, row.status)
		}
		if row.generated == 0 && (string(body) != "upstream response" || response.Header.Get("X-Fixture-Provenance") != "upstream-http") {
			t.Fatalf("%s: the forwarded body or provenance header changed", row.name)
		}
		counts := observer.snapshot()
		if counts.Total != row.forwarded+row.generated || counts.ForwardedUpstreamHTTP502 != row.forwarded ||
			counts.ErrorHandler502.Total != row.generated || counts.DispatchTransportRoundTripErrors.Total != row.generated {
			t.Fatalf("%s: counts = %+v", row.name, counts)
		}
		if output.Len() != 0 {
			t.Fatal("a proxy callback wrote diagnostic output")
		}
		if row.generated == 0 {
			d.mu.Lock()
			kept := d.integrity.KeptLines
			d.mu.Unlock()
			if kept != 0 {
				t.Fatalf("%s: an HTTP response fabricated %d diagnostic errors", row.name, kept)
			}
		}
	}
	counts := observer.snapshot()
	if counts.ErrorHandler502.ByClass["refused"] != 1 || counts.DispatchTransportRoundTripErrors.ByClass["refused"] != 1 {
		t.Fatalf("the refused connection lost its error classes: %+v", counts)
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("K9_DATA pass-through-502 %s", encoded)
	if account := d.finish(true); !account.complete() {
		t.Fatalf("proxy diagnostic accounting = %+v", account)
	}
	events := bootReadDiagnostics(t, output.Bytes())
	if len(events) != 1 || events[0].Component != "dispatch-proxy" || events[0].Error == nil || events[0].Error.Class != "refused" {
		t.Fatalf("only the refused upstream should record a proxy error: %+v", events)
	}
}

func TestBootProxyEmptyCountsEncodeClassMapsAsObjects(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal((&bootProxyObserver{}).snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var counts map[string]any
	if err := json.Unmarshal(encoded, &counts); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"error_handler_502s", "dispatch_transport_round_trip_failures"} {
		group, ok := counts[name].(map[string]any)
		if !ok {
			t.Fatalf("%s is not an object: %s", name, encoded)
		}
		classes, ok := group["by_class"].(map[string]any)
		if !ok || len(classes) != 0 {
			t.Fatalf("%s.by_class is not an empty object: %s", name, encoded)
		}
	}
}
