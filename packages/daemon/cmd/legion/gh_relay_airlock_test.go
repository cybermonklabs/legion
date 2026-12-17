package main

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ghAirlockGrantPlaceholder stands for the placeholder of the grant the keeper released for acme:
// the broker's placeholder shape, and words that say it is no secret.
const ghAirlockGrantPlaceholder = cipheraddr.PlaceholderPrefix + "of-the-mirrors-grant-not-a-secret"

// ghAirlockMarker is the marker the daemon writes into acme's hosts.yml where the switch maps the
// role's App (ghconfig.RenderAirlock).
var ghAirlockMarker = ghconfig.Airlock{Profile: "GITHUB_WRITE", Targets: []string{"acme/widgets"}}

// ghAirlockProxyCredential is the credential a CONNECT to the airlock carries: the proxy URL's
// user and the grant's placeholder.
var ghAirlockProxyCredential = "Basic " + base64.StdEncoding.EncodeToString([]byte(cipheraddr.AirlockProxyUser+":"+ghAirlockGrantPlaceholder))

// ghAirlockMark rewrites the gh directory dir with token and the airlock's marker beside it.
func ghAirlockMark(t *testing.T, dir, token string) {
	t.Helper()
	rendered := ghconfig.RenderAirlock(ghconfig.Render(token, "implement", time.Now().Add(time.Hour)), ghAirlockMarker)
	if _, err := ghconfig.Write(dir, rendered, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
}

// ghAirlockRelease writes into mirror, as the keeper writes it, acme's release of a grant that
// ends in an hour, whose proxy is at address with the placeholder as its password and whose
// bundle holds ca, then the keeper's successful attempt that released it.
func ghAirlockRelease(t *testing.T, mirror, address string, ca []byte) {
	t.Helper()
	ends := time.Now().Add(time.Hour)
	proxy := url.URL{Scheme: "http", User: url.UserPassword(cipheraddr.AirlockProxyUser, ghAirlockGrantPlaceholder), Host: address}
	if err := ghairlock.WriteVersion(mirror, []ghairlock.Release{{
		Owner: "acme", Profile: ghAirlockMarker.Profile, Targets: ghAirlockMarker.Targets, Placeholder: ghAirlockGrantPlaceholder,
		ProxyURL: proxy.String(), GrantID: "grant-of-acme", ExpiresAt: &ends, Enrollment: "enrollment-of-the-role",
	}}, ca); err != nil {
		t.Fatal(err)
	}
	ghAirlockAttempt(t, mirror, ghairlock.OutcomeOK)
}

// ghAirlockReleaseThrough is ghAirlockRelease of a grant whose proxy is airlock, a capture proxy,
// and whose bundle holds the CA airlock signs GitHub's certificates with.
func ghAirlockReleaseThrough(t *testing.T, mirror string, airlock *captureProxy) {
	t.Helper()
	ca, err := os.ReadFile(airlock.caFile)
	if err != nil {
		t.Fatal(err)
	}
	ghAirlockRelease(t, mirror, strings.TrimPrefix(airlock.url, "http://"), ca)
}

// ghAirlockAttempt records the keeper's latest attempt at acme's grant, of outcome.
func ghAirlockAttempt(t *testing.T, mirror, outcome string) {
	t.Helper()
	attempt := ghairlock.Attempt{Outcome: outcome, At: time.Now()}
	if outcome == ghairlock.OutcomeFailed {
		attempt.Reason = "GRANT_REFUSED"
	}
	if err := ghairlock.WriteAttempt(mirror, "acme", attempt); err != nil {
		t.Fatal(err)
	}
}

// ghAirlockArmed arms the role whose `legion gh` env runs, a ghRelayRig's: its acme directory,
// GH_CONFIG_DIR, carries the airlock's marker, the mirror holds acme's live release through a
// capture proxy of its own, and the role's launch names that mirror. It answers that proxy, the
// airlock, which answers only what a test has it answer.
func ghAirlockArmed(t *testing.T, env map[string]string) *captureProxy {
	t.Helper()
	airlock := startCaptureProxy(t)
	ghAirlockMark(t, env["GH_CONFIG_DIR"], "ghs_acme_write")
	mirror := filepath.Join(t.TempDir(), "gh-airlock")
	ghAirlockReleaseThrough(t, mirror, airlock)
	env[ghairlock.DirVar] = mirror
	return airlock
}

// ghAirlockOwnAnswer is an answer the airlock proxy gives of its own, as packages/envoy's proxy
// writes one (record.go's ownAnswer): its code, and whether the request may have left it.
func ghAirlockOwnAnswer(status int, code, forwarded string) ghRelayReply {
	return ghRelayReply{Status: status, Headers: http.Header{"Cipher-Proxy-Code": {code}, "Cipher-Proxy-Forwarded": {forwarded},
		"Content-Type": {"text/plain; charset=utf-8"}}, Body: "airlock: refused"}
}

// ghAirlockRig is a call's relay, in this process, for a role whose acme directory carries the
// airlock's marker: a request goes direct through the child's own proxy (direct), or through the
// proxy acme's release names (airlock). Each is a capture proxy standing in for GitHub, which
// answers only what a test has it answer.
type ghAirlockRig struct {
	call            *ghCallRecord
	config, mirror  string
	direct, airlock *captureProxy
}

// newGhAirlockRig is the rig of a role whose launch names the mirror where armed. The mirror holds
// nothing until the test writes it.
func newGhAirlockRig(t *testing.T, armed bool) *ghAirlockRig {
	t.Helper()
	root, routed := gitCredentialBundle(t)
	ghAirlockMark(t, routed, "ghs_acme_write")
	rig := &ghAirlockRig{mirror: filepath.Join(t.TempDir(), "gh-airlock"), direct: startCaptureProxy(t), airlock: startCaptureProxy(t)}
	env := map[string]string{"LEGION_GH_OWNERS_DIR": root}
	if armed {
		env[ghairlock.DirVar] = rig.mirror
	}
	rig.call = ghCallForTest(t, env)
	rig.call.relays.cache.dir = filepath.Join(t.TempDir(), "legion-gh")
	environ, err := rig.call.relays.child([]string{"GH_CONFIG_DIR=" + routed, "HTTPS_PROXY=" + rig.direct.url, "SSL_CERT_FILE=" + rig.direct.caFile}, ghKindRun)
	if err != nil {
		t.Fatal(err)
	}
	rig.config = envValue(environ, "GH_CONFIG_DIR")
	return rig
}

// start sends gh's request through the relay, method on target with credential as gh's token and
// header and body, and answers the channel gh's answer arrives on.
func (rig *ghAirlockRig) start(t *testing.T, method, target, credential string, header http.Header, body string) <-chan ghRelayAnswer {
	t.Helper()
	request, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	if credential != "" {
		request.Header.Set("Authorization", "token "+credential)
	}
	_, received := ghRelayStartRequest(t, rig.config, request)
	return received
}

// send is start's answer.
func (rig *ghAirlockRig) send(t *testing.T, method, target, credential string, header http.Header, body string) ghRelayAnswer {
	t.Helper()
	return testwait.Receive(t, "gh's answer through the relay", rig.start(t, method, target, credential, header, body))
}

// line is the call's final line, once the call's relay closed.
func (rig *ghAirlockRig) line(t *testing.T) map[string]any {
	t.Helper()
	rig.call.relays.close()
	return ghReportLine(t, rig.call, true)
}

// ghAirlockAnswered fails t unless gh received status and body.
func ghAirlockAnswered(t *testing.T, answer ghRelayAnswer, status int, body string) {
	t.Helper()
	if answer.err != nil {
		t.Fatalf("gh received no answer: %v; want %d %q", answer.err, status, body)
	}
	if answer.response.StatusCode != status || string(answer.body) != body {
		t.Fatalf("gh received %d %q, want %d %q", answer.response.StatusCode, answer.body, status, body)
	}
}

// A request carries the token of the directory gh was routed to, and only that token is the
// role's own: the relay sends a request carrying it to the airlock as a copy with the grant's
// placeholder in its place, over a tunnel whose proxy password is the placeholder too, with every
// other header as gh sent it. A request carrying any other credential (a caller's GH_TOKEN, an
// agent-secrets placeholder, another owner's token) or none goes direct as gh sent it, and decides
// no route, since only the directory's own token waits for the keeper.
func TestTheRelaySwapsOnlyTheDirectorysOwnToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, credential string
		airlock          bool
	}{
		{"the directory's own token", "ghs_acme_write", true},
		{"a caller's GH_TOKEN", "ghs_a_callers_own_token", false},
		{"an agent-secrets placeholder", cipheraddr.PlaceholderPrefix + "of-another-grant", false},
		{"another owner's token", "ghs_sjawhar_write", false},
		{"no credential", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGhAirlockRig(t, true)
			ghAirlockReleaseThrough(t, rig.mirror, rig.airlock)
			const pull = "/repos/acme/widgets/pulls/1"
			rig.direct.relayReplies("api.github.com", "GET", pull, ghRelayReply{Body: `{"number":1}`})
			rig.airlock.relayReplies("api.github.com", "GET", pull, ghRelayReply{Body: `{"number":1}`})
			answer := rig.send(t, "GET", "https://api.github.com"+pull, row.credential,
				http.Header{"X-Github-Api-Version": {"2022-11-28"}, "Accept": {"application/vnd.github+json"}}, "")
			ghAirlockAnswered(t, answer, http.StatusOK, `{"number":1}`)

			throughAirlock, direct := rig.airlock.relayTake(), rig.direct.relayTake()
			line := rig.line(t)
			if row.airlock {
				if len(direct) != 0 || len(throughAirlock) != 1 || throughAirlock[0].auth != "token "+ghAirlockGrantPlaceholder {
					t.Fatalf("the airlock received %d requests and the direct path %d; want one through the airlock with the grant's placeholder, got %+v",
						len(throughAirlock), len(direct), throughAirlock)
				}
				if got := throughAirlock[0].headers; got.Get("X-Github-Api-Version") != "2022-11-28" || got.Get("Accept") != "application/vnd.github+json" {
					t.Errorf("the copy through the airlock carried %v, want gh's other headers as gh sent them", got)
				}
				if connects := rig.airlock.takeConnects(); len(connects) != 1 || connects[0].host != "api.github.com:443" || connects[0].auth != ghAirlockProxyCredential {
					t.Errorf("the airlock's tunnels = %+v, want one to api.github.com:443 whose proxy credential is the grant's placeholder", connects)
				}
				if line["route"] != ghRouteAirlockWord {
					t.Errorf("the call's line = %v, want route airlock", line)
				}
				return
			}
			want := ""
			if row.credential != "" {
				want = "token " + row.credential
			}
			if len(throughAirlock) != 0 || len(direct) != 1 || direct[0].auth != want {
				t.Fatalf("the airlock received %d requests and the direct path %+v; want one direct request carrying %q as gh sent it", len(throughAirlock), direct, want)
			}
			if _, decided := line["route"]; decided {
				t.Errorf("the call's line = %v, want no route: no request carried the directory's token", line)
			}
		})
	}
}

