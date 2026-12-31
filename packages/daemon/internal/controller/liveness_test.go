package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/rolestandin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var probeNow = time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)

type listener struct {
	status        int
	body          string
	path, bearer  string
	authorization bool
}

func (l *listener) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.path = r.URL.Path
		l.bearer = r.Header.Get("Authorization")
		_, l.authorization = r.Header["Authorization"]
		w.WriteHeader(l.status)
		_, _ = io.WriteString(w, l.body)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func holder(session string, lastSeen time.Time) string {
	return `{"role":"legion-demo-controller","holder":"` + session +
		`","title":"controller","dir":"/x","machine_id":"m","capabilities":[],"last_seen":` + strconv.FormatInt(lastSeen.UnixMilli(), 10) + `}`
}

func lapsed(state string) string {
	return `{"error":"role legion-demo-controller holder ses_ctl lapsed; claim retained","reason":"holder_lapsed","holder":"ses_ctl","holder_state":"` +
		state + `","last_seen":` + strconv.FormatInt(probeNow.Add(-10*time.Minute).UnixMilli(), 10) + `,"claim_released":false}`
}

func newTestProber(url, token string, log *bytes.Buffer) *Prober {
	return NewProber(ProberOptions{
		EnvoyURL: url, EnvoyToken: token, Project: "demo", Log: slog.New(slog.NewTextHandler(log, nil)),
	})
}

func cutAnswer(t *testing.T, status int, body string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, out, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack the connection: %v", err)
			return
		}
		defer conn.Close()
		fmt.Fprintf(out, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			status, http.StatusText(status), len(body), body[:len(body)/2])
		_ = out.Flush()
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestProbeIsLiveWhileTheSessionHoldsTheRole(t *testing.T) {
	var log bytes.Buffer
	l := &listener{status: http.StatusOK, body: holder("ses_ctl", probeNow.Add(-4*time.Minute))}
	url := l.serve(t)
	if got := newTestProber(url, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Live {
		t.Fatalf("Probe = %s, want live; log %s", got, log.String())
	}
	if l.path != "/v1/roles/legion-demo-controller" || l.bearer != "Bearer envoy-bearer" {
		t.Fatalf("lookup = %s with %q, want the controller token with the listener's bearer", l.path, l.bearer)
	}
}

func TestProbeSendsNoBearerWithoutAToken(t *testing.T) {
	var log bytes.Buffer
	l := &listener{status: http.StatusOK, body: holder("ses_ctl", probeNow)}
	url := l.serve(t)
	if got := newTestProber(url, "", &log).Probe(context.Background(), "ses_ctl"); got != Live {
		t.Fatalf("Probe = %s, want live", got)
	}
	if l.authorization {
		t.Fatalf("the lookup carried Authorization %q with no token configured", l.bearer)
	}
}

type presenting string

func (p presenting) RoundTrip(r *http.Request) (*http.Response, error) {
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", string(p))
	return http.DefaultTransport.RoundTrip(presented)
}

func TestProbePresentsWhatItsTransportSets(t *testing.T) {
	var log bytes.Buffer
	l := &listener{status: http.StatusOK, body: holder("ses_ctl", probeNow)}
	url := l.serve(t)
	prober := NewProber(ProberOptions{
		EnvoyURL: url, Transport: presenting("DPoP daemon-broker-token"), Project: "demo", Log: slog.New(slog.NewTextHandler(&log, nil)),
	})
	if got := prober.Probe(context.Background(), "ses_ctl"); got != Live {
		t.Fatalf("Probe = %s, want live; log %s", got, log.String())
	}
	if l.path != "/v1/roles/legion-demo-controller" || l.bearer != "DPoP daemon-broker-token" {
		t.Fatalf("lookup = %s with %q, want the controller token with what the transport sets", l.path, l.bearer)
	}

	elsewhere := &listener{status: http.StatusOK, body: holder("ses_ctl", probeNow)}
	target := elsewhere.serve(t)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirecting.Close)
	redirected := NewProber(ProberOptions{
		EnvoyURL: redirecting.URL, Transport: presenting("DPoP daemon-broker-token"), Project: "demo", Log: slog.New(slog.NewTextHandler(&log, nil)),
	})
	if got := redirected.Probe(context.Background(), "ses_ctl"); got != Unknown || elsewhere.path != "" {
		t.Fatalf("Probe of a listener answering 307 = %s, and the redirect's target saw %q; want unknown and no request there", got, elsewhere.path)
	}
}

