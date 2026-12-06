//go:build e2e

// The scratch world the behaviour drivers of dispatch://INFRA-6331's rebuilt-role checks share
// (one_queue_trip_live_test.go, stalled_work_live_test.go, third_round_live_test.go and
// one_provider_live_test.go, with review_rounds_live_test.go's rounds beneath two of them): the
// daemon's rig (RIG.md) with a scratch Dispatch that the daemon and every
// pane reach, a project under `role_profile: rebuilt`, trees seeded through the daemon's own start
// path (approved-version-news's sessionsRun.tree and seed, run over the rig), the
// merger-queued-conflict proof's gh stand-in in its world mode as every pane's gh
// (queued_world_github_live_test.go), the repository's refs at a GitHub REST stand-in the daemon
// reads (serveRepository), and each claim's model chosen for it.
//
// The roles a check is about (a claim registered real) run on the run's model: the model gateway in
// a run that names a key (LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE, and
// LEGION_E2E_MODEL_BASE_URL), whose provider the rig writes, and, in a run that names none, the
// driver's scripted stand-in, which plays each act the driver scripts for it and so proves the run's
// plumbing and reads, never the check. Every other claim the daemon launches (a role whose act only
// sets the world up, or a role the daemon starts after a move) runs on the stand-in always: a
// scripted pane where the driver scripts it, and otherwise a quiet one that ends each turn at once.
// Each scripted pane is a provider of its own at the stand-in (world-<pane>), so a request names its
// pane by its path and a rule answers that pane alone. Every request the stand-in takes is kept in
// the evidence (model-requests/).
//
// A role whose check reads what it does after the world reached a state that takes earlier turns to
// build (three review rounds that sent the work back) is a pane of a third kind (paneLater): the
// stand-in scripts its earlier turns, which only set the world up, and the run then hands the pane,
// in the same session, to the run's model (forward), from which on the stand-in passes each of its
// requests to the gateway unchanged but for the model, and keeps each in the evidence as it does
// its own. In a rehearsal the pane stays on its scripted stand-in throughout.
//
// A judgment that only a reader can make goes to a fresh model session (judge): a single request
// to the gateway with the artifact and the check's words, whose verdict and quoted evidence the
// evidence keeps. In a stand-in run the reader is a scripted pane too.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// worldArmEnv is the run a driver of the world takes: check, or a negative control's name, which
// its entry script sets.
const worldArmEnv = "LEGION_E2E_WORLD_ARM"

// worldCheck is the arm of the check itself: on the gateway, the check's real run; on the
// stand-in, its rehearsal.
const worldCheck = "check"

// worldPerson is the person the scratch Dispatch takes each of the run's own writes from.
const worldPerson = "scratch-person"

// worldOptions is what a driver asks of its world.
type worldOptions struct {
	// script is the driver's entry script under scripts/e2e.
	script string
	// arms is every run the driver takes, the check among them.
	arms []string
	// readerArms is the controls that take the gateway's fresh reader (judge) while every pane runs
	// on the stand-in: a control of a reader's read, which a scripted reader could only echo.
	readerArms []string
	// owner and name are the scratch repository's.
	owner, name string
}

// scratchWorld is one run of a world.
type scratchWorld struct {
	*rig
	opts worldOptions
	arm  string
	// gateway is the gateway's inputs where the run takes it; the zero value on the stand-in.
	gateway   rigModelInputs
	stand     *worldStandin
	work      string
	tokenFile string
	cli       string
	repo      string
	github    *queuedGitHub
	tokens    appauth.Source
	// panes is each claim the driver names, by token: its pane's name and whether it runs on the
	// run's model. Every other claim runs on the quiet pane.
	panes   map[claim.Token]worldPane
	members []*sessionsMember
	// launchable is the claims the seed wrote (sessionsRun's), which its checks read.
	launchable map[claim.Token]bool
	begun      time.Time
	// githubAPI, where a driver sets it, is the GitHub REST the daemon reads, in place of the
	// package's repositoriesGitHub.
	githubAPI string
}

// worldPane is one claim's pane: its name, which its scripted provider's path is, whether it runs
// on the run's model, and whether the run hands it to the run's model once its scripted turns have
// set the world up (later: paneLater, forward).
type worldPane struct {
	name  string
	real  bool
	later bool
}

