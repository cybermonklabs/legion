package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// stateReadPaths is every route the read authorization guards: the whole state, its observed view
// (Dispatch's read) and one issue's record (a role's read_record).
var stateReadPaths = []string{"/legion/v1/state", "/legion/v1/state?view=observed", "/legion/v1/issues/LEGION-208/record"}

// testStateToken is the read-only bearer a daemon of these tests gives Dispatch's whole read.
const testStateToken = "state-reader-bearer-for-tests"

// countedSource is a state source that counts its reads, so a refusal is shown to come before the
// state is read at all.
type countedSource struct {
	fakeSource
	reads *atomic.Int32
}

func (c countedSource) State(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
	c.reads.Add(1)
	return c.fakeSource.State(ctx, tx)
}

func (c countedSource) ObservedState(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
	c.reads.Add(1)
	return c.fakeSource.ObservedState(ctx, tx)
}

// stateReadServer is a daemon of project testProject whose operator bearer is testOperatorToken
// and whose read-only bearer is stateToken ("" for none), answering a state that records one
// issue, and the counter of its state reads.
func stateReadServer(stateToken string, opts Options) (http.Handler, *atomic.Int32) {
	reads := &atomic.Int32{}
	state := State{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208"}}}
	base := stateOptions(state, nil)
	base.State = countedSource{fakeSource: fakeSource{state: state, observed: state}, reads: reads}
	base.Project, base.DispatchProject = testProject, testDispatchProject
	base.OperatorToken, base.StateToken = testOperatorToken, stateToken
	base.Supervisor, base.Controller, base.BootTokens = opts.Supervisor, opts.Controller, opts.BootTokens
	return NewServer("127.0.0.1", 0, base).Handler, reads
}

// readState is a GET of path on handler with header.
func readState(handler http.Handler, path string, header http.Header) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	for name, values := range header {
		request.Header[name] = values
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// readerHeader is the Authorization header of token, beside a Legion-Claim naming claim where it
// is set.
func readerHeader(token string, claim claim.Token) http.Header {
	header := http.Header{"Authorization": {"Bearer " + token}}
	if claim != "" {
		header.Set(stateClaimHeader, string(claim))
	}
	return header
}

// operatorRead is a GET of target carrying the operator's bearer (testOperatorToken), as `legion
// state` asks: what a test of the state's shape asks with, since every state read presents a
// credential (stateReader) and the shape is the same for every credential.
func operatorRead(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return request
}

// Contract entry 20261130025255: the state, its observed view and an issue's record answer
// no caller that presents no credential of this daemon, and the state is not read for one. The
// daemon's own operator bearer and its read-only bearer are the controls: with the authorization
// taken out every row reads 200, and with a check that refused everyone the controls would fail.
func TestStateReadsRefuseACallerWithoutACredentialOfThisDaemon(t *testing.T) {
	for _, path := range stateReadPaths {
		t.Run(path, func(t *testing.T) {
			handler, reads := stateReadServer(testStateToken, Options{})
			for _, tc := range []struct {
				name   string
				header http.Header
				want   int
			}{
				{"no credential", nil, http.StatusForbidden},
				// A plugin of the release before states its own contract and sends no credential: the
				// contract it states chooses the shape it would be served and never whether it is.
				{"a plugin of the contract before this entry, with no credential", http.Header{pluginContractHeader: {strconv.Itoa(entryNumber(stateReadCredentialContract) - 1)}}, http.StatusForbidden},
				{"an empty bearer", http.Header{"Authorization": {"Bearer "}}, http.StatusForbidden},
				{"the operator token without its scheme", http.Header{"Authorization": {testOperatorToken}}, http.StatusForbidden},
				{"another project's operator bearer", readerHeader("operator-bearer-of-another-project", ""), http.StatusForbidden},
				{"another project's read-only bearer", readerHeader("state-reader-bearer-of-another-project", ""), http.StatusForbidden},
				{"another project's controller", readerHeader("a-controller-secret", claim.ControllerToken("other")), http.StatusForbidden},
				{"another project's claim", readerHeader("a-claim-secret", "legion-other-other-1-planner"), http.StatusForbidden},
				{"the operator bearer named as a claim's secret", readerHeader(testOperatorToken, "legion-legion-legion-208-planner"), http.StatusForbidden},
				{"the read-only bearer named as the controller's secret", readerHeader(testStateToken, claim.ControllerToken(testProject)), http.StatusForbidden},
			} {
				before := reads.Load()
				got := readState(handler, path, tc.header)
				if got.Code != tc.want {
					t.Errorf("%s: GET %s = %d, want %d: %s", tc.name, path, got.Code, tc.want, got.Body)
				}
				if after := reads.Load(); after != before {
					t.Errorf("%s: GET %s read the state %d times, want none before the refusal", tc.name, path, after-before)
				}
			}
			for name, header := range map[string]http.Header{
				"the operator bearer":  readerHeader(testOperatorToken, ""),
				"the read-only bearer": readerHeader(testStateToken, ""),
			} {
				if got := readState(handler, path, header); got.Code != http.StatusOK {
					t.Errorf("%s: GET %s = %d, want 200: %s", name, path, got.Code, got.Body)
				}
			}
		})
	}
}

// A daemon that names no read-only bearer admits no service reader, an empty one included, and the
// read-only bearer opens no operator route.
func TestTheReadOnlyBearerOpensNothingElse(t *testing.T) {
	unset, reads := stateReadServer("", Options{})
	for _, path := range stateReadPaths {
		for _, header := range []http.Header{{"Authorization": {"Bearer "}}, readerHeader(testStateToken, "")} {
			if got := readState(unset, path, header); got.Code != http.StatusForbidden {
				t.Errorf("GET %s with %q on a daemon with no read-only bearer = %d, want 403", path, header.Get("Authorization"), got.Code)
			}
		}
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the state was read %d times for refused callers, want none", n)
	}
	set, _ := stateReadServer(testStateToken, Options{})
	if got := readState(set, "/legion/v1/operator/claims", readerHeader(testStateToken, "")); got.Code != http.StatusForbidden {
		t.Errorf("GET /legion/v1/operator/claims with the read-only bearer = %d, want 403: %s", got.Code, got.Body)
	}
}

// R2: an agent reads the state and records with the secret its registration was issued, named by
// its claim, and the controller with its own. A secret a later registration replaced, and a secret
// presented under a claim it was not issued for, are refused.
func TestStateReadsAdmitARegisteredClaimAndTheController(t *testing.T) {
	h := newHarness(t)
	planner, boot := h.launch("LEGION-208", claim.RolePlanner)
	registered := h.registered(boot, "ses_planner")
	if registered.ClaimToken != planner {
		t.Fatalf("registered claim %s, want %s", registered.ClaimToken, planner)
	}
	controller := h.registeredController(h.mintedSecret(), "ses_controller")
	handler, _ := stateReadServer(testStateToken, Options{Supervisor: h.supervisor, Controller: h.store, BootTokens: h.tokens})

	for _, path := range stateReadPaths {
		for name, header := range map[string]http.Header{
			"the planner":    readerHeader(registered.Secret, planner),
			"the controller": readerHeader(controller.Secret, controller.ClaimToken),
		} {
			if got := readState(handler, path, header); got.Code != http.StatusOK {
				t.Errorf("%s: GET %s = %d, want 200: %s", name, path, got.Code, got.Body)
			}
		}
		for name, header := range map[string]http.Header{
			"the planner's secret without its claim":             readerHeader(registered.Secret, ""),
			"the planner's secret as the controller's":           readerHeader(registered.Secret, controller.ClaimToken),
			"the controller's secret as the planner's":           readerHeader(controller.Secret, planner),
			"the planner's claim with a secret it was not given": readerHeader("not-the-planner-secret", planner),
		} {
			if got := readState(handler, path, header); got.Code != http.StatusForbidden {
				t.Errorf("%s: GET %s = %d, want 403: %s", name, path, got.Code, got.Body)
			}
		}
	}

	// The planner's process is launched again and its session registers again, which issues it a
	// new secret: the first one is revoked.
	h.registered(h.relaunch(planner), "ses_planner")
	// The controller registers again: its first secret is revoked.
	h.registeredController(h.mintedSecret(), "ses_controller_again")
	for _, path := range stateReadPaths {
		for name, header := range map[string]http.Header{
			"the planner's replaced secret":    readerHeader(registered.Secret, planner),
			"the controller's replaced secret": readerHeader(controller.Secret, controller.ClaimToken),
		} {
			if got := readState(handler, path, header); got.Code != http.StatusForbidden {
				t.Errorf("%s: GET %s = %d, want 403: %s", name, path, got.Code, got.Body)
			}
		}
	}
}

// The records of an issue's pods that no path could read are read under the state's read policy
// (GET /legion/v1/issues/pod-release-records, contract entry 20261207043452), and the state's issue
// carries the same records (Issue.PodReleaseRecords): the route answers the credentials the state
// answers and refuses every other caller 403. The state's own readers are the controls: the
// operator's bearer, the read-only bearer, a registered role's secret with its claim, and the
// controller's.
func TestPodReleaseRecordsAnswerOnlyAStateReader(t *testing.T) {
	h := newHarness(t)
	planner, boot := h.launch("LEGION-208", claim.RolePlanner)
	registered := h.registered(boot, "ses_planner")
	controller := h.registeredController(h.mintedSecret(), "ses_controller")
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, StateToken: testStateToken, Controller: h.store,
		Log:  slog.New(slog.NewTextHandler(h.serverLog, nil)),
		Pool: h.store.Pool(), Record: record.NewStore(), PodReleases: h.store, IssuePods: h.runtime,
	})
	const path = "/legion/v1/issues/pod-release-records?issue=LEGION-208"
	for name, header := range map[string]http.Header{
		"no credential":                          nil,
		"an empty bearer":                        {"Authorization": {"Bearer "}},
		"another project's operator bearer":      readerHeader("operator-bearer-of-another-project", ""),
		"another project's read-only bearer":     readerHeader("state-reader-bearer-of-another-project", ""),
		"another project's controller":           readerHeader("a-controller-secret", claim.ControllerToken("other")),
		"another project's claim":                readerHeader("a-claim-secret", "legion-other-other-1-planner"),
		"the planner's secret without its claim": readerHeader(registered.Secret, ""),
	} {
		got := h.request(http.MethodGet, path, nil, header)
		if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "Invalid state read credential") {
			t.Errorf("%s: GET %s = %d %s, want 403 Invalid state read credential", name, path, got.Code, got.Body)
		}
	}
	for name, header := range map[string]http.Header{
		"the operator bearer":  readerHeader(testOperatorToken, ""),
		"the read-only bearer": readerHeader(testStateToken, ""),
		"the planner":          readerHeader(registered.Secret, planner),
		"the controller":       readerHeader(controller.Secret, controller.ClaimToken),
	} {
		if got := h.request(http.MethodGet, path, nil, header); got.Code != http.StatusOK {
			t.Errorf("%s: GET %s = %d, want 200: %s", name, path, got.Code, got.Body)
		}
	}
}

