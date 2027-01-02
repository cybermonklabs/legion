package telemetrytest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

const exceptionCode = "X-ClickHouse-Exception-Code"

// Settle runs after ClickHouse answered a statement without an exception and before the proxy
// passes the answer on. answer is the header of ClickHouse's answer.
type Settle func(ctx context.Context, answer http.Header) error

// Edit gives the statement to send in place of statement. It may change the settings of the
// request in params, and it may give a Settle for ClickHouse's answer.
type Edit func(ctx context.Context, statement string, params url.Values) (string, Settle)

// ProxyStatements serves a reverse proxy to the ClickHouse HTTP endpoint. The body of each POST is
// a statement, and edit changes it before the proxy sends it. When edit gives a Settle and
// ClickHouse answers the statement without an exception, the proxy passes the answer on only after
// Settle returns. An error from Settle is the proxy's answer in its place: a 500 with the error's
// text and, when the error holds a *eventstoreaccess.Error, that error's exception code. stop closes the
// proxy.
func ProxyStatements(endpoint string, edit Edit) (proxyURL string, stop func(), err error) {
	target, err := url.Parse(endpoint)
	if err != nil {
		return "", nil, err
	}
	router := httputil.NewSingleHostReverseProxy(target)
	transport := &statementTransport{Transport: http.DefaultTransport.(*http.Transport).Clone(), edit: edit}
	router.Transport = transport
	proxy := httptest.NewServer(router)
	return proxy.URL, func() {
		proxy.Close()
		transport.CloseIdleConnections()
	}, nil
}

type statementTransport struct {
	*http.Transport
	edit Edit
}

func (t *statementTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost {
		return t.Transport.RoundTrip(r)
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if err := r.Body.Close(); err != nil {
		return nil, err
	}
	params := r.URL.Query()
	statement, settle := t.edit(r.Context(), string(data), params)
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(strings.NewReader(statement))
	r.ContentLength = int64(len(statement))
	r.URL.RawQuery = params.Encode()
	response, err := t.Transport.RoundTrip(r)
	if err != nil || settle == nil {
		return response, err
	}
	body, err := io.ReadAll(response.Body)
	if closed := response.Body.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	if response.StatusCode != http.StatusOK || response.Header.Get(exceptionCode) != "" || response.Trailer.Get(exceptionCode) != "" {
		return response, nil
	}
	if err := settle(r.Context(), response.Header); err != nil {
		return refusal(r, err), nil
	}
	return response, nil
}

func refusal(r *http.Request, err error) *http.Response {
	text := err.Error()
	header := http.Header{"Content-Type": {"text/plain; charset=utf-8"}}
	var refused *eventstoreaccess.Error
	if errors.As(err, &refused) {
		header.Set(exceptionCode, strconv.Itoa(refused.Code))
	}
	return &http.Response{
		Status: "500 Internal Server Error", StatusCode: http.StatusInternalServerError,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: io.NopCloser(strings.NewReader(text)), ContentLength: int64(len(text)), Request: r,
	}
}