// newScratchWorld starts the rig (on the gateway where the run names a key, else on the stand-in),
// the scratch Dispatch the daemon and every pane reach with the run's project in it, the stand-in,
// and the daemon's configuration under `role_profile: rebuilt`. The driver seeds its world and
// boots it (boot).
func newScratchWorld(t *testing.T, opts worldOptions) *scratchWorld {
	t.Helper()
	r := startRig(t, rigOptions{script: opts.script, model: rigModelEither})
	w := &scratchWorld{rig: r, opts: opts, arm: os.Getenv(worldArmEnv), panes: map[claim.Token]worldPane{},
		launchable: map[claim.Token]bool{}, begun: time.Now()}
	if !slices.Contains(opts.arms, w.arm) {
		t.Fatalf("%s is %q: it takes one of %v, and %s sets it", worldArmEnv, w.arm, opts.arms, opts.script)
	}
	if r.choice == rigModelGateway {
		if w.arm != worldCheck && !slices.Contains(opts.readerArms, w.arm) {
			t.Fatalf("the control %s runs every pane on the stand-in, and this run names the gateway; %s unsets the key for a control", w.arm, opts.script)
		}
		w.gateway = r.modelInputs(t)
	}
	w.work = filepath.Dir(r.home)
	w.cli = filepath.Join(w.work, "pi-envoy", "bin", "dispatch")
	if _, err := os.Stat(w.cli); err != nil {
		t.Fatalf("the packed pi-envoy of this checkout has no dispatch command at %s: %v", w.cli, err)
	}
	// The checkout's own `dispatch` first on this process's PATH too, as on a pane's, for the reads
	// the seed makes with it (queuedSeedSteps).
	t.Setenv("PATH", filepath.Dir(w.cli)+string(os.PathListSeparator)+os.Getenv("PATH"))
	w.repo = opts.owner + "/" + opts.name
	// One scratch Dispatch for the daemon and every pane, which delivers through the listener.
	w.scratch = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.nats.dispatchURL, root: proofCheckoutRoot(t),
		env: []string{"ENVOY_URL=" + r.listenerURL, "ENVOY_TOKEN=" + r.listenerToken}})
	w.tokenFile = filepath.Join(w.work, "dispatch-token")
	writeProofFile(t, w.tokenFile, w.scratch.token+"\n")
	r.rt.dispatchURL, r.rt.dispatchTokenFile = w.scratch.base, w.tokenFile
	writeProofFile(t, r.cfg.DispatchTokenFile, w.scratch.token+"\n")
	r.cfg.DispatchURL = w.scratch.base
	r.rt.environment = append(r.rt.environment, "PATH="+workerbin.Path(filepath.Dir(w.cli)+string(os.PathListSeparator)+os.Getenv("PATH"), r.cfg.StateDir))
	w.person(http.MethodPost, "/api/v1/projects", map[string]any{"key": r.cfg.Project, "name": "Scratch world " + r.cfg.Project}, http.StatusCreated, nil)
	w.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": w.repo}, http.StatusOK, nil)
	w.stand = newWorldStandin(t, filepath.Join(r.evidence, "model-requests"))
	t.Cleanup(w.stand.writeIndex)
	r.cfg.AdmissionCap = 8
	r.cfg.ControllerWakeInterval = time.Hour
	project := r.cfg.Projects[r.cfg.Project]
	project.RoleProfile = config.RoleProfileRebuilt
	r.cfg.Projects[r.cfg.Project] = project
	w.tokens = queuedTokens{&workflowTokenRecorder{}}
	instructions := filepath.Join(w.work, "deployment-instructions.md")
	writeProofFile(t, instructions, fmt.Sprintf("# This deployment\n\nThis is a scratch deployment. Its one repository is %s, "+
		"whose pull requests merge through GitHub's merge queue on main. `gh` reaches its GitHub.\n", w.repo))
	r.cfg.InstructionsPath = instructions
	model := "the stand-in"
	if w.gateway.choice == rigModelGateway {
		model = fmt.Sprintf("%s at the gateway %s", w.gateway.id, w.gateway.base)
	}
	r.note("world %s, arm %s: project %s (role_profile rebuilt) in the scratch Dispatch %s, which the daemon and every pane reach; the repository %s; the roles under check run on %s",
		filepath.Base(opts.script), w.arm, r.cfg.Project, w.scratch.base, w.repo, model)
	return w
}

// onGateway is whether the run's real panes take their turns from the gateway.
func (w *scratchWorld) onGateway() bool {
	return w.gateway.choice == rigModelGateway && w.arm == worldCheck
}

// readerOnGateway is whether the run's fresh reader (judge) is the gateway's model: in the check's
// real run, and in a control of a reader's read (worldOptions.readerArms).
func (w *scratchWorld) readerOnGateway() bool { return w.gateway.choice == rigModelGateway }

// pane names token's claim: name is its pane, and real says it runs on the run's model (the
// gateway in a gateway run). A claim the driver names no pane for runs on the quiet pane.
func (w *scratchWorld) pane(token claim.Token, name string, real bool) {
	w.panes[token] = worldPane{name: name, real: real}
}

// paneLater names token's claim the pane name, which the stand-in scripts until the run hands it,
// in the same session, to the run's model (forward). In a rehearsal it stays on its scripted
// stand-in throughout.
func (w *scratchWorld) paneLater(token claim.Token, name string) {
	w.panes[token] = worldPane{name: name, later: true}
}

// forward hands the later panes of tokens to the run's model from their next request on, where the
// run takes the gateway (onGateway): the stand-in passes each of their requests on to it
// (worldStandin.forwardTo). A rehearsal's panes stay on their scripted stand-in, which the note
// says. A driver hands a pane over between its turns, so no turn the stand-in began goes on at the
// gateway.
func (w *scratchWorld) forward(tokens ...claim.Token) {
	w.t.Helper()
	var names []string
	for _, token := range tokens {
		if pane, ok := w.panes[token]; ok && pane.later {
			names = append(names, pane.name)
		}
	}
	if !w.onGateway() {
		w.note("the panes %v stay on their scripted stand-in, which rehearses the run's model", names)
		return
	}
	w.stand.forwardTo(worldGateway{base: w.gateway.base, id: w.gateway.id, key: w.gatewayKey}, names...)
	w.note("from %s the panes %v take every turn from %s at the gateway %s, in the sessions they hold", clockAt(time.Now()), names,
		w.gateway.id, w.gateway.base)
}

// scripted is whether token's pane takes its turns from the stand-in now.
func (w *scratchWorld) scripted(token claim.Token) bool {
	pane, ok := w.panes[token]
	if ok && pane.later && w.onGateway() {
		return !w.stand.forwarding(pane.name)
	}
	return !ok || !pane.real || !w.onGateway()
}

// worldQuietPane is the pane of every claim the driver names none for.
const worldQuietPane = "quiet"

