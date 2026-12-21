package main

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/testport"
)

// TestASlackSignInTheBrowserBringsBackIsStored: the form listens at its redirect's port on
// 127.0.0.1 alone, so the browser Slack sends back completes the sign-in with no paste. A request
// for any other path (a browser's favicon) is answered 404 and ends nothing; a GET of the redirect
// with another state, or an error and another state, as any web page or local process can send to
// the loopback, is answered 400 and ends nothing either, and the form waits on; the GET of the
// redirect with this sign-in's state and a code is answered a short plain page, and the form trades
// the code and stores the sign-in, on each store.
//
// The port is reserved on 127.0.0.1 with SO_REUSEADDR (testport.Reserve), which a Go listener's
// bind takes on Linux alone, so the test is Linux's.
//
// The production changes that fail it: no listener, a listener on another address than the
// redirect's, one that ends the sign-in on a request for another path or on a redirect of another
// state, and one that answers the browser nothing.
func TestASlackSignInTheBrowserBringsBackIsStored(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	onEachSlackStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		fake := useSlackFake(t, slackRotatingAnswer)
		reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Close(reservation) })
		redirect := "http://127.0.0.1:" + strconv.Itoa(port) + "/slack/callback"
		run := startSlackRun(t, store.stores(), slackCreateArgs(redirect)...)
		link := run.link(t)
		requireAuthorizeLink(t, link, redirect)
		// The link is printed once the listener is up. One on another address than the redirect's,
		// such as 0.0.0.0, takes a connection to 127.0.0.2, which Linux routes over the loopback;
		// one on 127.0.0.1 alone refuses it.
		if conn, err := net.DialTimeout("tcp", "127.0.0.2:"+strconv.Itoa(port), 5*time.Second); err == nil {
			_ = conn.Close()
			t.Fatalf("the sign-in's listener took a connection to 127.0.0.2:%d; want it listening on 127.0.0.1 alone", port)
		}

		browser := &http.Client{Transport: &http.Transport{}, Timeout: time.Minute}
		t.Cleanup(browser.CloseIdleConnections)
		get := func(address string) (int, string, string) {
			t.Helper()
			response, err := browser.Get(address)
			if err != nil {
				t.Fatalf("GET %s: %v; stderr %q", address, err, run.stderr.String())
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatalf("read the answer to GET %s: %v", address, err)
			}
			return response.StatusCode, response.Header.Get("Content-Type"), string(body)
		}
		if status, _, _ := get("http://127.0.0.1:" + strconv.Itoa(port) + "/favicon.ico"); status != http.StatusNotFound {
			t.Fatalf("GET /favicon.ico answered %d; want 404", status)
		}
		for _, forged := range []url.Values{
			{"code": {slackTestCode}, "state": {"another-sign-ins-state"}},
			{"error": {"access_denied"}, "state": {"another-sign-ins-state"}},
			{"code": {slackTestCode}},
		} {
			if status, _, page := get(redirect + "?" + forged.Encode()); status != http.StatusBadRequest || !strings.Contains(page, "did not take this address") {
				t.Fatalf("the redirect with %v answered %d %q; want 400 and the page that says it was not taken", forged, status, page)
			}
		}
		if exchanges := fake.exchanges(); len(exchanges) != 0 {
			t.Fatalf("the forged redirects traded %d codes; want none", len(exchanges))
		}
		before := time.Now()
		status, contentType, page := get(redirect + "?" + url.Values{"code": {slackTestCode}, "state": {link.Get("state")}}.Encode())
		if status != http.StatusOK || !strings.HasPrefix(contentType, "text/plain") || page == "" {
			t.Fatalf("the redirect answered %d %q %q; want 200 and a plain page", status, contentType, page)
		}
		end := run.wait(t)
		after := time.Now()
		if end.code != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0", end.code, end.stdout, run.stderr.String())
		}
		verifier := requireExchange(t, fake.exchanges(), redirect, link.Get("code_challenge"))
		requireStoredSignIn(t, store.value(t, "SLACK_LOGIN"), before, after)
		if got := store.tags(t, "SLACK_LOGIN")[policy.TagType]; got != policy.TypeSlackLogin {
			t.Fatalf("SLACK_LOGIN's type tag = %q, want %s", got, policy.TypeSlackLogin)
		}
		if rereads, _ := broker.recorded(); !slices.Equal(rereads, []string{"SLACK_LOGIN"}) {
			t.Fatalf("rereads %v; want SLACK_LOGIN once", rereads)
		}
		requireNoCredential(t, run.output()+page, verifier)
	})
}
