//go:build linux

package helper

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type neverEndingBody struct{ base http.RoundTripper }

func (t neverEndingBody) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	pr, pw := io.Pipe()
	go func() { _, _ = pw.Write([]byte(`{"runtime_id":"box-1"`)) }()
	clone.Body = pr
	clone.ContentLength = -1
	clone.GetBody = nil
	return t.base.RoundTrip(clone)
}

func pointBrokerAtHTTP2(t *testing.T, r *rig, handler http.HandlerFunc) <-chan string {
	t.Helper()
	proto := make(chan string, 1)
	h2 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case proto <- req.Proto:
		default:
		}
		handler(w, req)
	}))
	h2.EnableHTTP2 = true
	h2.StartTLS()
	t.Cleanup(h2.Close)
	r.srv.Broker.URL = cipheraddr.New(h2.URL)
	r.srv.Broker.HTTP = &http.Client{Transport: neverEndingBody{base: h2.Client().Transport}}
	return proto
}

func wantHTTP2(t *testing.T, proto <-chan string) {
	t.Helper()
	p := testwait.Receive(t, "the stand-in to see the request", proto)
	if p != "HTTP/2.0" {
		t.Fatalf("the stand-in spoke %s, not HTTP/2.0; this row proves nothing about the HTTP/2-only clause", p)
	}
	t.Logf("the stand-in spoke %s", p)
}

func TestAnEnrollWhoseBodyIsStillBeingWrittenAtTheBoundIsUnknown(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)

	proto := pointBrokerAtHTTP2(t, r, func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
	})

	const what = "enroll whose body is still being written at the bound"
	replies := sendCall(t, r.sock, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"})
	armBrokerCall(t, r.clock, replies, what)
	wantHTTP2(t, proto)
	r.clock.Advance(DefaultBrokerCallBound)
	wantSettled(t, what, replyOf(t, replies, what), CodeEnrollUnknown)
}

func TestAnEnrollWhoseAnswerBeginsBeforeItsBodyIsWrittenIsUnknown(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)

	proto := pointBrokerAtHTTP2(t, r, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{"))
	})

	resp := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"})
	wantHTTP2(t, proto)
	wantSettled(t, "enroll whose answer begins before its body is written", resp, CodeEnrollUnknown)
}
