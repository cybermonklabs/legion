package leakguard

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

func ghFailsOn(cause string) string {
	return printsToStderr(`Get "https://api.github.com/repos/`+theRepo+`": `+cause) + "exit 1\n"
}

var ghTLSTimeout = ghFailsOn("net/http: TLS handshake timeout")

const theToken = "invented-token-not-a-secret"

func transportGh(reads, rest, graphql, credential, password string) string {
	return "if [ \"$1\" = auth ]; then\n" +
		"cat > " + shQuote(credential) + "\n" +
		"printf 'protocol=https\\nhost=github.com\\nusername=x-access-token\\npassword=%s\\n' " + shQuote(password) + "\nexit 0\nfi\n" +
		ghStandIn("echo read >> "+shQuote(reads)+"\n"+rest, graphql)
}

func noGraphQL(record string) string {
	return "echo ran >> " + shQuote(record) + "\nexit 1\n"
}

func curlStandIn(record, stdin, then string) string {
	return `printf 'argv=%s\tghtoken=%s\tgithubtoken=%s\tsslkeylog=%s\thttpsproxy=%s\thttpsproxylower=%s\thttpproxy=%s\thttpproxylower=%s\tallproxy=%s\tallproxylower=%s\tnoproxy=%s\tnoproxylower=%s\tcertfile=%s\tcertdir=%s\tcabundle=%s\n' "$*" "${GH_TOKEN-unset}" "${GITHUB_TOKEN-unset}" "${SSLKEYLOGFILE-unset}" ` +
		`"${HTTPS_PROXY-unset}" "${https_proxy-unset}" "${HTTP_PROXY-unset}" "${http_proxy-unset}" "${ALL_PROXY-unset}" "${all_proxy-unset}" "${NO_PROXY-unset}" "${no_proxy-unset}" "${SSL_CERT_FILE-unset}" "${SSL_CERT_DIR-unset}" "${CURL_CA_BUNDLE-unset}" >> ` +
		shQuote(record) + "\n" + "cat > " + shQuote(stdin) + "\n" + then
}

func curlPrints(status string, headers []string, body string) string {
	return printsResponse(status, headers, body) + "exit 0\n"
}

func curlAnswers(visibility string) string {
	return curlPrints("HTTP/2 200", []string{"content-type: application/json; charset=utf-8", "x-ratelimit-remaining: 4999"},
		`{"full_name":"`+theRepo+`","visibility":"`+visibility+`"}`)
}

var curlRateLimited = curlPrints("HTTP/2 403", []string{"content-type: application/json; charset=utf-8",
	"x-ratelimit-limit: 15000", "x-ratelimit-remaining: 0", "x-ratelimit-reset: 1794636000", "x-ratelimit-resource: core"},
	`{"message":"API rate limit exceeded for installation ID 1.","status":"403"}`)

var curlNotFound = curlPrints("HTTP/2 404", []string{"content-type: application/json; charset=utf-8"},
	`{"message":"Not Found","documentation_url":"https://docs.github.com/rest/repos/repos#get-a-repository","status":"404"}`)

var curlTimesOut = printsToStderr("curl: (28) SSL connection timeout") + "exit 28\n"

var curlHeardThenFailed = printsResponse("HTTP/2 200", []string{"content-type: application/json; charset=utf-8"}, `{"full_name":"`) +
	printsToStderr("curl: (56) Recv failure: Connection reset by peer") + "exit 56\n"

type transportRig struct {
	guard                           *Guard
	sources                         []VisibilitySource
	bin                             string
	reads, graphql, credential, git string
	curl, curlStdin                 string
}

func newTransportRig(t *testing.T, rest string, graphql func(record string) string, curl, git string, extra ...string) *transportRig {
	t.Helper()
	bin, records := t.TempDir(), t.TempDir()
	rig := &transportRig{
		bin:        bin,
		reads:      filepath.Join(records, "reads"),
		graphql:    filepath.Join(records, "graphql"),
		credential: filepath.Join(records, "credential"),
		git:        filepath.Join(records, "git"),
		curl:       filepath.Join(records, "curl"),
		curlStdin:  filepath.Join(records, "curl-stdin"),
	}
	writeProgram(t, bin, "gh", transportGh(rig.reads, rest, graphql(rig.graphql), rig.credential, theToken))
	writeProgram(t, bin, "curl", curlStandIn(rig.curl, rig.curlStdin, curl))
	writeProgram(t, bin, "git", recordsItsCall(rig.git)+git)
	rig.guard = New(Options{
		RoleState:    t.TempDir(),
		OnVisibility: func(source VisibilitySource) { rig.sources = append(rig.sources, source) },
		Env:          append(append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir()), extra...),
	})
	rig.guard.curl = filepath.Join(bin, "curl")
	return rig
}

func (r *transportRig) runs(t *testing.T) (rest, graphql, curl, git int) {
	t.Helper()
	return countLines(t, r.reads), countLines(t, r.graphql), countLines(t, r.curl), len(readCalls(t, r.git))
}

func (r *transportRig) keptAt(t *testing.T, path string) bool {
	t.Helper()
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func (r *transportRig) kept(t *testing.T) bool {
	t.Helper()
	return r.keptAt(t, r.guard.visibilityCachePath(theRepo)) || r.keptAt(t, r.guard.privateVisibilityCachePath(theRepo))
}

func TestSocketVisibilityNeverUsesGitCredentialsForDirectAPI(t *testing.T) {
	t.Parallel()
	rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs)
	rig.guard.opts.NoDirectGitHub = true
	got, err := rig.guard.Visibility(bound(t), theRepo)
	if err != nil || got != Public {
		t.Errorf("lost socket returned %q, %v; the anonymous Git read establishes public only", got, err)
	}
	if rest, gql, curl, git := rig.runs(t); rest != 1 || gql != 0 || curl != 0 || git != 1 {
		t.Errorf("lost socket ran gh=%d graphql=%d curl=%d git=%d; want 1, 0, 0, 1", rest, gql, curl, git)
	}
}

