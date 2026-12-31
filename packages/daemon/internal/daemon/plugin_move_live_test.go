//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	moveOldContract = 411
	moveNewContract = 412
	moveUnsaved     = "plugin-move-unsaved.txt"
)

const moveLook = `cd "${LEGION_WORKSPACE:-$PWD}" || exit 1
echo "MOVE-FILE $(sha256sum < plugin-move-unsaved.txt | cut -d' ' -f1)"
echo "MOVE-HOSTS $(getent hosts api.github.com codeload.github.com registry.npmjs.org | tr '\n' ';')"
for p in $(cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n' | grep -oE '/[^ :,]*/pi-(legion|envoy)' | sort -u); do
  echo "MOVE-PLUGIN $p $(tr -d ' \n' < "$p/package.json" | grep -oE '"(version|daemonApiVersion)":[^,}]*' | tr '\n' ' ')"
  for b in superpowers compound-engineering; do
    [ -d "$p/node_modules/$b" ] && echo "MOVE-BUNDLED $p $b $(find "$p/node_modules/$b/skills" -name SKILL.md | wc -l) skills"
  done
done
ls -d "$HOME"/.omp/profiles/*/legion-plugins/g* "$HOME"/legion-plugins/g* 2>/dev/null
true`

type moveRoot struct {
	n       int
	issue   string
	token   claim.Token
	tester  claim.Token
	marker  string
	pod     upgradePod
	session string
	sum     string
}

type moveChange struct {
	At       time.Time `json:"at"`
	Claim    string    `json:"claim"`
	State    string    `json:"state"`
	Contract int       `json:"contract"`
	Session  string    `json:"session"`
	Failures int       `json:"launchFailures"`
	Start    string    `json:"lastStartFailure,omitempty"`
	Death    string    `json:"lastDeathCause,omitempty"`
	Failure  any       `json:"failure,omitempty"`
	Suspend  string    `json:"suspendedBy,omitempty"`
}

type moveFault struct {
	Fault    string      `json:"fault"`
	Pod      []string    `json:"podSays,omitempty"`
	Issue    string      `json:"issue"`
	Since    time.Time   `json:"since"`
	Seconds  int         `json:"seconds"`
	Fetches  []moveFetch `json:"fetches"`
	Launches int         `json:"launches"`
	Last     moveChange  `json:"last"`
}

type moveReport struct {
	Roots    []string            `json:"roots"`
	Starts   map[string][]string `json:"starts"`
	Faults   []moveFault         `json:"faults"`
	Catalogs map[string][]string `json:"catalogs"`
	Looks    map[string]string   `json:"looks"`
	Readers  map[string]any      `json:"readers"`
}

type moveRun struct {
	*upgradeRun
	act      *moveModel
	files    *moveFiles
	moveCA   string
	appKey   string
	programs [2]string
	home     string
	dispatch string
	late     *moveRoot
	port     int
	stream   int
	p        *moveProgram
	roots    []*moveRoot
	js       jetstream.JetStream
	seqs     map[string]int64
	moved    time.Time
	found    moveReport

	mu      sync.Mutex
	changes []moveChange
}

//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live).
func TestAPluginMoveKeepsEveryRoleLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newMoveRun(t)
	defer r.writeMoveReport()
	run := func(name string, body func(s *upgradeStep)) bool {
		return t.Run(name, func(sub *testing.T) {
			whole := r.t
			r.t = sub
			defer func() { r.t = whole }()
			r.step(name, body)
		})
	}
	if !run("the-old-daemon-starts-every-role", r.oldDaemon) {
		return
	}
	run("control-the-old-plugin-shows-no-private-event", r.controlOldPlugin)
	if !run("the-project-is-paused-and-the-new-daemon-starts", r.move) {
		return
	}
	run("the-paced-start-and-a-second-pause", r.paced)
	run("the-updated-role-keeps-its-pod-file-and-session-and-shows-private-events", r.goodCase)
	run("the-file-host-answers-404-to-the-launch-limit", r.launchLimit)
	run("an-updated-role-starts-again-with-private-events-waiting", r.secondStart)
	run("a-role-that-never-ran-in-the-pod", r.neverRan)
	run("each-fault-of-the-file-host", r.faults)
	run("the-role-at-its-launch-limit-an-hour-later", r.hourLater)
	run("a-role-from-the-real-addresses", r.realAddresses)
	run("a-role-in-a-new-pod-of-the-new-image", r.newPod)
	run("the-way-back-to-the-old-daemon", r.wayBack)
}

