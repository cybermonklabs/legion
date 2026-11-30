package gcp_test

import (
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

// R11 of dispatch://INFRA-3562, agent-secrets' read of Google's userinfo endpoint for --owner me:
// it sends over the transport agent-secrets' main sets (cipherclient.SetTransport), so a handshake
// that peer never answers ends in net/http's own TLS handshake timeout and the record under that
// transport writes one line naming agent-secrets, www.googleapis.com alone and the handshake
// timeout as its event, with neither the access token the read carried nor its path. The read's
// base dials a peer that takes the connection and never answers TLS (tlstimeouttest.Silent) for
// every address, and the record's own Go probe goes to the proxy TestMain sets, which closes the
// connection at once, so nothing reaches the network.
func TestTheUserinfoReadRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the transport of every client internal/cipherclient makes in the process (cipherclient.SetTransport).
	var stderr logtest.Buffer
	dir := t.TempDir()
	silent := tlstimeouttest.Silent(t)
	base := &http.Transport{
		// No proxy: TestMain's would take the CONNECT and close it, and no handshake would start.
		Proxy: nil,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, silent)
		},
		TLSHandshakeTimeout: 500 * time.Millisecond,
	}
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	cipherclient.SetTransport(tlstimeout.Transport(base, &tlstimeout.Recorder{
		Client: "agent-secrets", Stderr: &stderr, Bound: time.Second,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}))
	token := "invented-access-token-" + rand.Text()
	creds := &google.Credentials{TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})}
	email, err := gcp.Options{}.WithDefaults().Userinfo(context.Background(), creds)
	if err == nil || email != "" || !strings.Contains(err.Error(), gcp.UserinfoURL) {
		t.Errorf("the userinfo read answered %q, %v; want a failure naming %s", email, err, gcp.UserinfoURL)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "agent-secrets: tls handshake timeout recorded: host=www.googleapis.com event=handshake_timeout ") {
		t.Errorf("the read wrote %q, want one record line naming agent-secrets, host=www.googleapis.com and event=handshake_timeout", written)
	}
	for _, word := range []string{token, "/oauth2"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the read: %q", word, written)
		}
	}
}