func TestProbeIsGone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		wantLogs []string
	}{
		{name: "nobody claimed the role", status: http.StatusNotFound, body: `{"error":"no holder for role legion-demo-controller","reason":"unclaimed"}`,
			wantLogs: []string{"unclaimed"}},
		{name: "the holder is gone", status: http.StatusNotFound, body: lapsed("gone"), wantLogs: []string{"holder_lapsed", "gone"}},
		{name: "another session holds the role", status: http.StatusOK, body: holder("ses_other", probeNow),
			wantLogs: []string{"ses_other", "ses_ctl"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			l := &listener{status: tc.status, body: tc.body}
			url := l.serve(t)
			if got := newTestProber(url, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Gone {
				t.Fatalf("Probe = %s, want gone; log %s", got, log.String())
			}
			for _, want := range tc.wantLogs {
				if !strings.Contains(log.String(), want) {
					t.Errorf("log %q does not name %q", log.String(), want)
				}
			}
		})
	}
}

func TestA404IsGoneOnlyWhenItsBodyIsTheListenersRoleRefusal(t *testing.T) {
	const notRefusal = "is not its role refusal"
	for _, tc := range []struct {
		name, body string
		want       Liveness
		wantLog    string
	}{
		{name: "the listener's refusal of a role nobody claimed", want: Gone, wantLog: "the controller is gone",
			body: `{"error":"no holder for role legion-demo-controller","reason":"unclaimed","claim_revision":0}`},
		{name: "the listener's refusal naming a gone holder", body: lapsed("gone"), want: Gone, wantLog: "the controller is gone"},
		{name: "the listener's refusal naming an unresponsive holder", body: lapsed("unresponsive"), want: Unknown, wantLog: "unresponsive, not gone"},
		{name: "a proxy's HTML page", body: "<html><body><h1>404 Not Found</h1></body></html>", want: Unknown, wantLog: notRefusal},
		{name: "an empty body", body: "", want: Unknown, wantLog: notRefusal},
		{name: "JSON of another shape", body: `{"status":404,"message":"route not found"}`, want: Unknown, wantLog: notRefusal},
		{name: "an earlier listener's refusal, an error and no reason", body: `{"error":"no live holder for role legion-demo-controller"}`,
			want: Gone, wantLog: "the controller is gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			l := &listener{status: http.StatusNotFound, body: tc.body}
			url := l.serve(t)
			if got := newTestProber(url, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != tc.want {
				t.Fatalf("Probe of a 404 with body %q = %s, want %s; log %s", tc.body, got, tc.want, log.String())
			}
			if !strings.Contains(log.String(), tc.wantLog) {
				t.Errorf("log %q does not say %q", log.String(), tc.wantLog)
			}
		})
	}
}

func TestProbeIsUnknownForA404ItCouldNotRead(t *testing.T) {
	var log bytes.Buffer
	url := cutAnswer(t, http.StatusNotFound, lapsed("unresponsive"))
	if got := newTestProber(url, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Unknown {
		t.Fatalf("Probe = %s, want unknown: the 404's body was cut off, and it named an unresponsive holder; log %s", got, log.String())
	}
	if !strings.Contains(log.String(), "could not be read to its end") {
		t.Errorf("log %q does not say the 404 could not be read", log.String())
	}
}

func TestProbeReadsTheHolderOfAStackWithoutListenerRoles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holder notify.Holder
		err    error
		want   Liveness
	}{
		{name: "the session holds the role", holder: notify.Holder{Session: "ses_ctl", State: notify.StateLive}, want: Live},
		{name: "the session holds the role and is unresponsive", holder: notify.Holder{Session: "ses_ctl", State: notify.StateUnresponsive}, want: Unknown},
		{name: "the session is given up", holder: notify.Holder{Session: "ses_ctl", State: "gone", Gone: true}, want: Gone},
		{name: "another session holds the role", holder: notify.Holder{Session: "ses_other", State: notify.StateLive}, want: Gone},
		{name: "nobody holds the role", want: Gone},
		{name: "no answer", err: errors.New("no answer"), want: Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := &listener{status: http.StatusOK, body: holder("ses_ctl", probeNow)}
			var asked string
			prober := NewProber(ProberOptions{EnvoyURL: listener.serve(t), Project: "demo", Log: slog.New(slog.DiscardHandler),
				RoleHolder: func(_ context.Context, role string) (notify.Holder, error) {
					asked = role
					return tc.holder, tc.err
				}})
			if got := prober.Probe(context.Background(), "ses_ctl"); got != tc.want {
				t.Errorf("Probe = %s, want %s", got, tc.want)
			}
			if asked != "legion-demo-controller" || listener.path != "" {
				t.Errorf("the probe asked for %q and sent the listener %q; want the controller's role asked, and nothing sent to the listener", asked, listener.path)
			}
		})
	}
}

