package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The proof reads real launcher child processes, real runtime requests and the stand-in's
// pod/Sandbox identities. The stand-in's disk is a boolean model, never a PVC/PV identity.
func TestAdmittedPodsStayRunningWithoutIdleRelease(t *testing.T) {
	binary := idleRigLauncherBinary(t)
	t.Run("retention", func(t *testing.T) { admittedRetention(t, binary) })
	t.Run("historical_recovery", func(t *testing.T) { admittedHistoricalRecovery(t, binary) })
	t.Run("authority", func(t *testing.T) { admittedAuthority(t, binary) })
	t.Run("retained_explicit_behavior", func(t *testing.T) { admittedExplicitBehavior(t, binary) })
}

type admittedProof struct {
	*idleWakeRig
	clock *idleRigClock
	trace *admittedMutations
}

type admittedMutation struct{ resource, name, act string }

type admittedMutations struct {
	mu    sync.Mutex
	items []admittedMutation
}

// admittedWait bounds every wait of the proof and of its rig. The daemon runs on idleRigClock,
// whose timers fire only when the proof moves it, so a wait whose fact needs a timer nobody fired
// fails at this bound with the rig's state rather than at the test binary's deadline.
const admittedWait = 3 * time.Minute

type admittedOptions struct {
	configure func(*config.Config)
	roles     []claim.Role
	children  map[string]string
	microVM   []string
}

// admittedPaced gives the daemon a wake pace: project pause is refused without one
// (pause.Unavailable), and a pace this fast holds no start of the proof back.
func admittedPaced(cfg *config.Config) {
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 600, 60
}

func newAdmittedProof(t *testing.T, binary string, opts admittedOptions, names ...string) *admittedProof {
	t.Helper()
	clock := &idleRigClock{}
	trace := &admittedMutations{}
	r := newIdleWakeRigWith(t, idleRigOptions{Clock: clock, LauncherBinary: binary, LauncherRoles: opts.roles, WaitBound: admittedWait,
		KeepsAddress: true,
		Children:     opts.children, MicroVMIssues: opts.microVM,
		Configure: func(cfg *config.Config) {
			cfg.WorkerWakesPerMinute = 0
			if opts.configure != nil {
				opts.configure(cfg)
			}
		},
		// Production's worker shim keeps its agent across a daemon restart and dials the new
		// daemon again; the retention cases restart the daemon and require the same process.
		Prepared: func(r *idleWakeRig) {
			r.kube.url = admittedTrace(t, r.kube, trace)
			r.agents.mu.Lock()
			r.agents.plan.RedialsStream = true
			r.agents.mu.Unlock()
		},
	}, nil, names...)
	p := &admittedProof{idleWakeRig: r, clock: clock, trace: trace}
	for _, issue := range r.issues {
		p.awaitStarts(issue, 1)
		p.assertLaunchers(issue, false)
	}
	return p
}

// admittedTrace records the daemon's physical requests before the stand-in serves them.
func admittedTrace(t *testing.T, kube *issueSandboxAPI, trace *admittedMutations) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		resource, name, found := kubePath(req.URL.Path)
		act := ""
		if found && (resource == "sandboxes" || resource == "pods") {
			switch req.Method {
			case http.MethodDelete:
				act = "delete"
			case http.MethodPost:
				act = "create"
				var object struct {
					Metadata struct {
						Name string `json:"name"`
					} `json:"metadata"`
				}
				if json.Unmarshal(body, &object) == nil {
					name = object.Metadata.Name
				}
			case http.MethodPatch, http.MethodPut:
				if bytes.Contains(body, []byte(`"Suspended"`)) {
					act = "suspend"
				}
			}
		}
		if act != "" {
			trace.mu.Lock()
			trace.items = append(trace.items, admittedMutation{resource: resource, name: name, act: act})
			trace.mu.Unlock()
		}
		kube.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (p *admittedProof) supervisorMachine(issue idleRigIssue) *supervise.Machine {
	p.t.Helper()
	p.built.mu.Lock()
	sup := p.supervised
	p.built.mu.Unlock()
	if sup == nil {
		p.t.Fatal("the boot handed the proof no supervisor")
	}
	m, found := sup.Machine(p.token(issue))
	if !found {
		p.t.Fatalf("no supervised claim %s", p.token(issue))
	}
	return m
}

func (p *admittedProof) handle(issue idleRigIssue, event supervise.Event) {
	p.t.Helper()
	if err := p.supervisorMachine(issue).Handle(context.Background(), event); err != nil {
		p.t.Fatalf("handle %T for %s: %v", event, p.token(issue), err)
	}
}

// releasedByOldProducer posts the event an old release's role stop posted (outbox's release op).
func (p *admittedProof) releasedByOldProducer(issue idleRigIssue) {
	p.t.Helper()
	p.handle(issue, supervise.RequestSuspend{Claim: p.token(issue), Reason: "historical automatic release", By: supervise.SuspendedByReleased})
	p.eventually(p.t, "the old release's stop of "+string(p.token(issue)), func() bool {
		c := p.api.claim(p.token(issue))
		return string(c.State) == string(supervise.StateSuspended) && c.Locator == nil
	})
}

func (p *admittedProof) advance(by time.Duration) {
	p.t.Helper()
	at := p.clock.Now().Add(by)
	// The old live-idle rule also required a fresh listener report; it is kept fresh at the moved clock.
	p.exec(`insert into listener_reports(project, ready_at) values ($1, $2)
		on conflict(project) do update set ready_at = excluded.ready_at`, p.project, at.UTC())
	p.clock.advance(by)
	p.t.Logf("daemon clock advanced %s to %s without a wall-clock wait", by, at.UTC().Format(time.RFC3339Nano))
}

func (p *admittedProof) observe(check func()) {
	p.t.Helper()
	end := time.NewTimer(12 * idleRigTick)
	defer end.Stop()
	poll := time.NewTicker(idleRigTick)
	defer poll.Stop()
	for {
		check()
		select {
		case <-end.C:
			return
		case <-poll.C:
		}
	}
}

func (p *admittedProof) tx(f func(context.Context, pgx.Tx) error) {
	p.t.Helper()
	if err := store.Transact(context.Background(), p.pool, f); err != nil {
		p.t.Fatal(err)
	}
}

func (p *admittedProof) store() *store.Store {
	p.t.Helper()
	st, err := store.Open(context.Background(), p.cfg.PostgresDSN)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(st.Close)
	return st
}

func (p *admittedProof) exec(sql string, args ...any) {
	p.t.Helper()
	if _, err := p.pool.Exec(context.Background(), sql, args...); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
}