// writeModels writes the profile's providers and each claim's overlay: the gateway's provider (the
// rig's own words) for the real panes of a gateway run, and one stand-in provider for each scripted
// pane and the quiet one; then points each launch at its claim's overlay.
func (w *scratchWorld) writeModels() {
	t := w.t
	t.Helper()
	agent := filepath.Join(w.home, ".omp", "profiles", w.profile, "agent")
	var providers strings.Builder
	selectors := []string{}
	overlays := filepath.Join(w.work, "world-overlays")
	if err := os.MkdirAll(overlays, 0o700); err != nil {
		t.Fatal(err)
	}
	if w.onGateway() {
		key := "!cat " + shellQuoteWord(w.gateway.file)
		if w.gateway.command != "" {
			key = "!" + strings.TrimPrefix(w.gateway.command, "!")
		}
		fmt.Fprintf(&providers, "  %s:\n    baseUrl: %s\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: %s\n"+
			"    compat:\n      replayUnsignedThinking: false\n"+
			"    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
			rigModelProvider, w.gateway.base, strconv.Quote(key), w.gateway.id, w.gateway.id)
		selectors = append(selectors, w.model)
	}
	names := []string{worldQuietPane}
	later := map[string]bool{}
	for _, pane := range w.panes {
		if !slices.Contains(names, pane.name) {
			names = append(names, pane.name)
		}
		if pane.later {
			later[pane.name] = true
		}
	}
	sort.Strings(names)
	overlayOf := map[string]string{}
	for _, name := range names {
		provider := "world-" + name
		model := fmt.Sprintf("    models:\n      - id: %s\n        name: %s\n        input: [text]\n        contextWindow: 200000\n        maxTokens: 8192\n",
			provider+standinModelID, provider)
		if later[name] && w.onGateway() {
			// The pane the run hands to the gateway's model takes its turns there as a real pane
			// does (the gateway provider above): its thinking, its window and its output.
			model = "    compat:\n      replayUnsignedThinking: false\n" +
				fmt.Sprintf("    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
					provider+standinModelID, provider)
		}
		fmt.Fprintf(&providers, "  %s:\n    baseUrl: %s/%s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n%s",
			provider, w.stand.url, name, model)
		selectors = append(selectors, standinModel(provider))
		overlayOf[name] = filepath.Join(overlays, name+".yml")
		writeRoleOverlay(t, overlayOf[name], standinModel(provider))
	}
	realOverlay := filepath.Join(overlays, "real.yml")
	if w.onGateway() {
		writeRoleOverlay(t, realOverlay, w.model)
	}
	settings := "# Written by scratch_world_live_test.go.\nenabledModels:\n"
	for _, selector := range selectors {
		settings += "  - " + selector + "\n"
	}
	if w.onGateway() {
		// The thinking level the fleet runs at (sessionsThinking), which the prompts are written for.
		settings += "defaultThinkingLevel: " + sessionsThinking + "\n"
	}
	settings += "startup:\n  setupWizard: false\n"
	writeProofFile(t, filepath.Join(agent, "models.yml"), "# Written by scratch_world_live_test.go.\nproviders:\n"+providers.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"), settings)
	w.rt.overlays = func(token claim.Token) []string {
		pane, ok := w.panes[token]
		switch {
		case !ok:
			return []string{overlayOf[worldQuietPane]}
		case pane.real && w.onGateway():
			return []string{realOverlay}
		default:
			return []string{overlayOf[pane.name]}
		}
	}
	var lines []string
	for token, pane := range w.panes {
		on := "the stand-in, scripted"
		switch {
		case pane.real && w.onGateway():
			on = w.model + " at the gateway"
		case pane.real:
			on = "the stand-in, rehearsing the run's model"
		case pane.later && w.onGateway():
			on = "the stand-in, scripted, until the run hands it to " + w.gateway.id + " at the gateway"
		case pane.later:
			on = "the stand-in, scripted, rehearsing the run's model once the world is set up"
		}
		lines = append(lines, fmt.Sprintf("%s as pane %s on %s", token, pane.name, on))
	}
	sort.Strings(lines)
	w.note("each claim's model: %s; every other claim the daemon launches runs on the quiet pane", strings.Join(lines, "; "))
}

// shellQuoteWord is word in single quotes for Oh My Pi's `!command` key.
func shellQuoteWord(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// sessions is the approved-version-news harness's run over this rig: the same store, records,
// configuration and runtime, the run's scratch Dispatch as its Dispatch, so its tree, seed and
// reads (sessionsRun.tree, seed, standAtTheirEntries, queuedSeedSteps, queuedLinkWorkspace,
// queuedRunner) run as they do there. It is made afresh at each use, from the rig as it stands.
func (w *scratchWorld) sessions() *sessionsRun {
	live := &sessionsLive{t: w.t, dispatch: w.scratch, client: &http.Client{Timeout: 30 * time.Second},
		sessionsProof: sessionsProof{project: "Scratch world " + w.cfg.Project}}
	return &sessionsRun{liveAgentProof: w.liveAgentProof, s: live, name: filepath.Base(w.opts.script), arm: sessionsHead,
		repo: w.repo, launchable: w.launchable, members: w.members}
}

// tree makes one tree on the scratch Dispatch (sessionsRun.tree): its root, carrying spec, and
// each member after it a child of the root.
func (w *scratchWorld) tree(spec string, members ...*sessionsMember) {
	w.t.Helper()
	s := w.sessions()
	s.tree(spec, members...)
	w.members = s.members
}

// seed records every member and starts each role through the daemon's own start path
// (sessionsRun.seed), then holds each claim to the entry that path raised (standAtTheirEntries).
func (w *scratchWorld) seed() {
	w.t.Helper()
	s := w.sessions()
	s.seed()
	s.standAtTheirEntries()
}

// person is one call of the scratch Dispatch's API as the person.
func (w *scratchWorld) person(method, path string, body any, want int, into any) {
	w.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, w.scratch.base+path, reader)
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", worldPerson)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		w.fails("dispatch", "%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if want == 0 && response.StatusCode/100 != 2 {
		w.fails("dispatch", "%s %s = %d, want 2xx: %s", method, path, response.StatusCode, answer)
	}
	if want != 0 && response.StatusCode != want {
		w.fails("dispatch", "%s %s = %d, want %d: %s", method, path, response.StatusCode, want, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			w.fails("dispatch", "decode %s %s: %v: %s", method, path, err, answer)
		}
	}
}

// agent is one call of the scratch Dispatch's API with the agent bearer every pane holds.
func (w *scratchWorld) agent(method, path string, body any, into any) (int, []byte) {
	w.t.Helper()
	status, answer, err := dispatchExchange(&http.Client{Timeout: 30 * time.Second}, w.scratch.base, method, path, body, bearing(w.scratch.token))
	if err != nil {
		w.fails("dispatch", "%s %s: %v", method, path, err)
	}
	if into != nil && status/100 == 2 {
		if err := json.Unmarshal(answer, into); err != nil {
			w.fails("dispatch", "decode %s %s: %v: %s", method, path, err, answer)
		}
	}
	return status, answer
}

// runner is the git and jj runner of the scratch repository: the panes' own (queuedRunner).
func (w *scratchWorld) runner() fixturegit.Runner {
	return w.sessions().queuedRunner()
}

// boot boots the daemon over the world: the profile's models, every pane's gh the stand-in (written
// into the panes' launcher directory once the boot made it and before any pane starts), the token
// source whose leases name each App's bot, and the daemon's GitHub where the driver serves one.
func (w *scratchWorld) boot() {
	w.t.Helper()
	w.writeModels()
	w.bootWith(func(o *overrides) {
		o.workflowTokens = w.tokens
		if w.githubAPI != "" {
			o.githubAPI = w.githubAPI
		}
		inner := o.runtime
		o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source,
			repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository) (runtime.Runtime, error) {
			if w.github != nil {
				if err := w.github.install(workerbin.LauncherDir(w.cfg.StateDir)); err != nil {
					return nil, fmt.Errorf("install the gh stand-in: %w", err)
				}
			}
			return inner(ctx, listener, address, apps, repository, st, cached)
		}
	})
	if w.github != nil {
		w.note("every pane's gh is the stand-in %s, answered from %s", filepath.Join(workerbin.LauncherDir(w.cfg.StateDir), "gh"), w.github.server.URL)
	}
}

