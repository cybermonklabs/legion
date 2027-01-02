//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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
func TestResumedArchitectReadsTheDecisionMadeWhileItsRootWasInBacklogOrIceboxLive(t *testing.T) {
	fixtureenv.Live(t)
	omp := os.Getenv(liveOmpPathEnv)
	if !filepath.IsAbs(omp) {
		t.Fatalf("%s must name the pinned Oh My Pi executable by absolute path", liveOmpPathEnv)
	}
	root, work := proofCheckoutRoot(t), t.TempDir()
	legion := buildProofLegion(t, root, work)
	home, profile := filepath.Join(work, "home"), "resumed-architect"
	installProofPlugins(t, root, work, home, profile, omp)
	model := standinModel("resumed")
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(agent, "config.yml"), "enabledModels:\n  - "+model+"\nstartup:\n  setupWizard: false\n")
	overlay := filepath.Join(work, "role.yml")
	writeRoleOverlay(t, overlay, model)

	for _, status := range []string{"backlog", "icebox"} {
		for _, kind := range []backlogOrIceboxDecisionKind{backlogOrIceboxRootAnswer, backlogOrIceboxTreeAnswer, backlogOrIceboxPrimaryApproval} {
			t.Run(status+"/"+string(kind), func(t *testing.T) {
				p := newBacklogOrIceboxDecisionCase(t, status, kind)
				front, reads := resumedArchitectDispatch(t, p)
				turn := newResumedArchitectTurn(t)
				defer turn.release()
				writeProofFile(t, filepath.Join(agent, "models.yml"), "providers:\n"+standinProviderEntry("resumed", turn.url, true))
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
				turn.release()
				result := testwait.Until(t, "the architect's first turn to return its Dispatch tool result to the model", func() (resumedArchitectResult, bool) {
					select {
					case result := <-turn.result:
						return result, true
					default:
						return resumedArchitectResult{}, false
					}
				})
				p.requireSavedDecision()
				p.requireOneLaunch(launches())
				p.checkCopies()
				if result.untold {
					t.Fatalf("the architect's first task in session %s does not tell it %q, so it read nothing in Dispatch: %q",
						session, readmittedReadInstruction, input)
				}
				if result.failed {
					t.Fatalf("the architect's Dispatch tool failed in session %s: %s", session, result.text)
				}
				if err := p.checkDecision([]byte(result.text)); err != nil {
					t.Fatalf("the architect's first turn did not read the saved Dispatch decision: %v", err)
				}
				if got := reads(); !slices.Contains(got, resumedArchitectRead{p.decisionPath(), session}) {
					t.Fatalf("Dispatch served reads %+v; want a successful %s read with architect session %s", got, p.decisionPath(), session)
				}
				if got := result.paths; !slices.Contains(got, p.decisionPath()) {
					t.Fatalf("the architect read %v from its task's root %s; want the decision at %s among them", got, p.root.Key, p.decisionPath())
				}
				t.Logf("architect session %s read %s during its first turn", session, p.decisionPath())
			})
		}
	}
}

type resumedArchitectRead struct {
	path, session string
}