func (p *admittedProof) count(sql string, args ...any) int {
	p.t.Helper()
	var n int
	if err := p.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (p *admittedProof) editIssue(issue idleRigIssue, edit func(*record.Issue)) {
	p.t.Helper()
	p.tx(func(ctx context.Context, tx pgx.Tx) error {
		held, err := p.records.Issue(ctx, tx, issue.key)
		if err != nil {
			return err
		}
		if held == nil {
			return fmt.Errorf("issue %s is absent", issue.key)
		}
		edit(held)
		return p.records.PutIssue(ctx, tx, *held)
	})
}

func (p *admittedProof) issueRecord(issue idleRigIssue) record.Issue {
	p.t.Helper()
	var got record.Issue
	p.tx(func(ctx context.Context, tx pgx.Tx) error {
		held, err := p.records.Issue(ctx, tx, issue.key)
		if err != nil {
			return err
		}
		if held == nil {
			return fmt.Errorf("issue %s is absent", issue.key)
		}
		got = *held
		return nil
	})
	return got
}

func (p *admittedProof) phases(issue idleRigIssue) string {
	p.t.Helper()
	var snapshot string
	if err := p.pool.QueryRow(context.Background(), `select coalesce(jsonb_agg(jsonb_build_object('role', role, 'entry', entry,
		'handoff', handoff_record, 'version', handoff_version) order by role), '[]'::jsonb)::text from phases where issue = $1`,
		issue.key).Scan(&snapshot); err != nil {
		p.t.Fatal(err)
	}
	return snapshot
}

func (p *admittedProof) completed(issue idleRigIssue) {
	p.t.Helper()
	p.tx(func(ctx context.Context, tx pgx.Tx) error {
		rows, err := p.records.Phases(ctx, tx, issue.key)
		if err != nil {
			return err
		}
		row := record.PhaseRowOf(rows, issue.role)
		row.Issue, row.Role, row.Claim = issue.key, issue.role, p.token(issue)
		row.HandoffRecord, row.HandoffVersion = "completed-before-upgrade", 1
		return p.records.PutPhase(ctx, tx, row)
	})
}

func (p *admittedProof) enqueue(issue idleRigIssue, payload record.OutboxPayload) {
	p.t.Helper()
	enqueueOutbox(p.t, p.pool, p.records, mustOutboxRow(p.t, issue.key, payload, p.clock.Now()))
}

func (p *admittedProof) other(issue idleRigIssue, role claim.Role) idleRigIssue {
	other := issue
	other.role = role
	return other
}

func (p *admittedProof) startRole(issue idleRigIssue, role claim.Role) idleRigIssue {
	p.t.Helper()
	other := p.other(issue, role)
	p.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: role, Generation: 1})
	// The pod's start gate holds the new role until the role already running there has settled its
	// session load, at a timer on the daemon clock (supervise's podLoadSettle). The clock moves only
	// until the new role's process starts, so it carries that role past no registration deadline.
	p.awaitWithClock("the pod start gate letting the "+string(role)+" of "+issue.key+" start", func() bool { return p.starts(other) > 0 })
	p.awaitStarts(other, 1)
	p.eventually(p.t, "the started "+string(role)+" of "+issue.key+" ready", func() bool {
		return idleRigWorking(string(p.api.claim(p.token(other)).State))
	})
	return other
}

func (p *admittedProof) starts(issue idleRigIssue) int {
	return len(p.pods.actualStarts(issue.pod, string(issue.role)))
}

func (p *admittedProof) awaitStarts(issue idleRigIssue, want int) {
	p.t.Helper()
	p.eventually(p.t, fmt.Sprintf("%d actual child process starts of %s", want, p.token(issue)), func() bool {
		return p.starts(issue) == want && p.agents.role(issue.key, string(issue.role)).Registered == want
	})
}

func (p *admittedProof) assertLaunchers(issue idleRigIssue, exited bool) {
	p.t.Helper()
	children := p.pods.launcherChildren(issue.pod)
	if len(children) == 0 {
		p.t.Fatalf("%s ran no launcher child process", issue.key)
	}
	for _, child := range children {
		if child.pid <= 0 || child.pid == os.Getpid() {
			p.t.Fatalf("launcher %s/%s PID %d is not a child process of test PID %d", issue.key, child.role, child.pid, os.Getpid())
		}
		done := false
		select {
		case <-child.done:
			done = true
		default:
		}
		if done != exited && (exited || child.podUID == p.podUID(issue)) {
			p.t.Fatalf("launcher %s/%s PID %d of pod %s exited=%t, want %t", issue.key, child.role, child.pid, child.podUID, done, exited)
		}
	}
}

func (p *admittedProof) awaitLaunchersExit(issue idleRigIssue, podUID string) {
	p.t.Helper()
	p.eventually(p.t, "the launchers of deleted pod "+podUID+" exiting", func() bool {
		for _, child := range p.pods.launcherChildren(issue.pod) {
			if child.podUID != podUID {
				continue
			}
			select {
			case <-child.done:
			default:
				return false
			}
		}
		return true
	})
	for _, child := range p.pods.launcherChildren(issue.pod) {
		if child.podUID == podUID {
			p.t.Logf("launcher %s/%s PID %d exited after pod %s was deleted (test PID %d)", issue.key, child.role, child.pid, podUID, os.Getpid())
		}
	}
}

// awaitLaunchersSince waits until every launcher of each issue's current pod has sent the daemon
// its state since since. A daemon that has just booted reads a pod's workspace only once a
// launcher of the pod has said hello and sent it a state; a clock moved before that would meet
// a release rule whose workspace read cannot be made, and a rule the proof restores would be
// declined there rather than release the pod.
func (p *admittedProof) awaitLaunchersSince(since time.Time, issues ...idleRigIssue) {
	p.t.Helper()
	for _, issue := range issues {
		p.eventually(p.t, "the launchers of "+issue.key+"'s pod sending their state to the booted daemon", func() bool {
			uid, sent := p.podUID(issue), false
			for _, child := range p.pods.launcherChildren(issue.pod) {
				if child.podUID != uid {
					continue
				}
				if !p.pods.stateSentSince(uid, child.role, since) {
					return false
				}
				sent = true
			}
			return sent
		})
	}
}

type admittedIdentity struct {
	pod, sandbox, session, volumes, owners, templates string
	starts, registrations, mutations                  int
}

func (p *admittedProof) identity(issue idleRigIssue) admittedIdentity {
	p.t.Helper()
	pod, found := p.kube.controllerSandboxPodOf(issue.pod)
	sandbox := p.kube.sandbox(issue.pod)
	if !found || pod.uid == "" || sandbox == nil || p.kube.uid(issue.pod) == "" || !p.kube.disk(issue.pod) {
		p.t.Fatalf("%s has no live pod, Sandbox or modeled disk", issue.key)
	}
	encode := func(value any) string {
		body, err := json.Marshal(value)
		if err != nil {
			p.t.Fatal(err)
		}
		return string(body)
	}
	spec, _ := sandbox["spec"].(map[string]any)
	seen := p.agents.role(issue.key, string(issue.role))
	p.trace.mu.Lock()
	mutations := 0
	for _, m := range p.trace.items {
		if m.name == issue.pod {
			mutations++
		}
	}
	p.trace.mu.Unlock()
	return admittedIdentity{pod: pod.uid, sandbox: p.kube.uid(issue.pod), session: seen.Session,
		volumes: encode(pod.pod.Spec.Volumes), owners: encode(pod.pod.OwnerReferences), templates: encode(spec["volumeClaimTemplates"]),
		starts: p.starts(issue), registrations: seen.Registered, mutations: mutations}
}

