//go:build e2e

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const (
	versionNewsA2  = "a2-the-reviewer-is-told-the-changed-sections"
	versionNewsA1  = "a1-one-request-opens-both-rows"
	versionNewsA3  = "a3-a-checks-change-reaches-accepting-and-implementing"
	versionNewsA6  = "a6-a-merged-root-is-told-nothing"
	versionNewsR6  = "r6-only-the-root-is-told-of-its-checks"
	versionNewsOff = "off-the-daemon-sends-nothing"
)

const versionNewsPerson = "smoke"

const versionNewsWait = 2 * time.Minute

const (
	versionNewsDesign      = "The reader takes one page at a time."
	versionNewsDesignAgain = "The reader takes two pages at a time, and keeps the second for the next read."
	versionNewsCheck       = "The read answers 200."
	versionNewsCheckAgain  = "The read answers 200 with the page it read."
)

const versionNewsAsk = ":::ask{#wave urgency=\"med\" multiple=\"false\"}\nHow many regions take the first wave?\n\n" +
	"- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"

type versionNewsLive struct {
	liveProof
	natsURL   string
	dispatch  *scratchDispatch
	client    *http.Client
	repo      string
	rt        *fake.Runtime
	built     *built
	running   string
	named     bool
	trees     map[string]*versionNewsTree
	claimants map[claim.Token]*versionNewsClaimant
	envoy     *versionNewsEnvoy
	apply     func(context.Context, string, string, intake.Fact) (intake.Result, error)
}

type versionNewsTree struct {
	name         string
	members      []*versionNewsIssue
	spec         string
	verification string
	check        string
}

type versionNewsIssue struct {
	key    string
	tree   string
	parent string
	phase  phase.Phase
	roles  []claim.Role
	pr     int
}

type versionNewsMember struct {
	phase phase.Phase
	roles []claim.Role
}

func (tree *versionNewsTree) root() *versionNewsIssue { return tree.members[0] }

func (tree *versionNewsTree) steps() []record.DesignStep {
	if tree.verification == "" {
		return []record.DesignStep{record.DesignStepSpec}
	}
	return []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}
}

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its steps watch liveSettle's 3 s for what must not happen.
func TestAnApprovedVersionReachesItsHolderLive(t *testing.T) {
	r := newVersionNewsLive(t)
	r.boot("root-issues", config.DesignGateRootIssues.Steps(), liveRepo, r.rootIssuesFixture)
	r.run(versionNewsA2, r.a2)
	r.run(versionNewsA1, r.a1)
	r.run(versionNewsA3, r.a3)
	r.run(versionNewsA6, r.a6)
	r.run(versionNewsR6, r.r6)
	r.d.stop()
	r.boot("off", config.DesignGateOff.Steps(), "acme/gadgets", r.offFixture)
	r.run(versionNewsOff, r.off)
}

func newVersionNewsLive(t *testing.T) *versionNewsLive {
	t.Helper()
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker to carry Dispatch's events; scripts/e2e/approved-version-news.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	checkout := os.Getenv(testbuild.RootEnv)
	if checkout == "" {
		checkout = filepath.Join("..", "..", "..", "..")
	}
	checkout, err := filepath.Abs(checkout)
	if err != nil {
		t.Fatal(err)
	}
	r := &versionNewsLive{natsURL: natsURL, client: &http.Client{Timeout: 30 * time.Second}}
	r.t = t
	r.running = "setup"
	js := workflowJetStream(t, natsURL)
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	r.js = js
	options := scratchDispatchOptions{natsURL: natsURL, root: checkout}
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		file, err := os.OpenFile(filepath.Join(filepath.Dir(daemonLog), "dispatch.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("open Dispatch's log: %v", err)
		}
		t.Cleanup(func() { file.Close() })
		options.log = file
	}
	r.dispatch = startScratchDispatchOn(t, options)
	r.note("Dispatch %s built from %s, its events on %s, header identity, the person %s", r.dispatch.base, checkout, natsURL, versionNewsPerson)
	return r
}