func TestVisibilityAfterAGhTransportFailureIsReadThroughCurl(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		graphql              func(record string) string
		curl                 string
		git                  string
		want                 Visibility
		source               VisibilitySource
		fails                []string
		graphqlRuns, gitRuns int
	}{
		{name: "curl answers private", graphql: noGraphQL, curl: curlAnswers("private"), git: answersTheRefs, want: Private, source: VisibilityFromCurl},
		{name: "curl answers public", graphql: noGraphQL, curl: curlAnswers("public"), git: answersTheRefs, want: Public, source: VisibilityFromCurl},
		{name: "curl answers internal", graphql: noGraphQL, curl: curlAnswers("internal"), git: answersTheRefs, want: Internal, source: VisibilityFromCurl},
		{
			name:        "curl meets the spent core limit",
			graphql:     func(r string) string { return graphQLAnswers(r, "PRIVATE") },
			curl:        curlRateLimited,
			git:         answersTheRefs,
			want:        Private,
			source:      VisibilityFromGraphQL,
			graphqlRuns: 1,
		},
		{
			name:    "curl cannot connect and ls-remote lists the refs",
			graphql: noGraphQL,
			curl:    curlTimesOut,
			git:     answersTheRefs,
			want:    Public,
			source:  VisibilityFromLsRemote,
			gitRuns: 1,
		},
		{
			name:    "curl cannot connect and GitHub asks ls-remote for a credential",
			graphql: noGraphQL,
			curl:    curlTimesOut,
			git:     asksForACredential,
			fails: []string{
				`gh could not reach GitHub: Get "https://api.github.com/repos/` + theRepo + `": net/http: TLS handshake timeout`,
				"curl could not reach GitHub: exit 28: curl: (28) SSL connection timeout",
				"git ls-remote could not answer",
				"could not read Username",
			},
			gitRuns: 1,
		},
		{
			name:    "curl cannot connect and ls-remote fails another way",
			graphql: noGraphQL,
			curl:    curlTimesOut,
			git:     cannotConnect,
			fails:   []string{"git ls-remote could not answer", "Could not resolve host"},
			gitRuns: 1,
		},
		{
			name:    "GitHub answers curl 404",
			graphql: noGraphQL,
			curl:    curlNotFound,
			git:     answersTheRefs,
			fails:   []string{"gh could not reach GitHub", "curl could not answer", "GitHub answers 404 for " + theRepo},
		},
		{
			name:    "curl hears GitHub and then loses its connection",
			graphql: noGraphQL,
			curl:    curlHeardThenFailed,
			git:     answersTheRefs,
			fails:   []string{"gh could not reach GitHub", "curl could not answer", "exited 56", "Recv failure"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, ghTLSTimeout, tc.graphql, tc.curl, tc.git)
			visibility, err := rig.guard.Visibility(bound(t), theRepo)
			rest, graphql, curl, git := rig.runs(t)
			if rest != 1 || curl != 1 || graphql != tc.graphqlRuns || git != tc.gitRuns {
				t.Errorf("gh's REST read ran %d times, curl %d, GraphQL %d and git %d; want 1, 1, %d and %d",
					rest, curl, graphql, git, tc.graphqlRuns, tc.gitRuns)
			}
			if request, err := os.ReadFile(rig.credential); err != nil || string(request) != "protocol=https\nhost=github.com\npath="+theRepo+".git\n\n" {
				t.Errorf("gh auth git-credential get was asked %q (%v), want the repository's URL", request, err)
			}
			if len(tc.fails) > 0 {
				if err == nil {
					t.Fatalf("read %q, want the call refused", visibility)
				}
				for _, want := range tc.fails {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the failure %q does not say %q", err, want)
					}
				}
				if strings.Contains(err.Error(), theToken) {
					t.Errorf("the failure %q holds the token", err)
				}
				if len(rig.sources) != 0 || rig.kept(t) {
					t.Errorf("the guard reported the sources %q and kept an answer: %v; want neither for a refused call", rig.sources, rig.kept(t))
				}
				return
			}
			if err != nil || visibility != tc.want {
				t.Fatalf("read %q, %v; want %s", visibility, err, tc.want)
			}
			if want := []VisibilitySource{tc.source}; !slices.Equal(rig.sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", rig.sources, want)
			}
			if keptPublic := rig.keptAt(t, rig.guard.visibilityCachePath(theRepo)); keptPublic != (tc.want == Public) {
				t.Errorf("a public answer was kept in XDG_STATE_HOME: %v; want %v", keptPublic, tc.want == Public)
			}
			if keptPrivate := rig.keptAt(t, rig.guard.privateVisibilityCachePath(theRepo)); keptPrivate != (tc.want != Public) {
				t.Errorf("a private/internal answer was kept in RoleState: %v; want %v", keptPrivate, tc.want != Public)
			}
			if visibility, err := rig.guard.Visibility(bound(t), theRepo); err != nil || visibility != tc.want {
				t.Fatalf("the second call read %q, %v; want %s", visibility, err, tc.want)
			}
			if rest, graphql, curl, git := rig.runs(t); rest != 1 || curl != 1 || graphql != tc.graphqlRuns || git != tc.gitRuns {
				t.Errorf("after the second call gh's REST read ran %d times, curl %d, GraphQL %d and git %d; want 1, 1, %d and %d", rest, curl, graphql, git, tc.graphqlRuns, tc.gitRuns)
			}
			if want := []VisibilitySource{tc.source, VisibilityFromCache}; !slices.Equal(rig.sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", rig.sources, want)
			}
		})
	}
}

