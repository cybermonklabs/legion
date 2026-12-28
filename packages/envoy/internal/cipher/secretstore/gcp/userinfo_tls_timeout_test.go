package gcp_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets the transport of every client internal/cipherclient makes in the process (cipherclient.SetTransport).
func TestTheUserinfoReadRecordsATLSHandshakeTimeout(t *testing.T) {
	var stderr logtest.Buffer
	dir := t.TempDir()
	base := &http.Transport{
		Proxy:               nil,
		DialContext:         tlstimeouttest.SilentDial(tlstimeouttest.Silent(t)),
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
