package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pcnOtherRepo = "acme/contributor"
	pcnBound     = 15 * time.Second
)

// TestANeedIntoAnotherIssueIsRefusedOrWaitsAndTellsItsArchitect runs two projects on one Dispatch
// with the home project's daemon up. Parent P plans A and D, its child Q plans B after A, and F, an
// issue of the other project, plans same. Dispatch refuses B after D, A after the whole of Q while B
// merges, and needs on a missing task, on prose and on a private project: each answer names the
// reference, and the selected plan and its attempts stay as they were. A removal of a producer's task
// that commits first refuses a later wait on it. A wait that commits first keeps waiting after the
// removal: Dispatch writes one notice to the waiting issue's architect and sends it to the session
// that holds the role, and the daemon, which starts a task the same plan added, never starts the task
// that waits.
func TestANeedIntoAnotherIssueIsRefusedOrWaitsAndTellsItsArchitect(t *testing.T) {
	n := newPCNRun(t)
	home, other := n.home, n.other
	p := n.issue(home, "Parent whose needs are checked", "")
	q := n.issue(home, "Child whose needs are checked", p)
	f := n.issue(other, "Other project's issue whose task is needed", "")
	pdoc, qdoc, fdoc := n.document(p, "a", "d"), n.document(q, "b", "e"), n.document(f, "same")
	n.chosen("the other project's plan", other, f, fdoc, pcnTask("same", "implementer"))
	child := func(bNeeds string, merges bool) []map[string]any {
		b := pcnTask("b", "implementer", bNeeds)
		b["merges"] = merges
		return []map[string]any{b, pcnTask("e", "tester")}
	}
	parent := func(aNeeds ...string) []map[string]any {
		return []map[string]any{pcnTask("a", "implementer", aNeeds...), pcnTask("d", "implementer", pcnRef(q, "b"))}
	}
	n.chosen("the parent's plan with no need on another issue", home, p, pdoc, pcnTask("a", "implementer"), pcnTask("d", "implementer"))
	n.chosen("the child's B needing the parent's A", home, q, qdoc, child(pcnRef(p, "a"), false)...)
	n.chosen("the parent's D needing the child's B", home, p, pdoc, parent()...)

	n.refused("B needing D", home, q, qdoc, child(pcnRef(p, "d"), false), "dependency cycle: task b → "+pcnRef(p, "d")+" → task b")
	missing, prose := pcnRef(q, "missing"), pcnRef(q, n.proseBlock(qdoc))
	n.refused("A needing a task the child's plan lacks", home, p, pdoc, parent(missing), "task a names", missing)
	n.refused("A needing prose of the child's plan document", home, p, pdoc, parent(prose), "task a names", prose)
	n.visibility(other.cfg.Project, "private")
	private := pcnRef(f, "same")
	n.refused("A needing a task of a private project", home, p, pdoc, parent(private), "task a names", private)
	n.visibility(other.cfg.Project, "public")
	n.chosen("the child's B merging itself", home, q, qdoc, child(pcnRef(p, "a"), true)...)
	n.refused("A needing the whole child while B merges", home, p, pdoc, parent("dispatch://"+q), "dependency cycle: "+pcnRef(q, "b"), "task a → dispatch://"+q+" → ")
	n.removedFirst()

	race := n.raceSetup()
	home.boot()
	home.status(race.consumer, "todo")
	architect := n.architect(home, race.consumer)
	n.notices.holds(string(n.architectOf(race.consumer)), architect.session)
	n.start("the waiting consumer's independent task", home, race.consumer, "independent")
	n.waiting("before the wait", home, race.consumer, "dependent")
	n.waitedFirst(race)
	n.told(race.consumer, race.ref)
	n.start("the task the wait's plan added", home, race.consumer, "later")
	n.waiting("after its daemon took the plan that holds the wait", home, race.consumer, "dependent")
	n.unchanged(map[string]string{p: "", q: p, f: "", race.consumer: "", race.producer: ""})
}

