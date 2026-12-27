package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func visibilityTestSocket(t *testing.T, name string) string {
	t.Helper()
	directory := testtmp.WithoutAccepting(t, name, "", func(directory string) error {
		return protectedVisibilityParent(filepath.Join(directory, name))
	})
	return filepath.Join(directory, name)
}

func TestProjectVisibilitySocketServesOnlyAuthenticatedClassification(t *testing.T) {
	t.Parallel()
	issuer, other := oidctest.New(t), oidctest.New(t)
	signing := issuer.PublishKey(t, "visibility")
	otherSigning := other.PublishKey(t, "other")
	const subject = "system:serviceaccount:envoy:role-service"
	boot := resolveWith(t, map[string]string{
		"DISPATCH_OIDC_ISSUER":          "machine=" + issuer.URL(),
		"DISPATCH_OIDC_AUDIENCE":        "envoy-dispatch",
		projectVisibilityReadersSetting: subject + "=machine",
		"DISPATCH_ACCESS_ACCOUNTS":      "broader=machine",
	})
	database := storetest.Open(t)
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		Store: database, Lifetime: t.Context(), OIDC: serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t))),
	})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, background := routes.New(appCtx)
	t.Cleanup(background.Wait)
	socket := visibilityTestSocket(t, "dispatch.sock")
	listener, err := listenProjectVisibility(socket)
	if err != nil {
		t.Fatal(err)
	}
	server := newHTTPServer(projectVisibilityTransport(ordinary, background.PublicVisibility), time.Now, nil)
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveDone := make(chan error, 2)
	go func() { serveDone <- server.Serve(listener) }()
	go func() { serveDone <- server.Serve(tcp) }()
	t.Cleanup(func() {
		_ = server.Close()
		<-serveDone
		<-serveDone
	})
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	mint := func(sub, audience string) string { return issuer.Mint(t, signing, issuer.Claims(sub, audience)) }
	allowed := mint(subject, "envoy-dispatch")
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility", allowed, 200},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility", "", 401},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility", mint("unlisted", "envoy-dispatch"), 401},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility", mint(subject, "envoy-nats"), 401},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility", other.Mint(t, otherSigning, other.Claims(subject, "envoy-dispatch")), 401},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?person=", allowed, 400},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?person=someone@example.com", allowed, 400},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?other=", allowed, 400},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?&", allowed, 400},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?%", allowed, 400},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?session=", allowed, 400},
		{http.MethodGet, "/api/v2/projects/PHASE/public-visibility?", allowed, 400},
		{http.MethodGet, "/api/v2/access/person?person=someone@example.com", mint("broader", "envoy-dispatch"), 404},
		{http.MethodGet, "/api/v2/projects/PHASE/membership", allowed, 404},
		{http.MethodPut, "/api/v2/projects/PHASE/privacy-state/acks/archive", allowed, 404},
		{http.MethodPost, "/api/v2/projects/PHASE/public-visibility", allowed, 405},
		{http.MethodHead, "/api/v2/projects/PHASE/public-visibility", allowed, 405},
	} {
		request, err := http.NewRequestWithContext(t.Context(), tc.method, "http://dispatch"+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.token != "" {
			request.Header.Set("Authorization", "Bearer "+tc.token)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != tc.want {
			t.Errorf("Unix %s %s = %d %s, want %d", tc.method, tc.path, response.StatusCode, body, tc.want)
		}
		if tc.want == 200 && (strings.TrimSpace(string(body)) != `{"project":"PHASE","visibility":"private"}` || response.Header.Get("Cache-Control") != "no-store") {
			t.Errorf("Unix classification = %s, headers %v", body, response.Header)
		}
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+tcp.Addr().String()+"/api/v2/access/person?person=someone@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+mint("broader", "envoy-dispatch"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Errorf("ordinary TCP router = %d, want 200", response.StatusCode)
	}
	if err := server.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Errorf("socket after shutdown: %v, want removed", err)
	}
	restarted, err := listenProjectVisibility(socket)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	_ = restarted.Close()
	if connection, err := net.DialTimeout("unix", socket, time.Second); err == nil {
		_ = connection.Close()
		t.Error("closed listener still accepts a connection")
	}
}

func TestProjectVisibilitySocketRefusesUnsafeReplacement(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"symlink", "file", "unsafe parent", "symlink parent", "stale socket"} {
		t.Run(kind, func(t *testing.T) {
			socket := visibilityTestSocket(t, "visibility.sock")
			switch kind {
			case "symlink":
				if err := os.Symlink(filepath.Join(t.TempDir(), "target"), socket); err != nil {
					t.Fatal(err)
				}
			case "file":
				if err := os.WriteFile(socket, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "unsafe parent":
				if err := os.Chmod(filepath.Dir(socket), 0o777); err != nil {
					t.Fatal(err)
				}
			case "symlink parent":
				parent := filepath.Dir(socket)
				if err := os.Symlink(parent, filepath.Join(parent, "link")); err != nil {
					t.Fatal(err)
				}
				socket = filepath.Join(parent, "link", "visibility.sock")
			case "stale socket":
				stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
				if err != nil {
					t.Fatal(err)
				}
				stale.SetUnlinkOnClose(false)
				_ = stale.Close()
			}
			listener, err := listenProjectVisibility(socket)
			if kind == "stale socket" {
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				info, err := os.Stat(socket)
				if err != nil || info.Mode().Perm() != 0o660 {
					t.Fatalf("socket = %v (%v), want mode 0660", info, err)
				}
			} else if err == nil {
				_ = listener.Close()
				t.Errorf("%s was accepted", kind)
			} else if kind == "file" {
				if body, readErr := os.ReadFile(socket); readErr != nil || string(body) != "keep" {
					t.Errorf("refused file changed: %q %v", body, readErr)
				}
			}
		})
	}
}

func TestProjectVisibilitySocketCloseKeepsAReplacement(t *testing.T) {
	t.Parallel()
	socket := visibilityTestSocket(t, "visibility.sock")
	first, err := listenProjectVisibility(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := listenProjectVisibility(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	before, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(socket)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("closing the old listener removed the replacement: %v", err)
	}
	connection, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		t.Fatalf("replacement listener: %v", err)
	}
	_ = connection.Close()
}
