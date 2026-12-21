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

// The tests of the reads the guard makes when gh's REST read fails on its connection to GitHub
// (Guard.readWithoutGh): curl's REST read, then git's ls-remote.

// ghFailsOn is what gh 2.98.0 printed on standard error, exit 1, for a REST read of theRepo whose
// request failed with cause: Go's error for the request, naming its URL. Measured on 2026-11-18
// through a local proxy for a TLS handshake that never finished, a connection reset and a refused
// connection.
func ghFailsOn(cause string) string {
	return printsToStderr(`Get "https://api.github.com/repos/`+theRepo+`": `+cause) + "exit 1\n"
}

// ghTLSTimeout is gh's REST read failing as every gh call failed in the busy one-CPU pod.
var ghTLSTimeout = ghFailsOn("net/http: TLS handshake timeout")

// theToken is the token the stand-in `gh auth git-credential get` answers. Each invented token here
// says not-a-secret, which the shared leak check reads as no credential.
const theToken = "invented-token-not-a-secret"

// transportGh is a stand-in gh. Each REST read appends a line to reads and then does what rest
// says. The GraphQL read does what graphql says. `gh auth git-credential get` writes its request to
// credential and answers password, as `legion gh` answers from the bundle's hosts.yml.
func transportGh(reads, rest, graphql, credential, password string) string {
	return "if [ \"$1\" = auth ]; then\n" +
		"cat > " + shQuote(credential) + "\n" +
		"printf 'protocol=https\\nhost=github.com\\nusername=x-access-token\\npassword=%s\\n' " + shQuote(password) + "\nexit 0\nfi\n" +
		ghStandIn("echo read >> "+shQuote(reads)+"\n"+rest, graphql)
}

// noGraphQL is a GraphQL read that only records that it ran, to record, and fails.
func noGraphQL(record string) string {
	return "echo ran >> " + shQuote(record) + "\nexit 1\n"
}

// curlStandIn is a stand-in curl. It appends a line to record with its arguments and with the
// GH_TOKEN, GITHUB_TOKEN, SSLKEYLOGFILE, proxies and trust stores it was given (readCalls reads
// it), writes its standard input to stdin, and then does what then says.
func curlStandIn(record, stdin, then string) string {
	return `printf 'argv=%s\tghtoken=%s\tgithubtoken=%s\tsslkeylog=%s\thttpsproxy=%s\thttpsproxylower=%s\thttpproxy=%s\thttpproxylower=%s\tallproxy=%s\tallproxylower=%s\tnoproxy=%s\tnoproxylower=%s\tcertfile=%s\tcertdir=%s\tcabundle=%s\n' "$*" "${GH_TOKEN-unset}" "${GITHUB_TOKEN-unset}" "${SSLKEYLOGFILE-unset}" ` +
		`"${HTTPS_PROXY-unset}" "${https_proxy-unset}" "${HTTP_PROXY-unset}" "${http_proxy-unset}" "${ALL_PROXY-unset}" "${all_proxy-unset}" "${NO_PROXY-unset}" "${no_proxy-unset}" "${SSL_CERT_FILE-unset}" "${SSL_CERT_DIR-unset}" "${CURL_CA_BUNDLE-unset}" >> ` +
		shQuote(record) + "\n" + "cat > " + shQuote(stdin) + "\n" + then
}

// curlPrints is a curl that prints a response as `curl --include` prints one (printsResponse) and
// exits 0, which curl does whatever the status.
func curlPrints(status string, headers []string, body string) string {
	return printsResponse(status, headers, body) + "exit 0\n"
}

// curlAnswers is a curl to which GitHub answered 200 with visibility as theRepo's visibility.
func curlAnswers(visibility string) string {
	return curlPrints("HTTP/2 200", []string{"content-type: application/json; charset=utf-8", "x-ratelimit-remaining: 4999"},
		`{"full_name":"`+theRepo+`","visibility":"`+visibility+`"}`)
}