// retained fails t, the subtest that observes, where quiet time changed issue's pod, Sandbox,
// session, processes or release records since before. A release the workspace read declined
// leaves the pod and its records as they were, and only its decline says it was attempted.
func (p *admittedProof) retained(t *testing.T, issue idleRigIssue, before admittedIdentity) {
	t.Helper()
	if got := p.identity(issue); got != before {
		t.Fatalf("quiet time changed %s\nbefore %+v\nafter  %+v\n%s", issue.key, before, got, p.diagnose())
	}
	if n := p.count(`select (select count(*) from issue_releases where project = $1 and issue = $2) +
		(select count(*) from pod_releases where project = $1 and issue = $2) +
		(select count(*) from idle_release_declines where project = $1 and issue = $2)`, p.project, issue.key); n != 0 {
		t.Fatalf("quiet time marked, declined or recorded %d automatic releases of %s", n, issue.key)
	}
	p.assertLaunchers(issue, false)
}

// moveStatus is a person's Dispatch status move, as the rig's board publishes it.
func (p *admittedProof) moveStatus(issue idleRigIssue, status string) {
	p.t.Helper()
	var seq int64
	if err := p.pool.QueryRow(context.Background(), "select last_dispatch_seq from issues where key = $1", issue.key).Scan(&seq); err != nil {
		p.t.Fatal(err)
	}
	seq++
	var parent any
	if issue.tree == issue.key {
		p.board.show(issue.key, status)
	} else {
		p.board.place(issue.key, status, issue.tree, false)
		parent = issue.tree
	}
	p.publishDispatch("notifications.dispatch.issue."+issue.key+".issue.updated", map[string]any{
		"issue_key": issue.key, "project": p.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"key": issue.key, "status": status, "title": "An idle pod", "parent": parent, "rank": "U",
			"labels": liveDispatchLabels(parent == nil), "last_seq": seq, "project": p.cfg.Project, "resolved_repo": liveRepo},
	})
}

func (p *admittedProof) operator(path string, body any) {
	p.t.Helper()
	status, answer := p.api.request(http.MethodPost, path, body, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("POST %s = %d %s", path, status, answer)
	}
}

func (p *admittedProof) pause(on bool) {
	p.t.Helper()
	if on {
		p.operator("/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "the provider refuses requests"})
		return
	}
	p.operator("/legion/v1/operator/project/resume", nil)
}

func (p *admittedProof) deleteSandbox(issue idleRigIssue) {
	p.t.Helper()
	pod := p.livePodUID(issue)
	req, err := http.NewRequest(http.MethodDelete, p.kube.url+"/apis/agents.x-k8s.io/v1beta1/namespaces/"+sandboxNamespace+"/sandboxes/"+issue.pod,
		strings.NewReader(`{"propagationPolicy":"Foreground"}`))
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		p.t.Fatalf("the old committed teardown's Sandbox delete = %d %s", resp.StatusCode, body)
	}
	p.awaitLaunchersExit(issue, pod)
}

func (p *admittedProof) deletePod(issue idleRigIssue) string {
	p.t.Helper()
	pod := p.livePodUID(issue)
	p.pods.podGone(issue.pod)
	req, err := http.NewRequest(http.MethodDelete, p.kube.url+"/api/v1/namespaces/"+sandboxNamespace+"/pods/"+issue.pod, strings.NewReader(`{}`))
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	_ = resp.Body.Close()
	p.awaitLaunchersExit(issue, pod)
	return pod
}

// awaitWithClock moves the daemon clock in small steps while a timer-driven recovery is awaited.
func (p *admittedProof) awaitWithClock(what string, done func() bool) {
	p.t.Helper()
	polls := 0
	p.eventually(p.t, what, func() bool {
		polls++
		if polls%8 == 0 {
			p.clock.advance(15 * time.Second)
		}
		return done()
	})
}

func admittedRetention(t *testing.T, binary string) {
	for _, idle := range []int{5, 0} {
		t.Run(fmt.Sprintf("legacy_idle_minutes_%d", idle), func(t *testing.T) {
			loaded := admittedLegacyConfig(t, idle)
			p := newAdmittedProof(t, binary, admittedOptions{configure: func(cfg *config.Config) {
				cfg.Runtime.Kubernetes.IdleRelease = loaded.Runtime.Kubernetes.IdleRelease
				cfg.Warnings = loaded.Warnings
			}}, "live-idle", "failed-only", "retired-only", "suspended-only", "person", "external", idleRigChecks)
			live := p.issue("live-idle")
			architect := p.startRole(live, claim.RoleArchitect)
			p.completed(live)
			p.exec(`insert into root_asks(issue, ask, open, seq, waiting_on, waiting_on_seq) values ($1, 'ask-person', true, 1, 'human', 1)`, p.issue("person").key)
			p.waitsOnAnother(p.issue("external"), p.cfg.Project+"-999")
			for _, name := range []string{"failed-only", "retired-only", "suspended-only"} {
				p.stopRole(p.issue(name))
			}
			p.stopDaemon()
			st := p.store()
			for name, edit := range map[string]func(*supervise.Claim){
				"failed-only": func(c *supervise.Claim) { c.State = supervise.StateFailed },
				"suspended-only": func(c *supervise.Claim) {
					c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByUnknown
				},
			} {
				c, found, err := st.ReadClaim(context.Background(), p.token(p.issue(name)))
				if err != nil || !found {
					t.Fatalf("read the %s fixture: %t %v", name, found, err)
				}
				edit(&c)
				if err := st.PutClaim(context.Background(), c); err != nil {
					t.Fatal(err)
				}
			}
			stopped := []idleRigIssue{p.issue("failed-only"), p.issue("retired-only"), p.issue("suspended-only")}
			booted := time.Now()
			p.restart()
			for _, issue := range []idleRigIssue{live, architect} {
				p.eventually(t, "the live idle claim after restart", func() bool { return idleRigWorking(string(p.api.claim(p.token(issue)).State)) })
			}
			p.awaitReported(p.token(live), "")
			p.awaitLaunchersSince(booted, append([]idleRigIssue{live}, stopped...)...)
			before := map[string]admittedIdentity{}
			for _, issue := range p.issues {
				before[issue.key] = p.identity(issue)
			}
			t.Run("live_idle", func(t *testing.T) {
				p.advance(6 * time.Minute)
				p.observe(func() { p.retained(t, live, before[live.key]) })
			})
			t.Run("stopped_claims", func(t *testing.T) {
				p.advance(11 * time.Minute)
				p.observe(func() {
					for _, issue := range p.issues {
						p.retained(t, issue, before[issue.key])
					}
				})
				for name, state := range map[string]supervise.ClaimState{"failed-only": supervise.StateFailed,
					"retired-only": supervise.StateRetired, "suspended-only": supervise.StateSuspended} {
					if got := string(p.api.claim(p.token(p.issue(name))).State); got != string(state) {
						t.Fatalf("%s moved to %s", name, got)
					}
				}
			})
			t.Run("restart_and_delivery", func(t *testing.T) {
				booted := time.Now()
				p.restart()
				p.awaitLaunchersSince(booted, append([]idleRigIssue{live}, stopped...)...)
				p.advance(17 * time.Minute)
				p.observe(func() {
					for _, issue := range p.issues {
						p.retained(t, issue, before[issue.key])
					}
				})
				p.deliver(live, "retained ordinary task")
				p.enqueue(live, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: "retained ordered notice one"})
				p.enqueue(live, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: "retained ordered notice two"})
				if status, body := p.listener.publish(map[string]any{"topic": notify.RoleTopicPrefix + string(p.token(live)),
					"message": "retained direct message"}); status != http.StatusOK && status != http.StatusAccepted {
					t.Fatalf("publish to the retained session = %d %s", status, body)
				}
				p.publishSettlement(p.issue(idleRigChecks))
				checks := p.issue(idleRigChecks)
				p.eventually(t, "task, notices, message and CI settlement reaching retained sessions", func() bool {
					return idleRigCount(p.agents.prompts(live.key, string(live.role)), "retained ordinary task") == 1 &&
						idleRigCount(p.agents.messages(live.key, string(live.role)), "retained direct message") == 1 &&
						idleRigCount(p.agents.messages(architect.key, string(architect.role)), "retained ordered notice two") == 1 &&
						len(p.agents.messages(checks.key, string(checks.role))) > 0
				})
				admittedOrdered(t, p.agents.messages(architect.key, string(architect.role)), "retained ordered notice one", "retained ordered notice two")
				for _, issue := range p.issues {
					p.retained(t, issue, before[issue.key])
				}
			})
			t.Run("configuration_warning", func(t *testing.T) {
				if len(loaded.Warnings) != 1 || !strings.Contains(loaded.Warnings[0], "idle_minutes") || !strings.Contains(loaded.Warnings[0], "changes nothing") {
					t.Fatalf("legacy idle_minutes %d warned %q, want one ignored-setting warning", idle, loaded.Warnings)
				}
				t.Logf("legacy idle_minutes=%d loaded and booted with warning %q; pod/Sandbox UIDs held, modeled disk held (not a PVC/PV identity)", idle, loaded.Warnings[0])
			})
		})
	}
}