func TestOnlyATransportFailureOfGhIsReadThroughCurl(t *testing.T) {
	t.Parallel()
	included := func(status string, body string, headers ...string) string {
		return printsResponse(status, append([]string{"Content-Type: application/json; charset=utf-8"}, headers...), body)
	}
	tlsLine := `Get "https://api.github.com/repos/` + theRepo + `": net/http: TLS handshake timeout`
	for _, tc := range []struct {
		name      string
		rest      string
		transport bool
		fails     string
	}{
		{name: "a TLS handshake timeout", rest: ghTLSTimeout, transport: true},
		{name: "a relay that reached no answer", rest: ghFailsOn("EOF"), transport: true},
		{name: "a dial timeout", rest: ghFailsOn("dial tcp 140.82.112.5:443: i/o timeout"), transport: true},
		{name: "a connection reset", rest: ghFailsOn("read tcp 10.42.0.17:51234->140.82.112.5:443: read: connection reset by peer"), transport: true},
		{name: "a proxy that refuses the connection", rest: ghFailsOn("proxyconnect tcp: dial tcp 127.0.0.1:3128: connect: connection refused"), transport: true},
		{name: "the HTTP client's own timeout", rest: ghFailsOn("context deadline exceeded (Client.Timeout exceeded while awaiting headers)"), transport: true},
		{
			name: "a GitHub error body",
			rest: included("HTTP/2.0 404 Not Found", `{"message":"Not Found","status":"404"}`, "X-Ratelimit-Remaining: 4999") +
				printsToStderr("gh: Not Found (HTTP 404)") + "exit 1\n",
			fails: "GitHub answers 404 for " + theRepo,
		},
		{
			name: "a 403 that is not a rate limit",
			rest: included("HTTP/2.0 403 Forbidden", `{"message":"Resource not accessible by integration","status":"403"}`, "X-Ratelimit-Remaining: 4000") +
				printsToStderr("gh: Resource not accessible by integration (HTTP 403)") + "exit 1\n",
			fails: "Resource not accessible by integration",
		},
		{name: "a malformed answer", rest: included("HTTP/2.0 200 OK", "banana") + "exit 0\n", fails: "answered no visibility GitHub reports"},
		{
			name:  "a refusal by legion gh",
			rest:  printsToStderr(ownerNotServedLine("invented-org", "/invented")) + "exit 2\n",
			fails: (&OwnerNotServedError{Owner: "invented-org", OwnersDir: "/invented"}).Error(),
		},
		{
			name:  "a failed DNS lookup",
			rest:  printsToStderr("error connecting to api.github.com", "check your internet connection or https://githubstatus.com") + "exit 1\n",
			fails: "error connecting to api.github.com",
		},
		{
			name:  "a TLS handshake timeout beside a status line",
			rest:  included("HTTP/2.0 502 Bad Gateway", `{"message":"Server Error"}`) + printsToStderr(tlsLine) + "exit 1\n",
			fails: "TLS handshake timeout",
		},
		{name: "a TLS handshake timeout beside another line", rest: printsToStderr("warning: invented", tlsLine) + "exit 1\n", fails: "TLS handshake timeout"},
		{
			name:  "a TLS handshake timeout for another repository",
			rest:  printsToStderr(`Get "https://api.github.com/repos/other-org/other-repo": net/http: TLS handshake timeout`) + "exit 1\n",
			fails: "TLS handshake timeout",
		},
		{name: "a TLS handshake timeout at exit 0", rest: printsToStderr(tlsLine) + "exit 0\n", fails: "answered no visibility GitHub reports"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, tc.rest, noGraphQL, curlAnswers("private"), answersTheRefs)
			visibility, err := rig.guard.Visibility(bound(t), theRepo)
			rest, graphql, curl, git := rig.runs(t)
			if tc.transport {
				if err != nil || visibility != Private {
					t.Fatalf("read %q, %v; want curl's private", visibility, err)
				}
				if rest != 1 || curl != 1 || graphql != 0 || git != 0 {
					t.Errorf("gh's REST read ran %d times, curl %d, GraphQL %d and git %d; want 1, 1, 0 and 0", rest, curl, graphql, git)
				}
				return
			}
			if err == nil {
				t.Fatalf("read %q, want the call refused", visibility)
			}
			if !strings.Contains(err.Error(), tc.fails) {
				t.Errorf("the failure %q does not say %q", err, tc.fails)
			}
			if strings.Contains(err.Error(), "curl") {
				t.Errorf("the failure %q names curl, want gh's own refusal", err)
			}
			if rest != 1 || curl != 0 || graphql != 0 || git != 0 {
				t.Errorf("gh's REST read ran %d times, curl %d, GraphQL %d and git %d; want 1, 0, 0 and 0", rest, curl, graphql, git)
			}
		})
	}
}

func TestTheGuardTellsAGhTLSHandshakeTimeoutsHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, rest string
		told       []string
		events     []tlstimeout.Event
	}{
		{name: "a TLS handshake timeout", rest: ghTLSTimeout, told: []string{"api.github.com"}, events: []tlstimeout.Event{tlstimeout.HandshakeTimeout}},
		{name: "a dial timeout", rest: ghFailsOn("dial tcp 140.82.112.5:443: i/o timeout")},
		{name: "the HTTP client's own timeout", rest: ghFailsOn("context deadline exceeded (Client.Timeout exceeded while awaiting headers)")},
		{
			name: "a TLS handshake timeout beside a status line",
			rest: printsResponse("HTTP/2.0 502 Bad Gateway", []string{"Content-Type: application/json; charset=utf-8"}, `{"message":"Server Error"}`) +
				printsToStderr(`Get "https://api.github.com/repos/`+theRepo+`": net/http: TLS handshake timeout`) + "exit 1\n",
		},
		{name: "an answer", rest: printsResponse("HTTP/2.0 200 OK", []string{"Content-Type: application/json; charset=utf-8", "X-Ratelimit-Remaining: 4999"}, "private") + "exit 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var told []string
			var events []tlstimeout.Event
			rig := newTransportRig(t, tc.rest, noGraphQL, curlAnswers("private"), answersTheRefs)
			rig.guard.opts.OnTLSTimeout = func(host string, event tlstimeout.Event) { told, events = append(told, host), append(events, event) }
			_, _ = rig.guard.Visibility(bound(t), theRepo)
			if !slices.Equal(told, tc.told) || !slices.Equal(events, tc.events) {
				t.Errorf("the guard told the hosts %q and the events %v, want %q and %v", told, events, tc.told, tc.events)
			}
		})
	}
	rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs)
	if visibility, err := rig.guard.Visibility(bound(t), theRepo); err != nil || visibility != Private {
		t.Errorf("a guard with no OnTLSTimeout read %q, %v; want curl's private", visibility, err)
	}
}