// ghRouteAirlockWord and the two below are the line's route values, spelled out so that a test of
// the line reads the words the line's readers parse.
const (
	ghRouteAirlockWord        = "airlock"
	ghRouteDirectWord         = "direct"
	ghRouteDirectFallbackWord = "direct-fallback"
)

// The airlock carries the grant to GitHub's hosts alone: hosts.yml's github.com and its api. and
// uploads. names, on HTTPS's port. A request to any other host goes direct with what gh sent, even
// the directory's own token: the target of a 302 GitHub answers a job's log with, a host that only
// begins with a GitHub name, and GitHub's API on another port. No tunnel opens to any of them.
func TestTheRelaySendsOnlyGitHubHostsThroughTheAirlock(t *testing.T) {
	t.Parallel()
	rig := newGhAirlockRig(t, true)
	ghAirlockReleaseThrough(t, rig.mirror, rig.airlock)
	const logs = "/repos/acme/widgets/actions/jobs/7/logs"
	const target = "https://results-receiver.actions.githubusercontent.com/jobs/7/logs?sig=fixture"
	rig.airlock.relayReplies("api.github.com", "GET", logs, ghRelayReply{Status: http.StatusFound, Headers: http.Header{"Location": {target}}})
	bound := []string{"github.com", "uploads.github.com"}
	for _, host := range bound {
		rig.airlock.relayReplies(host, "GET", "/bound", ghRelayReply{Body: "through the airlock"})
	}
	unbound := []string{"results-receiver.actions.githubusercontent.com", "api.github.com.example.test", "api.github.com:8443"}
	rig.direct.relayReplies(unbound[0], "GET", "/jobs/7/logs?sig=fixture", ghRelayReply{Body: "the log"})
	for _, host := range unbound[1:] {
		rig.direct.relayReplies(host, "GET", "/bound", ghRelayReply{Body: "direct"})
	}

	redirect := rig.send(t, "GET", "https://api.github.com"+logs, "ghs_acme_write", nil, "")
	if redirect.err != nil || redirect.response.StatusCode != http.StatusFound || redirect.response.Header.Get("Location") != target {
		t.Fatalf("gh received %v, %v; want GitHub's 302 to %s", redirect.err, redirect.response, target)
	}
	// gh follows the redirect; this one keeps the directory's token, which the relay sends on.
	ghAirlockAnswered(t, rig.send(t, "GET", target, "ghs_acme_write", nil, ""), http.StatusOK, "the log")
	for _, host := range bound {
		ghAirlockAnswered(t, rig.send(t, "GET", "https://"+host+"/bound", "ghs_acme_write", nil, ""), http.StatusOK, "through the airlock")
	}
	for _, host := range unbound[1:] {
		ghAirlockAnswered(t, rig.send(t, "GET", "https://"+host+"/bound", "ghs_acme_write", nil, ""), http.StatusOK, "direct")
	}

	var airlocked, direct []string
	for _, request := range rig.airlock.relayTake() {
		airlocked = append(airlocked, request.host+" "+request.auth)
	}
	for _, request := range rig.direct.relayTake() {
		direct = append(direct, request.host+" "+request.auth)
	}
	wantAirlocked := []string{"api.github.com token " + ghAirlockGrantPlaceholder, "github.com token " + ghAirlockGrantPlaceholder, "uploads.github.com token " + ghAirlockGrantPlaceholder}
	wantDirect := []string{unbound[0] + " token ghs_acme_write", unbound[1] + " token ghs_acme_write", unbound[2] + " token ghs_acme_write"}
	if !slices.Equal(airlocked, wantAirlocked) || !slices.Equal(direct, wantDirect) {
		t.Fatalf("through the airlock %q and direct %q; want %q through the airlock and %q direct", airlocked, direct, wantAirlocked, wantDirect)
	}
	for _, connect := range rig.airlock.takeConnects() {
		if !slices.Contains([]string{"api.github.com:443", "github.com:443", "uploads.github.com:443"}, connect.host) {
			t.Errorf("the airlock opened a tunnel to %s, which is no GitHub host it carries the grant to", connect.host)
		}
	}
}