func admittedOrdered(t *testing.T, messages []idleRigMessage, first, second string) {
	t.Helper()
	one, two := -1, -1
	for i, m := range messages {
		if strings.Contains(m.Text, first) {
			one = i
		}
		if strings.Contains(m.Text, second) {
			two = i
		}
	}
	if one < 0 || two <= one {
		t.Fatalf("%q and %q were not delivered once each in order: %+v", first, second, messages)
	}
}

func admittedLegacyConfig(t *testing.T, idle int) config.Config {
	t.Helper()
	text := fmt.Sprintf(`project: RETAIN
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
bind: 192.0.2.10
daemon_url: http://192.0.2.10:13370
envoy_url: http://listener.internal.example:9020
nats_urls: [nats://nats.internal.example:4222]
envoy_token_file: /var/run/legion/ENVOY_TOKEN
operator_token_file: /var/run/legion/OPERATOR_TOKEN
dispatch_url: https://dispatch.internal.example
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  RETAIN: {}
github_apps:
  implement: {app_id: "1", private_key_command: "exit 1"}
  review: {app_id: "2", private_key_command: "exit 1"}
runtime:
  kubernetes:
    namespace: legion
    image: %s
    storage_class: standard
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    idle_release: {idle_minutes: %d, backstop_minutes: 10}
`, idleRigImage, idle)
	file := filepath.Join(t.TempDir(), "legacy.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(file, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load the previously valid idle_minutes %d: %v", idle, err)
	}
	return cfg
}

// holdRecoveryStarts keeps durable recovery starts unexecuted, so a restart crosses the window
// in which recovery is owed and its start has not run.
func (p *admittedProof) holdRecoveryStarts() {
	p.t.Helper()
	p.exec(fmt.Sprintf(`create or replace function admitted_hold_recovery() returns trigger language plpgsql as $$
		begin
			if new.kind = 'supervise' and new.payload->>'op' = 'start' and new.payload->>'releaseResume' = 'true' then
				new.next_at := '%s'::timestamptz;
			end if;
			return new;
		end $$`, p.clock.Now().Add(48*time.Hour).UTC().Format(time.RFC3339Nano)))
	p.exec(`create trigger admitted_hold_recovery before insert or update on outbox for each row execute function admitted_hold_recovery()`)
}

func (p *admittedProof) releaseRecoveryStarts() {
	p.t.Helper()
	p.exec(`drop trigger admitted_hold_recovery on outbox`)
	p.exec(`update outbox set next_at = $1, lease_until = null where kind = 'supervise' and payload->>'releaseResume' = 'true'`, p.clock.Now().UTC())
}