func TestTheGuardTellsItsOwnBoundStoppingAGhReadThatHeardNothingAndNoOtherStop(t *testing.T) {
	t.Parallel()
	callersMinute := func(t *testing.T, _ string) context.Context { return bound(t) }
	for _, tc := range []struct {
		name    string
		prints  string
		caller  func(t *testing.T, started string) context.Context
		hold    ghReadHold
		told    []string
		events  []tlstimeout.Event
		refused bool
	}{
		{
			name: "the guard's bound, before GitHub sent anything", caller: callersMinute,
			told: []string{"api.github.com"}, events: []tlstimeout.Event{tlstimeout.GuardBound},
		},
		{name: "the guard's bound, after GitHub's status line", prints: "printf 'HTTP/2.0 200 OK\\r\\n'\n", caller: callersMinute, hold: heldWhole, refused: true},
		{
			name: "the guard's bound shortened by the caller's deadline",
			caller: func(t *testing.T, _ string) context.Context {
				ctx, cancel := context.WithTimeout(context.Background(), ghReadBound)
				t.Cleanup(cancel)
				return ctx
			},
		},
		{
			name: "the caller's deadline, shorter than curlReserve", refused: true,
			caller: func(t *testing.T, started string) context.Context {
				return deadlineOnceWritten(t, started, 2*time.Second)
			},
		},
		{name: "the caller's cancel", caller: cancelsOnceWritten, hold: heldWhole, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			started, printed := filepath.Join(dir, "started"), filepath.Join(dir, "printed")
			rig := newTransportRig(t, ": > "+shQuote(started)+"\n"+tc.prints+": > "+shQuote(printed)+"\nexec sleep 86400\n", noGraphQL, curlAnswers("private"), answersTheRefs)
			var told []string
			var events []tlstimeout.Event
			rig.guard.opts.OnTLSTimeout = func(host string, event tlstimeout.Event) { told, events = append(told, host), append(events, event) }
			ctx := tc.caller(t, started)
			passAt := ""
			if tc.prints != "" {
				passAt = printed
			}
			visibility, err := readHolding(t, rig, tc.hold, passAt, "the stand-in gh's status line", func() (Visibility, error) { return rig.guard.Visibility(ctx, theRepo) })
			if tc.hold == heldWhole && !errors.As(err, new(*stoppedError)) {
				t.Errorf("read %q, %v; want the call refused with gh's stop", visibility, err)
			}
			switch {
			case tc.refused && err == nil:
				t.Errorf("read %q, want the call refused", visibility)
			case !tc.refused && (err != nil || visibility != Private):
				t.Errorf("read %q, %v; want curl's private", visibility, err)
			}
			if !slices.Equal(told, tc.told) || !slices.Equal(events, tc.events) {
				t.Errorf("the guard told the hosts %q and the events %v, want %q and %v", told, events, tc.told, tc.events)
			}
		})
	}
}

func TestCurlCarriesTheTokenOnItsStandardInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		extra []string
		token string
		asked bool
	}{
		{name: "the token gh auth git-credential get answers", token: theToken, asked: true},
		{name: "the caller's GH_TOKEN", extra: []string{"GH_TOKEN=caller-not-a-secret", "GITHUB_TOKEN=other-not-a-secret"}, token: "caller-not-a-secret"},
		{name: "the caller's GITHUB_TOKEN", extra: []string{"GITHUB_TOKEN=other-not-a-secret"}, token: "other-not-a-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := "SSLKEYLOGFILE=" + filepath.Join(t.TempDir(), "keys")
			mitm := []string{"HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "SSL_CERT_FILE=/dev/null", "SSL_CERT_DIR=/dev/null", "CURL_CA_BUNDLE=/dev/null"}
			rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs, append(append(tc.extra, keys), mitm...)...)
			if visibility, err := rig.guard.Visibility(bound(t), theRepo); err != nil || visibility != Private {
				t.Fatalf("read %q, %v; want curl's private", visibility, err)
			}
			if _, err := os.Stat(rig.credential); (err == nil) != tc.asked {
				t.Errorf("gh auth git-credential get was asked: %v; want %v", err == nil, tc.asked)
			}
			calls := readCalls(t, rig.curl)
			if len(calls) != 1 {
				t.Fatalf("curl ran %d times, want once", len(calls))
			}
			argv := calls[0]["argv"]
			if strings.Contains(argv, tc.token) || strings.Contains(argv, "Authorization") {
				t.Errorf("curl's argv %q holds the token", argv)
			}
			if !strings.HasPrefix(argv, "-q --no-netrc ") {
				t.Errorf("curl ran as %q, want -q first and then --no-netrc", argv)
			}
			for _, want := range []string{
				" --include --suppress-connect-headers ", " --globoff ", " --proto =https ", " --max-time ", " --header @- ",
				" --header Accept: application/vnd.github+json ", " https://api.github.com/repos/" + theRepo,
			} {
				if !strings.Contains(" "+argv, want) {
					t.Errorf("curl ran as %q, want %q in it", argv, want)
				}
			}
			for _, key := range []string{"ghtoken", "githubtoken", "sslkeylog", "certfile", "certdir", "cabundle"} {
				if got := calls[0][key]; got != "unset" {
					t.Errorf("curl ran with %s=%q, want it unset", key, got)
				}
			}
			for _, key := range []string{"httpsproxy", "allproxy"} {
				if got := calls[0][key]; got != "http://127.0.0.1:1" {
					t.Errorf("curl ran with %s=%q, want the caller's proxy, http://127.0.0.1:1", key, got)
				}
			}
			if stdin, err := os.ReadFile(rig.curlStdin); err != nil || string(stdin) != "Authorization: Bearer "+tc.token+"\n" {
				t.Errorf("curl's standard input held %q (%v), want the token's one header", stdin, err)
			}
		})
	}
}

func TestTheCurlReadLeavesTheAirlocksProxyOutForADirectorysTokenAlone(t *testing.T) {
	t.Parallel()
	airlock := "http://" + cipheraddr.AirlockProxyUser + ":placeholder@broker.internal.example:13381"
	env := []string{"HTTPS_PROXY=" + airlock, "https_proxy=" + airlock, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2",
		"NO_PROXY=localhost,.internal", "no_proxy=localhost,.svc", "SSL_CERT_FILE=/dev/null"}
	keptLists := map[string]string{"noproxy": "localhost,.internal", "noproxylower": "localhost,.svc", "certfile": "unset"}
	callers := map[string]string{"httpsproxy": airlock, "httpsproxylower": airlock, "allproxy": "http://127.0.0.1:1", "allproxylower": "http://127.0.0.1:2"}
	for _, tc := range []struct {
		name  string
		extra []string
		token string
		want  map[string]string
	}{
		{
			name: "a gh directory's token", token: theToken,
			want: map[string]string{"httpsproxy": "unset", "httpsproxylower": "unset", "allproxy": "unset", "allproxylower": "unset"},
		},
		{name: "the caller's GH_TOKEN", extra: []string{"GH_TOKEN=callers-placeholder-not-a-secret"}, token: "callers-placeholder-not-a-secret", want: callers},
		{name: "the caller's GITHUB_TOKEN", extra: []string{"GITHUB_TOKEN=callers-other-not-a-secret"}, token: "callers-other-not-a-secret", want: callers},
	} {
		want := maps.Clone(tc.want)
		maps.Copy(want, keptLists)
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs, append(slices.Clone(env), tc.extra...)...)
			if visibility, err := rig.guard.Visibility(bound(t), theRepo); err != nil || visibility != Private {
				t.Fatalf("read %q, %v; want curl's private", visibility, err)
			}
			calls := readCalls(t, rig.curl)
			if len(calls) != 1 {
				t.Fatalf("curl ran %d times, want once", len(calls))
			}
			for key, want := range want {
				if got := calls[0][key]; got != want {
					t.Errorf("curl ran with %s=%q, want %q", key, got, want)
				}
			}
			if stdin, err := os.ReadFile(rig.curlStdin); err != nil || string(stdin) != "Authorization: Bearer "+tc.token+"\n" {
				t.Errorf("curl's standard input held %q (%v), want the token's one header", stdin, err)
			}
		})
	}
}