// curlRateLimited is a curl to which GitHub answered as it answers once the installation's core
// limit is spent: 403, X-RateLimit-Remaining 0 and the reset.
var curlRateLimited = curlPrints("HTTP/2 403", []string{"content-type: application/json; charset=utf-8",
	"x-ratelimit-limit: 15000", "x-ratelimit-remaining: 0", "x-ratelimit-reset: 1794636000", "x-ratelimit-resource: core"},
	`{"message":"API rate limit exceeded for installation ID 1.","status":"403"}`)

// curlNotFound is a curl to which GitHub answered 404.
var curlNotFound = curlPrints("HTTP/2 404", []string{"content-type: application/json; charset=utf-8"},
	`{"message":"Not Found","documentation_url":"https://docs.github.com/rest/repos/repos#get-a-repository","status":"404"}`)

// curlTimesOut is a curl whose TLS handshake did not finish within its --max-time.
var curlTimesOut = printsToStderr("curl: (28) SSL connection timeout") + "exit 28\n"

// curlHeardThenFailed is a curl that heard GitHub's status line and headers and then lost the
// connection while it received the body: exit 56, which is also an exit of a curl that heard
// nothing (curlTransportExits).
var curlHeardThenFailed = printsResponse("HTTP/2 200", []string{"content-type: application/json; charset=utf-8"}, `{"full_name":"`) +
	printsToStderr("curl: (56) Recv failure: Connection reset by peer") + "exit 56\n"

// transportRig is one guard whose gh, curl and git are stand-ins, the directory they are in, the
// files they record to, and the sources the guard reported.
type transportRig struct {
	guard                           *Guard
	sources                         []VisibilitySource
	bin                             string
	reads, graphql, credential, git string
	curl, curlStdin                 string
}

// newTransportRig is a transportRig whose gh REST read does what rest says, whose GraphQL read
// what graphql says (given the file it records to), whose curl what curl says, and whose git what
// git says, with extra on top of the guard's environment.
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
	// The guard's curl is the stand-in, where the guard would otherwise run curlProgram.
	rig.guard.curl = filepath.Join(bin, "curl")
	return rig
}

// runs is how many times each stand-in ran: gh's REST read, gh's GraphQL read, curl and git.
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

// kept is whether the guard kept any answer (public or private/internal) for theRepo.
func (r *transportRig) kept(t *testing.T) bool {
	t.Helper()
	return r.keptAt(t, r.guard.visibilityCachePath(theRepo)) || r.keptAt(t, r.guard.privateVisibilityCachePath(theRepo))
}