func (p *admittedProof) recoveryStarts(issue idleRigIssue) int {
	return p.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'releaseResume' = 'true' and coalesce(nullif(payload->>'claim', ''), $2::text || (payload->>'role')) = $3`,
		issue.key, strings.TrimSuffix(string(p.token(issue)), string(issue.role)), string(p.token(issue)))
}

// historicalMark writes an old daemon's release mark and rows; it decides nothing.
func (p *admittedProof) historicalMark(st *store.Store, issue idleRigIssue, targets []idleRigIssue, recorded int, unowned bool) (release, teardown int64) {
	p.t.Helper()
	pod := p.podUID(issue)
	marked, err := st.ReleaseIdleIssue(context.Background(), p.project, issue.key, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		rows := markRows{issue: issue.key, act: "historical release", now: p.clock.Now().UTC()}
		mark := store.IdleReleaseMark{Generation: view.Generation, SuspendsNoRole: unowned}
		if !unowned {
			mark.Role = targets[0].role
		}
		for i, target := range targets {
			if err := rows.add(record.SuperviseRequest{Op: "release", Tree: issue.tree, Role: target.role, Generation: view.Generation,
				Reason: "historical automatic release"}, i == 0); err != nil {
				return mark, err
			}
		}
		if err := rows.add(record.IssueRelease{Tree: issue.tree, Generation: view.Generation, TreeGeneration: view.Root.Generation, PodUID: pod}, unowned); err != nil {
			return mark, err
		}
		mark.Rows = rows.rows
		return mark, nil
	}, nil)
	if err != nil || !marked {
		p.t.Fatalf("write the historical mark of %s: %t %v", issue.key, marked, err)
	}
	var boundary int64
	if err := p.pool.QueryRow(context.Background(), `select id, boundary_row from issue_releases where project = $1 and issue = $2`,
		p.project, issue.key).Scan(&release, &boundary); err != nil {
		p.t.Fatal(err)
	}
	if err := p.pool.QueryRow(context.Background(), `select max(id) from outbox where issue = $1 and kind = 'issue_release'`, issue.key).Scan(&teardown); err != nil {
		p.t.Fatal(err)
	}
	for _, target := range targets[:recorded] {
		if err := st.ReleaseSuspendedClaim(context.Background(), p.project, issue.key, p.token(target), boundary); err != nil {
			p.t.Fatal(err)
		}
	}
	return release, teardown
}

func (p *admittedProof) historicalRecord(st *store.Store, issue idleRigIssue, release int64, targets []idleRigIssue, roles []claim.Role) {
	p.t.Helper()
	var names, tokens []string
	for _, role := range roles {
		names = append(names, string(role))
	}
	for _, target := range targets {
		tokens = append(tokens, string(p.token(target)))
	}
	slices.Sort(names)
	slices.Sort(tokens)
	if _, _, err := st.RecordPodRelease(context.Background(), store.PodRelease{Project: p.project, Issue: issue.key,
		Generation: p.issueRecord(issue).Generation, Roles: names, Claims: tokens, At: p.clock.Now().UTC(), BundleBytes: 137, Release: release}); err != nil {
		p.t.Fatal(err)
	}
}

type admittedHistory struct {
	issue          idleRigIssue
	targets        []idleRigIssue
	sessions       map[claim.Role]string
	before         record.Issue
	phases, oldPod string
}

func admittedHistoricalRecovery(t *testing.T, binary string) {
	stages := []string{"uncommitted", "stop-before-mark", "committed", "recorded-unfinished", "completed", "record-gave-up", "legacy-record"}
	p := newAdmittedProof(t, binary, admittedOptions{roles: []claim.Role{claim.RoleTester}}, stages...)
	histories := map[string]*admittedHistory{}
	for _, stage := range stages {
		issue := p.issue(stage)
		p.completed(issue)
		h := &admittedHistory{issue: issue, sessions: map[claim.Role]string{}}
		// The old release stopped every claim of the pod, the rig's implementer included, and the
		// teardown is authorized only once none of them is live (store.CommitIssueRelease).
		h.targets = []idleRigIssue{p.startRole(issue, claim.RoleArchitect), p.startRole(issue, claim.RoleTester), issue}
		for _, target := range h.targets {
			h.sessions[target.role] = p.api.claim(p.token(target)).Session
			if h.sessions[target.role] == "" {
				t.Fatalf("%s records no session before its historical release", p.token(target))
			}
			p.releasedByOldProducer(target)
		}
		h.oldPod, h.before, h.phases = p.livePodUID(issue), p.issueRecord(issue), p.phases(issue)
		histories[stage] = h
	}
	p.stopDaemon()
	st := p.store()
	assertPending := func(target idleRigIssue, boundary string) {
		t.Helper()
		c, found, err := st.ReadClaim(context.Background(), p.token(target))
		if err != nil || !found {
			t.Fatalf("read %s at %s: found %t, error %v", p.token(target), boundary, found, err)
		}
		id := "preserved-" + string(target.role)
		task := "preserved pending task " + target.key + " " + string(target.role)
		if c.Pending == nil || c.Pending.ID != id || c.Pending.Task != task || c.Pending.QueuedAt.IsZero() ||
			!c.Pending.DeliveredAt.IsZero() || !c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("%s at %s: pending %+v, want unsent delivery %q with task %q", p.token(target), boundary, c.Pending, id, task)
		}
	}
	for _, stage := range stages {
		h := histories[stage]
		for _, target := range h.targets {
			pending := supervise.Delivery{ID: "preserved-" + string(target.role), Task: "preserved pending task " + h.issue.key + " " + string(target.role),
				QueuedAt: p.clock.Now().UTC()}
			if err := st.PutDelivery(context.Background(), p.token(target), pending); err != nil {
				t.Fatalf("seed the pending task of %s: %v", p.token(target), err)
			}
			assertPending(target, "before historical recovery")
		}
		p.enqueue(h.issue, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: "preserved notice one " + h.issue.key})
		p.enqueue(h.issue, record.Notice{Kind: "close-waits", Role: claim.RoleArchitect, Reason: "preserved notice two " + h.issue.key})
		p.enqueue(h.issue, record.RoleMessage{Role: string(p.token(h.targets[1])), Body: "preserved message " + h.issue.key})
		p.exec(`update outbox set next_at = $2 where issue = $1 and (payload->>'reason' like 'preserved%' or payload->>'body' like 'preserved%')`,
			h.issue.key, p.clock.Now().Add(72*time.Hour).UTC())
		roles := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
		if stage == "legacy-record" {
			p.deleteSandbox(h.issue)
			p.historicalRecord(st, h.issue, 0, nil, roles)
			continue
		}
		recorded := len(h.targets)
		if stage == "stop-before-mark" {
			recorded--
		}
		release, teardown := p.historicalMark(st, h.issue, h.targets, recorded, false)
		if stage == "uncommitted" || stage == "stop-before-mark" {
			continue
		}
		p.exec(`delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'release'`, h.issue.key)
		decision, err := st.CommitIssueRelease(context.Background(), p.project, store.IssueReleased{Issue: h.issue.key, Tree: h.issue.tree,
			IssueGeneration: h.before.Generation, TreeGeneration: h.before.TreeRun(), Row: teardown}, record.OutOfWorkflow)
		if err != nil || decision.Act != store.ReleaseActs {
			t.Fatalf("commit the historical teardown of %s: %+v %v", h.issue.key, decision, err)
		}
		if stage == "committed" {
			continue
		}
		p.deleteSandbox(h.issue)
		if stage == "record-gave-up" {
			if _, err := st.SettleUnrecordedRelease(context.Background(), p.project, h.issue.key, release, p.clock.Now().UTC(), nil); err != nil {
				t.Fatal(err)
			}
			p.exec(`delete from outbox where id = $1`, teardown)
			continue
		}
		p.historicalRecord(st, h.issue, release, h.targets, roles)
		if stage == "completed" {
			if err := st.ClearIssueRelease(context.Background(), p.project, h.issue.key); err != nil {
				t.Fatal(err)
			}
			p.exec(`delete from outbox where id = $1`, teardown)
		}
	}
	p.holdRecoveryStarts()
	p.restart()
	p.eventually(t, "every eligible claim owed one durable claim-specific recovery start", func() bool {
		for _, h := range histories {
			for _, target := range h.targets {
				if p.recoveryStarts(target) != 1 {
					return false
				}
			}
		}
		return true
	})
	for _, h := range histories {
		if n := p.count(`select count(*) from issue_releases where project = $1 and issue = $2`, p.project, h.issue.key); n != 0 {
			t.Fatalf("%s kept its historical mark after recovery became owed", h.issue.key)
		}
		for _, target := range h.targets {
			if got := p.starts(target); got != 1 {
				t.Fatalf("%s started before the owed-start restart boundary: %d starts", p.token(target), got)
			}
			assertPending(target, "recovery owed before restart")
		}
	}
	p.restart()
	for _, h := range histories {
		for _, target := range h.targets {
			if n := p.recoveryStarts(target); n != 1 {
				t.Fatalf("the restart left %d recovery starts of %s, want the one owed", n, p.token(target))
			}
			assertPending(target, "recovery owed after restart")
			var generation uint64
			if err := p.pool.QueryRow(context.Background(), `select (payload->>'generation')::bigint from outbox where issue = $1 and kind = 'supervise'
				and payload->>'releaseResume' = 'true' and payload->>'role' = $2`, h.issue.key, string(target.role)).Scan(&generation); err != nil {
				t.Fatal(err)
			}
			want := h.before.Generation
			if target.role == claim.RoleArchitect {
				want = h.before.TreeRun()
			}
			if generation != want {
				t.Fatalf("%s recovery serves generation %d, want %d", p.token(target), generation, want)
			}
		}
	}
	p.releaseRecoveryStarts()
	for _, stage := range stages {
		h := histories[stage]
		t.Run(stage, func(t *testing.T) {
			for _, target := range h.targets {
				p.awaitWithClock("historical recovery starting "+string(p.token(target))+" once without an incoming event", func() bool {
					return p.starts(target) == 2 && p.agents.role(target.key, string(target.role)).Registered == 2
				})
				if got := p.api.claim(p.token(target)).Session; got != h.sessions[target.role] {
					t.Fatalf("%s session %q became %q", p.token(target), h.sessions[target.role], got)
				}
				task := "preserved pending task " + h.issue.key + " " + string(target.role)
				p.awaitWithClock("the preserved pending task of "+string(p.token(target))+" delivered once", func() bool {
					return idleRigCount(p.agents.prompts(target.key, string(target.role)), task) == 1
				})
			}
			p.exec(`update outbox set next_at = $2 where issue = $1 and (payload->>'reason' like 'preserved%' or payload->>'body' like 'preserved%')`,
				h.issue.key, p.clock.Now().UTC())
			architect, tester := h.targets[0], h.targets[1]
			p.awaitWithClock("preserved notices and message reaching the recovered sessions", func() bool {
				return idleRigCount(p.agents.messages(architect.key, string(architect.role)), "preserved notice two "+h.issue.key) == 1 &&
					idleRigCount(p.agents.messages(tester.key, string(tester.role)), "preserved message "+h.issue.key) == 1
			})
			admittedOrdered(t, p.agents.messages(architect.key, string(architect.role)), "preserved notice one "+h.issue.key, "preserved notice two "+h.issue.key)
			after := p.issueRecord(h.issue)
			if after.Generation != h.before.Generation || after.TreeRun() != h.before.TreeRun() || after.Phase != h.before.Phase || p.phases(h.issue) != h.phases {
				t.Fatalf("recovery advanced generation, phase entry or completed work: before %+v %s, after %+v %s", h.before, h.phases, after, p.phases(h.issue))
			}
			current := p.livePodUID(h.issue)
			p.enqueue(h.issue, record.IssueRelease{Tree: h.issue.tree, Generation: h.before.Generation, TreeGeneration: h.before.TreeRun(), PodUID: h.oldPod})
			p.eventually(t, "the replayed old destructive row finishing", func() bool {
				return p.count(`select count(*) from outbox where issue = $1 and kind = 'issue_release'`, h.issue.key) == 0
			})
			p.observe(func() {
				if p.podUID(h.issue) != current || !p.kube.disk(h.issue.pod) {
					t.Fatalf("the replayed old destructive row removed recovered pod %s", current)
				}
				for _, target := range h.targets {
					if p.starts(target) != 2 {
						t.Fatalf("%s started again after recovery", p.token(target))
					}
				}
			})
			if stage == "recorded-unfinished" || stage == "completed" || stage == "legacy-record" {
				if n := p.count(`select count(*) from pod_releases where project = $1 and issue = $2 and bundle_bytes = 137`, p.project, h.issue.key); n != 1 {
					t.Fatalf("recovery rewrote %s's historical release record", h.issue.key)
				}
			}
			t.Logf("%s: old pod %s, current pod %s, sessions %v kept across the owed-before-start restart; modeled disk is not a PVC/PV identity",
				stage, h.oldPod, current, h.sessions)
		})
	}
}

func admittedAuthority(t *testing.T, binary string) {
	t.Run("lifecycle_generation_and_holds", func(t *testing.T) {
		names := []string{"operator-hold", "controller-hold", "withdrawn", "closed", "superseded", "existing-start", "newer-transition", "live-idle-mixed", "unowned-mixed"}
		p := newAdmittedProof(t, binary, admittedOptions{roles: []claim.Role{claim.RoleTester, claim.RolePlanner}}, names...)
		mixed := map[string][]idleRigIssue{}
		for _, name := range names {
			issue := p.issue(name)
			p.completed(issue)
			switch name {
			case "operator-hold":
				p.operator("/legion/v1/operator/claims/"+string(p.token(issue))+"/suspend", nil)
			case "controller-hold":
				p.handle(issue, supervise.RequestSuspend{Claim: p.token(issue), Reason: "controller hold", By: supervise.SuspendedByController})
			case "live-idle-mixed", "unowned-mixed":
				architect := p.startRole(issue, claim.RoleArchitect)
				failed, retired := p.startRole(issue, claim.RoleTester), p.startRole(issue, claim.RolePlanner)
				p.stopRole(issue)
				p.stopRole(failed)
				p.stopRole(retired)
				if name == "live-idle-mixed" {
					p.releasedByOldProducer(architect)
				} else {
					// The operator's stop refuses a tree's root claim, so the root architect's process
					// is stopped by a suspension, and the claim is made failed with the store below.
					p.operator("/legion/v1/operator/claims/"+string(p.token(architect))+"/suspend", nil)
					p.eventually(t, "the suspension stopping "+string(p.token(architect)), func() bool {
						c := p.api.claim(p.token(architect))
						return string(c.State) == string(supervise.StateSuspended) && c.Locator == nil
					})
				}
				mixed[name] = []idleRigIssue{architect, failed, retired, issue}
			default:
				p.releasedByOldProducer(issue)
			}
		}
		p.stopDaemon()
		p.holdRecoveryStarts()
		st := p.store()
		for _, name := range names {
			issue := p.issue(name)
			switch name {
			case "withdrawn":
				p.editIssue(issue, func(i *record.Issue) { i.Status, i.DispatchStatus = "backlog", "backlog" })
				p.board.show(issue.key, "backlog")
			case "closed":
				p.editIssue(issue, func(i *record.Issue) { i.Status, i.DispatchStatus = "done", "done" })
				p.board.show(issue.key, "done")
			case "superseded":
				p.editIssue(issue, func(i *record.Issue) { i.Generation++ })
			case "existing-start":
				p.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: issue.role, Generation: 1, ReleaseResume: true})
			}
			if group, ok := mixed[name]; ok {
				failed := []idleRigIssue{group[1]}
				if name == "unowned-mixed" {
					failed = append(failed, group[0])
				}
				for _, target := range failed {
					c, found, err := st.ReadClaim(context.Background(), p.token(target))
					if err != nil || !found {
						t.Fatalf("read the failed fixture %s: %t %v", p.token(target), found, err)
					}
					c.State, c.SuspendedBy = supervise.StateFailed, ""
					if err := st.PutClaim(context.Background(), c); err != nil {
						t.Fatal(err)
					}
				}
				if name == "live-idle-mixed" {
					p.historicalRecord(st, issue, 0, group[:1], []claim.Role{claim.RoleArchitect})
				} else {
					p.historicalRecord(st, issue, 0, nil, nil)
				}
				continue
			}
			p.historicalRecord(st, issue, 0, []idleRigIssue{issue}, []claim.Role{issue.role})
		}
		p.restart()
		newer := p.issue("newer-transition")
		p.eventually(t, "recovery owed for the eligible claims only", func() bool {
			return p.recoveryStarts(newer) == 1 && p.recoveryStarts(p.issue("existing-start")) == 1 && p.recoveryStarts(mixed["live-idle-mixed"][0]) == 1
		})
		p.moveStatus(newer, "backlog")
		p.eventually(t, "the newer withdrawal applied", func() bool {
			return p.issueRecord(newer).Status == "backlog"
		})
		p.releaseRecoveryStarts()
		p.awaitWithClock("the existing start and the live-idle release's own claim recovering once", func() bool {
			return p.starts(p.issue("existing-start")) == 2 && p.starts(mixed["live-idle-mixed"][0]) == 2
		})
		p.advance(17 * time.Minute)
		p.observe(func() {
			for _, name := range []string{"operator-hold", "controller-hold", "withdrawn", "closed", "superseded", "newer-transition"} {
				issue := p.issue(name)
				if p.starts(issue) != 1 {
					t.Fatalf("%s: recovery started a claim it has no authority to start", name)
				}
				if name != "newer-transition" && p.recoveryStarts(issue) != 0 {
					t.Fatalf("%s: recovery wrote a start it has no authority for", name)
				}
			}
			if p.starts(p.issue("existing-start")) != 2 {
				t.Fatal("recovery duplicated the start already queued for the claim")
			}
			for _, name := range []string{"live-idle-mixed", "unowned-mixed"} {
				for i, target := range mixed[name] {
					want := 1
					if name == "live-idle-mixed" && i == 0 {
						want = 2
					}
					if p.starts(target) != want {
						t.Fatalf("%s: %s started %d times, want %d: an automatic release authorizes no retry of a failed or retired claim",
							name, p.token(target), p.starts(target), want)
					}
				}
			}
		})
		for name, holder := range map[string]string{"operator-hold": "operator", "controller-hold": "controller"} {
			c := p.api.claim(p.token(p.issue(name)))
			if string(c.State) != string(supervise.StateSuspended) || string(c.SuspendedBy) != holder {
				t.Fatalf("%s's explicit hold was lifted: %+v", name, c)
			}
		}
	})
	t.Run("pause", func(t *testing.T) {
		p := newAdmittedProof(t, binary, admittedOptions{configure: admittedPaced}, "pause-stopped", "pause-owed")
		stopped, owed := p.issue("pause-stopped"), p.issue("pause-owed")
		p.completed(stopped)
		p.completed(owed)
		session := p.api.claim(p.token(owed)).Session
		before := p.identity(owed)
		p.releasedByOldProducer(owed)
		p.pause(true)
		p.eventually(t, "the real pause stopping the live process", func() bool {
			c := p.api.claim(p.token(stopped))
			return string(c.State) == string(supervise.StateSuspended) && c.Locator == nil
		})
		p.stopDaemon()
		st := p.store()
		p.exec(`update project_pause_stops set launch_owed = false where claim = $1`, string(p.token(stopped)))
		if p.count(`select count(*) from project_pause_stops where claim = $1 and ended_as = 'stopped' and not launch_owed`, string(p.token(stopped))) != 1 {
			t.Fatal("the pause-stopped claim has no durable stop without an authorized return")
		}
		p.historicalRecord(st, stopped, 0, nil, []claim.Role{stopped.role})
		p.historicalRecord(st, owed, 0, []idleRigIssue{owed}, []claim.Role{owed.role})
		p.restart()
		p.advance(17 * time.Minute)
		p.eventually(t, "the paused recovery recorded as a durable owed launch", func() bool {
			return p.count(`select count(*) from project_pause_stops where claim = $1 and launch_owed`, string(p.token(owed))) >= 1
		})
		p.observe(func() {
			if p.starts(owed) != 1 || p.starts(stopped) != 1 {
				t.Fatal("historical recovery started a process during the project's pause")
			}
			if p.recoveryStarts(stopped) != 0 || p.count(`select count(*) from project_pause_stops where claim = $1 and launch_owed`, string(p.token(stopped))) != 0 {
				t.Fatal("the pause-stopped claim with no authorized return was selected for recovery")
			}
		})
		p.pause(false)
		p.awaitWithClock("the pause-held historical recovery starting once at the resume", func() bool { return p.starts(owed) == 2 })
		// The launch's registration deadline is on the daemon clock, so a move of that clock before
		// the agent says it is ready retires the launch and starts the claim a third time.
		p.eventually(t, "the resumed claim's agent ready before the clock moves", func() bool {
			return idleRigWorking(string(p.api.claim(p.token(owed)).State))
		})
		p.advance(17 * time.Minute)
		p.observe(func() {
			if p.starts(stopped) != 1 || p.starts(owed) != 2 {
				t.Fatal("the resume started a claim twice or the claim with no authorized return")
			}
		})
		if p.api.claim(p.token(owed)).Session != session || p.podUID(owed) != before.pod || p.kube.uid(owed.pod) != before.sandbox || !p.kube.disk(owed.pod) {
			t.Fatal("pause and resume replaced the retained session, pod, Sandbox or modeled disk")
		}
	})
}

func admittedExplicitBehavior(t *testing.T, binary string) {
	t.Run("pause_resume_and_lifecycle_cleanup", func(t *testing.T) {
		children := map[string]string{"child-live": "tree-root", "child-stopped": "tree-root", "child-closed": "tree-root"}
		p := newAdmittedProof(t, binary, admittedOptions{roles: []claim.Role{claim.RoleTester}, children: children, configure: admittedPaced},
			"tree-root", "child-live", "child-stopped", "child-closed", "paused", "failure")
		paused := p.issue("paused")
		session, before := p.api.claim(p.token(paused)).Session, p.identity(paused)
		t.Run("pause_resume", func(t *testing.T) {
			p.pause(true)
			p.eventually(t, "the pause stopping the process", func() bool {
				c := p.api.claim(p.token(paused))
				return string(c.State) == string(supervise.StateSuspended) && c.Locator == nil
			})
			// The operator's deliver is refused while the project is paused; the daemon's own role
			// message to a role the pause stopped is held for it instead (outbox.roleMessage).
			p.enqueue(paused, record.RoleMessage{Role: string(p.token(paused)), Body: "message held by the pause"})
			p.advance(17 * time.Minute)
			p.observe(func() {
				if got := p.identity(paused); got.pod != before.pod || got.sandbox != before.sandbox || got.starts != 1 {
					t.Fatalf("the pause deleted or replaced the pod: %+v", got)
				}
				if n := idleRigCount(p.agents.messages(paused.key, string(paused.role)), "message held by the pause"); n != 0 {
					t.Fatalf("the paused role got the held message %d times during the pause", n)
				}
			})
			p.pause(false)
			p.awaitWithClock("the resume restarting the process in the kept pod", func() bool { return p.starts(paused) == 2 })
			if p.api.claim(p.token(paused)).Session != session || p.podUID(paused) != before.pod {
				t.Fatal("the resume changed the session or the pod")
			}
			p.eventually(t, "the pause-held message delivered once after the resume", func() bool {
				return idleRigCount(p.agents.messages(paused.key, string(paused.role)), "message held by the pause") == 1
			})
		})
		t.Run("withdrawal_and_close_clean_up", func(t *testing.T) {
			for name, status := range map[string]string{"child-live": "backlog", "child-stopped": "backlog", "child-closed": "done"} {
				issue := p.issue(name)
				pod := p.livePodUID(issue)
				p.moveStatus(issue, status)
				p.eventually(t, name+"'s withdrawal deleting its Sandbox and modeled disk", func() bool {
					return p.kube.sandbox(issue.pod) == nil && !p.kube.disk(issue.pod)
				})
				p.awaitLaunchersExit(issue, pod)
			}
		})
		t.Run("left_children_with_live_and_stopped_claims", func(t *testing.T) {
			for _, name := range []string{"child-live", "child-stopped"} {
				issue := p.issue(name)
				p.operator("/legion/v1/operator/claims/"+string(p.token(issue))+"/resume", nil)
				p.awaitWithClock("the operator's resume building "+name+"'s pod again", func() bool {
					return p.kube.pod(issue.pod) && idleRigWorking(string(p.api.claim(p.token(issue)).State))
				})
				if name == "child-stopped" {
					p.stopRole(issue)
				}
				pod := p.livePodUID(issue)
				p.advance(11 * time.Minute)
				p.eventually(t, "lifecycle cleanup closing left "+name, func() bool {
					return p.kube.sandbox(issue.pod) == nil && !p.kube.disk(issue.pod)
				})
				p.awaitLaunchersExit(issue, pod)
			}
		})
		t.Run("genuine_failure_recovers_and_permits_other_launches", func(t *testing.T) {
			issue := p.issue("failure")
			session, sandbox := p.api.claim(p.token(issue)).Session, p.kube.uid(issue.pod)
			// The pause above stopped this role too, and its resume starts it again where the pause
			// held work for it, so the recovery is counted from the starts the role has had so far.
			starts := p.starts(issue)
			old := p.deletePod(issue)
			p.awaitWithClock("the failed pod's claim recovering in a new pod", func() bool {
				return p.starts(issue) == starts+1 && p.podUID(issue) != "" && p.podUID(issue) != old && idleRigWorking(string(p.api.claim(p.token(issue)).State))
			})
			if p.api.claim(p.token(issue)).Session != session {
				t.Fatal("genuine failure recovery lost the existing session")
			}
			p.startRole(issue, claim.RoleTester)
			pod, _ := p.kube.controllerSandboxPodOf(issue.pod)
			t.Logf("pod-owned storage: new pod %s on Sandbox %s (was %s), volumes %+v; the stand-in's disk boolean is not evidence that a pod-owned ephemeral disk survives",
				pod.uid, p.kube.uid(issue.pod), sandbox, pod.pod.Spec.Volumes)
		})
	})
	t.Run("workspace_protection", func(t *testing.T) {
		p := newAdmittedProof(t, binary, admittedOptions{children: map[string]string{"unpushed": "root", "unreadable": "root"}}, "root", "unpushed", "unreadable")
		for _, name := range []string{"unpushed", "unreadable"} {
			issue := p.issue(name)
			p.moveStatus(issue, "backlog")
			p.eventually(t, name+"'s withdrawal", func() bool { return p.kube.sandbox(issue.pod) == nil })
			p.operator("/legion/v1/operator/claims/"+string(p.token(issue))+"/resume", nil)
			p.awaitWithClock("the resumed left pod of "+name, func() bool { return p.kube.pod(issue.pod) && idleRigWorking(string(p.api.claim(p.token(issue)).State)) })
			p.stopRole(issue)
			restore := func() {}
			if name == "unpushed" {
				file := filepath.Join(p.pods.workspace, "unpushed-work.txt")
				if err := os.WriteFile(file, []byte("work origin does not hold\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				restore = func() { _ = os.Remove(file) }
			} else {
				hidden := filepath.Join(filepath.Dir(p.pods.workspace), "hidden-jj")
				if err := os.Rename(filepath.Join(p.pods.workspace, ".jj"), hidden); err != nil {
					t.Fatal(err)
				}
				restore = func() { _ = os.Rename(hidden, filepath.Join(p.pods.workspace, ".jj")) }
			}
			before := p.identity(issue)
			p.advance(11 * time.Minute)
			p.eventually(t, name+"'s cleanup declining destructive teardown", func() bool {
				return p.count(`select count(*) from idle_release_declines where issue = $1`, issue.key) > 0
			})
			p.observe(func() {
				if got := p.identity(issue); got.pod != before.pod || got.sandbox != before.sandbox {
					t.Fatalf("%s's protected pod was torn down: %+v", name, got)
				}
			})
			restore()
		}
	})
	t.Run("kept_volume_storage", func(t *testing.T) {
		p := newAdmittedProof(t, binary, admittedOptions{microVM: []string{"kept"}, configure: func(cfg *config.Config) {
			cfg.Runtime.Kubernetes.Sandbox = config.SandboxConfig{Type: config.SandboxGVisor, CanaryIssues: []string{cfg.Project + "-1"},
				MicroVM: &config.MicroVMConfig{ComputeClass: "example-microvm", RuntimeClass: "legion-microvm", DefaultMemory: 512,
					StorageClass: "standard", KeepVolume: true}}
		}}, "kept")
		issue := p.issue("kept")
		before := p.identity(issue)
		if !strings.Contains(before.templates, "issue") {
			t.Fatalf("the microVM issue's Sandbox owns no kept volume claim template: %s", before.templates)
		}
		session := p.api.claim(p.token(issue)).Session
		old := p.deletePod(issue)
		p.awaitWithClock("the kept-volume claim recovering in a new pod", func() bool {
			return p.starts(issue) == 2 && p.podUID(issue) != "" && p.podUID(issue) != old
		})
		after := p.identity(issue)
		if after.sandbox != before.sandbox || after.templates != before.templates || !p.kube.disk(issue.pod) || p.api.claim(p.token(issue)).Session != session {
			t.Fatalf("the kept volume's owner, template, modeled disk or session changed: before %+v after %+v", before, after)
		}
		t.Logf("kept volume: Sandbox %s kept claim template %s across pod %s -> %s; modeled disk present, not a measured PVC/PV identity",
			after.sandbox, after.templates, old, after.pod)
	})
}