// TestAParentsWorkWaitsOnlyForTheChildSiblingAndForeignTasksItNeeds runs two project daemons on one
// Dispatch, each on a Git repository of its own with unrelated histories. Parent P plans A, C, D,
// same and external; its child Q plans B after A, E and its own same; Q's sibling S plans a task after
// B; F, an issue of the other project, plans the same that external waits for. Each need resolves to
// the original issue and task although P and Q both have a task named same. With the daemons up, A,
// C, E and F's task start while Q and S are open, and no waiting task starts. external starts only
// after F's report, B only after A's, D and S's task only after B's: each on the producing issue's
// original attempt, repository and revision that Dispatch saved and that its brief names, in a
// workspace that holds no commit of the other history, while E stays unfinished, Q has no verified
// close, no issue is copied or moved and no history is merged. P's verified close is refused while
// its children are open, and again, with the children closed, while its approved check has no pass.
func TestAParentsWorkWaitsOnlyForTheChildSiblingAndForeignTasksItNeeds(t *testing.T) {
	n := newPCNRun(t)
	home, other := n.home, n.other
	homeMain, otherMain := n.repos[liveRepo].Head(t, "main"), n.repos[pcnOtherRepo].Head(t, "main")
	p := n.issue(home, "Parent with independent work", "")
	q := n.issue(home, "Child with unfinished work", p)
	s := n.issue(home, "Sibling of the child", p)
	f := n.issue(other, "Unrelated issue of the other project", "")
	pdoc := n.document(p, "a", "c", "d", "same", "external")
	qdoc := n.document(q, "b", "e", "same")
	sdoc := n.document(s, "sibling")
	fdoc := n.document(f, "same")
	n.chosen("the other project's plan", other, f, fdoc, pcnTask("same", "implementer"))
	n.chosen("the parent's plan with no need on another issue", home, p, pdoc,
		pcnTask("a", "implementer"), pcnTask("c", "tester"), pcnTask("d", "implementer"),
		pcnTask("same", "implementer", "c"), pcnTask("external", "implementer"))
	n.chosen("the child's B needing the parent's A", home, q, qdoc,
		pcnTask("b", "implementer", pcnRef(p, "a")), pcnTask("e", "tester"), pcnTask("same", "implementer", "e"))
	n.chosen("the sibling's task needing the child's B", home, s, sdoc, pcnTask("sibling", "implementer", pcnRef(q, "b")))
	n.chosen("the parent's D needing the child's B and external needing the other project's same", home, p, pdoc,
		pcnTask("a", "implementer"), pcnTask("c", "tester"), pcnTask("d", "implementer", pcnRef(q, "b")),
		pcnTask("same", "implementer", "c"), pcnTask("external", "implementer", pcnRef(f, "same")))
	n.resolved(home, p, "d", q, "b")
	n.resolved(home, p, "external", f, "same")
	n.resolved(home, q, "b", p, "a")
	n.resolved(home, s, "sibling", q, "b")

	home.boot()
	other.boot()
	for _, key := range []string{p, q, s} {
		home.status(key, "todo")
	}
	other.status(f, "todo")
	n.architect(home, p)
	n.architect(other, f)
	a := n.start("the parent's independent A while its children are open", home, p, "a")
	n.start("the parent's independent C while its children are open", home, p, "c")
	e := n.start("the child's E, which no task needs", home, q, "e")
	x := n.start("the other project's original same", other, f, "same")
	n.waiting("while the other project's same runs", home, p, "external")
	n.waiting("while the parent's A runs", home, q, "b")
	n.waiting("while the child's B has not run", home, p, "d")
	n.waiting("while the child's B has not run", home, s, "sibling")

	fHead := n.commit(pcnOtherRepo, "legion/"+f+".same", otherMain, "same")
	n.report(other, x, f, fHead)
	external := n.start("external on the other project's original result", home, p, "external")
	n.after("external", home, p, external, x)
	n.boundTo("external", n.inputs(home, p, external), f, x.launch.Attempt, pcnOtherRepo, fHead)
	n.assigned("external", home, p, external, f, n.key(other, f, "same"), pcnOtherRepo, fHead, liveRepo)
	if head := n.repos[liveRepo].Head(t, "main"); head != homeMain {
		t.Fatalf("external's start moved the main of %s from %s to %s", liveRepo, homeMain, head)
	}
	if head := n.repos[pcnOtherRepo].Head(t, "main"); head != otherMain {
		t.Fatalf("external's start moved the main of %s from %s to %s", pcnOtherRepo, otherMain, head)
	}
	if slot := typedPlanSlot(t, readTypedPlan(t, other.client, f), "same"); slot.Attempt != x.launch.Attempt {
		t.Fatalf("external's start moved the original same of %s: slot %+v, want attempt %s", f, slot, x.launch.Attempt)
	}

	aHead := n.commit(liveRepo, "legion/"+p+".a", homeMain, "a")
	n.report(home, a, p, aHead)
	b := n.start("the child's B on the parent's A", home, q, "b")
	n.after("the child's B", home, q, b, a)
	n.boundTo("the child's B", n.inputs(home, q, b), p, a.launch.Attempt, liveRepo, aHead)
	n.assigned("the child's B", home, q, b, p, n.key(home, p, "a"), liveRepo, aHead, liveRepo)
	n.waiting("while the child's B runs", home, p, "d")
	bHead := n.commit(liveRepo, "legion/"+q+".b", aHead, "b")
	n.report(home, b, q, bHead)
	d := n.start("the parent's D on the child's B", home, p, "d")
	n.after("the parent's D", home, p, d, b)
	n.boundTo("the parent's D", n.inputs(home, p, d), q, b.launch.Attempt, liveRepo, bHead)
	n.assigned("the parent's D", home, p, d, q, n.key(home, q, "b"), liveRepo, bHead, liveRepo)
	sibling := n.start("the sibling's task on the child's B", home, s, "sibling")
	n.after("the sibling's task", home, s, sibling, b)
	n.boundTo("the sibling's task", n.inputs(home, s, sibling), q, b.launch.Attempt, liveRepo, bHead)
	n.assigned("the sibling's task", home, s, sibling, q, n.key(home, q, "b"), liveRepo, bHead, liveRepo)

	qv := readTypedPlan(t, home.client, q)
	if slot := typedPlanSlot(t, qv, "e"); slot.Attempt != e.launch.Attempt || pcnAttempt(t, qv, e.launch.Attempt).Report != nil {
		t.Fatalf("D's start moved the child's unrelated E: slot %+v, want attempt %s still running unreported", slot, e.launch.Attempt)
	}
	if closing := n.closeState(q); scratchIssueOf(t, n.board.base, q).Status == "done" || !qv.Open || closing.Disposition != nil {
		t.Fatalf("D's start on B's work milestone closed the child %s: open %t, close %+v", q, qv.Open, closing)
	}
	n.waiting("while the parent's C is unfinished", home, p, "same")
	n.unchanged(map[string]string{p: "", q: p, s: p, f: ""})
	n.noMerge()

	n.closeRefused(p, "CLOSE_CHILD_OPEN", q)
	check := n.approvedCheck(p)
	for _, key := range []string{q, s} {
		dispatchCallAs(t, n.board.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, nil, asPerson)
	}
	n.closeRefused(p, "CLOSE_CHECK_PENDING", check)
}