func newMoveRun(t *testing.T) *moveRun {
	t.Helper()
	r := &moveRun{upgradeRun: newUpgradeRun(t), seqs: map[string]int64{}}
	r.found = moveReport{Starts: map[string][]string{}, Catalogs: map[string][]string{}, Looks: map[string]string{}, Readers: map[string]any{}}
	r.programs = [2]string{roleProfileEnv(t, "LEGION_E2E_OLD_PROGRAM"), roleProfileEnv(t, "LEGION_E2E_NEW_PROGRAM")}
	files := map[string][]byte{}
	dir := roleProfileEnv(t, "LEGION_E2E_PLUGIN_FILES")
	listed, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range listed {
		if !strings.HasSuffix(entry.Name(), ".tgz") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = body
	}
	for _, want := range []string{"pi-legion.tgz", "pi-envoy.tgz", "unchanged-pi-legion.tgz", "wrong-pi-legion.tgz"} {
		if len(files[want]) == 0 {
			t.Fatalf("LEGION_E2E_PLUGIN_FILES %s holds no %s", dir, want)
		}
	}
	authority := newMoveAuthority(t)
	r.files = serveMoveFiles(t, authority, r.bind, r.host, files)
	r.moveCA = filepath.Join(r.work, "move-ca")
	if err := os.MkdirAll(r.moveCA, 0o755); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(r.moveCA, "ca.pem"), string(authority.pem))
	r.appKey = serveMoveGitHub(t, authority, r.evidence, r.github, upgradeRepository.String()).privateKey
	r.dispatch = serveRoleProfileHTTP(t, r.bind, r.host, sharedScratchBroker().answersWhoami(r.front))
	r.home = filepath.Join(r.work, "daemon-home")
	if err := os.MkdirAll(r.home, 0o755); err != nil {
		t.Fatal(err)
	}
	var who []string
	for n := 1; n <= 9; n++ {
		root := &moveRoot{n: n, issue: fmt.Sprintf("%s-%d", r.project, n), marker: upgradeHex(t, 4)}
		if root.token, err = claim.NewToken(r.ptoken, root.issue, claim.RoleImplementer); err != nil {
			t.Fatal(err)
		}
		if root.tester, err = claim.NewToken(r.ptoken, root.issue, claim.RoleTester); err != nil {
			t.Fatal(err)
		}
		r.origin.setBranch(claim.IssueBranch(root.issue), r.origin.head(r.origin.branch))
		r.roots = append(r.roots, root)
		r.found.Roots = append(r.found.Roots, root.issue+" "+string(root.token))
		who = append(who, string(root.token), string(root.tester))
	}
	r.late, r.roots = r.roots[8], r.roots[:8:8]
	r.act = serveMoveModel(t, r.bind, r.host, filepath.Join(r.evidence, "requests"), who)
	ctx := context.Background()
	config, err := r.kube.CoreV1().ConfigMaps(roleProfileNamespace).Get(ctx, upgradeRouteConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	config.Data["models.yml"] = roleProfileModels(r.act.url)
	if _, err := r.kube.CoreV1().ConfigMaps(roleProfileNamespace).Update(ctx, config, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	trusted, err := r.kube.CoreV1().ConfigMaps(roleProfileNamespace).Get(ctx, kindBrokerCAConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	trusted.Data["ca.pem"] = strings.TrimSpace(trusted.Data["ca.pem"]) + "\n" + string(authority.pem)
	if _, err := r.kube.CoreV1().ConfigMaps(roleProfileNamespace).Update(ctx, trusted, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, port := range []*int{&r.port, &r.stream} {
		held, free := heldPort(t, r.bind)
		_ = held.Close()
		*port = free
	}
	r.js = workflowJetStream(t, r.natsURL)
	return r
}

func (r *moveRun) writeMoveReport() {
	r.writeReport()
	r.mu.Lock()
	changes := slices.Clone(r.changes)
	r.mu.Unlock()
	for name, body := range map[string]any{"move.json": r.found, "claims.json": changes, "fetches.json": r.files.since(time.Time{})} {
		encoded, err := json.MarshalIndent(body, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, name), encoded, 0o644)
		}
		if err != nil {
			r.t.Errorf("write %s: %v", name, err)
		}
	}
}

func (r *moveRun) moveConfig(s *upgradeStep, dir string, updated bool, addresses string) string {
	t := r.t
	image := r.images[0]
	if updated {
		image = r.images[1]
	}
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.port, WorkerStreamPort: r.stream, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.port)),
		EnvoyURL: r.listener, DispatchURL: r.dispatch, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	body, err := os.ReadFile(path)
	if err != nil {
		s.fail("read %s: %v", path, err)
	}
	var file map[string]any
	if err := yaml.Unmarshal(body, &file); err != nil {
		s.fail("read %s: %v", path, err)
	}
	file["github_apps"] = map[string]any{
		"implement": map[string]any{"app_id": "1", "private_key": r.appKey},
		"review":    map[string]any{"app_id": "2", "private_key": r.appKey},
	}
	kubernetes, ok := file["runtime"].(map[string]any)["kubernetes"].(map[string]any)
	if !ok {
		s.fail("%s holds no runtime.kubernetes", path)
	}
	kubernetes["idle_release"] = map[string]any{"idle_minutes": 600, "backstop_minutes": 1200}
	if updated {
		file["worker_wakes_per_minute"] = 2
	}
	if addresses != "" {
		kubernetes["plugins"] = map[string]any{"pi_legion": addresses + "pi-legion" + r.suffix(addresses, "31.1.1"), "pi_envoy": addresses + "pi-envoy" + r.suffix(addresses, "29.1.1")}
	}
	if body, err = yaml.Marshal(file); err != nil {
		s.fail("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		s.fail("write %s: %v", path, err)
	}
	return path
}