func resumedArchitectDispatch(t *testing.T, p *backlogOrIceboxDecisionCase) (string, func() []resumedArchitectRead) {
	t.Helper()
	var mu sync.Mutex
	var reads []resumedArchitectRead
	broker := sharedScratchBroker()
	upstream, err := url.Parse(p.r.baseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ModifyResponse = func(response *http.Response) error {
		req := response.Request
		if req.Method == http.MethodGet && response.StatusCode == http.StatusOK {
			if caller, ok := broker.presented(req); ok {
				mu.Lock()
				reads = append(reads, resumedArchitectRead{req.URL.Path, caller.Session})
				mu.Unlock()
			}
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	p.r.scratch.acceptProofsAt(front.URL)
	return front.URL, func() []resumedArchitectRead {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reads)
	}
}

type resumedArchitectResult struct {
	text   string
	failed bool
	// untold is set when the delivered task does not carry readmittedReadInstruction, so the
	// stand-in, like an architect nobody told, reads nothing.
	untold bool
	// paths are the Dispatch reads the stand-in made, in order.
	paths []string
}

type resumedArchitectTurn struct {
	url     string
	first   chan string
	result  chan resumedArchitectResult
	release func()
}

func (turn *resumedArchitectTurn) finish(result resumedArchitectResult) {
	select {
	case turn.result <- result:
	default:
	}
}

const (
	resumedRootRead     = "toolu_resumed_root"
	resumedDecisionRead = "toolu_resumed_decision"
)

var resumedTaskIssueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[0-9]+\b`)

// resumedTaskRoot is the root that the delivered task names: the first issue key of the user text
// block that carries readmittedReadInstruction. It is "" when no block carries the instruction.
func resumedTaskRoot(input roleProfileMessages) string {
	for _, raw := range input.Messages {
		var message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil || message.Role != "user" {
			continue
		}
		var texts []string
		var text string
		if json.Unmarshal(message.Content, &text) == nil {
			texts = append(texts, text)
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(message.Content, &blocks) == nil {
			for _, block := range blocks {
				if block.Type == "text" {
					texts = append(texts, block.Text)
				}
			}
		}
		for _, text := range texts {
			if strings.Contains(text, readmittedReadInstruction) {
				return resumedTaskIssueKey.FindString(text)
			}
		}
	}
	return ""
}

type resumedRead struct {
	id, path string
}

// resumedNextRead works out the stand-in architect's next Dispatch read of root's tree from the reads
// it already made, as an architect told to read its tree's questions, answers and approvals would:
// the root, then the asks of the root and of each child the root names, then the one decision those
// point at, an answered ask before the root's own spec. It returns the reads made so far, and a
// zero read once the decision read returned. fail is set when a read failed or returned no JSON.
func resumedNextRead(input roleProfileMessages, root string) (next resumedRead, paths []string, fail string) {
	rootPath := "/api/v1/issues/" + root
	text, failed, found := input.toolResult(resumedRootRead)
	if !found {
		return resumedRead{resumedRootRead, rootPath}, nil, ""
	}
	paths = append(paths, rootPath)
	if failed {
		return resumedRead{}, paths, text
	}
	var issue struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
		Children          []struct {
			Key string `json:"key"`
		} `json:"children"`
	}
	if err := json.NewDecoder(strings.NewReader(text)).Decode(&issue); err != nil {
		return resumedRead{}, paths, fmt.Sprintf("decode %s: %v in %q", rootPath, err, text)
	}
	keys := []string{root}
	for _, child := range issue.Children {
		keys = append(keys, child.Key)
	}
	var answered []string
	for i, key := range keys {
		id, path := fmt.Sprintf("toolu_resumed_asks_%d", i), "/api/v1/issues/"+key+"/asks"
		text, failed, found := input.toolResult(id)
		if !found {
			return resumedRead{id, path}, paths, ""
		}
		paths = append(paths, path)
		if failed {
			return resumedRead{}, paths, text
		}
		var asks []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		}
		if err := json.NewDecoder(strings.NewReader(text)).Decode(&asks); err != nil {
			return resumedRead{}, paths, fmt.Sprintf("decode %s: %v in %q", path, err, text)
		}
		for _, ask := range asks {
			if ask.State == "answered" {
				answered = append(answered, ask.ID)
			}
		}
	}
	decision := "/api/v1/artifacts/" + issue.PrimaryArtifactID
	if len(answered) > 0 {
		decision = "/api/v1/asks/" + answered[0]
	}
	if _, _, found := input.toolResult(resumedDecisionRead); !found {
		return resumedRead{resumedDecisionRead, decision}, paths, ""
	}
	return resumedRead{}, append(paths, decision), ""
}

func newResumedArchitectTurn(t *testing.T) *resumedArchitectTurn {
	t.Helper()
	const provider = "resumed"
	allowRead := make(chan struct{})
	turn := &resumedArchitectTurn{first: make(chan string, 1), result: make(chan resumedArchitectResult, 1),
		release: sync.OnceFunc(func() { close(allowRead) })}
	model := &modelStandin{name: provider}
	var issued atomic.Bool
	read := func(w http.ResponseWriter, next resumedRead) {
		streamAnthropicToolUse(w, provider, next.id, "bash", map[string]any{"command": "dispatch api --path " + next.path,
			"i": "Read the tree's questions, answers and approvals"})
	}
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
		root := resumedTaskRoot(input)
		if _, _, started := input.toolResult(resumedRootRead); started {
			next, paths, fail := resumedNextRead(input, root)
			switch {
			case fail != "":
				turn.finish(resumedArchitectResult{text: fail, failed: true, paths: paths})
				streamAnthropicText(w, provider, "The Dispatch tool failed.")
			case next.id == "":
				text, failed, _ := input.toolResult(resumedDecisionRead)
				turn.finish(resumedArchitectResult{text: text, failed: failed, paths: paths})
				streamAnthropicText(w, provider, "The Dispatch tool returned.")
			default:
				read(w, next)
			}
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
		if root == "" {
			turn.finish(resumedArchitectResult{untold: true})
			streamAnthropicText(w, provider, "Nothing in this task asks me to read Dispatch.")
			return
		}
		next, _, _ := resumedNextRead(input, root)
		read(w, next)
	}))
	turn.url = model.url
	return turn
}
