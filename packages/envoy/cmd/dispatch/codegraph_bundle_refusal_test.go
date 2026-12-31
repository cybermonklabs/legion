package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCodegraphBundleFetchRefusalKeepsItsClassAndNoCredential(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, class    string
		connect, inner int
		down           bool
	}{
		{name: "connect-403", connect: http.StatusForbidden, class: "the proxy refused the tunnel with HTTP 403"},
		{name: "connect-407", connect: http.StatusProxyAuthRequired, class: "the proxy refused the tunnel with HTTP 407"},
		{name: "tunnel-403", inner: http.StatusForbidden, class: "the fetch was answered with HTTP 403"},
		{name: "tunnel-407", inner: http.StatusProxyAuthRequired, class: "the fetch was answered with HTTP 407"},
		{name: "proxy-down", down: true, class: "could not connect"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			echo := func(w http.ResponseWriter, status int) {
				w.Header().Set("Cipher-Proxy-Code", echoedCredential+" "+rig.password+" "+rig.placeholder)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, echoedCredential+" "+rig.password+" "+rig.placeholder+"\n")
			}
			var proxy string
			switch {
			case row.connect != 0:
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { echo(w, row.connect) }))
				t.Cleanup(server.Close)
				proxy = server.URL
			case row.inner != 0:
				var connects redirectRecord
				proxy = tunnelProxy(t, rig, &connects, func(_ string, w http.ResponseWriter, _ *http.Request) { echo(w, row.inner) }).URL
			default:
				server := httptest.NewServer(http.NotFoundHandler())
				proxy = server.URL
				server.Close()
			}
			settings := rig.settings(t)
			settings["DISPATCH_BROKER_PROXY_URL"] = proxy
			backend := rig.backend(t, settings)
			grant, err := backend.airlockGrant(t.Context(), airlockTestListed)
			if err != nil || grant == nil {
				t.Fatalf("the fetch's grant: %v", err)
			}
			_, err = writeCodegraphBundle(t.Context(), t.TempDir(), airlockTestListed, rig.pinned, "", grant)
			if err == nil || !strings.Contains(err.Error(), "source bundle git fetch") || !strings.Contains(err.Error(), row.class) {
				t.Fatalf("fetch through a refusing airlock: %v; want the class %q", err, row.class)
			}
			for _, secret := range append(grant.Credentials(), grant.ProxyURL(), echoedCredential) {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the fetch's error %q holds %q", err, secret)
				}
			}
		})
	}
}
