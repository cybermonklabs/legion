//go:build e2e

package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Not parallel: fixtureenv.Live restores the process environment.
func TestResumedArchitectReadsTheParkedDecisionLive(t *testing.T) {
	fixtureenv.Live(t)
	omp := os.Getenv(liveOmpPathEnv)
	if !filepath.IsAbs(omp) {
		t.Fatalf("%s must name the pinned Oh My Pi executable by absolute path", liveOmpPathEnv)
	}
	root, work := proofCheckoutRoot(t), t.TempDir()
	legion := buildProofLegion(t, root, work)
	home, profile := filepath.Join(work, "home"), "parked-architect"
	installProofPlugins(t, root, work, home, profile, omp)
	model := standinModel("parked")
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(agent, "config.yml"), "enabledModels:\n  - "+model+"\nstartup:\n  setupWizard: false\n")
	overlay := filepath.Join(work, "role.yml")
	writeRoleOverlay(t, overlay, model)

	for _, status := range []string{"backlog", "icebox"} {
		for _, kind := range []parkedDecisionKind{parkedRootAnswer, parkedTreeAnswer, parkedPrimaryApproval} {
			t.Run(status+"/"+string(kind), func(t *testing.T) {
				p := newParkedDecisionCase(t, status, kind)
				front, reads := parkedArchitectDispatch(t, p)
				turn := newParkedArchitectTurn(t)
				defer turn.release()
				writeProofFile(t, filepath.Join(agent, "models.yml"), "providers:\n"+standinProviderEntry("parked", turn.url, true))
				r := p.r
				rt := newLocalRuntime(t, r.cfg.StateDir, legion, omp, home, profile)
				rt.daemonURL, rt.envoyURL, rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
				rt.dispatchURL = front
				rt.environment = sharedScratchBroker().withDaemonIdentity([]string{"DISPATCH_TOKEN_BROKER=1"})
				rt.overlays = func(claim.Token) []string { return []string{overlay} }
				rt.standsIn = func(token claim.Token) bool { return token != p.architect }
				r.tune = func(o *overrides) {
					live := rt.daemonOverrides(rt)
					o.runtime, o.paneLegion, o.clock = live.runtime, live.paneLegion, live.clock
				}

				p.save()
				launches := func() int { return len(rt.LaunchesOf(p.architect)) }
				task := p.restart(launches, func() storedTask {
					testwait.Eventually(t, "the daemon to start "+p.root.Key+"'s real architect", func() bool { return launches() > 0 })
					return r.heldStartTask(p.root.Key)
				})
				input := testwait.Until(t, "the architect's first model request", func() (string, bool) {
					select {
					case input := <-turn.first:
						return input, true
					default:
						return "", false
					}
				})
				p.checkFirstTask(input)
				if !strings.Contains(input, task) {
					t.Fatalf("the architect's first model request did not contain its daemon delivery %q: %q", task, input)
				}
				session := ""
				for _, held := range r.d.claims() {
					if held.Token == p.architect {
						session = held.Session
					}
				}
				if session == "" {
					t.Fatalf("architect %s reached the model with no registered session", p.architect)
				}
				turn.path = p.decisionPath()
				turn.release()
				result := testwait.Until(t, "the architect's first turn to return its Dispatch tool result to the model", func() (parkedArchitectResult, bool) {
					select {
					case result := <-turn.result:
						return result, true
					default:
						return parkedArchitectResult{}, false
					}
				})
				p.requireSavedDecision()
				p.requireOneLaunch(launches())
				p.checkCopies()
				if result.failed {
					t.Fatalf("the architect's Dispatch tool failed in session %s: %s", session, result.text)
				}
				if err := p.checkDecision([]byte(result.text)); err != nil {
					t.Fatalf("the architect's first turn did not read the saved Dispatch decision: %v", err)
				}
				if got := reads(); !slices.Contains(got, parkedArchitectRead{p.decisionPath(), session}) {
					t.Fatalf("Dispatch served reads %+v; want a successful %s read with architect session %s", got, p.decisionPath(), session)
				}
				t.Logf("architect session %s read %s during its first turn", session, p.decisionPath())
			})
		}
	}
}

type parkedArchitectRead struct {
	path, session string
}

func parkedArchitectDispatch(t *testing.T, p *parkedDecisionCase) (string, func() []parkedArchitectRead) {
	t.Helper()
	var mu sync.Mutex
	var reads []parkedArchitectRead
	broker := sharedScratchBroker()
	proxy := reportReverseProxy(t, p.r.baseURL)
	proxy.ModifyResponse = func(response *http.Response) error {
		req := response.Request
		if req.Method == http.MethodGet && response.StatusCode == http.StatusOK {
			if caller, ok := broker.presented(req); ok {
				mu.Lock()
				reads = append(reads, parkedArchitectRead{req.URL.Path, caller.Session})
				mu.Unlock()
			}
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	p.r.scratch.acceptProofsAt(front.URL)
	return front.URL, func() []parkedArchitectRead {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reads)
	}
}

type parkedArchitectResult struct {
	text   string
	failed bool
}

type parkedArchitectTurn struct {
	url, path string
	first     chan string
	result    chan parkedArchitectResult
	release   func()
}

func newParkedArchitectTurn(t *testing.T) *parkedArchitectTurn {
	t.Helper()
	const provider, call = "parked", "toolu_parked_decision"
	allowRead := make(chan struct{})
	turn := &parkedArchitectTurn{first: make(chan string, 1), result: make(chan parkedArchitectResult, 1),
		release: sync.OnceFunc(func() { close(allowRead) })}
	model := &modelStandin{name: provider}
	var issued atomic.Bool
	model.serve(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1000}`)
			return
		}
		body, ok := model.take(w, req)
		if !ok {
			return
		}
		var input roleProfileMessages
		if err := json.Unmarshal([]byte(body), &input); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if isSideQuestion(body) || strings.Contains(body, roleProfileSkillHintMarker) {
			streamAnthropicText(w, provider, "Proceed.")
			return
		}
		if text, failed, found := input.toolResult(call); found {
			select {
			case turn.result <- parkedArchitectResult{text: text, failed: failed}:
			default:
			}
			streamAnthropicText(w, provider, "The Dispatch tool returned.")
			return
		}
		if !issued.CompareAndSwap(false, true) {
			streamAnthropicText(w, provider, "The read was already requested.")
			return
		}
		turn.first <- input.userText()
		select {
		case <-req.Context().Done():
			return
		case <-allowRead:
		}
		command := "dispatch api --path " + turn.path
		streamAnthropicToolUse(w, provider, call, "bash", map[string]any{"command": command, "i": "Read the person's saved decision"})
	}))
	turn.url = model.url
	return turn
}