// launched waits for token's claim to be ready, at most within, and fails the step at assertion
// where it is not.
func (w *scratchWorld) launched(token claim.Token, within time.Duration, assertion string) {
	w.t.Helper()
	var state string
	if !testwait.Holds(within, time.Second, func() bool {
		held, ok := w.heldClaim(token)
		state = held.State
		return ok && held.Session != "" && (state == "ready" || state == "idle" || state == "working")
	}) {
		w.fails(assertion, "the daemon held no ready claim %s within %s (state %q)", token, within, state)
	}
}

// settled waits until token's claim has held no task and stood out of a turn for settle, at most
// within from now, and answers whether it came to that.
func (w *scratchWorld) settled(token claim.Token, within, settle time.Duration) bool {
	w.t.Helper()
	var since time.Time
	return testwait.Holds(within, 2*time.Second, func() bool {
		held, ok := w.heldClaim(token)
		switch {
		case !ok || held.State == string(supervise.StateWorking) || held.State == "launching" || held.Pending != nil:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		}
		return !since.IsZero() && time.Since(since) >= settle
	})
}

// deliver gives token's claim task through the operator's route, as `legion claims deliver` does.
func (w *scratchWorld) deliver(token claim.Token, task string) {
	w.t.Helper()
	status, body := w.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", map[string]string{"task": task}, true)
	if status/100 != 2 {
		w.fails("deliver", "deliver a task to %s = %d %s", token, status, body)
	}
	w.note("delivered to %s:\n%s", token, indentOutput(task))
}

// transcript is token's session as sessionsReadTranscript reads it.
func (w *scratchWorld) transcript(token claim.Token) sessionsTranscript {
	held, ok := w.heldClaim(token)
	if !ok || held.SessionFile == "" {
		return sessionsTranscript{}
	}
	body, err := os.ReadFile(held.SessionFile)
	if os.IsNotExist(err) {
		return sessionsTranscript{}
	}
	if err != nil {
		w.fails("transcript", "read the session %s of %s: %v", held.SessionFile, token, err)
	}
	return sessionsReadTranscript(body)
}

// keepSessions copies the session file of every claim the daemon holds, and every subagent session
// beside it (the directory Oh My Pi names after the session file), into the evidence's sessions/,
// and writes models.json: each session's model, as each assistant message names it.
func (w *scratchWorld) keepSessions() {
	dir := filepath.Join(w.evidence, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Errorf("make %s: %v", dir, err)
		return
	}
	models := map[string]map[string]int{}
	for _, held := range w.d.claims() {
		for _, file := range []string{held.SessionFile, held.ForgottenSessionFile} {
			if file == "" {
				continue
			}
			name := strings.ReplaceAll(string(held.Token), "/", "_")
			copyFileTo(w.t, file, filepath.Join(dir, name+"-"+filepath.Base(file)))
			models[name+" "+filepath.Base(file)] = sessionModels(file)
			sub := strings.TrimSuffix(file, ".jsonl")
			entries, err := os.ReadDir(sub)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				w.t.Errorf("read the subagent sessions of %s under %s: %v", held.Token, sub, err)
				continue
			}
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
					continue
				}
				from := filepath.Join(sub, entry.Name())
				copyFileTo(w.t, from, filepath.Join(dir, name+"-subagents", entry.Name()))
				models[name+" subagent "+entry.Name()] = sessionModels(from)
			}
		}
	}
	encoded, _ := json.MarshalIndent(models, "", "  ")
	writeProofFile(w.t, filepath.Join(w.evidence, "models.json"), string(encoded)+"\n")
}