// ghCacheEntries is the entries of the relay's cache in dir, which holds none where it is not there.
func ghCacheEntries(t *testing.T, dir string) []string {
	t.Helper()
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	for _, file := range files {
		if regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(file.Name()) {
			entries = append(entries, file.Name())
		}
	}
	return entries
}

// A read through the airlock carries no validator of the relay's own and leaves no answer in the
// relay's cache: the proxy revalidates its scope token's reads from a cache every call on the
// broker shares, and sends a caller's validator to GitHub past it. Two identical reads reach the
// airlock with neither If-None-Match nor If-Modified-Since, and nothing is stored; a validator gh
// itself sends passes on as gh sent it. The control: the same reads made with a credential that
// goes direct carry the relay's own validator the second time, so the rig's cache is live.
func TestTheRelaySendsNoValidatorOfItsOwnThroughTheAirlock(t *testing.T) {
	t.Parallel()
	rig := newGhAirlockRig(t, true)
	ghAirlockReleaseThrough(t, rig.mirror, rig.airlock)
	const pull = "/repos/acme/widgets/pulls/1"
	rig.airlock.relayReplies("api.github.com", "GET", pull, ghRelayOK())
	rig.direct.relayReplies("api.github.com", "GET", pull, ghRelayOK())

	for range 2 {
		ghAirlockAnswered(t, rig.send(t, "GET", "https://api.github.com"+pull, "ghs_acme_write", nil, ""), http.StatusOK, ghRelayBody)
	}
	reads := rig.airlock.relayTake()
	if len(reads) != 2 {
		t.Fatalf("the airlock received %d reads, want both", len(reads))
	}
	for i, read := range reads {
		if _, etag := read.headers["If-None-Match"]; etag {
			t.Errorf("read %d reached the airlock with If-None-Match %q, a validator of the relay's own", i+1, read.headers.Get("If-None-Match"))
		}
		if _, modified := read.headers["If-Modified-Since"]; modified {
			t.Errorf("read %d reached the airlock with If-Modified-Since %q, a validator of the relay's own", i+1, read.headers.Get("If-Modified-Since"))
		}
	}
	if entries := ghCacheEntries(t, rig.call.relays.cache.dir); len(entries) != 0 {
		t.Errorf("the relay's cache holds %d answers after two reads through the airlock, want none", len(entries))
	}

	own := rig.send(t, "GET", "https://api.github.com"+pull, "ghs_acme_write", http.Header{"If-None-Match": {ghRelayETag}}, "")
	if own.err != nil || own.response.StatusCode != http.StatusNotModified {
		t.Fatalf("gh's own validator through the airlock = %v, %v; want GitHub's 304 to it", own.err, own.response)
	}
	if reads := rig.airlock.relayTake(); len(reads) != 1 || reads[0].headers.Get("If-None-Match") != ghRelayETag {
		t.Fatalf("gh's own validator reached the airlock as %+v, want gh's If-None-Match as gh sent it", reads)
	}

	for range 2 {
		ghAirlockAnswered(t, rig.send(t, "GET", "https://api.github.com"+pull, "ghs_a_callers_own_token", nil, ""), http.StatusOK, ghRelayBody)
	}
	direct := rig.direct.relayTake()
	if len(direct) != 2 || direct[0].headers.Get("If-None-Match") != "" || direct[1].headers.Get("If-None-Match") != ghRelayETag {
		t.Fatalf("control: the direct reads reached GitHub as %+v; want the second with the relay's validator, so this rig's cache is live", direct)
	}
}