func (r *moveRun) start(s *upgradeStep, updated bool, addresses string, whole *testing.T) {
	r.boots++
	name, program := "old", r.programs[0]
	if updated {
		name, program = "new", r.programs[1]
	}
	dir := filepath.Join(r.evidence, fmt.Sprintf("boot-%d-%s", r.boots, name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.fail("%v", err)
	}
	path := r.moveConfig(s, dir, updated, addresses)
	if r.boots == 1 {
		r.cfg = loadRoleProfileConfig(r.t, path)
		for _, root := range r.roots {
			r.seedRoot(s, root)
		}
	}
	dirs := strings.Join([]string{os.Getenv("SSL_CERT_DIR"), r.moveCA, "/etc/ssl/certs"}, ":")
	p, err := startMoveProgram(whole, name, program, path, "http://"+net.JoinHostPort(r.host, strconv.Itoa(r.port)), filepath.Join(dir, "daemon.log"), r.home, dirs)
	if err != nil {
		s.fail("%v", err)
	}
	r.p = p
	s.note("boot %d: the %s program serves at %s; its log is %s", r.boots, name, r.p.url, r.p.log)
}

func (r *moveRun) seedRoot(s *upgradeStep, root *moveRoot) {
	ctx := context.Background()
	artifact := "spec-" + root.issue
	r.board.show(root.issue, workflow.PhaseStatus(phase.Implementing))
	r.board.approve(artifact, 1, 1)
	records := record.NewStore()
	engine := workflow.New(records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	proof := &liveProof{t: r.t, cfg: r.cfg, board: r.board, st: r.st, records: records, project: r.ptoken}
	issue := record.Issue{
		Key: root.issue, Repo: upgradeRepository.String(), DefaultBranch: r.origin.branch, GitHubRepo: upgradeRepository.String(),
		Tree: root.issue, Project: r.project, Title: "plugin move proof: " + root.issue, Phase: phase.Implementing, Generation: 1,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: string(rune('A' + root.n)),
		LastDispatchSeq: 1, HandedOver: true,
	}
	approved := 1
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root.issue, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if err := proof.admit(ctx, tx, root.issue); err != nil {
			return err
		}
		architect, err := claim.NewToken(r.ptoken, root.issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		task := planmodel.Task{ID: "a", Text: issue.Title, Steps: []planmodel.Step{{Role: string(claim.RoleImplementer)}, {Role: string(claim.RoleReviewer)}}}
		version := record.PlanVersion{Issue: root.issue, Generation: issue.Generation, Version: 1, ArtifactID: upgradePlanDocument,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now(), Added: []string{task.ID}}
		tasks := []record.PlanTask{{Issue: root.issue, Generation: issue.Generation, Task: task.ID, PlanVersion: 1, BlockText: task.Text,
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
		var steps []record.PlanStep
		for i, step := range task.Steps {
			steps = append(steps, record.PlanStep{Issue: root.issue, Generation: issue.Generation, Task: task.ID, Position: i + 1, Role: step.Role,
				Type: record.BuiltinDeployment.Roles[step.Role].Type, Agent: claim.RoleAgentName(claim.Role(step.Role))})
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, root.issue, issue.Generation)
		if err != nil {
			return err
		}
		running, ok := stored.TaskOf(task.ID)
		if !ok {
			return fmt.Errorf("the plan of %s holds no task %s", root.issue, task.ID)
		}
		if _, err := records.AssignTaskBranch(ctx, tx, running.ID); err != nil {
			return err
		}
		seeded, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		return startRoles(ctx, tx, records, engine, seeded, []claim.Role{claim.RoleImplementer})
	}); err != nil {
		s.fail("seed %s through the daemon's start path: %v", root.issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.ptoken, root.issue, treelifecycle.AuthorityWorkflow); err != nil {
		s.fail("open the lifecycle of %s: %v", root.issue, err)
	}
	body := "Plugin move proof " + root.marker + ": this file is saved nowhere else."
	r.act.enqueue(string(root.token),
		moveAct{name: "prepare", tool: "bash", input: map[string]any{"command": fmt.Sprintf(
			"cd \"${LEGION_WORKSPACE:-$PWD}\" || exit 1\nprintf '%%s\\n' '%s' > %s\n", body, moveUnsaved) + moveLook}},
		moveAct{name: "follow", tool: "envoy_subscribe", input: map[string]any{"topics": []string{"notifications.dispatch.issue." + root.issue + ".>"}}})
}

func (r *moveRun) sample() {
	status, body, err := r.p.request(http.MethodGet, "/legion/v1/operator/claims", nil)
	if err != nil || status != http.StatusOK {
		return
	}
	var list struct {
		Claims []struct {
			Token            string `json:"token"`
			State            string `json:"state"`
			Session          string `json:"session"`
			PluginContract   int    `json:"pluginContract"`
			LastStartFailure string `json:"lastStartFailure"`
			LastDeathCause   string `json:"lastDeathCause"`
			SuspendedBy      string `json:"suspendedBy"`
			Failure          any    `json:"failure"`
			Budgets          struct {
				LaunchFailures int `json:"launchFailures"`
			} `json:"budgets"`
		} `json:"claims"`
	}
	if json.Unmarshal(body, &list) != nil {
		return
	}
	now := time.Now().UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, held := range list.Claims {
		next := moveChange{At: now, Claim: held.Token, State: held.State, Contract: held.PluginContract, Session: held.Session, Failures: held.Budgets.LaunchFailures,
			Start: held.LastStartFailure, Death: held.LastDeathCause, Failure: held.Failure, Suspend: held.SuspendedBy}
		var last moveChange
		for _, change := range slices.Backward(r.changes) {
			if change.Claim == held.Token {
				last = change
				break
			}
		}
		if last.State != next.State || last.Contract != next.Contract || last.Session != next.Session || last.Failures != next.Failures ||
			last.Start != next.Start || last.Death != next.Death || fmt.Sprint(last.Failure) != fmt.Sprint(next.Failure) || last.Suspend != next.Suspend {
			r.changes = append(r.changes, next)
			fmt.Printf("   [%s] %s %s contract %d failures %d %s\n", now.Format("15:04:05"), held.Token, held.State, held.PluginContract, next.Failures, next.Suspend)
		}
	}
}

func (r *moveRun) watch(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Second):
				r.sample()
			}
		}
	}()
}

func (r *moveRun) now(token claim.Token) moveChange {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, change := range slices.Backward(r.changes) {
		if change.Claim == string(token) {
			return change
		}
	}
	return moveChange{}
}

func (r *moveRun) logged(token claim.Token, since time.Time, message string) []time.Time {
	logs, _ := filepath.Glob(filepath.Join(r.evidence, "boot-*", "daemon.log"))
	var times []time.Time
	for _, path := range logs {
		body, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for line := range bytes.Lines(body) {
			if !bytes.Contains(line, []byte(message)) || !bytes.Contains(line, []byte(token)) {
				continue
			}
			var record struct {
				Time    time.Time `json:"time"`
				Message string    `json:"msg"`
				Claim   string    `json:"claim"`
			}
			if json.Unmarshal(line, &record) == nil && record.Message == message && record.Claim == string(token) && record.Time.After(since) {
				times = append(times, record.Time)
			}
		}
	}
	slices.SortFunc(times, time.Time.Compare)
	return times
}

func (r *moveRun) launched(token claim.Token, since time.Time) []time.Time {
	return r.logged(token, since, "supervise: launched")
}