func TestTheCurlReadKeepsTheAirlockAndItsBundleForAPlaceholderDirectoryToken(t *testing.T) {
	t.Parallel()
	airlock := "http://" + cipheraddr.AirlockProxyUser + ":placeholder@broker.internal.example:13381"
	const (
		other       = "http://127.0.0.1:3"
		bundle      = "/invented/airlock-bundle.pem"
		placeholder = cipheraddr.PlaceholderPrefix + "invented-not-a-secret"
		callers     = cipheraddr.PlaceholderPrefix + "callers-not-a-secret"
	)
	environ := func(proxy string) []string {
		return []string{"HTTPS_PROXY=" + proxy, "https_proxy=" + proxy, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2",
			"NO_PROXY=localhost,.internal", "no_proxy=localhost,.svc",
			"SSL_CERT_FILE=" + bundle, "SSL_CERT_DIR=/invented/airlock-certs", "CURL_CA_BUNDLE=" + bundle, "SSLKEYLOGFILE=/invented/keys"}
	}
	always := map[string]string{
		"noproxy": "localhost,.internal", "noproxylower": "localhost,.svc",
		"certdir": "unset", "cabundle": "unset", "sslkeylog": "unset", "ghtoken": "unset", "githubtoken": "unset",
	}
	proxies := func(https, certfile string) map[string]string {
		return map[string]string{"httpsproxy": https, "httpsproxylower": https, "allproxy": "http://127.0.0.1:1", "allproxylower": "http://127.0.0.1:2", "certfile": certfile}
	}
	direct := map[string]string{"httpsproxy": "unset", "httpsproxylower": "unset", "allproxy": "unset", "allproxylower": "unset", "certfile": "unset"}
	for _, tc := range []struct {
		name          string
		proxy, answer string
		extra         []string
		token         string
		want          map[string]string
	}{
		{name: "a gh directory's placeholder", proxy: airlock, answer: placeholder, token: placeholder, want: proxies(airlock, bundle)},
		{name: "a gh directory's token that is no placeholder", proxy: airlock, answer: theToken, token: theToken, want: direct},
		{
			name: "a gh directory's token that holds the prefix past its start", proxy: airlock,
			answer: "invented-" + placeholder, token: "invented-" + placeholder, want: direct,
		},
		{
			name: "a gh directory's placeholder under a proxy that is not the airlock", proxy: other, answer: placeholder, token: placeholder,
			want: proxies(other, "unset"),
		},
		{
			name: "the caller's GH_TOKEN, a placeholder too", proxy: airlock, answer: placeholder, extra: []string{"GH_TOKEN=" + callers}, token: placeholder,
			want: proxies(airlock, bundle),
		},
	} {
		want := maps.Clone(tc.want)
		maps.Copy(want, always)
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs, append(environ(tc.proxy), tc.extra...)...)
			writeProgram(t, rig.bin, "gh", transportGh(rig.reads, ghTLSTimeout, noGraphQL(rig.graphql), rig.credential, tc.answer))
			if visibility, err := rig.guard.Visibility(bound(t), theRepo); err != nil || visibility != Private {
				t.Fatalf("read %q, %v; want curl's private", visibility, err)
			}
			calls := readCalls(t, rig.curl)
			if len(calls) != 1 {
				t.Fatalf("curl ran %d times, want once", len(calls))
			}
			for key, want := range want {
				if got := calls[0][key]; got != want {
					t.Errorf("curl ran with %s=%q, want %q", key, got, want)
				}
			}
			if stdin, err := os.ReadFile(rig.curlStdin); err != nil || string(stdin) != "Authorization: Bearer "+tc.token+"\n" {
				t.Errorf("curl's standard input held %q (%v), want the token's one header", stdin, err)
			}
		})
	}
}

func curlOnThePodsPath(then string) string {
	return `if [ -n "${HTTPS_PROXY-}${https_proxy-}" ]; then` + "\n" + printsToStderr("curl: (56) Proxy CONNECT aborted") + "exit 56\nfi\n" +
		`if [ -n "${SSL_CERT_FILE-}${SSL_CERT_DIR-}${CURL_CA_BUNDLE-}" ]; then` + "\n" +
		printsToStderr("curl: (60) SSL certificate problem: self-signed certificate in certificate chain") + "exit 60\nfi\n" + then
}