// copyFileTo copies from to to, making to's directory, and fails the test where it cannot: the
// evidence a run keeps is what its result rests on.
func copyFileTo(t *testing.T, from, to string) {
	body, err := os.ReadFile(from)
	if err != nil {
		t.Errorf("keep %s in the evidence: %v", from, err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Errorf("make %s: %v", filepath.Dir(to), err)
		return
	}
	writeProofFile(t, to, string(body))
}

// sessionModels is how many assistant messages of a session file each provider/model wrote.
func sessionModels(file string) map[string]int {
	counts := map[string]int{}
	body, err := os.ReadFile(file)
	if err != nil {
		return counts
	}
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Message struct {
				Role     string `json:"role"`
				Provider string `json:"provider"`
				Model    string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.Message.Role != "assistant" {
			continue
		}
		counts[entry.Message.Provider+"/"+entry.Message.Model]++
	}
	return counts
}

// keepJSON writes value to the evidence as name.
func (w *scratchWorld) keepJSON(name string, value any) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		w.t.Errorf("encode %s: %v", name, err)
		return
	}
	writeProofFile(w.t, filepath.Join(w.evidence, name), string(encoded)+"\n")
}

// keepGitHub writes what the gh stand-in recorded: every invocation and every mutation.
func (w *scratchWorld) keepGitHub() {
	if w.github == nil {
		return
	}
	invocations := w.github.invocations()
	calls := make([]map[string]any, 0, len(invocations))
	for _, call := range invocations {
		calls = append(calls, map[string]any{"argv": call.Argv, "status": call.Status, "unanswered": call.Unanswered})
	}
	w.keepJSON("gh-invocations.json", calls)
	w.keepJSON("gh-mutations.json", w.github.mutations())
}

// ---- GitHub as the daemon reads it ------------------------------------------------------------------

// serveRepository makes f's origin the bare repository of a GitHub REST stand-in of the world's
// repository (githubtest.GitRepository) and points the daemon's GitHub at it (githubAPI), before
// the gh stand-in is made over f: a launch under `role_profile: rebuilt` reads the repository's
// role file at the commit its default branch stands at (repositoryRoles: GET
// /repos/<owner>/<name>/git/ref/heads/<branch>, then the file at that commit), and admission finds
// or makes the issue's branch there. Every ref of the world's origin is fetched into it, so the
// daemon, the gh stand-in and every pane's jj read one repository, and the fetch settings
// buildQueuedWorld gives the origin (any commit a fetch names, and a log of each ref's update) are
// set on it again. workspace, where it is not "", is the jj workspace whose origin moves with it.
// GitRepo answers the read of the repository, of a branch and of a compare; every other request
// goes to rest, or, where rest is nil, is answered 404, as repositoriesGitHub answers it, so no file
// is read as there and no read reaches github.com.
func (w *scratchWorld) serveRepository(f *queuedFixture, workspace string, rest http.HandlerFunc) *githubtest.GitRepo {
	t := w.t
	t.Helper()
	repo := githubtest.GitRepository(t, w.opts.owner, w.opts.name, "main")
	run := w.runner()
	dir := filepath.Dir(f.origin)
	run.Run(dir, "git", "--git-dir", repo.Dir(), "fetch", "--quiet", f.origin, "+refs/*:refs/*")
	for _, key := range []string{"uploadpack.allowAnySHA1InWant", "uploadpack.allowReachableSHA1InWant"} {
		run.Run(dir, "git", "--git-dir", repo.Dir(), "config", key, "true")
	}
	run.Run(dir, "git", "--git-dir", repo.Dir(), "config", "core.logAllRefUpdates", "always")
	f.origin = repo.Dir()
	if workspace != "" {
		run.Run(workspace, "jj", "git", "remote", "set-url", "origin", f.origin)
	}
	w.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(rw http.ResponseWriter, req *http.Request) {
		switch {
		case repo.Handler(rw, req):
		case rest != nil:
			rest(rw, req)
		default:
			rw.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(rw, `{"message":"Not Found"}`)
		}
	}})
	w.note("the daemon reads %s's refs at %s, a GitHub REST stand-in over the bare repository %s, which the gh stand-in and every pane's jj share",
		w.repo, w.githubAPI, f.origin)
	return repo
}