func (r *versionNewsLive) boot(gates string, steps []record.DesignStep, repo string, fixture func()) {
	t := r.t
	t.Helper()
	r.running = "setup"
	cfg := workflowConfig(t, r.natsURL)
	cfg.Project = "AV" + randomSuffix(t)[:6]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.AdmissionCap = 32
	cfg.Gates.Design = steps
	cfg.DispatchURL = r.dispatch.base
	cfg.PostgresDSN = testdb.Database(t, "legion_version_news")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	notices := newNoticeListener()
	r.envoy = &versionNewsEnvoy{noticeListener: notices, t: t}
	envoy := httptest.NewServer(r.envoy)
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	r.liveProof = liveProof{t: t, cfg: cfg, js: r.js, notices: notices, st: st, records: record.NewStore(), project: project}
	r.repo = repo
	r.trees = map[string]*versionNewsTree{}
	r.claimants = map[claim.Token]*versionNewsClaimant{}
	r.rt, r.built = fake.NewRuntime(), &built{}
	r.rt.InPod = true
	r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Approved version news, " + gates}, nil)
	fixture()
	r.seed()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.pullsGitHub()
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = apply
	}
	r.d = startDaemonLogging(t, cfg, o, r.log())
	r.note("daemon booted under gates.design: %s, project %s, each tree's root on repository %s, dispatch_url %s", gates, cfg.Project, repo, r.dispatch.base)
	for _, tree := range r.trees {
		for _, member := range tree.members {
			for _, role := range member.roles {
				r.connect(member, role, nil)
			}
		}
	}
	for _, tree := range r.trees {
		for _, member := range tree.members {
			for _, role := range member.roles {
				r.claimant(member, role).awaitStartTold()
			}
		}
	}
	r.standAtTheirEntries()
}

func (r *versionNewsLive) pullsGitHub() string {
	pulls := map[int]versionNewsPull{}
	for _, tree := range r.trees {
		for _, member := range tree.members {
			if member.pr != 0 && reviewerLaunchedFrom(member.phase) {
				pulls[member.pr] = versionNewsPull{key: member.key, head: versionNewsHead(member.key)}
			}
		}
	}
	return versionNewsGitHub(r.t, pulls)
}

type versionNewsPull struct {
	key, head string
}