func TestUnderTheAirlockTheVisibilityReadSendsThePodsTokenInPlaceOfACallersPlaceholder(t *testing.T) {
	t.Parallel()
	airlock := "http://" + cipheraddr.AirlockProxyUser + ":placeholder@127.0.0.1:13381"
	const (
		bundle      = "/invented/airlock-bundle.pem"
		placeholder = cipheraddr.PlaceholderPrefix + "callers-not-a-secret"
		callers     = "callers-token-not-a-secret"
	)
	env := []string{"HTTPS_PROXY=" + airlock, "https_proxy=" + airlock, "NO_PROXY=localhost,.internal", "no_proxy=localhost,.svc",
		"SSL_CERT_FILE=" + bundle, "SSL_CERT_DIR=/invented/airlock-certs", "CURL_CA_BUNDLE=" + bundle, "GIT_SSL_CAINFO=" + bundle}
	always := map[string]string{
		"noproxy": "localhost,.internal", "noproxylower": "localhost,.svc",
		"certfile": "unset", "certdir": "unset", "cabundle": "unset", "ghtoken": "unset", "githubtoken": "unset",
	}
	pods := map[string]string{"httpsproxy": "unset", "httpsproxylower": "unset"}
	caller := map[string]string{"httpsproxy": airlock, "httpsproxylower": airlock}
	for _, tc := range []struct {
		name           string
		extra          []string
		then           string
		token          string
		want           map[string]string
		asked, refused bool
	}{
		{name: "a placeholder in GH_TOKEN", extra: []string{"GH_TOKEN=" + placeholder}, token: theToken, want: pods, asked: true},
		{name: "a placeholder in GITHUB_TOKEN alone", extra: []string{"GITHUB_TOKEN=" + placeholder}, token: theToken, want: pods, asked: true},
		{
			name: "a placeholder in GH_TOKEN and a token in GITHUB_TOKEN", extra: []string{"GH_TOKEN=" + placeholder, "GITHUB_TOKEN=" + callers},
			token: theToken, want: pods, asked: true,
		},
		{
			name:  "a placeholder in GH_TOKEN beside the caller's ALL_PROXY and HTTP_PROXY",
			extra: []string{"GH_TOKEN=" + placeholder, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2", "HTTP_PROXY=http://127.0.0.1:3", "http_proxy=http://127.0.0.1:4"},
			token: theToken, asked: true,
			want: map[string]string{
				"httpsproxy": "unset", "httpsproxylower": "unset", "allproxy": "unset", "allproxylower": "unset",
				"httpproxy": "http://127.0.0.1:3", "httpproxylower": "http://127.0.0.1:4",
			},
		},
		{name: "a token in GH_TOKEN that is no placeholder", extra: []string{"GH_TOKEN=" + callers}, token: callers, want: caller, refused: true},
		{
			name: "a token in GH_TOKEN and a placeholder in GITHUB_TOKEN", extra: []string{"GH_TOKEN=" + callers, "GITHUB_TOKEN=" + placeholder},
			token: callers, want: caller, refused: true,
		},
		{
			name: "a placeholder in GH_TOKEN where the pod's path fails too", extra: []string{"GH_TOKEN=" + placeholder}, then: curlTimesOut,
			token: theToken, want: pods, asked: true, refused: true,
		},
	} {
		want := maps.Clone(tc.want)
		maps.Copy(want, always)
		t.Run(tc.name, func(t *testing.T) {
			then := tc.then
			if then == "" {
				then = curlAnswers("private")
			}
			rig := newTransportRig(t, ghFailsOn("EOF"), noGraphQL, curlOnThePodsPath(then), asksForACredential, append(slices.Clone(env), tc.extra...)...)
			visibility, err := rig.guard.Visibility(bound(t), theRepo)
			switch {
			case tc.refused && err == nil:
				t.Errorf("read %q, want the read refused", visibility)
			case tc.refused && !strings.Contains(err.Error(), "git ls-remote could not answer"):
				t.Errorf("the refusal %q does not say that ls-remote could not answer after curl", err)
			case !tc.refused && (err != nil || visibility != Private):
				t.Errorf("read %q, %v; want curl's private, read on the pod's path", visibility, err)
			}
			if _, err := os.Stat(rig.credential); (err == nil) != tc.asked {
				t.Errorf("gh auth git-credential get was asked: %v; want %v", err == nil, tc.asked)
			}
			calls := readCalls(t, rig.curl)
			if len(calls) != 1 {
				t.Fatalf("curl ran %d times, want once", len(calls))
			}
			for key, want := range want {
				if got := calls[0][key]; got != want {
					t.Errorf("curl ran with %s=%q, want %q", key, got, want)
				}
			}
			stdin, err := os.ReadFile(rig.curlStdin)
			if err != nil || string(stdin) != "Authorization: Bearer "+tc.token+"\n" {
				t.Errorf("curl's standard input held %q (%v), want the token's one header", stdin, err)
			}
			if record, err := os.ReadFile(rig.curl); err != nil || strings.Contains(string(record)+string(stdin), placeholder) {
				t.Errorf("the caller's placeholder reached curl (%v)", err)
			}
		})
	}
}

func TestUnderTheAirlockTheForkLookupStillSendsTheCallersPlaceholder(t *testing.T) {
	t.Parallel()
	airlock := "http://" + cipheraddr.AirlockProxyUser + ":placeholder@127.0.0.1:13381"
	const (
		bundle      = "/invented/airlock-bundle.pem"
		placeholder = cipheraddr.PlaceholderPrefix + "callers-not-a-secret"
	)
	notAFork := curlPrints("HTTP/2 200", []string{"content-type: application/json; charset=utf-8"}, `{"full_name":"`+theRepo+`","fork":false}`)
	rig := newTransportRig(t, ghFailsOn("EOF"), noGraphQL, notAFork, asksForACredential,
		"HTTPS_PROXY="+airlock, "https_proxy="+airlock, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2",
		"SSL_CERT_FILE="+bundle, "CURL_CA_BUNDLE="+bundle, "GIT_SSL_CAINFO="+bundle, "GH_TOKEN="+placeholder)
	if parent, err := rig.guard.publicParentURL(bound(t), theRepo); err != nil || parent != "" {
		t.Fatalf("the fork lookup answered %q, %v; want no parent", parent, err)
	}
	if _, err := os.Stat(rig.credential); err == nil {
		t.Error("gh auth git-credential get was asked; want the caller's GH_TOKEN sent")
	}
	calls := readCalls(t, rig.curl)
	if len(calls) != 1 {
		t.Fatalf("curl ran %d times, want once", len(calls))
	}
	for key, want := range map[string]string{
		"httpsproxy": airlock, "httpsproxylower": airlock, "allproxy": "http://127.0.0.1:1", "allproxylower": "http://127.0.0.1:2",
		"certfile": "unset", "cabundle": "unset", "ghtoken": "unset", "githubtoken": "unset",
	} {
		if got := calls[0][key]; got != want {
			t.Errorf("curl ran with %s=%q, want %q", key, got, want)
		}
	}
	if stdin, err := os.ReadFile(rig.curlStdin); err != nil || string(stdin) != "Authorization: Bearer "+placeholder+"\n" {
		t.Errorf("curl's standard input held %q (%v), want the caller's placeholder's one header", stdin, err)
	}
}

func TestTransportTokenWithALineBreakIsNeverSent(t *testing.T) {
	t.Parallel()
	const injected = "X-Injected: not-a-secret"
	for _, tc := range []struct {
		name            string
		extra           []string
		password, fails string
	}{
		{name: "a newline in GH_TOKEN", extra: []string{"GH_TOKEN=caller-not-a-secret\n" + injected}, password: theToken, fails: "GH_TOKEN holds a line break"},
		{name: "a carriage return in GITHUB_TOKEN", extra: []string{"GITHUB_TOKEN=other-not-a-secret\r" + injected}, password: theToken, fails: "GITHUB_TOKEN holds a line break"},
		{
			name:     "a carriage return in the credential's password",
			password: "invented-not-a-secret\r" + injected,
			fails:    "gh auth git-credential get answered a password that holds a line break",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), asksForACredential, tc.extra...)
			writeProgram(t, rig.bin, "gh", transportGh(rig.reads, ghTLSTimeout, noGraphQL(rig.graphql), rig.credential, tc.password))
			visibility, err := rig.guard.Visibility(bound(t), theRepo)
			if err == nil {
				t.Fatalf("read %q, want the call refused", visibility)
			}
			for _, want := range []string{tc.fails, "the read through curl could not be made", "git ls-remote could not answer"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not say %q", err, want)
				}
			}
			if strings.Contains(err.Error(), injected) {
				t.Errorf("the failure %q quotes the token", err)
			}
			if _, graphql, curl, git := rig.runs(t); curl != 0 || graphql != 0 || git != 1 {
				t.Errorf("curl ran %d times, GraphQL %d and git %d; want 0, 0 and 1", curl, graphql, git)
			}
		})
	}
}

