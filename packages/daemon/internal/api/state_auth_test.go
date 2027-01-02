package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var stateReadPaths = []string{"/legion/v1/state", "/legion/v1/state?view=observed", "/legion/v1/issues/LEGION-208/record"}

const testStateToken = "state-reader-bearer-for-tests"

type countedSource struct {
	fakeSource
	reads *atomic.Int32
}

func (c countedSource) State(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
	c.reads.Add(1)
	return c.fakeSource.State(ctx, tx)
}

func (c countedSource) ObservedState(ctx context.Context, tx pgx.Tx) (State, error) {
	c.reads.Add(1)
	return c.fakeSource.ObservedState(ctx, tx)
}

func stateReadServer(stateToken string, opts Options) (http.Handler, *atomic.Int32) {
	reads := &atomic.Int32{}
	state := State{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208"}}}
	base := stateOptions(state, nil)
	base.State = countedSource{fakeSource: fakeSource{state: state, observed: state}, reads: reads}
	base.Project, base.DispatchProject = testProject, testDispatchProject
	base.OperatorToken, base.StateToken = testOperatorToken, stateToken
	base.Supervisor, base.Controller, base.BootTokens = opts.Supervisor, opts.Controller, opts.BootTokens
	base.ControllerLaunched = opts.ControllerLaunched
	return NewServer("127.0.0.1", 0, base).Handler, reads
}

func readState(handler http.Handler, path string, header http.Header) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	for name, values := range header {
		request.Header[name] = values
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func readerHeader(token string, claim claim.Token) http.Header {
	header := http.Header{"Authorization": {"Bearer " + token}}
	if claim != "" {
		header.Set("Legion-Claim", string(claim))
	}
	return header
}

func operatorRead(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	return request
}

func TestStateReadsRefuseACallerWithoutACredentialOfThisDaemon(t *testing.T) {
	t.Parallel()
	for _, path := range stateReadPaths {
		t.Run(path, func(t *testing.T) {
			handler, reads := stateReadServer(testStateToken, Options{})
			for _, tc := range []struct {
				name   string
				header http.Header
				want   int
			}{
				{"no credential", nil, http.StatusForbidden},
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

func TestTheReadOnlyBearerOpensNothingElse(t *testing.T) {
	t.Parallel()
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

func TestStateReadsAdmitARegisteredClaimAndTheController(t *testing.T) {
	t.Parallel()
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

	h.registered(h.relaunch(planner), "ses_planner")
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

// The commands of the controller have the secret that it was started with, and not the one of its registration.
func TestStateReadsAdmitTheSecretThatThePresentControllerWasStartedWith(t *testing.T) {
	t.Parallel()
	project := claim.ControllerToken(testProject)
	for _, tc := range []struct {
		name     string
		launched bool
		start    func(h *harness, before string) string
	}{
		{"a person starts the controller", false, func(h *harness, _ string) string { return h.mintedSecret() }},
		{"the daemon launches the controller", true, func(h *harness, before string) string {
			if before != "" {
				h.relaunch(project)
				return h.bootToken(project)
			}
			_, boot := h.launchController()
			return boot
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newControllerHarness(t, tc.launched)
			first := tc.start(h, "")
			h.registeredController(first, "ses_first")
			agent, worker := h.launch("LEGION-208", claim.RoleImplementer)
			h.ready(agent, "ses_worker", 1)
			handler, _ := stateReadServer(testStateToken, Options{Supervisor: h.supervisor, Controller: h.store, BootTokens: h.tokens, ControllerLaunched: tc.launched})
			reads := func(when string, token claim.Token, secret string, want int) {
				t.Helper()
				for _, path := range stateReadPaths {
					if got := readState(handler, path, readerHeader(secret, token)); got.Code != want {
						t.Errorf("%s: GET %s = %d, want %d: %s", when, path, got.Code, want, got.Body)
					}
				}
			}

			reads("the present controller", project, first, http.StatusOK)
			reads("the controller's secret as a worker's", agent, first, http.StatusForbidden)
			reads("the controller's secret without its claim", "", first, http.StatusForbidden)
			reads("a worker's boot token as the controller's", project, worker, http.StatusForbidden)

			second := tc.start(h, first)
			reads("the controller that a later start replaced", project, first, http.StatusForbidden)
			h.registeredController(second, "ses_first")
			reads("the later controller", project, second, http.StatusOK)
		})
	}
}

type heldMint struct {
	ControllerStore
	entered, release chan struct{}
}

func (m heldMint) MintControllerThen(ctx context.Context, project string, capabilityHash []byte, onCommit func(generation uint64)) (uint64, error) {
	close(m.entered)
	<-m.release
	return m.ControllerStore.MintControllerThen(ctx, project, capabilityHash, onCommit)
}

func TestAControllerStateReadTakesNoControllerLock(t *testing.T) {
	t.Parallel()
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
	testwait.Receive(t, "the controller secret's mint to start", held.entered)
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
		if got := testwait.Receive(t, tc.name+"'s GET /legion/v1/state to answer while a mint holds controllerMu", answered); got != tc.want {
			t.Errorf("%s while a mint holds controllerMu: GET /legion/v1/state = %d, want %d", tc.name, got, tc.want)
		}
	}
}
