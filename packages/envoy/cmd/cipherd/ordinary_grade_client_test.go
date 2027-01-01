package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// An admission's GitHub reads, and the mint of their token, take the forwards' own transport when
// the broker's client carries none, as in production: not Go's default transport, which takes a
// proxy from the environment and keeps connections. A transport a test supplies stays, and the
// client given is not changed.
func TestOrdinaryGradeClientTakesTheForwardsTransport(t *testing.T) {
	t.Parallel()
	production := &http.Client{}
	client := ordinaryGradeClient(production)
	if client.Transport != api.OrdinaryGradeTransport() {
		t.Errorf("transport of a client with none = %T %p; want the forwards' own, %p", client.Transport, client.Transport, api.OrdinaryGradeTransport())
	}
	if client.CheckRedirect == nil {
		t.Error("the client follows redirects; want it to refuse them")
	}
	if production.Transport != nil || production.CheckRedirect != nil {
		t.Error("the client given was changed")
	}
	supplied := roundtrip.Func(func(*http.Request) (*http.Response, error) { return nil, http.ErrNotSupported })
	if got := ordinaryGradeClient(&http.Client{Transport: supplied}).Transport; got == nil || got == api.OrdinaryGradeTransport() {
		t.Errorf("transport of a client with a test's = %T; want the test's", got)
	}
}