type pcnRun struct {
	t        *testing.T
	board    *scratchDispatch
	github   *keepsGitHub
	home     *keepsRig
	other    *keepsRig
	clients  map[*keepsRig]*http.Client
	created  map[string]int
	repos    map[string]*githubtest.GitRepo
	notices  *pcnEnvoy
	reported map[string]time.Time
}

func newPCNRun(t *testing.T) *pcnRun {
	t.Helper()
	natsURL := testnats.URL(t)
	n := &pcnRun{t: t, github: newKeepsGitHub(t), clients: map[*keepsRig]*http.Client{}, created: map[string]int{}, notices: &pcnEnvoy{holders: map[string]string{}}, reported: map[string]time.Time{},
		repos: map[string]*githubtest.GitRepo{liveRepo: githubtest.GitRepository(t, "acme", "widgets", "main"),
			pcnOtherRepo: githubtest.GitRepository(t, "acme", "contributor", "main")}}
	n.github.extra = n.serveRepository
	envoy := httptest.NewServer(n.notices)
	t.Cleanup(envoy.Close)
	identity := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(identity, []byte("pcn-dispatch-identity\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: n.githubFor("dispatch"),
		env: append(slices.Clone(createsStaged), "ENVOY_URL="+envoy.URL, "ENVOY_ACCOUNT_TOKEN_FILE="+identity)})
	conn, err := pgx.Connect(t.Context(), n.board.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer conn.Close(t.Context())
	var known []string
	fence := uuid.NewString()
	if err := conn.QueryRow(t.Context(), `select public.begin_qualified_need_activation($1)::text[]`, fence).Scan(&known); err != nil || known == nil || len(known) != 0 {
		t.Fatalf("fence the scratch Dispatch database for needs into other issues: %v, %v", known, err)
	}
	var activated bool
	if err := conn.QueryRow(t.Context(), `select public.finish_qualified_need_activation($1, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate needs into other issues: %t, %v", activated, err)
	}
	n.home = n.daemon(natsURL, liveRepo, 4)
	n.other = n.daemon(natsURL, pcnOtherRepo, 2)
	return n
}

func (n *pcnRun) serveRepository(w http.ResponseWriter, r *http.Request, _, owner, name, tail string) bool {
	repo := n.repos[owner+"/"+name]
	if repo == nil || r.Method != http.MethodGet {
		return repo != nil && repo.Handler(w, r)
	}
	if repo.Handler(w, r) {
		return true
	}
	ref, commits := strings.CutPrefix(tail, "commits/")
	switch {
	case tail == "branches/main":
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]string{"sha": repo.Head(n.t, "main")}})
	case commits && strings.HasSuffix(ref, "/pulls"):
		_, _ = io.WriteString(w, `[]`)
	case commits:
		sha, err := pcnGit(repo.Dir(), "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
		if err != nil {
			http.Error(w, `{"message":"No commit found for SHA: `+ref+`"}`, http.StatusUnprocessableEntity)
			return true
		}
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			_, _ = io.WriteString(w, sha)
			return true
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"sha": sha})
	default:
		return false
	}
	return true
}

func pcnGit(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

func (n *pcnRun) commit(repository, branch, from, file string) string {
	n.t.Helper()
	repo := n.repos[repository]
	if _, err := pcnGit(repo.Dir(), "update-ref", "refs/heads/"+branch, from); err != nil {
		n.t.Fatalf("start %s of %s at %s: %v", branch, repository, from, err)
	}
	return repo.Commit(n.t, branch, map[string]string{file + ".txt": "The work of " + file + ".\n"}, "Do "+file)
}

func (n *pcnRun) githubFor(sender string) string {
	g := n.github
	return githubtest.Server(n.t, githubtest.Spec{
		Record: func(r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.requests = append(g.requests, keepsRequest{sender: sender, method: r.Method, path: r.URL.Path})
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/installation/repositories" {
				_, _ = io.WriteString(w, `{"total_count":2,"repositories":[{"full_name":"`+liveRepo+`"},{"full_name":"`+pcnOtherRepo+`"}]}`)
				return
			}
			g.serve(n.t, sender, w, r)
		},
	})
}

func (n *pcnRun) daemon(natsURL, repository string, admission int) *keepsRig {
	t := n.t
	t.Helper()
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return n.board.base })
	cfg.AdmissionCap = admission
	cfg.Gates.Design = config.DesignGateOff.Steps()
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(n.board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &keepsRig{t: t, cfg: cfg, board: n.board, sent: &keepsSends{}, github: n.github, listen: newNoticeListener()}
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.sent.add(message)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		r.listen.ServeHTTP(w, req)
	}))
	t.Cleanup(envoy.Close)
	r.cfg.EnvoyURL = envoy.URL
	dispatchCall(t, n.board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Needs " + cfg.Project}, nil)
	dispatchCall(t, n.board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project, map[string]string{"default_repository": repository}, nil)
	r.client = typedPlanDispatchClient(t, r.cfg)
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.built = &built{}
	r.o = fakeRuntime(r.rt, r.built)
	r.o.githubAPI, r.o.workflowTokens = n.githubFor("daemon "+cfg.Project), &workflowTokenRecorder{}
	r.o.outboxSweep = 100 * time.Millisecond
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), r.cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the %s daemon to scratch Dispatch: %v", cfg.Project, err)
	}
	n.clients[r] = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	return r
}

func (n *pcnRun) issue(r *keepsRig, title, parent string) string {
	n.t.Helper()
	n.created[r.cfg.Project]++
	return createBlockersIssue(n.t, n.board.base, r.cfg.Project, title, parent, nil)
}

func (n *pcnRun) document(issue string, tasks ...string) string {
	n.t.Helper()
	var text strings.Builder
	text.WriteString("## Prose\n\nThis paragraph names no executable task.\n\n")
	for _, task := range tasks {
		text.WriteString(":::plan_task{#" + task + "}\nPerform " + task + ".\n:::\n\n")
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCallAs(n.t, n.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]any{"name": "plan.md", "content": text.String()}, &uploaded, asSession)
	if uploaded.Artifact.ID == "" {
		n.t.Fatalf("Dispatch kept no plan document for %s", issue)
	}
	return uploaded.Artifact.ID
}

func (n *pcnRun) proseBlock(document string) string {
	n.t.Helper()
	var blocks []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	dispatchCall(n.t, n.board.base, http.MethodGet, "/api/v1/artifacts/"+document+"/blocks", nil, &blocks)
	for _, block := range blocks {
		if block.Type == "heading" {
			return block.ID
		}
	}
	n.t.Fatalf("the plan document %s holds no prose heading: %+v", document, blocks)
	return ""
}

func pcnTask(id, role string, needs ...string) map[string]any {
	return map[string]any{"id": id, "role": role, "merges": false, "needs": append([]string{}, needs...)}
}

func pcnRef(issue, task string) string {
	return dispatch.DocumentRef(issue, false, "plan-md") + "#b-" + task
}

func (n *pcnRun) planBody(r *keepsRig, document string, generation int, tasks ...map[string]any) map[string]any {
	return map[string]any{
		"source": "owner", "generation": generation, "plan_group": "owner", "tasks": tasks, "artifact_id": document, "version": 1,
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)},
	}
}

func (n *pcnRun) choose(r *keepsRig, issue, document string, generation int, tasks ...map[string]any) (int, []byte) {
	n.t.Helper()
	return dispatchAnswerWithClient(n.t, n.clients[r], n.board.base, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+uuid.NewString(),
		n.planBody(r, document, generation, tasks...), func(*http.Request) {})
}

func (n *pcnRun) generation(r *keepsRig, issue string) int {
	n.t.Helper()
	if plan := readTypedPlan(n.t, r.client, issue).Plan; plan != nil {
		return int(plan.Generation) + 1
	}
	return 1
}

func (n *pcnRun) chosen(what string, r *keepsRig, issue, document string, tasks ...map[string]any) {
	n.t.Helper()
	if status, answer := n.choose(r, issue, document, n.generation(r, issue), tasks...); status != http.StatusOK {
		n.t.Fatalf("%s: selecting the plan of %s answered %d %s, want 200", what, issue, status, answer)
	}
}

func (n *pcnRun) refused(what string, r *keepsRig, issue, document string, tasks []map[string]any, naming ...string) {
	n.t.Helper()
	before := readTypedPlan(n.t, r.client, issue)
	status, answer := n.choose(r, issue, document, n.generation(r, issue), tasks...)
	after := readTypedPlan(n.t, r.client, issue)
	if before.Plan == nil || after.Plan == nil || after.Plan.ID != before.Plan.ID || after.Plan.Generation != before.Plan.Generation {
		n.t.Fatalf("%s: Dispatch selected the new plan of %s, %+v in place of %+v (answer %d %s)", what, issue, after.Plan, before.Plan, status, answer)
	}
	if len(after.Attempts) != len(before.Attempts) {
		n.t.Fatalf("%s: the refused plan of %s started work: %d attempts, want the %d before it", what, issue, len(after.Attempts), len(before.Attempts))
	}
	if status != http.StatusBadRequest {
		n.t.Fatalf("%s: selecting the plan of %s answered %d %s, want 400", what, issue, status, answer)
	}
	for _, name := range naming {
		if !strings.Contains(string(answer), name) {
			n.t.Fatalf("%s: the refusal of the plan of %s is %s, want it to name %q", what, issue, answer, name)
		}
	}
}

func (n *pcnRun) resolved(r *keepsRig, issue, id, target, targetID string) {
	n.t.Helper()
	view := readTypedPlan(n.t, r.client, issue)
	want := n.key(n.rigOf(target), target, targetID)
	for _, task := range view.Plan.Tasks {
		if task.ID != id {
			continue
		}
		if len(task.QualifiedNeeds) != 1 || task.QualifiedNeeds[0].Issue != target || task.QualifiedNeeds[0].TaskKey != want ||
			task.QualifiedNeeds[0].TaskKey == n.key(r, issue, targetID) && issue != target {
			n.t.Fatalf("the task %s of %s resolved its needs to %+v, want the task %s (%s) of %s", id, issue, task.QualifiedNeeds, targetID, want, target)
		}
		return
	}
	n.t.Fatalf("the selected plan of %s has no task %s", issue, id)
}

func (n *pcnRun) rigOf(issue string) *keepsRig {
	if strings.HasPrefix(issue, n.other.cfg.Project+"-") {
		return n.other
	}
	return n.home
}

func (n *pcnRun) key(r *keepsRig, issue, id string) string {
	n.t.Helper()
	for _, slot := range readTypedPlan(n.t, r.client, issue).Tasks {
		if slot.ID == id {
			return slot.Key
		}
	}
	return ""
}

func (n *pcnRun) visibility(project, visibility string) {
	n.t.Helper()
	conn, err := pgx.Connect(n.t.Context(), n.board.database)
	if err != nil {
		n.t.Fatal(err)
	}
	defer conn.Close(n.t.Context())
	if result, err := conn.Exec(n.t.Context(), `update projects set visibility = $2 where key = $1`, project, visibility); err != nil || result.RowsAffected() != 1 {
		n.t.Fatalf("make the project %s %s: %s, %v", project, visibility, result, err)
	}
}

type pcnWrite struct {
	label  string
	client *http.Client
	path   string
	body   map[string]any
}

type pcnAnswer struct {
	status int
	body   []byte
	err    error
}

func (w pcnWrite) send(ctx context.Context, base string, out chan<- pcnAnswer) {
	data, err := json.Marshal(w.body)
	if err != nil {
		out <- pcnAnswer{err: err}
		return
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, base+w.path, bytes.NewReader(data))
	if err != nil {
		out <- pcnAnswer{err: err}
		return
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := w.client.Do(request)
	if err != nil {
		out <- pcnAnswer{err: err}
		return
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	out <- pcnAnswer{status: response.StatusCode, body: body, err: err}
}

func (n *pcnRun) write(label string, r *keepsRig, issue, document string, tasks ...map[string]any) (pcnWrite, string) {
	plan := uuid.NewString()
	return pcnWrite{label: label, client: n.clients[r], path: "/api/v2/issues/" + issue + "/plans/" + plan, body: n.planBody(r, document, n.generation(r, issue), tasks...)}, plan
}

func (n *pcnRun) inOrder(root string, writes ...pcnWrite) []pcnAnswer {
	t := n.t
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, n.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	barrier, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(x'54524545'::int, hashtext($1))`, root); err != nil {
		t.Fatal(err)
	}
	pending := make([]chan pcnAnswer, len(writes))
	for i, w := range writes {
		pending[i] = make(chan pcnAnswer, 1)
		go w.send(ctx, n.board.base, pending[i])
		if !testwait.Holds(pcnBound, testwait.Poll, func() bool {
			select {
			case early := <-pending[i]:
				t.Fatalf("%s answered %d %s before the issue tree of %s let it commit (%v)", w.label, early.status, early.body, root, early.err)
			default:
			}
			var waiting int
			if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())
				and classid = x'54524545'::int::oid`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == i+1
		}) {
			t.Fatalf("%s did not queue behind the issue tree of %s within %s", w.label, root, pcnBound)
		}
	}
	if err := barrier.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	answers := make([]pcnAnswer, len(writes))
	for i, w := range writes {
		select {
		case answers[i] = <-pending[i]:
		case <-time.After(pcnBound):
			t.Fatalf("%s did not answer within %s of the issue tree's release", w.label, pcnBound)
		}
		if answers[i].err != nil {
			t.Fatalf("%s: %v", w.label, answers[i].err)
		}
	}
	return answers
}

type pcnRace struct {
	producer, consumer, pdoc, cdoc, ref string
}

func (n *pcnRun) raceIssues(producerTitle, consumerTitle string) pcnRace {
	n.t.Helper()
	producer := n.issue(n.other, producerTitle, "")
	consumer := n.issue(n.home, consumerTitle, "")
	race := pcnRace{producer: producer, consumer: consumer, pdoc: n.document(producer, "target", "remaining"),
		cdoc: n.document(consumer, "dependent", "independent", "later"), ref: pcnRef(producer, "target")}
	n.chosen("the producer's plan with the target", n.other, producer, race.pdoc, pcnTask("target", "implementer"), pcnTask("remaining", "implementer"))
	return race
}

func (n *pcnRun) removedFirst() {
	t := n.t
	t.Helper()
	race := n.raceIssues("Service retiring a route first", "Caller subscribing afterward to that route")
	n.chosen("the consumer's plan with no wait", n.home, race.consumer, race.cdoc, pcnTask("dependent", "implementer"), pcnTask("independent", "implementer"))
	prior := readTypedPlan(t, n.home.client, race.consumer).Plan.ID
	wait, _ := n.write("the wait", n.home, race.consumer, race.cdoc, pcnTask("dependent", "implementer", race.ref), pcnTask("independent", "implementer"))
	remove, _ := n.write("the removal", n.other, race.producer, race.pdoc, pcnTask("remaining", "implementer"))
	answers := n.inOrder(race.producer, remove, wait)
	if answers[0].status != http.StatusOK || answers[1].status != http.StatusBadRequest || !strings.Contains(string(answers[1].body), race.ref) {
		t.Fatalf("with the removal committed first, the removal answered %d %s and the wait %d %s, want 200 and a refusal naming %s",
			answers[0].status, answers[0].body, answers[1].status, answers[1].body, race.ref)
	}
	if selected := readTypedPlan(t, n.home.client, race.consumer).Plan.ID; selected != prior {
		t.Fatalf("the refused wait moved the selected plan of %s from %s to %s", race.consumer, prior, selected)
	}
}

func (n *pcnRun) raceSetup() pcnRace {
	n.t.Helper()
	race := n.raceIssues("Library dropping an endpoint late", "Client registering early for that endpoint")
	n.chosen("the consumer's plan waiting on the producer's remaining task", n.home, race.consumer, race.cdoc,
		pcnTask("dependent", "implementer", pcnRef(race.producer, "remaining")), pcnTask("independent", "implementer"))
	return race
}

func (n *pcnRun) waitedFirst(race pcnRace) {
	t := n.t
	t.Helper()
	wait, waitPlan := n.write("the wait", n.home, race.consumer, race.cdoc,
		pcnTask("dependent", "implementer", race.ref), pcnTask("independent", "implementer"), pcnTask("later", "implementer"))
	remove, _ := n.write("the removal", n.other, race.producer, race.pdoc, pcnTask("remaining", "implementer"))
	answers := n.inOrder(race.producer, wait, remove)
	if answers[0].status != http.StatusOK || answers[1].status != http.StatusOK {
		t.Fatalf("with the wait committed first, the wait answered %d %s and the removal %d %s, want both 200",
			answers[0].status, answers[0].body, answers[1].status, answers[1].body)
	}
	view := readTypedPlan(t, n.home.client, race.consumer)
	if slot := typedPlanSlot(t, view, "dependent"); view.Plan == nil || view.Plan.ID != waitPlan || slot.Ready || slot.Attempt != "" {
		t.Fatalf("the removal of %s left the committed wait %+v under plan %+v, want it waiting under %s", race.ref, slot, view.Plan, waitPlan)
	}
	to := "dispatch://role/" + string(n.architectOf(race.consumer))
	var notices int
	for _, event := range scratchEventsOf(t, n.board.base, race.consumer) {
		if event.Type == "comment.created" && strings.Contains(string(event.Payload), to) && strings.Contains(string(event.Payload), race.ref) {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("the architect of %s received %d notices of the removal of %s addressed to %s, want 1", race.consumer, notices, race.ref, to)
	}
}

func (n *pcnRun) architectOf(issue string) claim.Token {
	n.t.Helper()
	project, err := claim.ProjectToken(n.rigOf(issue).cfg.Project)
	if err != nil {
		n.t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		n.t.Fatal(err)
	}
	return token
}

func (n *pcnRun) told(issue, ref string) {
	t := n.t
	t.Helper()
	role := string(n.architectOf(issue))
	conn, err := pgx.Connect(t.Context(), n.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	var states []string
	var published []pcnPost
	if !testwait.Holds(pcnBound, 100*time.Millisecond, func() bool {
		rows, err := conn.Query(t.Context(), `select d.target || ' ' || d.state || coalesce(': ' || d.last_error, '') from delivery_intents d join comments c on c.id = d.post_id
			where d.post_kind = 'comment' and c.issue_key = $1 and c.body like '%' || $2 || '%' order by d.attempt`, issue, ref)
		if err != nil {
			t.Fatal(err)
		}
		if states, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		published = nil
		for _, publish := range n.notices.on(role) {
			if strings.Contains(publish.body, ref) {
				published = append(published, publish)
			}
		}
		return slices.Contains(states, "role:"+role+" sent") && len(published) > 0
	}) {
		t.Fatalf("within %s Dispatch did not send the notice of the removal of %s to the holder of %s: delivery intents %q, writes to the Envoy stand-in %+v",
			pcnBound, ref, role, states, n.notices.all())
	}
	if len(published) != 1 {
		t.Fatalf("Dispatch sent the notice of the removal of %s to the holder of %s %d times, want once: %+v", ref, role, len(published), published)
	}
}

func (n *pcnRun) waiting(when string, r *keepsRig, issue, id string) {
	n.t.Helper()
	slot := typedPlanSlot(n.t, readTypedPlan(n.t, r.client, issue), id)
	if slot.Attempt != "" {
		n.t.Fatalf("%s, the daemon started the task %s of %s as attempt %s, want it waiting", when, id, issue, slot.Attempt)
	}
	if slot.Ready {
		n.t.Fatalf("%s, the task %s of %s is ready, want it waiting", when, id, issue)
	}
}

func (n *pcnRun) architect(r *keepsRig, issue string) *keepsAgent {
	n.t.Helper()
	if !testwait.Holds(pcnBound, 50*time.Millisecond, func() bool {
		return slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Issue == issue && call.Spec.Role == claim.RoleArchitect
		})
	}) {
		n.t.Fatalf("within %s the daemon of %s spawned no architect of %s", pcnBound, r.cfg.Project, issue)
	}
	return r.answerArchitect(issue)
}

func (n *pcnRun) start(what string, r *keepsRig, issue, id string) *keepsAgent {
	n.t.Helper()
	var slot dispatch.WorkflowTaskSlot
	if !testwait.Holds(pcnBound, 100*time.Millisecond, func() bool {
		slot = typedPlanSlot(n.t, readTypedPlan(n.t, r.client, issue), id)
		return slot.Attempt != ""
	}) {
		n.t.Fatalf("%s: within %s the daemon took no attempt of the task %s of %s: %+v", what, pcnBound, id, issue, slot)
	}
	return r.startTask(issue, id)
}

func (n *pcnRun) report(r *keepsRig, worker *keepsAgent, issue, commit string) {
	t := n.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(worker.session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	submission := report.Submission{Launch: worker.launch.Launch, BindingID: worker.launch.BindingID,
		Facts: report.Facts{Summary: "Finished " + issue + ".", Commit: commit, Body: `{}`}}
	n.reported[worker.launch.Attempt] = time.Now()
	status, answer := dispatchAnswerWithClient(t, client, n.board.base, http.MethodPut, "/api/v2/issues/"+issue+"/runs/"+worker.launch.Attempt+"/reports",
		submission, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
			request.Header.Set("Idempotency-Key", uuid.NewString())
		})
	if status != http.StatusOK {
		t.Fatalf("the report of attempt %s of %s answered %d %s, want 200", worker.launch.Attempt, issue, status, answer)
	}
}

func pcnAttempt(t *testing.T, view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	t.Helper()
	for _, attempt := range view.Attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("the workflow of %s has no attempt %s", view.Issue, id)
	return dispatch.WorkflowAttempt{}
}

func (n *pcnRun) inputs(r *keepsRig, issue string, worker *keepsAgent) []dispatch.WorkflowDependencyInput {
	n.t.Helper()
	return pcnAttempt(n.t, readTypedPlan(n.t, r.client, issue), worker.launch.Attempt).Definition.DependencyInputs
}

func (n *pcnRun) boundTo(what string, inputs []dispatch.WorkflowDependencyInput, issue, attempt, repository, revision string) {
	n.t.Helper()
	if len(inputs) != 1 || inputs[0].Issue != issue || inputs[0].Attempt != attempt {
		n.t.Fatalf("%s started on the inputs %+v, want the one original attempt %s of %s", what, inputs, attempt, issue)
	}
	if inputs[0].Repository != repository || inputs[0].Revision != revision {
		n.t.Fatalf("%s started on %s's revision %q of the repository %q, want %s of %s", what, issue, inputs[0].Revision, inputs[0].Repository, revision, repository)
	}
}

func (n *pcnRun) after(what string, r *keepsRig, issue string, worker, producer *keepsAgent) {
	n.t.Helper()
	started := pcnAttempt(n.t, readTypedPlan(n.t, r.client, issue), worker.launch.Attempt).StartedAt
	reported, ok := n.reported[producer.launch.Attempt]
	if started == nil || !ok || started.Before(reported) {
		n.t.Fatalf("%s started at %v, want it after the report of attempt %s sent at %v", what, started, producer.launch.Attempt, reported)
	}
}

func (n *pcnRun) assigned(what string, r *keepsRig, issue string, worker *keepsAgent, inputIssue, inputKey, inputRepository, inputRevision, repository string) {
	t := n.t
	t.Helper()
	if line := "Required result from " + inputIssue + " (" + inputKey + ") in " + inputRepository + " at " + inputRevision + "."; !slices.Contains(strings.Split(worker.prompt.Message, "\n"), line) {
		t.Fatalf("the brief of %s lacks the line %q: %s", what, line, worker.prompt.Message)
	}
	launches := pcnAttempt(t, readTypedPlan(t, r.client, issue), worker.launch.Attempt).Launches
	if len(launches) == 0 || launches[len(launches)-1].Placement == nil {
		t.Fatalf("%s has no placed launch: %+v", what, launches)
	}
	placement := *launches[len(launches)-1].Placement
	from := cmp.Or(placement.CheckoutRevision, placement.Revision, n.repos[repository].Head(t, "main"))
	if !strings.EqualFold(placement.Repository, repository) {
		t.Fatalf("%s was placed in %s, want %s", what, placement.Repository, repository)
	}
	history, err := pcnGit(n.repos[repository].Dir(), "rev-list", from)
	if err != nil || from == "" {
		t.Fatalf("%s's workspace start %q is not a commit of %s (placement %+v): %v", what, from, repository, placement, err)
	}
	for foreign, repo := range n.repos {
		if foreign == repository {
			continue
		}
		unrelated, err := pcnGit(repo.Dir(), "rev-list", "--all")
		if err != nil {
			t.Fatal(err)
		}
		for _, commit := range strings.Fields(unrelated) {
			if strings.Contains(history, commit) {
				t.Fatalf("%s's workspace at %s holds the commit %s of the unrelated history of %s", what, from, commit, foreign)
			}
		}
	}
}

func (n *pcnRun) unchanged(parents map[string]string) {
	t := n.t
	t.Helper()
	for key, want := range parents {
		if got := scratchIssueOf(t, n.board.base, key).Parent; (got == nil) != (want == "") || got != nil && *got != want {
			t.Fatalf("the parent of %s is %v, want %q", key, got, want)
		}
	}
	conn, err := pgx.Connect(t.Context(), n.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	for project, want := range n.created {
		var held int
		if err := conn.QueryRow(t.Context(), `select count(*) from issues where key like $1 || '-%'`, project).Scan(&held); err != nil || held != want {
			t.Fatalf("Dispatch holds %d issues of %s, want the %d the test created (%v)", held, project, want, err)
		}
	}
}

func (n *pcnRun) noMerge() {
	n.t.Helper()
	n.github.mu.Lock()
	requests := slices.Clone(n.github.requests)
	n.github.mu.Unlock()
	for _, request := range requests {
		if request.write() && (strings.HasSuffix(request.path, "/merges") || strings.HasSuffix(request.path, "/merge") || strings.Contains(request.path, "/git/refs/heads/")) {
			n.t.Fatalf("a Git history was merged or moved: %s", request)
		}
	}
}

type pcnCloseState struct {
	Revision int64  `json:"revision"`
	State    string `json:"state"`
	Blockers []struct {
		Rule string   `json:"rule"`
		Keys []string `json:"keys"`
	} `json:"blockers"`
	Disposition *string `json:"disposition"`
}

func (n *pcnRun) closeState(issue string) pcnCloseState {
	n.t.Helper()
	status, answer := dispatchAnswerWithClient(n.t, n.clients[n.rigOf(issue)], n.board.base, http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, func(*http.Request) {})
	var state pcnCloseState
	if err := json.Unmarshal(answer, &state); status != http.StatusOK || err != nil {
		n.t.Fatalf("read the close state of %s: %d %s (%v)", issue, status, answer, err)
	}
	return state
}

func (n *pcnRun) closeRefused(issue, code, naming string) {
	t := n.t
	t.Helper()
	state := n.closeState(issue)
	if code == "CLOSE_CHECK_PENDING" && (len(state.Blockers) != 1 || state.Blockers[0].Rule != code || !slices.Contains(state.Blockers[0].Keys, naming)) {
		t.Fatalf("%s's close is blocked by %+v, want only %s naming %s", issue, state.Blockers, code, naming)
	}
	if len(state.Blockers) == 0 || state.Blockers[0].Rule != code || !slices.Contains(state.Blockers[0].Keys, naming) {
		t.Fatalf("%s's close is blocked first by %+v, want %s naming %s", issue, state.Blockers, code, naming)
	}
	_, err := n.rigOf(issue).client.RequestClose(t.Context(), issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: state.Revision})
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Code != code || !strings.Contains(refusal.Message, naming) {
		t.Fatalf("the verified close of %s answered %v, want %s naming %s", issue, err, code, naming)
	}
	if status := scratchIssueOf(t, n.board.base, issue).Status; status == "done" {
		t.Fatalf("the refused close left %s %s, want it open", issue, status)
	}
}

func (n *pcnRun) approvedCheck(issue string) string {
	n.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCallAs(n.t, n.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]any{"name": "verification.md", "content": ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the parent's work.\n:::\n"}, &uploaded, asSession)
	dispatchCallAs(n.t, n.board.base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/reviews", map[string]string{"state": "approved"}, nil, asPerson)
	return "d1"
}

type pcnPost struct {
	path, role, session, body string
}

type pcnEnvoy struct {
	mu      sync.Mutex
	holders map[string]string
	posts   []pcnPost
}

func (e *pcnEnvoy) holds(role, session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.holders[role] = session
}

func (e *pcnEnvoy) on(role string) []pcnPost {
	e.mu.Lock()
	defer e.mu.Unlock()
	var found []pcnPost
	for _, post := range e.posts {
		if post.role == role || post.session != "" && post.session == e.holders[role] {
			found = append(found, post)
		}
	}
	return found
}

func (e *pcnEnvoy) all() []pcnPost {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.posts)
}

func (e *pcnEnvoy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		holder, held := e.holders[role]
		if !held {
			writeUnclaimed(w, "role "+role+" is unclaimed")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": holder, "holder_state": notify.StateLive,
			"last_seen": time.Now().UnixMilli(), "capabilities": []string{"steer", "aside", "btw"}})
		return
	}
	body, _ := io.ReadAll(r.Body)
	var request struct {
		Topic         string `json:"topic"`
		TargetSession string `json:"target_session"`
		Role          string `json:"role"`
	}
	_ = json.Unmarshal(body, &request)
	post := pcnPost{path: r.Method + " " + r.URL.Path, role: cmp.Or(strings.TrimPrefix(request.Topic, notify.RoleTopicPrefix), request.Role),
		session: request.TargetSession, body: string(body)}
	e.posts = append(e.posts, post)
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		return
	}
	recipient := cmp.Or(post.session, e.holders[post.role])
	_ = json.NewEncoder(w).Encode(map[string]any{"event_id": uuid.NewString(), "holder": recipient, "holder_state": notify.StateLive,
		"recipient": recipient, "recipient_state": notify.StateLive, "state": "delivered"})
}