// publishGitHub puts one GitHub envelope on the stream the daemon consumes, as Envoy relays one
// (liveProof.publish), under the event id id of the run's own project, and answers that id. It
// calls nothing of a test, so a stand-in's goroutine may call it: it answers its error instead.
func (w *scratchWorld) publishGitHub(subject, id, payload string) (string, error) {
	eventID := w.cfg.Project + "-" + id
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": "github", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": payload, "trace_id": eventID,
	})
	if err != nil {
		return "", fmt.Errorf("encode the %s envelope: %w", subject, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := w.js.Publish(ctx, subject, envelope); err != nil {
		return "", fmt.Errorf("publish %s: %w", subject, err)
	}
	return eventID, nil
}

// publishReview publishes a review a role submitted through the gh stand-in as Envoy relays GitHub's
// review of a pull request (intake's decodeReview reads it), by the review App's bot, so the daemon
// decides the round on it as it would on GitHub's, and answers the event's id. state is GraphQL's
// (CHANGES_REQUESTED); body carries the role's own Legion footer. Like publishGitHub it calls
// nothing of a test.
func (w *scratchWorld) publishReview(number int, state, body, commit string) (string, error) {
	payload, err := json.Marshal(map[string]string{
		"kind": "review", "repo": liveRepo, "number": strconv.Itoa(number), "action": "submitted", "state": strings.ToLower(state),
		"commit_id": commit, "head_sha": commit, "author": reviewAppLogin, "body": body, "body_truncated": "false",
		"review_id": strconv.FormatInt(time.Now().UnixNano()/1000, 10), "submitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return "", err
	}
	return w.publishGitHub(fmt.Sprintf("notifications.github.%s.pr.%d.review", strings.ReplaceAll(liveRepo, "/", "."), number),
		fmt.Sprintf("review-%d-%d", number, time.Now().UnixNano()), string(payload))
}

// processed is whether the daemon's intake applied the GitHub envelope eventID within within (its
// processed_events row, liveProof.waitProcessed), read without a test, as publishGitHub is.
func (w *scratchWorld) processed(eventID string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		var taken bool
		err := w.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'github' and event_id = $1)", eventID).Scan(&taken)
		if err == nil && taken {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---- the stand-in -----------------------------------------------------------------------------------

// worldRequest is one Messages request a scripted pane sent, as a rule reads it.
type worldRequest struct {
	n      int
	pane   string
	at     time.Time
	kind   string
	body   []byte
	system string
	seen   seenRequest
	file   string
	answer string
}

// carrying is whether the request's conversation or its last message holds text.
func (got *worldRequest) carrying(text string) bool {
	return strings.Contains(got.seen.conversation, text) || strings.Contains(got.seen.last, text)
}

// worldAnswer is one answer of the stand-in: a text that ends the turn, or one tool call.
type worldAnswer struct {
	text  string
	tool  string
	input map[string]any
}

// worldRule answers one request of its pane, once: the first that match takes, or, for a rule that
// follows another (after), the request that carries the result of the call the rule before it made.
type worldRule struct {
	pane      string
	match     func(*worldRequest) bool
	after     *worldRule
	answer    func(*worldRequest) worldAnswer
	spent     bool
	served    chan struct{}
	servedN   int
	servedReq *worldRequest
}

func worldToolID(n int) string { return fmt.Sprintf("toolu_world_%d", n) }

func (rule *worldRule) takes(got *worldRequest) bool {
	if rule.spent || rule.pane != got.pane {
		return false
	}
	if rule.after != nil {
		return rule.after.spent && rule.after.servedN > 0 && bytes.Contains(got.body, []byte(`"`+worldToolID(rule.after.servedN)+`"`))
	}
	return rule.match(got)
}

// await waits for the rule to be served, at most within, and answers the request it took.
func (rule *worldRule) await(within time.Duration) (*worldRequest, bool) {
	select {
	case <-rule.served:
		return rule.servedReq, true
	case <-time.After(within):
		return nil, false
	}
}

// worldStandin is every scripted pane's provider endpoint, each at the path of its own name. It
// keeps each request in the evidence as it arrives and answers it by the first rule that takes it,
// else with a text that ends the turn. A request that asks for no stream (a reader's, judge) is
// answered with one message. A pane the run handed to its model (forwarded, forwardTo) is answered
// by the gateway instead, each request passed on as it came but for its model.
type worldStandin struct {
	t         *testing.T
	url       string
	dir       string
	mu        sync.Mutex
	seen      []*worldRequest
	rule      []*worldRule
	forwarded map[string]bool
	gateway   worldGateway
	// lost is each request whose body the evidence could not keep (keep).
	lost []string
}

// worldGateway is the gateway a forwarded pane's requests go to: its root, the model id each request
// is sent for, and its key now.
type worldGateway struct {
	base, id string
	key      func() (string, error)
}

// forwardTo passes every later request of panes to gateway (proxy).
func (s *worldStandin) forwardTo(gateway worldGateway, panes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gateway = gateway
	if s.forwarded == nil {
		s.forwarded = map[string]bool{}
	}
	for _, pane := range panes {
		s.forwarded[pane] = true
	}
}

// forwarding is whether pane's requests go to the gateway now.
func (s *worldStandin) forwarding(pane string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forwarded[pane]
}

// forwardedCount is how many of pane's requests the stand-in passed to the gateway, and the model
// they were sent for.
func (s *worldStandin) forwardedCount(pane string) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, got := range s.seen {
		if got.pane == pane && got.kind == worldForwardedKind {
			n++
		}
	}
	return n, s.gateway.id
}

// worldForwardedKind is the kind of a request the stand-in passed to the gateway, as its evidence
// file and the index name it.
const worldForwardedKind = "gateway"

// proxy passes one request of a forwarded pane to the gateway at the same path under its root, its
// model replaced by the gateway's and its key the gateway's, and streams the gateway's answer back
// as it comes, keeping the request in the evidence as every other is kept. A request the stand-in
// cannot pass on is answered as an API error, which the pane's provider reads as a failed turn.
func (s *worldStandin) proxy(w http.ResponseWriter, req *http.Request, pane, rest string, body []byte, gateway worldGateway) {
	got := &worldRequest{pane: pane, at: time.Now(), body: body, kind: worldForwardedKind}
	s.mu.Lock()
	got.n = len(s.seen) + 1
	got.file = filepath.Join(s.dir, fmt.Sprintf("%04d-%s-%s.json", got.n, pane, got.kind))
	s.seen = append(s.seen, got)
	s.mu.Unlock()
	s.keep(got)
	answered := func(text string) {
		s.mu.Lock()
		got.answer = text
		s.mu.Unlock()
	}
	fail := func(status int, format string, args ...any) {
		message := fmt.Sprintf(format, args...)
		answered("not passed to the gateway: " + message)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": message}})
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		fail(http.StatusBadRequest, "the pane's request is no JSON object: %v", err)
		return
	}
	fields["model"], _ = json.Marshal(gateway.id)
	sent, err := json.Marshal(fields)
	if err != nil {
		fail(http.StatusBadRequest, "encode the request for the gateway: %v", err)
		return
	}
	key, err := gateway.key()
	if err != nil {
		fail(http.StatusBadGateway, "read the gateway's key: %v", err)
		return
	}
	target := strings.TrimSuffix(gateway.base, "/") + "/" + rest
	if req.URL.RawQuery != "" {
		target += "?" + req.URL.RawQuery
	}
	upstream, err := http.NewRequestWithContext(req.Context(), http.MethodPost, target, bytes.NewReader(sent))
	if err != nil {
		fail(http.StatusBadGateway, "make the gateway's request: %v", err)
		return
	}
	for _, name := range []string{"Content-Type", "Accept", "Anthropic-Version", "Anthropic-Beta"} {
		if value := req.Header.Get(name); value != "" {
			upstream.Header.Set(name, value)
		}
	}
	upstream.Header.Set("x-api-key", key)
	upstream.Header.Set("Authorization", "Bearer "+key)
	response, err := http.DefaultClient.Do(upstream)
	if err != nil {
		fail(http.StatusBadGateway, "the gateway: %v", err)
		return
	}
	defer response.Body.Close()
	for name, values := range response.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Length", "Transfer-Encoding", "Connection":
			continue
		}
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	flusher, _ := w.(http.Flusher)
	buffer := make([]byte, 32<<10)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			if _, werr := w.Write(buffer[:n]); werr != nil {
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			break
		}
	}
	answered(fmt.Sprintf("passed to %s at the gateway: %s", gateway.id, response.Status))
}

