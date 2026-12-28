//go:build linux

package helper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestAnEnrollWhoseBodyIsStillBeingWrittenWhenItsContextEndsIsUnknown(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)

	proto := pointBrokerAtHTTP2(t, r, func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
	})

	const what = "an enrollment whose body is still being written when its context ends"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failed := make(chan error, 1)
	go func() {
		_, _, err := r.srv.Broker.EnrollIdentity(ctx, identity{RuntimeID: "box-1", Thumbprint: "tp-1"})
		failed <- err
	}()
	wantHTTP2(t, proto)
	cancel()
	if err := testwait.Receive(t, what, failed); err == nil || !outcomeUnknown(err) {
		t.Fatalf("%s: %v; want a failure whose outcome is unknown", what, err)
	}
}

func TestAnEnrollWhoseAnswerBeginsBeforeItsBodyIsWrittenIsUnknown(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)

	proto := pointBrokerAtHTTP2(t, r, func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{"))
	})

	_, _, err := r.srv.Broker.EnrollIdentity(context.Background(), identity{RuntimeID: "box-1", Thumbprint: "tp-1"})
	wantHTTP2(t, proto)
	if err == nil || !outcomeUnknown(err) {
		t.Fatalf("an enrollment whose answer begins before its body is written: %v; want a failure whose outcome is unknown", err)
	}
}