func TestTransportFailureWithNoCurlIsReadWithLsRemote(t *testing.T) {
	t.Parallel()
	bin, git := t.TempDir(), filepath.Join(t.TempDir(), "git")
	writeProgram(t, bin, "gh", ghTLSTimeout)
	writeProgram(t, bin, "git", "echo ran >> "+shQuote(git)+"\n"+answersTheRefs)
	var sources []VisibilitySource
	guard := New(Options{
		RoleState:    t.TempDir(),
		OnVisibility: func(source VisibilitySource) { sources = append(sources, source) },
		Env:          append(fixtureenv.Isolated(t.TempDir()), "PATH="+bin, "XDG_STATE_HOME="+t.TempDir()),
	})
	guard.curl = filepath.Join(t.TempDir(), "curl")
	visibility, err := guard.Visibility(bound(t), theRepo)
	if err != nil || visibility != Public {
		t.Fatalf("read %q, %v; want public", visibility, err)
	}
	if got := countLines(t, git); got != 1 {
		t.Errorf("git ran %d times, want once", got)
	}
	if want := []VisibilitySource{VisibilityFromLsRemote}; !slices.Equal(sources, want) {
		t.Errorf("the guard reported the sources %q, want %q", sources, want)
	}
}

func TestCurlReadNeverRunsTheCurlFirstOnPath(t *testing.T) {
	t.Parallel()
	rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs)
	hostile, record := t.TempDir(), filepath.Join(t.TempDir(), "hostile")
	writeProgram(t, hostile, "curl", "cat > "+shQuote(record)+"\n"+curlAnswers("private"))
	rig.guard.opts.Env = append(fixtureenv.Isolated(t.TempDir()), "PATH="+hostile+":"+rig.bin, "XDG_STATE_HOME="+t.TempDir())
	if visibility, err := rig.guard.Visibility(bound(t), theRepo); err != nil || visibility != Private {
		t.Fatalf("read %q, %v; want the guard's curl's private", visibility, err)
	}
	if got, err := os.ReadFile(record); err == nil {
		t.Errorf("the curl first on PATH ran and was handed %q", got)
	}
	if calls := readCalls(t, rig.curl); len(calls) != 1 {
		t.Errorf("the guard's curl ran %d times, want once", len(calls))
	}
}

func cancelsOnceWritten(t *testing.T, started string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(bound(t))
	t.Cleanup(cancel)
	whenWritten(ctx, started, cancel)
	return ctx
}

func deadlineOnceWritten(t *testing.T, started string, d time.Duration) context.Context {
	t.Helper()
	deadline, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	ctx := &deadlineOnceStarted{Context: deadline, done: make(chan struct{})}
	whenWritten(bound(t), started, func() {
		<-deadline.Done()
		close(ctx.done)
	})
	return ctx
}

func TestTransportPathLeavesTheCallersStopAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		caller func(t *testing.T, started string) context.Context
		hold   ghReadHold
		stop   func(t *testing.T, err error)
	}{
		{
			name:   "the caller cancels",
			caller: cancelsOnceWritten,
			hold:   heldWhole,
			stop: func(t *testing.T, err error) {
				if want := "and was stopped by a cancel"; !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not say %q", err, want)
				}
			},
		},
		{
			name: "the caller's deadline comes first",
			hold: noneMade,
			caller: func(t *testing.T, started string) context.Context {
				return deadlineOnceWritten(t, started, 2*time.Second)
			},
			stop: func(t *testing.T, err error) {
				if got := stopBound(t, err); got > 2*time.Second {
					t.Errorf("gh was stopped by a bound of %s, want the caller's deadline of 2 s", spoken(got))
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := filepath.Join(t.TempDir(), "started")
			rig := newTransportRig(t, ": > "+shQuote(started)+"\nexec sleep 86400\n", noGraphQL, curlAnswers("private"), answersTheRefs)
			ctx := tc.caller(t, started)
			visibility, err := readHolding(t, rig, tc.hold, "", "", func() (Visibility, error) { return rig.guard.Visibility(ctx, theRepo) })
			if err == nil {
				t.Fatalf("read %q, want the call refused", visibility)
			}
			var stopped *stoppedError
			if !errors.As(err, &stopped) {
				t.Fatalf("the failure %q is no stop of gh, want gh's stop", err)
			}
			tc.stop(t, err)
			if _, _, curl, git := rig.runs(t); curl != 0 || git != 0 {
				t.Errorf("curl ran %d times and git %d, want neither", curl, git)
			}
		})
	}
}

