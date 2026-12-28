//go:build testhooks

package api

import (
	"net"
	"net/http"
	"os"
	"strings"
)

func applyArtifactFrameControl(w http.ResponseWriter, r *http.Request, id, name string, version int) {
	if os.Getenv("DISPATCH_TEST_HOOKS") != "1" || r.Method != http.MethodGet || r.TLS != nil ||
		version != 2 || name != "probe.html" || r.Header.Get("X-Dispatch-Test-Frame-Control") != id {
		return
	}
	client, _, clientErr := net.SplitHostPort(r.RemoteAddr)
	host, _, hostErr := net.SplitHostPort(r.Host)
	if clientErr != nil || hostErr != nil || client != "127.0.0.1" || host != "127.0.0.1" {
		return
	}
	headers := w.Header()
	if headers.Get("Content-Disposition") != "inline" {
		return
	}
	// Changing the header before it reaches Chromium preserves its network endpoint
	// and makes the navigation parse the relaxed policy from the wire response.
	policy := headers.Get("Content-Security-Policy")
	headers.Set("Content-Security-Policy", strings.TrimPrefix(policy, "sandbox allow-scripts; "))
}