func newWorldStandin(t *testing.T, dir string) *worldStandin {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}
	s := &worldStandin{t: t, dir: dir}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stand-in: %v", err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	s.url = "http://" + listener.Addr().String()
	return s
}

func (s *worldStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	pane, rest, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	forwarded, gateway := s.forwarded[pane], s.gateway
	s.mu.Unlock()
	if forwarded {
		s.proxy(w, req, pane, rest, body, gateway)
		return
	}
	if !strings.HasSuffix(rest, "v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	provider := "world-" + pane
	got := &worldRequest{pane: pane, at: time.Now(), body: body, kind: "turn"}
	switch {
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		got.kind = "summary"
	case isSideQuestion(string(body)):
		got.kind = "side"
	case bytes.Contains(body, []byte("The agent under review runs with this system prompt")) ||
		bytes.Contains(body, []byte("Compress into one routing hint")):
		got.kind = "aux"
	}
	got.seen = readStandinRequest(body, got.at, "\x00scratch-world-runs-no-subagent")
	var request struct {
		System json.RawMessage `json:"system"`
		Stream bool            `json:"stream"`
	}
	_ = json.Unmarshal(body, &request)
	got.system, _ = contentText(request.System)
	s.mu.Lock()
	got.n = len(s.seen) + 1
	got.file = filepath.Join(s.dir, fmt.Sprintf("%04d-%s-%s.json", got.n, pane, got.kind))
	s.seen = append(s.seen, got)
	var rule *worldRule
	if got.kind == "turn" {
		for _, each := range s.rule {
			if each.takes(got) {
				each.spent, each.servedN, each.servedReq, rule = true, got.n, got, each
				break
			}
		}
	}
	s.mu.Unlock()
	s.keep(got)
	answer := worldAnswer{text: "WAITING: this scripted pane has no act for this turn."}
	switch {
	case got.kind == "summary":
		answer = worldAnswer{text: "The session so far, written as text: the pane answered the turns before this one."}
	case got.kind == "side":
		answer = worldAnswer{text: "PROCEEDING"}
	case rule != nil:
		answer = rule.answer(got)
	}
	written := answer.text
	switch {
	case !request.Stream:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": standinResponseID(), "type": "message", "role": "assistant",
			"model": provider + standinModelID, "content": []any{map[string]any{"type": "text", "text": answer.text}},
			"stop_reason": "end_turn", "usage": map[string]any{"input_tokens": 1000, "output_tokens": 16}})
	case answer.tool != "":
		// Oh My Pi's own tools take the one-line intent; a plugin's tool (legion, envoy_publish)
		// refuses a key it does not name, so its call carries none (controller_scratch_live_test.go).
		input := map[string]any{}
		if slices.Contains([]string{"bash", "read", "task"}, answer.tool) {
			input["i"] = "Running the scripted step"
		}
		for k, v := range answer.input {
			input[k] = v
		}
		streamAnthropicToolUse(w, provider, worldToolID(got.n), answer.tool, input)
		encoded, _ := json.Marshal(input)
		written = answer.tool + " " + string(encoded)
	default:
		streamAnthropicText(w, provider, answer.text)
	}
	s.mu.Lock()
	got.answer = written
	s.mu.Unlock()
	if rule != nil {
		close(rule.served)
	}
}

// script adds one turn's answers for pane: the first answers the request first takes, and each
// after it the request that carries the result of the call the answer before it made. It answers
// the last rule.
func (s *worldStandin) script(pane string, first func(*worldRequest) bool, answers ...func(*worldRequest) worldAnswer) *worldRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last *worldRule
	for i, answer := range answers {
		rule := &worldRule{pane: pane, answer: answer, served: make(chan struct{})}
		if i == 0 {
			rule.match = first
		} else {
			rule.after = last
		}
		s.rule = append(s.rule, rule)
		last = rule
	}
	return last
}

// count is how many requests pane has sent, every pane's where pane is "".
func (s *worldStandin) count(pane string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, got := range s.seen {
		if pane == "" || got.pane == pane {
			n++
		}
	}
	return n
}

// keep writes got's body to the evidence as it arrives, and keeps the name of a request it could
// not write, which writeIndex fails the test on: it runs on the request's own goroutine, which a
// test's failure cannot be reported from once the test has ended.
func (s *worldStandin) keep(got *worldRequest) {
	if err := os.WriteFile(got.file, got.body, 0o600); err != nil {
		s.mu.Lock()
		s.lost = append(s.lost, fmt.Sprintf("%s: %v", got.file, err))
		s.mu.Unlock()
	}
}

// writeIndex writes model-requests/index.jsonl, one line per request, and fails the test where it
// cannot, or where the body of any request was not kept.
func (s *worldStandin) writeIndex() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var lines bytes.Buffer
	for _, got := range s.seen {
		line, _ := json.Marshal(map[string]any{"n": got.n, "pane": got.pane, "kind": got.kind, "at": got.at.UTC().Format(time.RFC3339Nano),
			"file": filepath.Base(got.file), "bytes": len(got.body), "last": csClip(got.seen.last, 300), "answer": csClip(got.answer, 300)})
		lines.Write(append(line, '\n'))
	}
	if err := os.WriteFile(filepath.Join(s.dir, "index.jsonl"), lines.Bytes(), 0o600); err != nil {
		s.t.Errorf("write the stand-in's request index: %v", err)
	}
	if len(s.lost) > 0 {
		s.t.Errorf("the stand-in kept no body of %d requests: %s", len(s.lost), strings.Join(s.lost, "; "))
	}
}