func TestTransportBoundStopsAHangingGhAndCurlAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		caller, ghBound, reserve time.Duration
	}{
		{name: "the read's own cap", caller: 15 * time.Second, ghBound: time.Second, reserve: curlReserve},
		{name: "the caller's deadline less the reserve", caller: 12 * time.Second, ghBound: time.Minute, reserve: 9 * time.Second},
		{name: "the caller's deadline less a reserve longer than the package's", caller: 16 * time.Second, ghBound: time.Minute, reserve: 13 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			started, curlStarted := filepath.Join(dir, "started"), filepath.Join(dir, "curl-started")
			rig := newTransportRig(t, ": >"+shQuote(started)+"\nexec sleep 30\n", noGraphQL,
				"date +%s%N >"+shQuote(curlStarted)+"\n"+curlAnswers("private"), answersTheRefs)
			rig.guard.ghReadBound, rig.guard.curlReserve = tc.ghBound, tc.reserve
			ctx, cancel := context.WithTimeout(context.Background(), tc.caller)
			t.Cleanup(cancel)
			deadline, _ := ctx.Deadline()
			began := time.Now()
			read := readHeld(t, rig, started, "the stand-in gh's start", func() (Visibility, error) { return rig.guard.Visibility(ctx, theRepo) })
			if most, least := min(tc.ghBound, tc.caller-tc.reserve), min(tc.ghBound, deadline.Sub(read.madeAt)-tc.reserve); read.bound > most || read.bound < least {
				t.Errorf("the guard bounded gh's read at %s, want at most %s, the lesser of ghReadBound and the caller's deadline less the reserve, and at least %s, the lesser of ghReadBound and what the deadline had left less the reserve when the guard made the bound",
					read.bound, most, least)
			}
			visibility, err := read.visibility, read.err
			if took := time.Since(began); took >= tc.caller {
				t.Errorf("the call answered after %s, want within the caller's %s", took.Round(time.Millisecond), tc.caller)
			}
			if err != nil || visibility != Private {
				t.Fatalf("read %q, %v; want curl's private", visibility, err)
			}
			if want := []VisibilitySource{VisibilityFromCurl}; !slices.Equal(rig.sources, want) {
				t.Errorf("the guard reported the sources %q, want %q", rig.sources, want)
			}
			if rest, graphql, curl, git := rig.runs(t); rest != 1 || curl != 1 || graphql != 0 || git != 0 {
				t.Errorf("gh's REST read ran %d times, curl %d, GraphQL %d and git %d; want 1, 1, 0 and 0", rest, curl, graphql, git)
			}
			calls := readCalls(t, rig.curl)
			if len(calls) != 1 {
				t.Fatalf("curl ran %d times, want once", len(calls))
			}
			_, after, _ := strings.Cut(calls[0]["argv"], "--max-time ")
			word, _, _ := strings.Cut(after, " ")
			maxTime, err := time.ParseDuration(word + "s")
			if err != nil {
				t.Fatalf("curl ran with --max-time %q: %v", word, err)
			}
			text, err := os.ReadFile(curlStarted)
			nanoseconds, parseErr := strconv.ParseInt(strings.TrimSpace(string(text)), 10, 64)
			if err != nil || parseErr != nil {
				t.Fatalf("the stand-in curl wrote %q as its start (%v, %v), want the nanoseconds `date +%%s%%N` writes", text, err, parseErr)
			}
			atStop, atCurl := deadline.Sub(read.passedAt)-curlMargin, deadline.Sub(time.Unix(0, nanoseconds))-curlMargin
			if maxTime < curlLeast || maxTime > atStop+maxTimeRounding || maxTime < atCurl-maxTimeRounding {
				t.Errorf("curl ran with --max-time %s, want at least %s, at most the %s the caller's deadline had left less %s when gh was stopped, and at least the %s it had left less %s when curl started",
					maxTime, curlLeast, atStop, curlMargin, atCurl, curlMargin)
			}
		})
	}
}

const maxTimeRounding = 50 * time.Millisecond

func TestTransportBoundRefusesAGhThatHeardGitHub(t *testing.T) {
	t.Parallel()
	heard := filepath.Join(t.TempDir(), "heard")
	rig := newTransportRig(t, "printf 'HTTP/2.0 200 OK\\r\\n'\n: >"+shQuote(heard)+"\nexec sleep 86400\n", noGraphQL, curlAnswers("private"), answersTheRefs)
	ctx := bound(t)
	read := readWhole(t, rig, heard, "the stand-in gh's status line", func() (Visibility, error) { return rig.guard.Visibility(ctx, theRepo) })
	if read.err == nil {
		t.Fatalf("read %q, want the call refused", read.visibility)
	}
	if ended := ctx.Err(); ended != nil {
		t.Errorf("the caller's context had ended (%v) when the read answered, want gh stopped by the guard's own bound before it", ended)
	}
	stopBound(t, read.err)
	if _, graphql, curl, git := rig.runs(t); curl != 0 || graphql != 0 || git != 0 {
		t.Errorf("curl ran %d times, GraphQL %d and git %d, want none", curl, graphql, git)
	}
}

const ghUpdateNotice = "A new release of gh is available: 2.98.0 → 2.99.0"

func TestARefusalAfterAShortenedBoundsStopSaysGitHubAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before string
	}{
		{name: "gh printed GitHub's status line first"},
		{name: "gh printed a line of its own before GitHub's status line", before: printsToStderr(ghUpdateNotice)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, visibility, err := readAfterAShortenedBoundsStop(t, tc.before, curlTimesOut, cannotConnect)
			if err == nil {
				t.Fatalf("read %q, want the call refused", visibility)
			}
			t.Logf("the refusal: %s", err)
			for _, want := range []string{
				"gh's read was stopped by its bound after GitHub answered (HTTP/2.0 200 OK): gh ran ",
				"curl could not reach GitHub: exit 28: curl: (28) SSL connection timeout",
				"git ls-remote could not answer",
				"Could not resolve host",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not say %q", err, want)
				}
			}
			if unreached := "gh could not reach GitHub"; strings.Contains(err.Error(), unreached) {
				t.Errorf("the failure %q says %q, but GitHub answered gh", err, unreached)
			}
			if notice := "answered (A new release"; strings.Contains(err.Error(), notice) {
				t.Errorf("the failure %q quotes gh's own line as GitHub's answer (%q)", err, notice)
			}
			if _, _, curl, git := rig.runs(t); curl != 1 || git != 1 {
				t.Errorf("curl ran %d times and git %d, want each once", curl, git)
			}
		})
	}
}

func TestTransportFailureWithNoTimeLeftForCurlRefuses(t *testing.T) {
	t.Parallel()
	rig := newTransportRig(t, ghTLSTimeout, noGraphQL, curlAnswers("private"), answersTheRefs)
	deadline, cancel := context.WithTimeout(context.Background(), time.Second)
	t.Cleanup(cancel)
	visibility, err := rig.guard.Visibility(&deadlineOnceStarted{Context: deadline, done: make(chan struct{})}, theRepo)
	if err == nil {
		t.Fatalf("read %q, want the call refused", visibility)
	}
	for _, want := range []string{"gh could not reach GitHub", "TLS handshake timeout", "too little of the caller's bound is left for the read through curl"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure %q does not say %q", err, want)
		}
	}
	if _, graphql, curl, git := rig.runs(t); curl != 0 || graphql != 0 || git != 0 {
		t.Errorf("curl ran %d times, GraphQL %d and git %d, want none", curl, graphql, git)
	}
	if _, err := os.Stat(rig.credential); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("gh auth git-credential get was asked (%v), want no token read with no time left for curl", err)
	}
}

func TestTransportFailureSaysGhsLine(t *testing.T) {
	t.Parallel()
	line := `Get "https://api.github.com/repos/` + theRepo + `": net/http: TLS handshake timeout`
	unreached := ghTransportFailure(1, "", line+"\n", theRepo)
	if unreached == nil {
		t.Fatal("gh's TLS handshake timeout is no transport failure")
	}
	if want := "gh could not reach GitHub: " + line; unreached.Error() != want {
		t.Errorf("the failure says %q, want %q", unreached, want)
	}
}