// heldMint is a controller store whose capability mint, which POST /legion/v1/controller/secret
// makes under controllerMu, waits until release closes; entered closes once a mint is waiting.
type heldMint struct {
	ControllerStore
	entered, release chan struct{}
}

func (m heldMint) MintControllerThen(ctx context.Context, project string, capabilityHash []byte, onCommit func(generation uint64)) (uint64, error) {
	close(m.entered)
	<-m.release
	return m.ControllerStore.MintControllerThen(ctx, project, capabilityHash, onCommit)
}

// The controller's token can be derived (claim.ControllerToken), so any caller that reaches the
// port can name it in Legion-Claim with a bearer of its own choosing. Such a read must not wait on
// controllerMu, the lock the controller's mint, registration and grant take: the read compares
// the presented secret against the controller's record without it, so a stream of such reads
// holds back no mint, and a mint in flight holds back no read. Here a mint waits under the lock,
// and a guessed bearer under the controller's token is refused at once, and the controller's own
// secret admitted at once, both while the mint still waits.
func TestAControllerStateReadTakesNoControllerLock(t *testing.T) {
	h := newHarness(t)
	controller := h.registeredController(h.mintedSecret(), "ses_controller")
	held := heldMint{ControllerStore: h.store, entered: make(chan struct{}), release: make(chan struct{})}
	handler, _ := stateReadServer(testStateToken, Options{Supervisor: h.supervisor, Controller: held, BootTokens: h.tokens})

	minted := make(chan int, 1)
	go func() {
		request := httptest.NewRequest(http.MethodPost, "/legion/v1/controller/secret",
			strings.NewReader(`{"pluginContract":`+strconv.Itoa(DaemonAPIVersion())+`}`))
		request.Header.Set("Authorization", "Bearer "+testOperatorToken)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		minted <- recorder.Code
	}()
	select {
	case <-held.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the controller secret's mint never started")
	}
	t.Cleanup(func() {
		close(held.release)
		if code := testwait.Receive(t, "the held mint's answer", minted); code != http.StatusOK {
			t.Errorf("the held mint answered %d once released, want 200", code)
		}
	})

	for _, tc := range []struct {
		name   string
		header http.Header
		want   int
	}{
		{"a guessed bearer under the controller's token", readerHeader("a-guessed-bearer", controller.ClaimToken), http.StatusForbidden},
		{"the controller's own secret", readerHeader(controller.Secret, controller.ClaimToken), http.StatusOK},
	} {
		answered := make(chan int, 1)
		go func() { answered <- readState(handler, "/legion/v1/state", tc.header).Code }()
		select {
		case got := <-answered:
			if got != tc.want {
				t.Errorf("%s while a mint holds controllerMu: GET /legion/v1/state = %d, want %d", tc.name, got, tc.want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: GET /legion/v1/state did not answer within 5s while a mint held controllerMu", tc.name)
		}
	}
}