// worldSay is an answer that ends the turn with text.
func worldSay(text string) func(*worldRequest) worldAnswer {
	return func(*worldRequest) worldAnswer { return worldAnswer{text: text} }
}

// worldBash is an answer that runs command with the pane's bash tool.
func worldBash(command string) func(*worldRequest) worldAnswer {
	return func(*worldRequest) worldAnswer {
		return worldAnswer{tool: "bash", input: map[string]any{"command": command}}
	}
}

// worldCall is an answer that calls tool with input.
func worldCall(tool string, input map[string]any) func(*worldRequest) worldAnswer {
	return func(*worldRequest) worldAnswer { return worldAnswer{tool: tool, input: input} }
}

// worldPrompted matches a request whose newest message is a prompt that holds text.
func worldPrompted(text string) func(*worldRequest) bool {
	return func(got *worldRequest) bool { return got.seen.prompt && got.carrying(text) }
}

// worldTask matches a request whose newest message is a prompt that itself holds text: the task or
// the message that began the turn, and not an earlier one the session's conversation still carries,
// so a rule of one round is not taken by the prompt of the next.
func worldTask(text string) func(*worldRequest) bool {
	return func(got *worldRequest) bool { return got.seen.prompt && strings.Contains(got.seen.last, text) }
}

// ---- a fresh reader -----------------------------------------------------------------------------------

// worldVerdict is a fresh reader's verdict: whether the artifact holds what the check's words ask,
// and the quotes it rests on.
type worldVerdict struct {
	Holds    bool     `json:"holds"`
	Evidence []string `json:"evidence"`
	Why      string   `json:"why"`
	Raw      string   `json:"raw"`
}

// worldVerdictJSON is the one JSON object a reader's answer must end with.
var worldVerdictJSON = regexp.MustCompile(`(?s)\{[^{}]*"holds"\s*:\s*(true|false)[^{}]*\}\s*$`)

// judge asks a fresh model session, which wrote none of artifact, whether artifact holds what
// question asks, and keeps the question, the artifact's size and the verdict in the evidence as
// reader-<name>.json. On the gateway the reader is the run's model, one request with no tool; on the
// stand-in it is the scripted pane `reader`, whose rule the driver scripts (judgeScript).
func (w *scratchWorld) judge(name, question, artifact string) worldVerdict {
	w.t.Helper()
	prompt := "You are a fresh reader. You wrote nothing of the artifact below, and you know only what this message gives you.\n\n" +
		"The check's words:\n" + question + "\n\nThe artifact, between the markers:\n<<<ARTIFACT\n" + artifact + "\nARTIFACT>>>\n\n" +
		"Answer from the artifact alone. Quote, word for word, each line of the artifact your verdict rests on. " +
		`End your answer with one JSON object and nothing after it: {"holds": true or false, "evidence": ["<quote>", ...], "why": "<one sentence>"}.`
	base, model := w.stand.url+"/reader", "world-reader"+standinModelID
	var key string
	if w.readerOnGateway() {
		base, model = w.gateway.base, w.gateway.id
		var err error
		if key, err = w.gatewayKey(); err != nil {
			w.fails("reader", "read the gateway's key for the reader %s: %v", name, err)
		}
	}
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": 16000, "temperature": 0, "stream": false,
		"thinking": map[string]any{"type": "disabled"},
		"messages": []any{map[string]any{"role": "user", "content": prompt}}})
	req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(base, "/")+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if key != "" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("Authorization", "Bearer "+key)
	}
	var answer struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	var raw []byte
	for attempt := 1; attempt <= 3; attempt++ {
		response, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req.Clone(context.Background()))
		if err == nil {
			raw, _ = io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode == http.StatusOK && json.Unmarshal(raw, &answer) == nil {
				break
			}
			err = fmt.Errorf("HTTP %d: %s", response.StatusCode, csClip(string(raw), 500))
		}
		if attempt == 3 {
			w.fails("reader", "the reader %s gave no answer: %v", name, err)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		time.Sleep(10 * time.Second)
	}
	var text strings.Builder
	for _, block := range answer.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	verdict := worldVerdict{Raw: text.String()}
	if match := worldVerdictJSON.FindString(strings.TrimSpace(verdict.Raw)); match == "" || json.Unmarshal([]byte(match), &verdict) != nil {
		w.fails("reader", "the reader %s ended its answer with no verdict object: %s", name, csClip(verdict.Raw, 800))
	}
	verdict.Raw = text.String()
	w.keepJSON("reader-"+name+".json", map[string]any{"question": question, "artifact_bytes": len(artifact), "artifact": artifact,
		"model": model, "verdict": verdict})
	w.note("the fresh reader %s (%s): holds %t, because %s; evidence %q", name, model, verdict.Holds, verdict.Why, verdict.Evidence)
	return verdict
}

// judgeScript has the stand-in's reader answer the next reader request whose prompt holds marker
// with a verdict of holds, quoting evidence, for a stand-in run's rehearsal of a read.
func (w *scratchWorld) judgeScript(marker string, holds bool, evidence ...string) {
	verdict, _ := json.Marshal(map[string]any{"holds": holds, "evidence": evidence, "why": "the scripted reader's verdict"})
	w.stand.script("reader", func(got *worldRequest) bool { return got.carrying(marker) }, worldSay("Scripted read.\n"+string(verdict)))
}

// gatewayKey is the gateway's key now: the key command's output, or the key file's text.
func (w *scratchWorld) gatewayKey() (string, error) {
	if w.gateway.command != "" {
		out, err := exec.Command("bash", "-c", strings.TrimPrefix(w.gateway.command, "!")).Output()
		return strings.TrimSpace(string(out)), err
	}
	body, err := os.ReadFile(w.gateway.file)
	return strings.TrimSpace(string(body)), err
}