// When gh's REST read fails with `net/http: TLS handshake timeout`, the guard makes the same REST
// read through curl, with the token `gh auth git-credential get` answers for the repository, and
// makes no GraphQL read, which goes through gh too, unless curl meets a spent core limit. curl's
// public, private and internal are the answer, reported as rest-curl, and each is kept as gh's is
// (public in $XDG_STATE_HOME, private and internal in the role volume). A rate limit that curl
// meets goes on to the rate-limit reads, whose first is GraphQL's (here it answers). A curl that
// fails on its connection too sends the read on to ls-remote, whose refs read public and whose
// `could not read Username` at exit 128 refuses the call. Any other curl answer refuses the call
// with no ls-remote: GitHub's 404, which the refusal tells as GitHub's
// answer for the repository, and a curl that heard GitHub's status line and then lost its
// connection among them.
func TestVisibilityAfterAGhTransportFailureIsReadThroughCurl(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		graphql func(record string) string
		curl    string
		git     string
		// want is the answer, empty where the call is refused, and source where it came from;
		// fails is what a refusal says; graphqlRuns and gitRuns how often each read ran.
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
			// A kept answer answers the next call inside its bound, which then needs no gh.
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

// Each of gh's transport failures (ghTransportFailures), in the line gh prints for it, sends the
// read on to curl. Every other failure of gh's REST read is refused, and runs neither curl, nor
// GraphQL, nor git: a GitHub error body (a 404, whose refusal tells it as GitHub's answer for the
// repository), a 403 that is not a rate limit, a malformed answer, a refusal by `legion gh`, a
// failed DNS lookup, and a transport failure's words beside a status line, beside another line,
// for another repository's URL or at exit 0.
func TestOnlyATransportFailureOfGhIsReadThroughCurl(t *testing.T) {
	t.Parallel()
	included := func(status string, body string, headers ...string) string {
		return printsResponse(status, append([]string{"Content-Type: application/json; charset=utf-8"}, headers...), body)
	}
	tlsLine := `Get "https://api.github.com/repos/` + theRepo + `": net/http: TLS handshake timeout`
	for _, tc := range []struct {
		name string
		rest string
		// transport is whether the read goes on to curl; fails what a refusal says.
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
			// `legion gh`'s refusal of an owner the bundle holds no directory for stays a refusal
			// that runs no curl and no git here: the rig's environment (fixtureenv.Isolated) names
			// no LEGION_GH_OWNERS_DIR, so Guard.unservedOwner does not read it as an unserved owner.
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

// The guard tells its caller the host of a TLS handshake timeout of gh's REST read and the event,
// the handshake timeout, in one call (Options.OnTLSTimeout), once, from gh's own line:
// api.github.com, whose read then goes on to curl as it does without the callback. No other
// failure of the read is told: another of gh's transport failures, which goes on to curl the same
// way, the TLS words beside GitHub's status line, which refuse the call, and a read that answers.
// A guard with no callback reads curl's answer too.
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

// The guard's own bound: where ghReadBound, the product's 8 s, which this package's tests do not
// stretch, stops gh's REST read before GitHub sent any answer (gh printed no status line, as the
// real gh prints none while its TLS handshake stalls), the guard tells its caller api.github.com
// and the guard's-bound event in one call (Options.OnTLSTimeout), once, and the read goes on to
// curl, as for gh's own line of a TLS handshake timeout. No other stop of the read is told. A bound
// the caller's deadline shortened, a deadline 8 s away less curlReserve's 5 s, stops a gh that
// printed nothing with the read going on to curl, since the stop is the caller's short bound and
// not the stall the record is for. The rest refuse the call: the guard's bound stopping a gh that
// printed GitHub's status line and then stalled, since GitHub answered; and the caller's own end,
// by a deadline of 2 s, which leaves less than curlReserve and so sets no bound of the guard's
// own, or by its cancel, since neither leaves a bound for another read. Each caller's end comes
// only once the stand-in gh has started, so it is a running gh the end stops on a loaded machine
// too.
func TestTheGuardTellsItsOwnBoundStoppingAGhReadThatHeardNothingAndNoOtherStop(t *testing.T) {
	t.Parallel()
	callersMinute := func(t *testing.T, _ string) context.Context { return bound(t) }
	for _, tc := range []struct {
		name string
		// rest is what the stand-in gh's REST read does once it has written the file it is handed,
		// and caller the caller's context, given that file.
		rest   string
		caller func(t *testing.T, started string) context.Context
		// told and events are what the guard tells; a call that is not refused reads curl's
		// private.
		told    []string
		events  []tlstimeout.Event
		refused bool
	}{
		{
			name: "the guard's bound, before GitHub sent anything", rest: "exec sleep 30\n", caller: callersMinute,
			told: []string{"api.github.com"}, events: []tlstimeout.Event{tlstimeout.GuardBound},
		},
		{name: "the guard's bound, after GitHub's status line", rest: "printf 'HTTP/2.0 200 OK\\r\\n'\nexec sleep 30\n", caller: callersMinute, refused: true},
		{
			name: "the guard's bound shortened by the caller's deadline", rest: "exec sleep 30\n",
			caller: func(t *testing.T, _ string) context.Context {
				ctx, cancel := context.WithTimeout(context.Background(), ghReadBound)
				t.Cleanup(cancel)
				return ctx
			},
		},
		{
			name: "the caller's deadline, shorter than curlReserve", rest: "exec sleep 30\n", refused: true,
			caller: func(t *testing.T, started string) context.Context {
				return deadlineOnceWritten(t, started, 2*time.Second)
			},
		},
		{name: "the caller's cancel", rest: "exec sleep 30\n", caller: cancelsOnceWritten, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			started := filepath.Join(t.TempDir(), "started")
			rig := newTransportRig(t, ": > "+shQuote(started)+"\n"+tc.rest, noGraphQL, curlAnswers("private"), answersTheRefs)
			var told []string
			var events []tlstimeout.Event
			rig.guard.opts.OnTLSTimeout = func(host string, event tlstimeout.Event) { told, events = append(told, host), append(events, event) }
			ctx := tc.caller(t, started)
			var visibility Visibility
			var err error
			answered(t, "the visibility read whose gh stalls", func() { visibility, err = rig.guard.Visibility(ctx, theRepo) })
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

// The curl read carries the token on its standard input, as the one header `--header @-` reads,
// and never in its argv or its environment. The token is the caller's GH_TOKEN, else its
// GITHUB_TOKEN, which gh would have sent, and else what `gh auth git-credential get` answers, which
// is asked only then. curl reads no .curlrc (-q first) and no netrc, takes https alone, reads no
// range or set in the URL (--globoff), so one read is one request, and asks GitHub's REST API for
// the repository with GitHub's media type. Of the caller's environment its proxy reaches it, so a
// host that reaches GitHub through one reaches it the same way, and no trust store and no TLS key
// log do: a proxy the caller names with a CA curl trusted would read the token's header, where
// with the system's own CAs it sees only a TLS tunnel.
func TestCurlCarriesTheTokenOnItsStandardInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		extra []string
		// token is the token curl must send; asked whether gh auth git-credential get is asked.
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

// Under `agent-secrets NAME -- git push`, whose NAME the secrets broker's airlock holds back, both
// HTTPS_PROXY and https_proxy name the airlock's proxy (TokenChildKeeps). The curl read of a gh
// directory's token keeps neither of them and no ALL_PROXY or all_proxy, which curl would fall
// back to, so it connects to GitHub directly. The curl read of the caller's own GH_TOKEN or
// GITHUB_TOKEN, the airlock's placeholder under `agent-secrets GH_TOKEN`, keeps the airlock's
// proxy, which alone swaps that placeholder for the real token, and the caller's ALL_PROXY as
// before. Each keeps the caller's NO_PROXY and no_proxy as they are, and none keeps a trust store.
// TestCurlCarriesTheTokenOnItsStandardInput is the case with no airlock, where each keeps the
// caller's HTTPS_PROXY and ALL_PROXY.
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

// A daemon run inside `agent-secrets NAME -- command` hands its roles gh directories whose token is
// the airlock's placeholder (cipheraddr.PlaceholderPrefix), which only the airlock swaps for the
// real token. Under HTTPS_PROXY and https_proxy that name the airlock, the curl read of such a
// token keeps both, the caller's ALL_PROXY and all_proxy, and SSL_CERT_FILE, the airlock's bundle,
// by which curl verifies the airlock, and sends the placeholder; it keeps no TLS key log and no
// token variable. Every other token (TokenChildKeeps): a directory's token that is no placeholder,
// and one that holds the prefix past its start, keep neither the airlock's proxy, nor ALL_PROXY,
// nor SSL_CERT_FILE, as the directory's row of
// TestTheCurlReadLeavesTheAirlocksProxyOutForADirectorysTokenAlone does; a placeholder under a
// proxy that is not the airlock keeps the caller's proxies and no trust store; and the caller's own
// GH_TOKEN, a placeholder too here, is no token of the visibility read (VisibilityTokenOf), which
// sends the directory's placeholder in its place, with the airlock's proxy and bundle.
// Each keeps NO_PROXY and no_proxy as they are.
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
	// proxies is curl's proxies, HTTPS_PROXY and https_proxy naming https, the caller's ALL_PROXY
	// and all_proxy, and its SSL_CERT_FILE, certfile.
	proxies := func(https, certfile string) map[string]string {
		return map[string]string{"httpsproxy": https, "httpsproxylower": https, "allproxy": "http://127.0.0.1:1", "allproxylower": "http://127.0.0.1:2", "certfile": certfile}
	}
	direct := map[string]string{"httpsproxy": "unset", "httpsproxylower": "unset", "allproxy": "unset", "allproxylower": "unset", "certfile": "unset"}
	for _, tc := range []struct {
		name string
		// proxy is what HTTPS_PROXY and https_proxy name; answer what gh auth git-credential get
		// answers, the directory's token; token the token curl must send.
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

// curlOnThePodsPath is a curl under `agent-secrets NAME -- git push` whose airlock cannot serve and
// whose airlock bundle verifies no GitHub certificate, as on a machine whose store lacks the
// airlock's roots: a read through an https proxy, the airlock in these rows, fails as curl fails on
// a proxy that drops its CONNECT, a read that names a trust store fails verifying GitHub, and only
// a read with neither, the pod's own path, does what then says.
func curlOnThePodsPath(then string) string {
	return `if [ -n "${HTTPS_PROXY-}${https_proxy-}" ]; then` + "\n" + printsToStderr("curl: (56) Proxy CONNECT aborted") + "exit 56\nfi\n" +
		`if [ -n "${SSL_CERT_FILE-}${SSL_CERT_DIR-}${CURL_CA_BUNDLE-}" ]; then` + "\n" +
		printsToStderr("curl: (60) SSL certificate problem: self-signed certificate in certificate chain") + "exit 60\nfi\n" + then
}

// Under `agent-secrets NAME=GH_TOKEN -- git push`, HTTPS_PROXY and https_proxy name the secrets
// broker's airlock, every trust-bundle variable names the airlock's bundle, and the caller's
// GH_TOKEN is the airlock's placeholder (cipheraddr.PlaceholderPrefix). gh's REST read fails on its
// connection, `EOF` as `legion gh`'s relay ends it, so the visibility is read through curl, which
// reaches GitHub on the pod's own path alone (curlOnThePodsPath).
//
// A caller's placeholder under the airlock is no token of the visibility read (VisibilityTokenOf):
// the read sends the token `gh auth git-credential get` answers, the pod's own, with no airlock
// proxy, no ALL_PROXY or all_proxy and no trust store, no token variable and no placeholder reach
// curl, and the read answers. So it does for a placeholder in GITHUB_TOKEN alone, and for one in
// GH_TOKEN beside a token in GITHUB_TOKEN, since gh sends GH_TOKEN first; HTTP_PROXY and
// http_proxy, which name no airlock, are kept. A caller's token that is no placeholder, in GH_TOKEN
// alone or beside a placeholder in GITHUB_TOKEN, is the token the read sends, with the airlock's
// proxy and no trust store, and that read fails here. Where the pod's path fails too the read is
// refused, and so is the push: the guard falls back to no caller's placeholder.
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
	// always is what curl gets on either path: the caller's NO_PROXY and no_proxy, no trust store
	// and no token variable.
	always := map[string]string{
		"noproxy": "localhost,.internal", "noproxylower": "localhost,.svc",
		"certfile": "unset", "certdir": "unset", "cabundle": "unset", "ghtoken": "unset", "githubtoken": "unset",
	}
	pods := map[string]string{"httpsproxy": "unset", "httpsproxylower": "unset"}
	caller := map[string]string{"httpsproxy": airlock, "httpsproxylower": airlock}
	for _, tc := range []struct {
		name  string
		extra []string
		// then is what curl does on the pod's path; token the token curl must send; asked whether
		// gh auth git-credential get is asked; refused whether the read is refused.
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

// The guard's fork-parent lookup (Guard.publicParentURL) takes TokenOf's answer, not
// VisibilityTokenOf's: under the airlock a caller's placeholder in GH_TOKEN is the token it sends,
// with the airlock's proxy and the caller's ALL_PROXY and no trust store, and `gh auth
// git-credential get` is not asked. GitHub answers that the destination is no fork, so there is no
// parent to read.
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

// A token that holds a line break, a carriage return included, is never sent: curl reads the
// header on its standard input a line at a time, so the break would put a header of the token's
// own on the request. The caller's GH_TOKEN or GITHUB_TOKEN, and the password `gh auth
// git-credential get` answers, are each refused, and the read goes on to ls-remote as it does for
// a read with no token. GitHub asks ls-remote for a credential here, so the call is refused, naming
// the line break and never the token.
func TestTransportTokenWithALineBreakIsNeverSent(t *testing.T) {
	t.Parallel()
	const injected = "X-Injected: not-a-secret"
	for _, tc := range []struct {
		name  string
		extra []string
		// password is what gh auth git-credential get answers; fails what the refusal says.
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

// With no curl at the guard's curlProgram, the read after gh's transport failure goes on to
// ls-remote, whose refs read public.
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

// The curl read runs the guard's own curl and never the first curl on the caller's PATH, which the
// caller put there and which would be handed the token on its standard input: a curl first on
// PATH, ahead of the stand-in's own directory, never runs, and the guard's curl answers.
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

// cancelsOnceWritten is a caller's context, within the test's minute, that the caller cancels once
// the stand-in program has written the file started names.
func cancelsOnceWritten(t *testing.T, started string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(bound(t))
	t.Cleanup(cancel)
	whenWritten(ctx, started, cancel)
	return ctx
}

// deadlineOnceWritten is a caller's context with a deadline d away, which ends at that deadline
// but not before the stand-in program has written the file started names (deadlineOnceStarted).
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

// A gh REST read that the caller's own bound stops is no transport failure: the call is refused
// at once, naming gh's stop, and neither curl nor git runs, since no bound is left for them. The
// caller cancels, or its deadline of 2 s, which leaves less than curlReserve and so sets no bound
// of the guard's own, comes first. Each caller's context ends only once the stand-in gh has
// started, so it is a running gh the end stops on a loaded machine too.
func TestTransportPathLeavesTheCallersStopAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// caller is the caller's context, given the file the stand-in gh writes before it hangs.
		caller func(t *testing.T, started string) context.Context
		// stop checks what the failure says of gh's stop.
		stop func(t *testing.T, err error)
	}{
		{
			name:   "the caller cancels",
			caller: cancelsOnceWritten,
			stop: func(t *testing.T, err error) {
				if want := "and was stopped by a cancel"; !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not say %q", err, want)
				}
			},
		},
		{
			name: "the caller's deadline comes first",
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
			var visibility Visibility
			var err error
			answered(t, "the visibility read whose gh never answers", func() { visibility, err = rig.guard.Visibility(ctx, theRepo) })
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

// A gh REST read that hangs, as gh did for about 42 s in the busy one-CPU pod, is stopped by the
// guard's own bound, which leaves the rest of the caller's bound to curl: curl answers private
// within the caller's bound, and gets what is left of it as its --max-time. The guard's bound is
// ghReadBound inside a caller's 15 s (the bound `legion gh` gives the shared check's own read),
// here shortened to 1 s; or the caller's deadline less curlReserve where that is sooner, here a
// deadline of 12 s and a reserve of 9 s, a bound of 3 s. In that case ghReadBound is a minute,
// longer than the caller's whole bound: only a reserve stops gh before the caller's deadline. The
// package's own 5 s reserve would also stop gh before that deadline, so a third case tells the
// guard's reserve from the package's: a deadline of 16 s and a reserve of 13 s, where a guard that
// ignored its reserve for the package's 5 s would bound gh at 11 s.
//
// The test reads each of these from what the guard did, never from how long the machine took to
// do it. The bound the guard chose is the one its stand-in deadline (heldGhRead) was made with,
// which the test passes once the stand-in gh has started, so the stop is a stop of a running gh.
// curl's --max-time is the caller's deadline less the moment the guard ran curl, less curlMargin
// (curlTime, said to a tenth of a second): the guard ran curl after the test passed the bound and
// before the curl stand-in wrote its start, so --max-time lies between what the deadline left at
// those two moments, each less curlMargin. A guard that read its curl time from its gh bound, or
// ran curl with no regard to the caller's deadline, fails it however fast or slow the machine is.
// What the call itself must do is the product's: answer inside the caller's deadline.
func TestTransportBoundStopsAHangingGhAndCurlAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// caller is the caller's bound; ghBound and reserve are ghReadBound and curlReserve for the
		// case.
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
			var visibility Visibility
			held := holdGhRead(rig.guard, func() (err error) {
				visibility, err = rig.guard.Visibility(ctx, theRepo)
				return err
			})
			gh := held.bound(t)
			if shortened := tc.caller - tc.reserve; shortened >= tc.ghBound {
				if gh.bound != tc.ghBound {
					t.Errorf("the guard bounded gh's REST read at %s, want its own %s", gh.bound, tc.ghBound)
				}
			} else if least := time.Until(deadline) - tc.reserve; gh.bound > shortened || gh.bound < least {
				t.Errorf("the guard bounded gh's REST read at %s, want the caller's deadline less the reserve: at most %s, and at least the %s that deadline less the reserve left when the bound was made", gh.bound, shortened, least)
			}
			held.written(t, started, "the stand-in gh's start")
			passedAt := time.Now()
			gh.pass(nil)
			err := held.answered(t, "the visibility read whose gh hangs")
			if answeredAt := time.Now(); !answeredAt.Before(deadline) {
				t.Errorf("the call answered %s after the caller's deadline, want within it", answeredAt.Sub(deadline).Round(time.Millisecond))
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
			leftAtPass, leftAtCurl := deadline.Sub(passedAt), deadline.Sub(startedAt(t, curlStarted))
			const tenth = 50 * time.Millisecond // curlTime says --max-time to a tenth of a second
			if maxTime < curlLeast || maxTime > leftAtPass-curlMargin+tenth || maxTime < leftAtCurl-curlMargin-tenth {
				t.Errorf("curl ran with --max-time %s, want at least %s, and between the %s and the %s the caller's deadline left when curl started and when the test passed gh's bound, each less %s",
					maxTime, curlLeast, leftAtCurl, leftAtPass, curlMargin)
			}
		})
	}
}

// startedAt is the moment a stand-in wrote to path as `date +%s%N` does, the nanoseconds since the
// Unix epoch.
func startedAt(t *testing.T, path string) time.Time {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the stand-in wrote no start: %v", err)
	}
	ns, err := strconv.ParseInt(strings.TrimSpace(string(content)), 10, 64)
	if err != nil {
		t.Fatalf("the stand-in's start %q is not `date +%%s%%N`: %v", content, err)
	}
	return time.Unix(0, ns)
}

// A gh REST read that heard GitHub's status line and then hung is no transport failure when the
// guard's own bound stops it: GitHub answered, so the call is refused as gh's stop, and neither
// curl nor git runs. That holds at ghReadBound itself, here 1 s inside the caller's minute: only
// at that bound is such a gh refused (ghStoppedByItsBound), so the test reads that the guard chose
// it. The bound is a stand-in deadline (heldGhRead) that the test passes once the stand-in gh has
// printed GitHub's status line and the mark after it, so the stop comes after the line however
// late a loaded machine starts gh, within the caller's minute.
func TestTransportBoundRefusesAGhThatHeardGitHub(t *testing.T) {
	t.Parallel()
	heard := filepath.Join(t.TempDir(), "heard")
	rig := newTransportRig(t, "printf 'HTTP/2.0 200 OK\\r\\n'\n: >"+shQuote(heard)+"\nexec sleep 86400\n", noGraphQL, curlAnswers("private"), answersTheRefs)
	rig.guard.ghReadBound = time.Second
	ctx := bound(t)
	var visibility Visibility
	held := holdGhRead(rig.guard, func() (err error) {
		visibility, err = rig.guard.Visibility(ctx, theRepo)
		return err
	})
	gh := held.bound(t)
	if gh.bound != rig.guard.ghReadBound {
		t.Errorf("the guard bounded gh's REST read at %s, want its own %s, which no deadline of the caller's minute shortens", spoken(gh.bound), spoken(rig.guard.ghReadBound))
	}
	held.written(t, heard, "GitHub's status line from the stand-in gh")
	gh.pass(nil)
	err := held.answered(t, "the visibility read whose gh heard GitHub and then hung")
	if err == nil {
		t.Fatalf("read %q, want the call refused", visibility)
	}
	stopBound(t, err)
	if ctx.Err() != nil {
		t.Errorf("the caller's minute ended (%v) before the guard answered, want gh stopped by the guard's own bound", ctx.Err())
	}
	if _, graphql, curl, git := rig.runs(t); curl != 0 || graphql != 0 || git != 0 {
		t.Errorf("curl ran %d times, GraphQL %d and git %d, want none", curl, graphql, git)
	}
}

// ghUpdateNotice is the line gh prints on standard error when a newer gh is out: a line of gh's
// own, which is no answer of GitHub's.
const ghUpdateNotice = "A new release of gh is available: 2.98.0 → 2.99.0"

// A bound the caller's deadline shortened that stops a gh after GitHub's status line reached it
// sends the read on to curl; where curl's TLS handshake then times out and ls-remote cannot
// resolve github.com, the call is refused within the caller's deadline. The refusal says that the
// bound stopped gh's read after GitHub answered, with GitHub's status line, and then what curl and
// ls-remote said; it never says that gh could not reach GitHub, which gh did. The status line is
// GitHub's whether gh printed it alone or printed a line of its own before it, here
// ghUpdateNotice on standard error, which the guard reads apart from gh's standard output, where
// GitHub's status line is: that line is never quoted as GitHub's answer. The guard's whole bound
// (ghReadBound) is a minute here, so only the caller's deadline less a reserve stops gh: a
// deadline of a minute and a reserve of 57 s, a bound of 3 s, which the test reads the guard
// chose. That bound is a stand-in deadline (heldGhRead) that the test passes once the stand-in gh
// has printed GitHub's status line and the mark after it, so the stop comes after the line
// however late a loaded machine starts gh, within the caller's minute; curl and git then each run
// once.
func TestARefusalAfterAShortenedBoundsStopSaysGitHubAnswered(t *testing.T) {
	t.Parallel()
	answers := "printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n'\n"
	for _, tc := range []struct {
		name string
		// before is what the stand-in gh's REST read does before GitHub's status line.
		before string
	}{
		{name: "gh printed GitHub's status line first"},
		{name: "gh printed a line of its own before GitHub's status line", before: printsToStderr(ghUpdateNotice)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			caller, reserve := time.Minute, 57*time.Second
			heard := filepath.Join(t.TempDir(), "heard")
			rig := newTransportRig(t, tc.before+answers+": >"+shQuote(heard)+"\nexec sleep 30\n", noGraphQL, curlTimesOut, cannotConnect)
			rig.guard.ghReadBound, rig.guard.curlReserve = time.Minute, reserve
			ctx, cancel := context.WithTimeout(context.Background(), caller)
			t.Cleanup(cancel)
			deadline, _ := ctx.Deadline()
			var visibility Visibility
			held := holdGhRead(rig.guard, func() (err error) {
				visibility, err = rig.guard.Visibility(ctx, theRepo)
				return err
			})
			gh := held.bound(t)
			if most, least := caller-reserve, time.Until(deadline)-reserve; gh.bound > most || gh.bound < least {
				t.Errorf("the guard bounded gh's REST read at %s, want the caller's deadline less the reserve: at most %s, and at least the %s that deadline less the reserve left when the bound was made", gh.bound, most, least)
			}
			held.written(t, heard, "GitHub's status line from the stand-in gh")
			gh.pass(nil)
			err := held.answered(t, "the visibility read whose gh heard GitHub and then hung")
			if answeredAt := time.Now(); !answeredAt.Before(deadline) {
				t.Errorf("the call answered %s after the caller's deadline, want within it", answeredAt.Sub(deadline).Round(time.Millisecond))
			}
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

// Where less than curlLeast of the caller's bound is left after gh's transport failure, the call
// is refused as it was before the reads after gh existed, naming gh's failure, and neither the
// token read, nor curl, nor git runs. The caller's deadline is 1 s away, and its context does not
// end before the guard answers, so the refusal is the guard's own and not a stop.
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

// ghTransportFailure names the failure in gh's own line on standard error, with the repository as
// it was written.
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