func versionNewsGitHub(t *testing.T, pulls map[int]versionNewsPull) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		rest, isRepository := strings.CutPrefix(req.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		number := 0
		if len(parts) == 4 && parts[2] == "pulls" {
			number, _ = strconv.Atoi(parts[3])
		}
		pull, known := pulls[number]
		switch {
		case req.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case req.Method == http.MethodGet && isRepository && known:
			repo := parts[0] + "/" + parts[1]
			_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}},"updated_at":"2026-10-28T00:00:00Z","mergeable":true,"mergeable_state":"clean"}`,
				number, "legion/"+pull.key, pull.head, repo, versionNewsBase(pull.key), repo)
		case req.Method == http.MethodGet && isRepository && strings.HasSuffix(rest, "/git/ref/heads/main"):
			_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, versionNewsCommit("main"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

func (r *versionNewsLive) rootIssuesFixture() {
	architect, implementer, tester := claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester
	reviewer, merger := claim.RoleReviewer, claim.RoleMerger
	r.tree("a2", false, false, versionNewsMember{phase.Reviewing, []claim.Role{architect, reviewer}})
	r.tree("a2-unmoved", false, false, versionNewsMember{phase.Reviewing, []claim.Role{architect, reviewer}})
	r.tree("a1", true, false, versionNewsMember{phase.Admitted, []claim.Role{architect}})
	r.tree("a3-accepting", true, false, versionNewsMember{phase.Accepting, []claim.Role{architect}})
	r.tree("a3-implementing", true, true, versionNewsMember{phase.Implementing, []claim.Role{architect, implementer}})
	r.tree("a6", false, false, versionNewsMember{phase.Merging, []claim.Role{architect, merger}},
		versionNewsMember{phase.Reviewing, []claim.Role{reviewer}})
	r.tree("r6", true, false, versionNewsMember{phase.Retro, []claim.Role{architect, implementer}},
		versionNewsMember{phase.Implementing, []claim.Role{implementer}}, versionNewsMember{phase.Testing, []claim.Role{tester}})
}

func (r *versionNewsLive) offFixture() {
	architect := claim.RoleArchitect
	r.tree("off", false, false, versionNewsMember{phase.Retro, []claim.Role{architect, claim.RoleImplementer}},
		versionNewsMember{phase.Reviewing, []claim.Role{claim.RoleReviewer}})
}

func (r *versionNewsLive) tree(name string, verification, decision bool, members ...versionNewsMember) {
	tree := &versionNewsTree{name: name}
	for i, shape := range members {
		title := fmt.Sprintf("Approved version news %s, member %d", name, i)
		body := map[string]any{"project": r.cfg.Project, "title": title, "force": true}
		member := &versionNewsIssue{phase: shape.phase, roles: shape.roles}
		if i == 0 {
			body["repo"] = r.repo
			body["spec"] = versionNewsSpec(name, versionNewsDesign, decision)
		} else {
			member.parent = tree.root().key
			body["parent"] = member.parent
		}
		var created struct {
			Key     string `json:"key"`
			Primary string `json:"primary_artifact_id"`
		}
		r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v1/issues", body, &created)
		if created.Key == "" || (i == 0 && created.Primary == "") {
			r.fail("Dispatch created %s with key %q and spec %q", title, created.Key, created.Primary)
		}
		r.dispatchAs(versionNewsPerson, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
		member.key, member.tree = created.Key, created.Key
		if i == 0 {
			tree.spec = created.Primary
		} else {
			member.tree = tree.root().key
		}
		tree.members = append(tree.members, member)
	}
	if verification {
		tree.check = "c-" + name
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v1/issues/"+tree.root().key+"/artifacts",
			map[string]string{"name": "verification.md", "content": versionNewsVerification(tree.check, versionNewsCheck)}, &uploaded)
		if uploaded.Artifact.ID == "" || uploaded.Version.Number != 1 {
			r.fail("the Verification document of %s uploaded as %q at version %d, want a document at version 1", tree.root().key, uploaded.Artifact.ID, uploaded.Version.Number)
		}
		tree.verification = uploaded.Artifact.ID
	}
	r.trees[name] = tree
	keys := make([]string, len(tree.members))
	for i, member := range tree.members {
		keys[i] = fmt.Sprintf("%s %s", member.key, member.phase)
	}
	r.note("tree %s on Dispatch: %s; spec %s, Verification document %q", name, strings.Join(keys, ", "), tree.spec, tree.verification)
}

func versionNewsSpec(tree, design string, decision bool) string {
	spec := "# The " + tree + " tree\n\n## Summary\n\nWhat the " + tree + " tree of the approved version news proof builds.\n\n## Design\n\n" + design + "\n"
	if decision {
		spec += "\n## Decisions\n\n" + versionNewsAsk
	}
	return spec
}

func versionNewsVerification(check, words string) string {
	return "# Verification\n\n:::check{#" + check + ` surface="cli" run="go test ./internal/news/"}` + "\n" + words + "\n:::\n"
}

func (r *versionNewsLive) run(name string, body func()) {
	r.t.Helper()
	r.running, r.named = name, false
	defer func() {
		if r.t.Failed() && !r.named {
			fmt.Printf("FAIL %s: the step stopped on the failure the test log above names\n", name)
		}
	}()
	r.step(name, body)
}

func (r *versionNewsLive) held(format string, args ...any) {
	fmt.Printf("   assert %s: %s\n", r.running, fmt.Sprintf(format, args...))
}

func (r *versionNewsLive) fail(format string, args ...any) {
	r.t.Helper()
	message := fmt.Sprintf(format, args...)
	r.named = true
	fmt.Printf("FAIL %s: %s\n", r.running, message)
	r.t.Fatalf("%s: %s", r.running, message)
}

func (r *versionNewsLive) await(what string, within time.Duration, ready func() (bool, string)) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		ok, seen := ready()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			r.fail("waited %s for %s; last seen: %s", within, what, seen)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *versionNewsLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *versionNewsLive) claimant(member *versionNewsIssue, role claim.Role) *versionNewsClaimant {
	r.t.Helper()
	c, ok := r.claimants[r.token(member.key, role)]
	if !ok {
		r.fail("the %s of %s was never brought to ready", role, member.key)
	}
	return c
}

func (r *versionNewsLive) launches(token claim.Token, calls []fake.Call) int {
	count := 0
	for _, call := range calls {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			count++
		}
	}
	return count
}

func (r *versionNewsLive) connect(member *versionNewsIssue, role claim.Role, before []fake.Call) *versionNewsClaimant {
	t := r.t
	t.Helper()
	token := r.token(member.key, role)
	already := r.launches(token, before)
	r.await("the launch of "+string(token), versionNewsWait, func() (bool, string) {
		calls := r.rt.Calls()
		return r.launches(token, calls) > already, fmt.Sprintf("%d launches of it, %d calls in all", r.launches(token, calls), len(calls))
	})
	launch := lastLaunch(t, r.rt, token)
	session := fmt.Sprintf("ses_%s_%s", strings.ToLower(member.key), role)
	r.notices.holds(string(token), session)
	r.d.answers(token, launch.Generation, session)
	c := &versionNewsClaimant{r: r, token: token, tree: member.tree, issue: member.key, role: role, session: session, generation: launch.Generation}
	r.claimants[token] = c
	return c
}

type versionNewsClaimant struct {
	r          *versionNewsLive
	token      claim.Token
	tree       string
	issue      string
	role       claim.Role
	session    string
	generation uint64
}

// versionNewsMessage is a message that the daemon published to an agent's role topic.
type versionNewsMessage struct {
	at      time.Time
	topic   string
	message string
}

// versionNewsEnvoy is the listener that the daemon publishes through. It keeps when each message came.
type versionNewsEnvoy struct {
	*noticeListener
	t       *testing.T
	heardMu sync.Mutex
	heard   []versionNewsMessage
}

func (e *versionNewsEnvoy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	answer := httptest.NewRecorder()
	e.noticeListener.ServeHTTP(answer, r)
	var published listenerPublish
	if r.Method == http.MethodPost && answer.Code == http.StatusOK && json.Unmarshal(body, &published) == nil {
		e.heardMu.Lock()
		e.heard = append(e.heard, versionNewsMessage{at: time.Now(), topic: published.Topic, message: cmp.Or(published.Payload, published.Message)})
		e.heardMu.Unlock()
	}
	for name, values := range answer.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.Code)
	if _, err := w.Write(answer.Body.Bytes()); err != nil {
		e.t.Logf("answer %s %s: %v", r.Method, r.URL.Path, err)
	}
}

func (c *versionNewsClaimant) name() string { return fmt.Sprintf("the %s of %s", c.role, c.issue) }

func (c *versionNewsClaimant) startTurn() {
	c.r.t.Helper()
	c.r.d.tells(c.token, supervise.StreamTurnStart{Claim: c.token, Generation: c.generation})
	c.r.await(c.name()+" in a turn", versionNewsWait, func() (bool, string) {
		served := c.r.d.claim(c.token)
		return claimHeldIn(served, supervise.StateWorking, nil), fmt.Sprintf("served %s (inTurn %t)", served.State, served.InTurn)
	})
}

func (c *versionNewsClaimant) endTurn() {
	c.r.t.Helper()
	c.r.d.tells(c.token, supervise.StreamTurnEnd{Claim: c.token})
	c.r.await(c.name()+" out of its turn", versionNewsWait, func() (bool, string) {
		served := c.r.d.claim(c.token)
		return !served.InTurn, fmt.Sprintf("served %s (inTurn %t)", served.State, served.InTurn)
	})
}

func (c *versionNewsClaimant) since(mark time.Time) []versionNewsMessage {
	c.r.envoy.heardMu.Lock()
	defer c.r.envoy.heardMu.Unlock()
	var kept []versionNewsMessage
	for _, heard := range c.r.envoy.heard {
		if heard.topic == notify.RoleTopicPrefix+string(c.token) && heard.at.After(mark) {
			kept = append(kept, heard)
		}
	}
	return kept
}

func (c *versionNewsClaimant) awaitMessage(what string, mark time.Time) versionNewsMessage {
	c.r.t.Helper()
	c.r.await(what+" on the role topic of "+c.name(), versionNewsWait, func() (bool, string) {
		return len(c.since(mark)) > 0, fmt.Sprintf("it was sent %d messages in all, none after %s", len(c.since(time.Time{})), mark.UTC().Format(time.RFC3339Nano))
	})
	return c.since(mark)[0]
}

func (r *versionNewsLive) register(architect *versionNewsClaimant, step record.DesignStep, artifact string, version int) {
	r.t.Helper()
	if err := registerGateFact(r.t.Context(), r.apply, r.dispatch.base, r.dispatch.token, architect.issue, step, artifact, version); err != nil {
		r.fail("the registration of %s's %s document %s at version %d: %v", architect.issue, step, artifact, version, err)
	}
	r.note("the registration of %s's %s document %s at version %d, applied through the daemon's fact intake", architect.issue, step, artifact, version)
}

type versionNewsApproval struct {
	ID       string `json:"id"`
	Approval struct {
		Documents []struct {
			ArtifactID string `json:"artifact_id"`
			Version    int    `json:"version"`
		} `json:"documents"`
	} `json:"approval"`
}

func (r *versionNewsLive) requestApproval(architect *versionNewsClaimant, tree *versionNewsTree) versionNewsApproval {
	r.t.Helper()
	body := map[string]any{"actor": map[string]string{"kind": "session", "id": architect.session}, "summary": "The design of the " + tree.name + " tree."}
	if tree.verification != "" {
		body["include_verification"] = true
	}
	var opened struct {
		Ask *versionNewsApproval `json:"ask"`
	}
	r.dispatchAgent(http.MethodPost, "/api/v1/artifacts/"+tree.spec+"/approval-requests", body, http.StatusCreated, &opened)
	if opened.Ask == nil {
		r.fail("the approval request of %s's spec opened no ask", tree.root().key)
	}
	return *opened.Ask
}

func (r *versionNewsLive) approve(artifact string, want int) {
	r.t.Helper()
	var review struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]string{"state": "approved"}, &review)
	if review.Version != want || review.State != "approved" {
		r.fail("%s's review of %s = %s at version %d, want approved at version %d", versionNewsPerson, artifact, review.State, review.Version, want)
	}
	r.note("POST /api/v1/artifacts/%s/reviews as %s: approved version %d", artifact, versionNewsPerson, want)
}

func (r *versionNewsLive) openTree(tree *versionNewsTree) {
	r.t.Helper()
	architect := r.claimant(tree.root(), claim.RoleArchitect)
	r.requestApproval(architect, tree)
	if tree.verification != "" {
		r.register(architect, record.DesignStepCriteria, tree.verification, 1)
	}
	r.register(architect, record.DesignStepSpec, tree.spec, 1)
	r.approve(tree.spec, 1)
	r.awaitSteps(tree, "the gate of "+tree.root().key+" open at version 1", func(views map[record.DesignStep]api.GatedStepView) bool {
		for _, step := range tree.steps() {
			if view := views[step]; view.Status != api.GatedStepApproved || view.CurrentVersion != 1 {
				return false
			}
		}
		return len(views) == len(tree.steps())
	})
	r.held("the setup approval opened the gate of %s at version 1 of %s", tree.root().key, versionNewsStepNames(tree.steps()))
}

func versionNewsStepNames(steps []record.DesignStep) string {
	names := make([]string, len(steps))
	for i, step := range steps {
		names[i] = string(step)
	}
	return strings.Join(names, " and ")
}

func (r *versionNewsLive) newVersion(tree *versionNewsTree, step record.DesignStep, find, with string, want int) {
	r.t.Helper()
	architect := r.claimant(tree.root(), claim.RoleArchitect)
	artifact := tree.spec
	if step == record.DesignStepCriteria {
		artifact = tree.verification
	}
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.dispatchAgent(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": find, "with": with}},
		"actor": map[string]string{"kind": "session", "id": architect.session},
	}, http.StatusOK, &edited)
	if edited.Version == nil || edited.Version.Number != want {
		r.fail("the architect's edit of %s's %s document %s stored version %+v, want version %d", tree.root().key, step, artifact, edited.Version, want)
	}
	r.note("POST /api/v1/artifacts/%s/edits as %s: version %d of %s's %s document", artifact, architect.session, want, tree.root().key, step)
	if len(r.cfg.Gates.Design) == 0 {
		return
	}
	r.awaitSteps(tree, fmt.Sprintf("the %s row of %s closed at version %d", step, tree.root().key, want), func(views map[record.DesignStep]api.GatedStepView) bool {
		view := views[step]
		return view.CurrentVersion == want && view.Status != api.GatedStepApproved
	})
}

func (r *versionNewsLive) awaitSteps(tree *versionNewsTree, what string, ready func(map[record.DesignStep]api.GatedStepView) bool) map[record.DesignStep]api.GatedStepView {
	r.t.Helper()
	var views map[record.DesignStep]api.GatedStepView
	r.await(what, versionNewsWait, func() (bool, string) {
		views = r.gatedSteps(tree.root().key)
		return ready(views), fmt.Sprintf("gatedSteps %s", versionNewsSteps(views))
	})
	return views
}

func (r *versionNewsLive) gatedSteps(key string) map[record.DesignStep]api.GatedStepView {
	r.t.Helper()
	views := map[record.DesignStep]api.GatedStepView{}
	for _, view := range r.stateIssue(key).GatedSteps {
		views[view.Step] = view
	}
	return views
}

func versionNewsSteps(views map[record.DesignStep]api.GatedStepView) string {
	var said []string
	for _, step := range record.DesignSteps() {
		view, ok := views[step]
		if !ok {
			continue
		}
		approved := "none"
		if view.ApprovedVersion != nil {
			approved = strconv.Itoa(*view.ApprovedVersion)
		}
		said = append(said, fmt.Sprintf("%s %s at version %d, approved %s", step, view.Status, view.CurrentVersion, approved))
	}
	if len(said) == 0 {
		return "none"
	}
	return "[" + strings.Join(said, "; ") + "]"
}

func (r *versionNewsLive) stateIssue(key string) api.Issue {
	r.t.Helper()
	issue, ok := r.d.state().Issues[key]
	if !ok {
		r.fail("GET /legion/v1/state records no issue %s", key)
	}
	return issue
}