// ghAirlockRefusingProxy is an airlock that answers every CONNECT on its own with status and code,
// none of the request having left it, as the broker answers a grant that has ended, and answers
// its address.
func ghAirlockRefusingProxy(t *testing.T, status int, code string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
					return
				}
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nCipher-Proxy-Code: %s\r\nCipher-Proxy-Forwarded: false\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
					status, http.StatusText(status), code)
			}()
		}
	}()
	return listener.Addr().String()
}

// A broker failure costs the agent nothing (D6): where the airlock cannot carry a request, the
// relay sends the request as gh made it, direct with the directory's token, and the call's line
// says direct-fallback and counts the request sent again. It does so where the proxy cannot be
// reached; where it refuses the tunnel; where it answers on its own that none of the request left
// it, whatever the status, a 407 for a grant that ended among them; and where it says a read may
// have left it, or loses a read's answer. A 407 also marks acme's grant stale for the keeper. A
// write the proxy says may have reached GitHub, or whose answer it lost, is not sent again: gh gets
// no answer, as for any answer that was lost, and the call's failure names the cause and no
// placeholder. GitHub's own answer, which the proxy carried, goes to gh as it is.
func TestTheRelayFallsBackDirect(t *testing.T) {
	t.Parallel()
	const labels = "/repos/acme/widgets/issues/7/labels"
	const pull = "/repos/acme/widgets/pulls/1"
	for _, row := range []struct {
		name     string
		method   string
		proxy    func(*testing.T, *ghAirlockRig) string
		reply    *ghRelayReply
		fallBack bool
		stale    bool
		// lost is what the call's failure says where gh gets no answer.
		lost string
	}{
		{name: "no proxy", method: "GET", proxy: func(t *testing.T, _ *ghAirlockRig) string { return testport.Refused(t) }, fallBack: true},
		{name: "a 407 to its CONNECT", method: "GET", proxy: func(t *testing.T, _ *ghAirlockRig) string {
			return ghAirlockRefusingProxy(t, http.StatusProxyAuthRequired, "GRANT_NOT_LIVE")
		}, fallBack: true, stale: true},
		{name: "the proxy's own 503", method: "GET", reply: new(ghAirlockOwnAnswer(http.StatusServiceUnavailable, "GRANT_UNREADABLE", "false")), fallBack: true},
		{name: "the proxy's own 407", method: "GET", reply: new(ghAirlockOwnAnswer(http.StatusProxyAuthRequired, "GRANT_NOT_LIVE", "false")), fallBack: true, stale: true},
		{name: "the proxy's own 403", method: "GET", reply: new(ghAirlockOwnAnswer(http.StatusForbidden, "NO_VALUE_RELEASED", "false")), fallBack: true},
		{name: "the proxy's own 403 to a write", method: "POST", reply: new(ghAirlockOwnAnswer(http.StatusForbidden, "NO_NAME_BOUND", "false")), fallBack: true},
		{name: "unknown on a GET", method: "GET", reply: new(ghAirlockOwnAnswer(http.StatusBadGateway, "UPSTREAM_UNREACHABLE", "unknown")), fallBack: true},
		{name: "unknown on an unkeyed POST", method: "POST", reply: new(ghAirlockOwnAnswer(http.StatusBadGateway, "UPSTREAM_UNREACHABLE", "unknown")), lost: "UPSTREAM_UNREACHABLE"},
		{name: "a read whose answer the airlock lost", method: "GET", reply: &ghRelayReply{Close: true}, fallBack: true},
		{name: "a write whose answer the airlock lost", method: "POST", reply: &ghRelayReply{Close: true}, lost: "the airlock failed a write that may have reached GitHub"},
		{name: "GitHub's own 403, which the proxy carried", method: "GET",
			reply: &ghRelayReply{Status: http.StatusForbidden, Headers: http.Header{"Cipher-Proxy-Forwarded": {"true"}}, Body: `{"message":"Resource not accessible by integration"}`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGhAirlockRig(t, true)
			ca, err := os.ReadFile(rig.airlock.caFile)
			if err != nil {
				t.Fatal(err)
			}
			address := strings.TrimPrefix(rig.airlock.url, "http://")
			if row.proxy != nil {
				address = row.proxy(t, rig)
			}
			ghAirlockRelease(t, rig.mirror, address, ca)
			uri, body := pull, ""
			if row.method == "POST" {
				uri, body = labels, `{"labels":["ready"]}`
			}
			if row.reply != nil {
				rig.airlock.relayReplies("api.github.com", row.method, uri, *row.reply)
			}
			rig.direct.relayReplies("api.github.com", row.method, uri, ghRelayReply{Body: `{"answered":"direct"}`})

			answer := rig.send(t, row.method, "https://api.github.com"+uri, "ghs_acme_write", http.Header{"Content-Type": {"application/json"}}, body)

			throughAirlock, direct := rig.airlock.relayTake(), rig.direct.relayTake()
			line := rig.line(t)
			if row.reply != nil && (len(throughAirlock) != 1 || throughAirlock[0].auth != "token "+ghAirlockGrantPlaceholder || throughAirlock[0].body != body) {
				t.Fatalf("the airlock received %+v, want gh's one request with the grant's placeholder", throughAirlock)
			}
			switch {
			case row.fallBack:
				ghAirlockAnswered(t, answer, http.StatusOK, `{"answered":"direct"}`)
				if len(direct) != 1 || direct[0].auth != "token ghs_acme_write" || direct[0].method != row.method || direct[0].body != body {
					t.Fatalf("the direct path received %+v, want gh's request as gh made it, with the directory's token", direct)
				}
				if line["route"] != ghRouteDirectFallbackWord || number(line, "fallback_requests") != 1 {
					t.Errorf("the call's line = %v, want route direct-fallback and fallback_requests 1", line)
				}
			case row.lost != "":
				if answer.err == nil {
					t.Fatalf("gh received %d %q, want no answer: the write may have reached GitHub", answer.response.StatusCode, answer.body)
				}
				if len(direct) != 0 {
					t.Fatalf("the direct path received %+v, want nothing: the write may have reached GitHub", direct)
				}
				if line["route"] != ghRouteAirlockWord || number(line, "fallback_requests") != -1 {
					t.Errorf("the call's line = %v, want route airlock and no fallback_requests", line)
				}
				rig.call.relays.mu.Lock()
				failures := strings.Join(rig.call.relays.failures, "\n")
				rig.call.relays.mu.Unlock()
				if !strings.Contains(failures, row.lost) || strings.Contains(failures, ghAirlockGrantPlaceholder) {
					t.Errorf("the call's failure says %q, want %q and no placeholder", failures, row.lost)
				}
			default:
				ghAirlockAnswered(t, answer, row.reply.Status, row.reply.Body)
				if len(direct) != 0 || line["route"] != ghRouteAirlockWord || number(line, "fallback_requests") != -1 {
					t.Errorf("GitHub's own answer went direct %d times and the line is %v; want gh handed it, route airlock and no fallback", len(direct), line)
				}
			}
			if stale := ghairlock.Stale(rig.mirror, "acme"); stale != row.stale {
				t.Errorf("acme's grant marked stale = %t, want %t", stale, row.stale)
			}
		})
	}
}