func TestARoleServiceThatDecidesNothingNeverSaysThatTheControllerIsGone(t *testing.T) {
	service := rolestandin.New(t, "demo", rolestandin.Delivers("ses_ctl", 7))
	prober := NewProber(ProberOptions{Project: "demo", Log: slog.New(slog.DiscardHandler), RoleHolder: service.Client().RoleHolder})
	want := func(when string, state Liveness) {
		t.Helper()
		if got := prober.Probe(t.Context(), "ses_ctl"); got != state {
			t.Errorf("Probe = %s %s, want %s", got, when, state)
		}
	}
	want("while nobody holds the role", Gone)
	service.Holds("legion-demo-controller", "ses_ctl", notify.StateLive, 7)
	want("while it holds the role", Live)
	for _, lease := range []native.RoleLeaseRead{{Result: native.LeaseResultUnavailable, RetryAfterMs: 1000}, {Result: native.LeaseResultNotAllowed}} {
		service.AnswersEachQuestion(&lease)
		want("after the answer "+string(lease.Result), Unknown)
	}
	for _, broken := range []rolestandin.Reply{{Unheard: true}, {Code: http.StatusInternalServerError}, {Code: http.StatusBadRequest}} {
		service.BreaksEachQuestion(broken)
		want(fmt.Sprintf("after the broken answer %+v", broken), Unknown)
	}
	service.Mute(true)
	want("without an answer", Unknown)
}

func TestProbeIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		status      int
		body        string
		wantLog     string
	}{
		{name: "a server error", token: "envoy-bearer", status: http.StatusInternalServerError, body: `{"error":"kv"}`, wantLog: "500"},
		{name: "an unauthorized lookup with no bearer", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, wantLog: "no bearer token sent"},
		{name: "a body that is not JSON", token: "envoy-bearer", status: http.StatusOK, body: "<html>", wantLog: "unreadable"},
		{name: "a body with no holder", token: "envoy-bearer", status: http.StatusOK, body: `{"last_seen":1}`, wantLog: "unreadable"},
		{name: "a last_seen that is not an integer", token: "envoy-bearer", status: http.StatusOK, body: `{"holder":"ses_ctl","last_seen":"now"}`, wantLog: "unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			l := &listener{status: tc.status, body: tc.body}
			url := l.serve(t)
			if got := newTestProber(url, tc.token, &log).Probe(context.Background(), "ses_ctl"); got != Unknown {
				t.Fatalf("Probe = %s, want unknown", got)
			}
			if !strings.Contains(log.String(), tc.wantLog) {
				t.Errorf("log %q does not say %q", log.String(), tc.wantLog)
			}
		})
	}
	t.Run("the listener is unreachable", func(t *testing.T) {
		var log bytes.Buffer
		url := "http://" + testport.Refused(t)
		if got := newTestProber(url, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Unknown {
			t.Fatalf("Probe = %s, want unknown", got)
		}
		if !strings.Contains(log.String(), "unreachable") {
			t.Errorf("log %q does not say the listener was unreachable", log.String())
		}
	})
}