func (r *moveRun) podSays(root *moveRoot, since time.Time) []string {
	at := metav1.NewTime(since.Add(-2 * time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pods, err := r.kube.CoreV1().Pods(roleProfileNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []string{err.Error()}
	}
	var lines []string
	for _, pod := range pods.Items {
		if pod.UID != types.UID(root.pod.UID) {
			continue
		}
		body, err := r.kube.CoreV1().Pods(roleProfileNamespace).GetLogs(pod.Name, &corev1.PodLogOptions{Container: "roles", SinceTime: &at}).DoRaw(ctx)
		if err != nil {
			return []string{err.Error()}
		}
		for line := range strings.Lines(string(body)) {
			if line = strings.TrimSpace(line); (strings.Contains(line, "legion plugins") || strings.Contains(line, "error:")) && !slices.Contains(lines, line) {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

func (r *moveRun) post(s *upgradeStep, path string, body any) {
	status, answer, err := r.p.request(http.MethodPost, "/legion/v1/operator/"+path, body)
	if err != nil || status < 200 || status > 299 {
		s.fail("the operator's POST %s answered %d %s (%v)", path, status, answer, err)
	}
}

func (r *moveRun) try(s *upgradeStep, token claim.Token, op string, body any) bool {
	status, answer, err := r.p.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+op, body)
	s.note("operator %s of %s: %d %.400s (%v)", op, token, status, answer, err)
	return err == nil && status >= 200 && status <= 299
}

func (r *moveRun) tell(s *upgradeStep, token claim.Token, text string) {
	encoded, err := json.Marshal(map[string]any{"topic": "notifications.role." + string(token), "source": "agent", "source_session": "ses_plugin_move_driver", "message": text})
	if err != nil {
		s.fail("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.listener+"/v1/messages/publish", strings.NewReader(string(encoded)))
	if err != nil {
		s.fail("%v", err)
	}
	token2, err := os.ReadFile(r.envoyTokenFile)
	if err != nil {
		s.fail("%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token2)))
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		s.fail("publish to %s: %v", token, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		s.fail("the listener answered %d to a message for %s", response.StatusCode, token)
	}
}

func (r *moveRun) comment(s *upgradeStep, issue string, private bool) (string, uint64) {
	marker := "move-event-" + upgradeHex(r.t, 6)
	person := map[string]any{"kind": "user", "id": "plugin-move-person"}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	r.seqs[issue]++
	event, id := r.board.storeNext(map[string]any{
		"issue_key": issue, "artifact_id": nil, "project": r.project, "seq": r.seqs[issue] + 1, "type": "comment.created", "actor": person, "notify": true, "created_at": at,
		"payload": map[string]any{"id": "comment-" + marker, "author": person, "body": "Plugin move proof " + marker, "reply_to": nil, "ask_id": nil,
			"resolved": false, "created_at": at, "issue_key": issue},
	})
	topic := "notifications.dispatch.issue." + issue + ".comment.created"
	subject := topic
	if private {
		topic = "notifications.dispatch.issue." + r.project + "." + issue + ".comment.created"
		subject = "private." + r.project + "." + topic
	}
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": "dispatch", "source_event_id": id, "topic": topic, "dedupe_key": id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "Dispatch: comment.created " + marker, "payload": string(event), "trace_id": id,
	})
	if err != nil {
		s.fail("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ack, err := r.js.Publish(ctx, subject, envelope)
	if err != nil {
		s.fail("publish %s: %v", subject, err)
	}
	return marker, ack.Sequence
}

func (r *moveRun) reader(s *upgradeStep, session string) *jetstream.ConsumerInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	name, err := r.js.StreamNameBySubject(ctx, "notifications.dispatch.issue."+r.roots[0].issue+".comment.created")
	if err != nil {
		s.fail("find the stream of Dispatch's events: %v", err)
	}
	stream, err := r.js.Stream(ctx, name)
	if err != nil {
		s.fail("open %s: %v", name, err)
	}
	listed := stream.ListConsumers(ctx)
	var found *jetstream.ConsumerInfo
	for info := range listed.Info() {
		if strings.Contains(info.Name, session) {
			found = info
		}
	}
	if found == nil {
		s.fail("the stream %s holds no reader of the session %s (%v)", name, session, listed.Err())
	}
	return found
}

func (r *moveRun) awaitShown(s *upgradeStep, token claim.Token, bound time.Duration, markers ...string) {
	for _, marker := range markers {
		s.await(bound, "the event "+marker+" in a request of "+string(token), func() (bool, string) {
			_, file, shown := r.act.firstWith(string(token), marker)
			return shown, fmt.Sprintf("%+v; %s", r.now(token), file)
		})
	}
}

func (r *moveRun) look(s *upgradeStep, token claim.Token, name string) string {
	r.act.enqueue(string(token), moveAct{name: name, tool: "bash", input: map[string]any{"command": moveLook}})
	if !testwait.Holds(20*time.Second, time.Second, func() bool { _, done := r.act.output(string(token), name); return done }) {
		r.try(s, token, "deliver", api.DeliverRequest{Task: "Plugin move proof: look at your workspace (" + name + ")."})
	}
	return r.looked(s, token, name)
}

func (r *moveRun) looked(s *upgradeStep, token claim.Token, name string) string {
	var out string
	s.await(20*time.Minute, "the command "+name+" of "+string(token), func() (bool, string) {
		var done bool
		out, done = r.act.output(string(token), name)
		return done, fmt.Sprintf("%+v", r.now(token))
	})
	r.found.Looks[string(token)+" "+name] = out
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, "MOVE-") {
			s.note("%s %s: %s", token, name, line)
		}
	}
	return out
}

func moveLine(out, opening string) string {
	for line := range strings.SplitSeq(out, "\n") {
		if rest, found := strings.CutPrefix(line, opening); found {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func (r *moveRun) podOf(s *upgradeStep, issue string) upgradePod {
	held := r.issue
	r.issue = issue
	defer func() { r.issue = held }()
	pods := r.livePods(s)
	if len(pods) != 1 {
		s.fail("%s runs in %d pods, %+v, where one is wanted", issue, len(pods), pods)
	}
	return pods[0]
}

func (r *moveRun) awaitState(s *upgradeStep, token claim.Token, bound time.Duration, states ...string) moveChange {
	s.await(bound, fmt.Sprintf("%s in %v", token, states), func() (bool, string) {
		now := r.now(token)
		return slices.Contains(states, now.State), fmt.Sprintf("%+v", now)
	})
	return r.now(token)
}

func (r *moveRun) block(s *upgradeStep, blocked bool) {
	ctx := context.Background()
	const opening = ".:53 {\n"
	const block = "    hosts {\n        127.0.0.1 api.github.com codeload.github.com registry.npmjs.org\n        fallthrough\n    }\n"
	config, err := r.kube.CoreV1().ConfigMaps(metav1.NamespaceSystem).Get(ctx, "coredns", metav1.GetOptions{})
	if err != nil {
		s.fail("read CoreDNS's file: %v", err)
	}
	file := strings.Replace(config.Data["Corefile"], block, "", 1)
	if blocked {
		file = strings.Replace(file, opening, opening+block, 1)
	}
	if blocked != strings.Contains(file, block) {
		s.fail("CoreDNS's file takes no hosts block: %s", file)
	}
	config.Data["Corefile"] = file
	if _, err := r.kube.CoreV1().ConfigMaps(metav1.NamespaceSystem).Update(ctx, config, metav1.UpdateOptions{}); err != nil {
		s.fail("write CoreDNS's file: %v", err)
	}
	began := time.Now()
	if err := r.kube.CoreV1().Pods(metav1.NamespaceSystem).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "k8s-app=kube-dns"}); err != nil {
		s.fail("restart CoreDNS: %v", err)
	}
	s.await(3*time.Minute, "CoreDNS's new pods", func() (bool, string) {
		list, err := r.kube.CoreV1().Pods(metav1.NamespaceSystem).List(ctx, metav1.ListOptions{LabelSelector: "k8s-app=kube-dns"})
		if err != nil {
			return false, err.Error()
		}
		ready := 0
		for _, pod := range list.Items {
			if pod.CreationTimestamp.Time.Before(began.Add(-2*time.Second)) || pod.DeletionTimestamp != nil {
				return false, pod.Name + " still ends"
			}
			for _, condition := range pod.Status.Conditions {
				if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
					ready++
				}
			}
		}
		return ready > 0 && ready == len(list.Items), fmt.Sprintf("%d of %d ready", ready, len(list.Items))
	})
	s.note("the pods' name server answers api.github.com, codeload.github.com and registry.npmjs.org with 127.0.0.1: %t", blocked)
}

func (r *moveRun) oldDaemon(s *upgradeStep) {
	whole := r.tools.t
	r.block(s, true)
	r.start(s, false, "", whole)
	r.watch(whole)
	for _, root := range r.roots {
		out := r.looked(s, root.token, "prepare")
		if root.sum = moveLine(out, "MOVE-FILE "); root.sum == "" {
			s.fail("%s wrote no file: %q", root.issue, out)
		}
		s.await(5*time.Minute, root.issue+"'s follow of its issue's events", func() (bool, string) {
			answer, done := r.act.output(string(root.token), "follow")
			return done, answer
		})
		answer, _ := r.act.output(string(root.token), "follow")
		s.note("%s follows: %.300s", root.issue, answer)
		s.await(5*time.Minute, root.issue+" idle after its first turn", func() (bool, string) {
			now := r.now(root.token)
			return now.Session != "" && (now.State == "idle" || now.State == "ready"), fmt.Sprintf("%+v", now)
		})
		root.pod, root.session = r.podOf(s, root.issue), r.now(root.token).Session
		if now := r.now(root.token); now.Contract != moveOldContract {
			s.fail("%s registered contract %d under the old daemon", root.issue, now.Contract)
		}
		s.note("%s runs in the pod %s, session %s, file %s", root.issue, root.pod.UID, root.session, root.sum)
	}
	r.keepCatalog(s, "old plugin", r.roots[0].token, time.Time{})
}

func (r *moveRun) keepCatalog(s *upgradeStep, name string, token claim.Token, since time.Time) {
	skills, agents, file := r.act.catalog(string(token), since)
	r.found.Catalogs[name+" skills"], r.found.Catalogs[name+" agents"] = skills, agents
	s.note("%s: %s is offered %d skills and %d agents (%s)", name, token, len(skills), len(agents), file)
}

func (r *moveRun) controlOldPlugin(s *upgradeStep) {
	root := r.roots[0]
	first, _ := r.comment(s, root.issue, false)
	r.awaitShown(s, root.token, 4*time.Minute, first)
	var hidden []string
	var last uint64
	for range 3 {
		marker, seq := r.comment(s, root.issue, true)
		hidden, last = append(hidden, marker), seq
	}
	after, _ := r.comment(s, root.issue, false)
	r.awaitShown(s, root.token, 4*time.Minute, after)
	time.Sleep(45 * time.Second)
	info := r.reader(s, root.session)
	r.found.Readers["old plugin"] = info
	private := slices.ContainsFunc(append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject), func(filter string) bool { return strings.HasPrefix(filter, "private.") })
	if !private || info.Delivered.Stream < last {
		s.fail("the control proves nothing: the listener's reader %s follows %v and was given the stream up to %d, where the last private event is %d",
			info.Name, info.Config.FilterSubjects, info.Delivered.Stream, last)
	}
	for _, marker := range hidden {
		if at, file, shown := r.act.firstWith(string(root.token), marker); shown {
			s.fail("the old plugin showed the private event %s at %s in %s", marker, at, file)
		}
	}
	s.note("the reader %s follows %v, was given the stream up to %d and acknowledged it up to %d; the last private event is %d; the role shows both public events and none of the three private ones",
		info.Name, info.Config.FilterSubjects, info.Delivered.Stream, info.AckFloor.Stream, last)
}

func (r *moveRun) pauseProject(s *upgradeStep, reason string) time.Time {
	r.post(s, "project/pause", map[string]any{"reason": reason})
	return time.Now()
}

func (r *moveRun) allStopped(s *upgradeStep) {
	for _, root := range r.roots {
		r.awaitState(s, root.token, 6*time.Minute, "suspended", "failed", "retired")
	}
}

func (r *moveRun) move(s *upgradeStep) {
	r.pauseProject(s, "The plugin move proof changes the daemon.")
	r.allStopped(s)
	r.p.stop()
	s.note("the project is paused, every role is stopped, and the old daemon ended")
	r.start(s, true, r.files.base+"/", r.tools.t)
	time.Sleep(20 * time.Second)
	for _, root := range r.roots {
		if now := r.now(root.token); now.State != "suspended" {
			s.fail("%s is %+v under the new daemon while the project is paused", root.issue, now)
		}
		if pod := r.podOf(s, root.issue); pod.UID != root.pod.UID {
			s.fail("%s runs in the pod %s after the move, where it was %s", root.issue, pod.UID, root.pod.UID)
		}
	}
	r.moved = time.Now()
	s.note("the new daemon serves with the project still paused; every role is stopped and every pod is the one of before")
}

func (r *moveRun) paced(s *upgradeStep) {
	waiting := r.roots[:4]
	for _, root := range waiting {
		r.tell(s, root.token, "Plugin move proof: a message waits for you.")
	}
	time.Sleep(10 * time.Second)
	launched := func(since time.Time) []time.Time {
		var times []time.Time
		for _, root := range waiting {
			if starts := r.launched(root.token, since); len(starts) > 0 {
				times = append(times, starts[0])
			}
		}
		slices.SortFunc(times, time.Time.Compare)
		return times
	}
	resumed := time.Now()
	r.post(s, "project/resume", nil)
	s.await(5*time.Minute, "the starts of two of the four waiting roles", func() (bool, string) {
		times := launched(resumed)
		return len(times) >= 2, fmt.Sprintf("%v", times)
	})
	paused := r.pauseProject(s, "The plugin move proof stops the starts that still wait.")
	first := launched(resumed)
	time.Sleep(100 * time.Second)
	if later := launched(resumed); len(later) != len(first) {
		s.fail("%d roles started before the second pause and %d while it stood: %v", len(first), len(later), later)
	}
	again := time.Now()
	r.post(s, "project/resume", nil)
	s.await(6*time.Minute, "the starts of all four waiting roles", func() (bool, string) {
		times := launched(resumed)
		return len(times) == 4, fmt.Sprintf("%v", times)
	})
	times := launched(resumed)
	var lines []string
	for i, at := range times {
		gap := time.Duration(0)
		if i > 0 {
			gap = at.Sub(times[i-1])
		}
		lines = append(lines, fmt.Sprintf("start %d at %s, %s after the one before", i+1, at.UTC().Format("15:04:05"), gap.Round(time.Second)))
	}
	r.found.Starts["paced"] = append([]string{"resumed " + resumed.UTC().Format("15:04:05"), "paused again " + paused.UTC().Format("15:04:05"), "resumed again " + again.UTC().Format("15:04:05")}, lines...)
	s.note("%s", strings.Join(r.found.Starts["paced"], "; "))
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) < 20*time.Second {
			s.fail("two waiting roles started %s apart, where two starts in a minute are allowed", times[i].Sub(times[i-1]))
		}
	}
}

func (r *moveRun) updated(s *upgradeStep, root *moveRoot, token claim.Token) {
	s.await(20*time.Minute, string(token)+" registered with the new contract", func() (bool, string) {
		now := r.now(token)
		return now.Contract == moveNewContract && (now.State == "idle" || now.State == "ready" || now.State == "working"), fmt.Sprintf("%+v", now)
	})
	if pod := r.podOf(s, root.issue); pod.UID != root.pod.UID {
		s.fail("%s runs in the pod %s, where it was %s", root.issue, pod.UID, root.pod.UID)
	}
}

func (r *moveRun) kept(s *upgradeStep, root *moveRoot, name, legion, envoy string) {
	out := r.look(s, root.token, name)
	if sum := moveLine(out, "MOVE-FILE "); sum != root.sum {
		s.fail("%s's file reads %s, where it was %s", root.issue, sum, root.sum)
	}
	if session := r.now(root.token).Session; session != root.session {
		s.fail("%s's session is %s, where it was %s", root.issue, session, root.session)
	}
	for _, want := range []string{"pi-legion " + legion, "pi-envoy " + envoy} {
		plugin, version, _ := strings.Cut(want, " ")
		if version == "" {
			continue
		}
		if !slices.ContainsFunc(strings.Split(out, "\n"), func(line string) bool {
			return strings.HasPrefix(line, "MOVE-PLUGIN ") && strings.Contains(line, "/"+plugin+" ") && strings.Contains(line, `"version":"`+version+`"`)
		}) {
			s.fail("%s runs no %s %s: %q", root.issue, plugin, version, out)
		}
	}
}

func (r *moveRun) privateShown(s *upgradeStep, issue string, tokens ...claim.Token) {
	var markers []string
	for range 3 {
		marker, _ := r.comment(s, issue, true)
		markers = append(markers, marker)
	}
	for _, token := range tokens {
		r.awaitShown(s, token, 4*time.Minute, markers...)
	}
	s.note("the three private events %v are in requests of %v", markers, tokens)
}

func (r *moveRun) goodCase(s *upgradeStep) {
	for _, root := range r.roots[:4] {
		r.updated(s, root, root.token)
		r.kept(s, root, "after-the-move", "31.1.1", "29.1.1")
	}
	root := r.roots[0]
	r.privateShown(s, root.issue, root.token)
	r.found.Readers["new plugin"] = r.reader(s, root.session)
	r.keepCatalog(s, "changed file", root.token, r.moved)
	if len(r.found.Catalogs["changed file skills"]) == 0 {
		s.fail("the role on the changed file is offered no skill")
	}
	s.note("%d fetches of the two files so far", len(r.files.since(r.moved)))
	for _, root := range r.roots[1:4] {
		r.try(s, root.token, "suspend", nil)
	}
}

func (r *moveRun) again(s *upgradeStep, token claim.Token) {
	now := r.now(token)
	if now.State == "suspended" {
		r.try(s, token, "resume", nil)
		return
	}
	if r.try(s, token, "retry", api.RetryRequest{}) {
		return
	}
	r.try(s, token, "suspend", nil)
	r.awaitState(s, token, 5*time.Minute, "suspended", "failed")
	r.try(s, token, "resume", nil)
}

func (r *moveRun) failOnce(s *upgradeStep, root *moveRoot, fault string, failures int, bound time.Duration) moveFault {
	began := time.Now()
	r.again(s, root.token)
	died := func() []time.Time { return r.logged(root.token, began, "supervise: process died") }
	s.await(bound, fmt.Sprintf("%d failed launches of %s under %s", failures, root.issue, fault), func() (bool, string) {
		now := r.now(root.token)
		return len(died()) >= failures || now.State == "failed" && now.At.After(began),
			fmt.Sprintf("%+v; launches %v; ends %v; fetches %d", now, r.launched(root.token, began), died(), len(r.files.since(began)))
	})
	time.Sleep(6 * time.Second)
	found := moveFault{Fault: fault, Issue: root.issue, Since: began.UTC(), Seconds: int(time.Since(began).Seconds()), Fetches: r.files.since(began), Launches: len(r.launched(root.token, began)),
		Last: r.now(root.token), Pod: r.podSays(root, began)}
	r.found.Faults = append(r.found.Faults, found)
	s.note("%s: after %ds and %d launches, ended at %v, the claim is %s with %d launch failures, %d fetches; death %.600q; failure %.600v; at the limit since %v",
		fault, found.Seconds, found.Launches, died(), found.Last.State, found.Last.Failures, len(found.Fetches), found.Last.Death, found.Last.Failure, r.logged(root.token, began, "supervise: claim failed"))
	for _, line := range found.Pod {
		s.note("%s: the pod's log says: %.500s", fault, line)
	}
	if len(found.Pod) == 0 {
		s.fail("%s: the pod's log says nothing about the plugins", fault)
	}
	return found
}

func (r *moveRun) launchLimit(s *upgradeStep) {
	root := r.roots[5]
	r.files.set("404", 1<<30)
	defer r.files.set("", 0)
	r.failOnce(s, root, "404", 3, 20*time.Minute)
	time.Sleep(60 * time.Second)
	r.files.set("", 0)
	now := r.now(root.token)
	fetched := len(r.files.since(time.Now().Add(-55 * time.Second)))
	s.note("a minute later %s is %+v; the files were asked for %d times in the last 55 seconds, and the host answers again", root.issue, now, fetched)
	if pod := r.podOf(s, root.issue); pod.UID != root.pod.UID {
		s.fail("%s lost its pod %s to the fault", root.issue, root.pod.UID)
	}
}

func (r *moveRun) faults(s *upgradeStep) {
	root := r.roots[4]
	defer r.block(s, true)
	defer r.files.set("", 0)
	for _, fault := range []string{"429", "503", "refused", "wrong", "unchanged", "hang"} {
		r.files.set(fault, 1<<30)
		failures := 3
		if fault == "hang" {
			failures = 1
		}
		r.failOnce(s, root, fault, failures, 20*time.Minute)
		r.files.set("", 0)
	}
	if now := r.now(root.token); now.State != "failed" {
		r.try(s, root.token, "suspend", nil)
		r.awaitState(s, root.token, 10*time.Minute, "suspended", "failed")
	}
	r.block(s, false)
	r.files.set("unchanged", 1<<30)
	r.again(s, root.token)
	r.updated(s, root, root.token)
	r.kept(s, root, "after-the-faults", "31.1.1", "29.1.1")
	r.files.set("", 0)
	r.keepCatalog(s, "unchanged file", root.token, r.moved)
	r.block(s, true)
	for _, kind := range []string{" skills", " agents"} {
		if changed, unchanged := r.found.Catalogs["changed file"+kind], r.found.Catalogs["unchanged file"+kind]; !slices.Equal(changed, unchanged) {
			s.fail("a role on the changed file is offered other%s than one on the unchanged file: %v, %v", kind, changed, unchanged)
		}
	}
	r.privateShown(s, root.issue, root.token)
	r.try(s, root.token, "suspend", nil)
}

func (r *moveRun) secondStart(s *upgradeStep) {
	root := r.roots[0]
	r.try(s, root.token, "suspend", nil)
	r.awaitState(s, root.token, 6*time.Minute, "suspended")
	var markers []string
	for range 3 {
		marker, _ := r.comment(s, root.issue, true)
		markers = append(markers, marker)
	}
	public, _ := r.comment(s, root.issue, false)
	began := time.Now()
	r.try(s, root.token, "resume", nil)
	r.updated(s, root, root.token)
	r.awaitShown(s, root.token, 6*time.Minute, public)
	time.Sleep(30 * time.Second)
	launches := r.launched(root.token, began)
	s.note("%s started again in %d launches, %d fetches; %+v", root.issue, len(launches), len(r.files.since(began)), r.now(root.token))
	var lost []string
	for _, marker := range markers {
		if _, _, shown := r.act.firstWith(string(root.token), marker); !shown {
			lost = append(lost, marker)
		}
	}
	r.found.Readers["after the second start"] = r.reader(s, root.session)
	r.kept(s, root, "after-the-second-start", "31.1.1", "29.1.1")
	r.privateShown(s, root.issue, root.token)
	if len(lost) > 0 {
		s.fail("of the three private events that waited for the second start, the role never showed %v", lost)
	}
}

func (r *moveRun) neverRan(s *upgradeStep) {
	root := r.roots[0]
	r.act.enqueue(string(root.tester),
		moveAct{name: "first", tool: "bash", input: map[string]any{"command": moveLook}},
		moveAct{name: "follow", tool: "envoy_subscribe", input: map[string]any{"topics": []string{"notifications.dispatch.issue." + root.issue + ".>"}}})
	began := time.Now()
	r.post(s, "claims", api.SpawnRequest{Tree: root.issue, Issue: root.issue, Role: claim.RoleTester, Task: "Plugin move proof: look at your workspace."})
	r.updated(s, root, root.tester)
	r.looked(s, root.tester, "first")
	s.await(5*time.Minute, "the tester's follow of its issue's events", func() (bool, string) {
		answer, done := r.act.output(string(root.tester), "follow")
		return done, answer
	})
	launches := r.launched(root.tester, began)
	s.note("the tester of %s started in %d launches, %d fetches; %+v", root.issue, len(launches), len(r.files.since(began)), r.now(root.tester))
	time.Sleep(5 * time.Second)
	r.privateShown(s, root.issue, root.tester, root.token)
}

const moveRealAddresses = "https://raw.githubusercontent.com/cybermonklabs/legion/9f269092bc6aa117823c513f1a86b36494a1b90a/sjawhar-"

func (r *moveRun) suffix(addresses, version string) string {
	if addresses == moveRealAddresses {
		return "-" + version + ".tgz"
	}
	return ".tgz"
}

func (r *moveRun) realAddresses(s *upgradeStep) {
	root := r.roots[7]
	r.pauseProject(s, "The plugin move proof names the real addresses.")
	for _, root := range r.roots {
		r.awaitState(s, root.token, 6*time.Minute, "suspended", "failed", "launching")
	}
	r.p.stop()
	r.seedRoot(s, r.late)
	r.start(s, true, moveRealAddresses, r.tools.t)
	time.Sleep(10 * time.Second)
	r.tell(s, root.token, "Plugin move proof: a message waits for you.")
	began := time.Now()
	r.post(s, "project/resume", nil)
	r.updated(s, root, root.token)
	r.kept(s, root, "from-the-real-addresses", "31.1.1", "29.1.1")
	r.privateShown(s, root.issue, root.token)
	r.keepCatalog(s, "real addresses", root.token, began)
	if fetched := r.files.since(began); len(fetched) > 0 {
		s.fail("the stand-in's files were asked for while the real addresses were named: %+v", fetched)
	}
}

func (r *moveRun) newPod(s *upgradeStep) {
	root := r.late
	out := r.looked(s, root.token, "prepare")
	if root.sum = moveLine(out, "MOVE-FILE "); root.sum == "" {
		s.fail("%s wrote no file: %q", root.issue, out)
	}
	s.await(5*time.Minute, root.issue+"'s follow of its issue's events", func() (bool, string) {
		answer, done := r.act.output(string(root.token), "follow")
		return done, answer
	})
	root.pod, root.session = r.podOf(s, root.issue), r.now(root.token).Session
	r.roots = append(r.roots, root)
	r.updated(s, root, root.token)
	r.kept(s, root, "new-pod", "31.1.1", "29.1.1")
	r.privateShown(s, root.issue, root.token)
	r.keepCatalog(s, "new pod", root.token, time.Time{})
	r.try(s, root.token, "suspend", nil)
	r.awaitState(s, root.token, 6*time.Minute, "suspended")
	var markers []string
	for range 3 {
		marker, _ := r.comment(s, root.issue, true)
		markers = append(markers, marker)
	}
	again := time.Now()
	r.try(s, root.token, "resume", nil)
	r.awaitShown(s, root.token, 10*time.Minute, markers...)
	s.note("%s started again in its new pod in %d launches and showed the three private events that waited, %v", root.issue, len(r.launched(root.token, again)), markers)
	s.note("%s runs in a new pod %s of %s: %s", root.issue, root.pod.UID, r.images[1], out)
}

func (r *moveRun) wayBack(s *upgradeStep) {
	updated, never, late := r.roots[0], r.roots[6], r.late
	onOld := func(token claim.Token, since time.Time) func() (bool, string) {
		return func() (bool, string) {
			now := r.now(token)
			return now.Contract == moveOldContract && (now.State == "idle" || now.State == "ready" || now.State == "working") && now.At.After(since), fmt.Sprintf("%+v", now)
		}
	}
	back := func(addresses string) {
		r.pauseProject(s, "The plugin move proof goes back to the old daemon.")
		for _, root := range r.roots {
			r.awaitState(s, root.token, 6*time.Minute, "suspended", "failed", "launching")
		}
		r.p.stop()
		r.start(s, false, addresses, r.tools.t)
		time.Sleep(10 * time.Second)
	}
	back(r.files.base + "/")
	began := time.Now()
	r.tell(s, never.token, "Plugin move proof: a message waits for you after the way back.")
	r.post(s, "project/resume", nil)
	s.await(15*time.Minute, "the role that never took the new plugin, under the old daemon", onOld(never.token, began))
	r.kept(s, never, "way-back", "", "")
	s.note("%s, which never took the new plugin, runs again under the old daemon with the two addresses left in its file", never.issue)
	left := r.failOnce(s, updated, "way back with the two addresses left in", 3, 20*time.Minute)
	s.note("what a watcher reads of %s: %+v", updated.issue, left.Last)
	back("")
	r.post(s, "project/resume", nil)
	r.failOnce(s, updated, "way back without the addresses, GitHub and npm blocked", 1, 25*time.Minute)
	r.block(s, false)
	if now := r.now(updated.token); !slices.Contains([]string{"idle", "ready", "working"}, now.State) {
		r.again(s, updated.token)
	}
	s.await(20*time.Minute, "the updated role back on the old contract", onOld(updated.token, began))
	r.kept(s, updated, "way-back", "31.1.0", "29.1.0")
	if pod := r.podOf(s, updated.issue); pod.UID != updated.pod.UID {
		s.fail("%s lost its pod on the way back", updated.issue)
	}
	r.keepCatalog(s, "way back", updated.token, began)
	r.tell(s, late.token, "Plugin move proof: a message waits for you after the way back.")
	s.await(20*time.Minute, "the role in the new image's pod, under the old daemon", onOld(late.token, began))
	r.kept(s, late, "way-back", "31.1.0", "29.1.0")
	s.note("%s, whose pod came from the new image, runs under the old daemon in the pod %s", late.issue, r.podOf(s, late.issue).UID)
	s.note("%s went back to 31.1.0 in its pod %s, session %s", updated.issue, updated.pod.UID, updated.session)
}

func (r *moveRun) hourLater(s *upgradeStep) {
	root := r.roots[5]
	ended := r.logged(root.token, r.moved, "supervise: process died")
	if len(ended) < 3 {
		s.fail("the launch limit was never reached, so nothing can be read an hour later: %v", ended)
	}
	limit := ended[2]
	due := ended[0].Add(65 * time.Minute)
	s.note("%s failed its launches at %v; it is watched until %s with no act of anyone", root.issue, ended, due.UTC().Format("15:04:05"))
	started := func() []time.Time { return r.launched(root.token, limit) }
	if !testwait.Holds(max(time.Until(due), time.Minute), 5*time.Second, func() bool { return len(started()) > 0 }) {
		s.fail("%s did not start by itself: %+v", root.issue, r.now(root.token))
	}
	s.note("%s started by itself at %v, %s after its first failed launch", root.issue, started(), started()[0].Sub(ended[0]).Round(time.Second))
	r.updated(s, root, root.token)
	r.kept(s, root, "after-the-hour", "31.1.1", "29.1.1")
}