func TestProbeLogsNoCredentialOfTheEnvoyURL(t *testing.T) {
	const userToken, quotedUserinfo = "madeUpEnvoyToken0123", "legion:madeUpEnvoy'Password0123"
	withUser := func(base, user string) string { return strings.Replace(base, "://", "://"+user+"@", 1) }
	l := &listener{status: http.StatusInternalServerError, body: `{"error":"kv"}`}
	served := l.serve(t)
	gone := "http://" + testport.Refused(t)
	for name, base := range map[string]string{"refused": served, "unreachable": gone} {
		for _, user := range []string{userToken, quotedUserinfo} {
			var log bytes.Buffer
			envoyURL := withUser(base, user)
			if got := newTestProber(envoyURL, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Unknown {
				t.Fatalf("%s: Probe = %s, want unknown", name, got)
			}
			if want := `url="` + redact.URL(envoyURL) + `/v1/roles/`; !strings.Contains(log.String(), want) {
				t.Errorf("%s: the log %q does not name the lookup as %s", name, log.String(), want)
			}
			if strings.Contains(log.String(), "madeUpEnvoy") {
				t.Errorf("%s: the log names the credential: %s", name, log.String())
			}
			if userName, _, _ := strings.Cut(user, ":"); strings.Contains(log.String(), "://"+userName) {
				t.Errorf("%s: the log names the URL's user name: %s", name, log.String())
			}
		}
	}
	var tailLog bytes.Buffer
	tailURL := "http://legion:p" + "@madeUpEnvoyTail0123.invalid"
	if got := newTestProber(tailURL, "envoy-bearer", &tailLog).Probe(context.Background(), "ses_ctl"); got != Unknown {
		t.Fatalf("a password holding an @: Probe = %s, want unknown", got)
	}
	if strings.Contains(tailLog.String(), "madeUpEnvoyTail") || !strings.Contains(tailLog.String(), "unreachable") {
		t.Errorf("a password holding an @: the log %q names the password's tail, or not the unreachable listener", tailLog.String())
	}
	var asciiLog bytes.Buffer
	asciiURL := "http://legion:p" + "@sswmadeuptail0123\u00f6rd.invalid"
	if got := newTestProber(asciiURL, "envoy-bearer", &asciiLog).Probe(context.Background(), "ses_ctl"); got != Unknown {
		t.Fatalf("a password holding an @ and a tail that is not ASCII: Probe = %s, want unknown", got)
	}
	if lower := strings.ToLower(asciiLog.String()); strings.Contains(lower, "madeuptail") || strings.Contains(lower, "xn--") {
		t.Errorf("a password holding an @ and a tail that is not ASCII: the log %q names the password's tail", asciiLog.String())
	}
	var portLog bytes.Buffer
	portURL := "http://legion:p" + "@madeuptail0123.invalid:98765432"
	if got := newTestProber(portURL, "envoy-bearer", &portLog).Probe(context.Background(), "ses_ctl"); got != Unknown {
		t.Fatalf("a password ending in digits read as the port: Probe = %s, want unknown", got)
	}
	if strings.Contains(portLog.String(), "98765432") || strings.Contains(portLog.String(), "madeuptail") {
		t.Errorf("a password ending in digits read as the port: the log %q names part of the password", portLog.String())
	}
	var log bytes.Buffer
	newTestProber(withUser(served, quotedUserinfo), "", &log).Probe(context.Background(), "ses_ctl")
	if user, password, ok := (&http.Request{Header: http.Header{"Authorization": {l.bearer}}}).BasicAuth(); !ok || user+":"+password != quotedUserinfo {
		t.Errorf("with no bearer token the lookup carried Authorization %q, want envoy_url's userinfo as Basic auth", l.bearer)
	}
}

func TestProbeLogsNoPortOfAnEnvoyURLWithUserinfo(t *testing.T) {
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	envoyURL := "http://legion:" + "madeuphead0123" + "@127.0.0.1:" + port
	if got := newTestProber(envoyURL, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Unknown {
		t.Fatalf("Probe = %s, want unknown", got)
	}
	if !strings.Contains(log.String(), "connect: connection refused") {
		t.Fatalf("the log %q holds no refused dial", log.String())
	}
	for _, part := range []string{":" + port, "madeuphead"} {
		if strings.Contains(log.String(), part) {
			t.Errorf("the log %q holds %q", log.String(), part)
		}
	}
}

func TestProbeFollowsNoRedirect(t *testing.T) {
	var targeted, bearer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			targeted, bearer = r.URL.Path, r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	t.Cleanup(server.Close)
	var log bytes.Buffer
	if got := newTestProber(server.URL, "envoy-bearer", &log).Probe(context.Background(), "ses_ctl"); got != Unknown {
		t.Fatalf("Probe = %s, want unknown", got)
	}
	if targeted != "" || bearer != "" {
		t.Fatalf("the probe followed the redirect to %q with Authorization %q", targeted, bearer)
	}
	if !strings.Contains(log.String(), "status=302") || !strings.Contains(log.String(), "answered the controller role lookup with a redirect, which the probe does not follow") {
		t.Errorf("the log %q does not name the redirect, not followed, and its status", log.String())
	}
}
