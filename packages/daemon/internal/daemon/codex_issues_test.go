package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestScopedCodexUsesOnlyTheFreshIssueAdmission(t *testing.T) {
	t.Parallel()
	const selected, child, sibling, legacy, retired, owed = "LEGION-371", "LEGION-372", "LEGION-373", "LEGION-374", "LEGION-375", "LEGION-376"
	const operatorTree = "LEGION-377"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	cfg.Project, cfg.EnvoyURL = "LEGION", ""
	cfg.CodexIssues = []string{selected, legacy, retired, owed, operatorTree}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendOmp}
	cfg.RoleConfigFiles = map[claim.Role][]string{claim.RoleImplementer: {"/etc/legion-roles/implementer.yml"}}
	cfg.DispatchTokenBroker = true
	cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
		URL: "https://secrets.example", Audience: "agent-secrets", ExchangeAudience: "legion-broker-exchange",
		TokenExpirySeconds: 1800,
	}
	cfg.Runtime.Kubernetes.Sandbox = config.SandboxConfig{Type: config.SandboxMicroVM,
		MicroVM: &config.MicroVMConfig{ComputeClass: "example-microvm"}}
	cfg.Runtime.Kubernetes.Pod = config.PodConfig{
		Env: map[string]string{runtime.CodexURLVariable: "https://models.example/v1",
			runtime.CodexModelVariable: "openai/gpt-example:xhigh"},
		Volumes: []corev1.Volume{
			{Name: "gateway", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Audience: "models.example", Path: "token"}},
			}}}},
			{Name: "role-overlays", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "role-overlays"},
			}}},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "gateway", MountPath: "/var/run/operator"},
			{Name: "role-overlays", MountPath: "/etc/legion-roles"},
		},
	}
	if err := cfg.CheckCodex(); err != nil {
		t.Fatalf("the fixture's Codex config: %v", err)
	}

	records := record.NewStore()
	if _, err := st.OpenTreeLifecycle(ctx, "legion", operatorTree, treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{sibling, legacy, retired, owed} {
		standing := phase.Implementing
		if key == retired {
			standing = phase.Done
		}
		putOutboxIssue(t, pool, records, runningRoot(key, standing))
	}
	for _, key := range []string{sibling, legacy, retired} {
		if _, err := st.OpenTreeLifecycle(ctx, "legion", key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
		c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateReady)
		c.SessionRun.Backend = runtime.BackendOmp
		if key == retired {
			c.State, c.Session, c.SessionFile = supervise.StateQueued, "", ""
		} else {
			c.Locator = podUpdateLocator(c.Token, key, "pod-"+key)
		}
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: selected, Project: cfg.Project, Seq: 1,
			Status: record.Carry("triage"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatal(err)
	}

	logger := quietLogger()
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Repositories = testRepositories
	_, admission, _ := composeWorkflow(ProjectRecords(cfg.Project), cfg, engineCfg, workflowtest.Core, time.Now, logger)

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := fakeRuntime(fake.NewRuntime(), &built{})
	p := plan{project: "legion", stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket), clock: stillClock{},
		prompts: composer, release: &projectRelease{}, repositories: newRepositories(cfg.Project, ghrepo.Renames{}),
		newRuntime: opts.runtime, plugins: &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1"},
		identityAs: func(_ context.Context, app appauth.AppRole, _ claim.Role, _ ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: string(app)}, nil
		}}
	custom := planRoleOn(selected, record.PlanRole{Role: "builder", Type: "implementation", Model: "omp-example", Prompt: "Build the task."})
	s, err := openSupervision(ctx, cfg, logger, p, st, nil, roleApps(custom), custom, nil, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.stop)
	deps := s.supervisor.deps
	fresh := previousClaim(t, cfg, selected, selected, claim.RoleImplementer, supervise.StateQueued)
	fresh.Session, fresh.SessionFile = "", ""
	if _, err := deps.Specs.SpawnSpec(ctx, fresh); err == nil || !strings.Contains(err.Error(), "codex_issues") {
		t.Errorf("SpawnSpec for the Dispatch triage copy = %v, want an admission refusal", err)
	}
	operatorTrees := codexOperatorTrees{TreeLifecycles: st, policy: s.plan.codexIssues}
	_, err = operatorTrees.OpenOperatorTreeLifecycle(ctx, "legion", selected, func(context.Context, pgx.Tx) error {
		t.Error("operator spawn opened a lifecycle before the scoped issue's first Legion admission")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "codex_issues") {
		t.Errorf("OpenOperatorTreeLifecycle for the Dispatch triage copy = %v, want an admission refusal", err)
	}

	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: selected, Title: "Fresh issue", ResolvedRepo: "acme/widgets", Status: "todo", Rank: "m", HandedOver: true, LastSeq: 2},
		{Key: operatorTree, Title: "Existing operator tree", ResolvedRepo: "acme/widgets", Status: "todo", Rank: "n", HandedOver: true, LastSeq: 3},
	}, 0, intake.DispatchConsumerPosition{Idle: true})
	if got := readIssue(t, pool, selected); got.Key != selected || got.Generation != 1 {
		t.Fatalf("first Legion admission: %+v", got)
	}
	for _, tc := range []struct {
		issue, tree string
		role        claim.Role
		backend     runtime.Backend
		keep, plan  bool
		app         appauth.AppRole
	}{
		{selected, selected, claim.RoleArchitect, runtime.BackendOmp, true, false, appauth.Review},
		{selected, selected, claim.RoleImplementer, runtime.BackendCodex, true, false, appauth.Implement},
		{selected, selected, claim.RoleReviewer, runtime.BackendOmp, true, false, appauth.Review},
		{selected, selected, "builder", runtime.BackendOmp, true, true, appauth.Implement},
		{child, selected, claim.RoleImplementer, runtime.BackendOmp, false, false, appauth.Implement},
		{sibling, sibling, claim.RoleImplementer, runtime.BackendOmp, false, false, appauth.Implement},
		{"", "", claim.RoleController, runtime.BackendOmp, false, false, ""},
	} {
		t.Run(tc.issue+"/"+string(tc.role), func(t *testing.T) {
			c := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: tc.role}
			if tc.issue != "" {
				c = previousClaim(t, cfg, tc.tree, tc.issue, tc.role, supervise.StateReady)
			}
			if tc.backend == runtime.BackendCodex {
				c = fresh
			}
			if tc.issue == sibling {
				stored, found, err := st.ReadClaim(ctx, c.Token)
				if err != nil || !found {
					t.Fatalf("read the live sibling: found %t, error %v", found, err)
				}
				c = stored
			}
			spec, err := deps.Specs.SpawnSpec(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			if spec.Backend != tc.backend || spec.KeepIssueVolume != tc.keep || spec.PlanRole != tc.plan {
				t.Errorf("launch has backend %q, keep volume %t, plan role %t; want %q, %t, %t", spec.Backend, spec.KeepIssueVolume, spec.PlanRole, tc.backend, tc.keep, tc.plan)
			}
			if spec.Env["GIT_AUTHOR_NAME"] != string(tc.app) {
				t.Errorf("git identity = %q, want %q", spec.Env["GIT_AUTHOR_NAME"], tc.app)
			}
			if tc.issue == sibling && (spec.Plugins == nil || deps.NoPluginInstall(c)) {
				t.Error("the sibling's stale Oh My Pi session lost its plugin install")
			}
		})
	}
	for _, tc := range []struct {
		key      string
		refusal  api.PodUpdateRefusal
		guidance string
	}{
		{legacy, api.PodUpdateAdmissionConflict, "remove its key"},
		{retired, api.PodUpdateNoClaim, ""},
		{owed, api.PodUpdateNoClaim, ""},
		{operatorTree, api.PodUpdateNoClaim, ""},
	} {
		key := tc.key
		t.Run("refuse/"+key, func(t *testing.T) {
			c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateQueued)
			if err := deps.Store.CheckLaunch(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("CheckLaunch = %v, want the issue's scoped Codex refusal", err)
			}
			if _, err := deps.Specs.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
				t.Errorf("SpawnSpec = %v, want the issue's scoped Codex refusal", err)
			}
			_, err := s.requestPodUpdate(ctx, key)
			var refused *api.PodUpdateRefused
			if !errors.As(err, &refused) || refused.Refusal != tc.refusal || !strings.Contains(refused.Message, tc.guidance) {
				t.Errorf("requestPodUpdate for %s = %T %v, want refusal %v with guidance %q", key, err, err, tc.refusal, tc.guidance)
			}
		})
	}
	for _, key := range []string{sibling, legacy, retired} {
		c := previousClaim(t, cfg, key, key, claim.RoleImplementer, supervise.StateQueued)
		stored, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || stored.RecordedSessionBackend() != runtime.BackendOmp {
			t.Errorf("the recorded claim of %s changed backend: found %t, backend %q, error %v", key, found, stored.RecordedSessionBackend(), err)
		}
		if key != retired && podOf(stored.Locator) != "pod-"+key {
			t.Errorf("the recorded pod of %s = %q, want %q", key, podOf(stored.Locator), "pod-"+key)
		}
	}
	t.Run("restore after the operator removes the key", func(t *testing.T) {
		changed := cfg
		changed.CodexIssues = []string{legacy}
		p.stream = "unix://" + filepath.Join(cfg.StateDir, "removed-key.sock")
		p.release = &projectRelease{}
		reopened, err := openSupervision(ctx, changed, logger, p, st, nil, roleApps(custom), custom, nil, 0, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(reopened.stop)
		c := previousClaim(t, cfg, selected, selected, claim.RoleImplementer, supervise.StateQueued)
		c.SessionRun.Backend = runtime.BackendCodex
		if _, err := reopened.supervisor.deps.Specs.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "codex_issues") {
			t.Errorf("SpawnSpec after removal = %v, want a scoped Codex refusal", err)
		}
		_, err = reopened.requestPodUpdate(ctx, selected)
		var refused *api.PodUpdateRefused
		if !errors.As(err, &refused) || refused.Refusal != api.PodUpdateNoClaim {
			t.Errorf("requestPodUpdate after removal = %T %v, want NO_CLAIM", err, err)
		}

		c.Session, c.SessionRun.Backend = "ses-recorded-backend", runtime.BackendOmp
		c.Abandoned = supervise.AbandonedSession{Session: "ses-scoped-history"}
		childHistory := previousClaim(t, cfg, selected, child, claim.RoleImplementer, supervise.StateQueued)
		legacyHistory := previousClaim(t, cfg, legacy, legacy, claim.RoleImplementer, supervise.StateQueued)
		reopened.recorder.Restore(ctx, "legion", []supervise.Claim{c, childHistory, legacyHistory})
		for session, want := range map[string]runtime.Backend{
			c.Session:             runtime.BackendOmp,
			c.Abandoned.Session:   runtime.BackendCodex,
			childHistory.Session:  runtime.BackendOmp,
			legacyHistory.Session: runtime.BackendOmp,
		} {
			row, found, err := st.AgentConversation(ctx, session)
			if err != nil || !found || row.Harness != want {
				t.Errorf("history of %s has backend %q, found %t, error %v; want %q", session, row.Harness, found, err, want)
			}
		}
	})
}

func TestScopedCodexWorkerResumeTaskNamesTheRetainedCheckout(t *testing.T) {
	t.Parallel()
	testScopedCodexResumeTask(t, claim.RoleImplementer, phase.Implementing, "D4")
}

func TestScopedCodexOwnerResumeTaskNamesTheRetainedCheckout(t *testing.T) {
	t.Parallel()
	testScopedCodexResumeTask(t, claim.RoleArchitect, phase.Accepting, "D5")
}

func TestScopedCodexOwnerAcceptanceNoticeNamesTheRetainedCheckout(t *testing.T) {
	t.Parallel()
	r := newScopedCodexTaskRig(t, claim.RoleArchitect, phase.Reviewing)
	c := r.claims[r.selected]
	if !r.logOwnerReceivingPlacement(t, c, scopedTaskRepository) {
		t.Fatal("the ready architect's fixture does not prove the receiving checkout")
	}
	topic := notify.RoleTopicPrefix + string(c.Token)
	summary := noticeSummary(record.OwnerStepNotice, c.Issue)
	r.notices.holds(string(c.Token), c.Session)
	r.approveOwnerAcceptance(t, c)
	var notice listenerPublish
	testwait.Eventually(t, "the first owner acceptance notice to publish to its architect", func() bool {
		for _, published := range r.notices.acceptedOn(topic) {
			if published.Message == summary {
				notice = published
				return true
			}
		}
		return false
	})
	want := "directory /legion/workspaces/" + scopedTaskRepository + "/" + strings.ToLower(c.Issue) + "."
	if !strings.Contains(notice.Payload, want) {
		t.Fatalf("the first owner acceptance notice to %s = %q, want it to name %q", c.Token, notice.Payload, want)
	}
}

func TestScopedOwnerAcceptanceEndsWithoutAnArchitectStart(t *testing.T) {
	t.Parallel()
	r := newScopedCodexTaskRig(t, claim.RoleArchitect, phase.Reviewing, &waitingScopedOwner{withoutClaim: true, repo: scopedTaskRepository})
	c := r.claims[r.selected]
	r.approveOwnerAcceptance(t, c)
	pool := r.daemon.storePool()
	testwait.Eventually(t, "the owner notice with no coming architect to finish", func() bool {
		return !noticeEndedOf(t, pool, c.Issue, 1).IsZero()
	})
	ctx := t.Context()
	issue := readIssue(t, pool, c.Issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.NewStore().RoleRun(ctx, tx, c.Token, *issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		if run.Claim != nil || run.StartQueued() {
			return errors.New("the notice with no coming reader started an architect")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if accepted := r.notices.acceptedOn(notify.RoleTopicPrefix + string(c.Token)); len(accepted) != 0 {
		t.Fatalf("Envoy accepted %+v for the issue without an architect", accepted)
	}
}

func TestFailedScopedRootOwnerNoticeEndsOrWaitsForItsPendingStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "no_start"},
		{name: "workflow_start_queued", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			clock := &hourClock{}
			waiting := &waitingScopedOwner{repo: scopedTaskRepository, failureClock: clock}
			r := newScopedCodexTaskRig(t, claim.RoleArchitect, phase.Reviewing, waiting)
			owner := r.claims[r.selected]
			topic := notify.RoleTopicPrefix + string(owner.Token)
			r.notices.holds(string(owner.Token), owner.Session)
			r.registerQueuedOwner(t, owner, waiting.repo)
			r.drainFailedOwnerPrerequisite(t, owner, "catch-up")
			machine, ok := r.supervisor.Machine(owner.Token)
			if !ok {
				t.Fatal("the registered root architect has no supervisor")
			}
			before := machine.Claim()
			launches := len(launchesSince(r.rt, owner.Token, 0))
			_ = machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *before.Locator, Kind: runtime.Gone, At: time.Now(),
			}})
			testwait.Returns(t, "the lost root architect's failure to settle", machine.Wait)
			failed, found, err := r.st.ClaimOfProject(ctx, owner.Project, owner.Token)
			if err != nil || !found || failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseDied ||
				failed.Budgets.LaunchFailures != 1 || failed.LastDeathCause != "gone" || failed.Failure != "launch failures ran out" ||
				failed.Session != before.Session || failed.SessionFile != before.SessionFile {
				t.Fatalf("lost architect: found=%t, error=%v, state=%s, cause=%s, launch failures=%d, death=%q, failure=%q, same session=%t",
					found, err, failed.State, failed.FailureCause, failed.Budgets.LaunchFailures, failed.LastDeathCause, failed.Failure,
					failed.Session == before.Session && failed.SessionFile == before.SessionFile)
			}
			if got := len(launchesSince(r.rt, owner.Token, 0)); got != launches {
				t.Fatalf("the lost architect made %d more launches after spending its budget, want none", got-launches)
			}
			r.drainFailedOwnerPrerequisite(t, owner, "worker-died")
			r.notices.mu.Lock()
			delete(r.notices.holders, string(owner.Token))
			r.notices.mu.Unlock()
			stillFailed, found, err := r.st.ClaimOfProject(ctx, owner.Project, owner.Token)
			if err != nil || !found || stillFailed.State != supervise.StateFailed || stillFailed.Generation != failed.Generation {
				t.Fatalf("after draining prior notices: found=%t, error=%v, state=%s, generation=%d, want Failed at generation %d",
					found, err, stillFailed.State, stillFailed.Generation, failed.Generation)
			}
			pool := r.daemon.storePool()
			var startID int64
			if tc.restart {
				r.queueOwnerStart(t, owner)
			} else if _, err := pool.Exec(ctx, `
				create table ended_owner_notice (issue text primary key, id bigint, first_publish jsonb, refusals int);
				create function record_ended_owner_notice() returns trigger language plpgsql as $$
				begin
					insert into ended_owner_notice values (old.issue, old.id, old.first_publish, old.refusals);
					return old;
				end $$;
				create trigger ended_owner_notice after delete on outbox for each row
					when (old.kind = 'notice' and old.payload->>'kind' = 'owner-step')
					execute function record_ended_owner_notice()`); err != nil {
				t.Fatal(err)
			}
			r.approveOwnerAcceptance(t, owner)
			issue := readIssue(t, pool, owner.Issue)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				run, err := record.NewStore().RoleRun(ctx, tx, owner.Token, *issue, claim.RoleArchitect)
				if err != nil {
					return err
				}
				if run.Claim == nil || run.Claim.State != supervise.StateFailed || run.StartQueued() != tc.restart {
					return fmt.Errorf("acceptance owner run = %+v, want its failed architect and queued start=%t", run, tc.restart)
				}
				if tc.restart {
					for _, row := range run.Queued {
						if row.Request.Op == "start" {
							startID = row.ID
							break
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var rowID int64
			var createdAt time.Time
			var frozen []byte
			var refusals int
			var lastError string
			testwait.Eventually(t, "the failed architect's owner notice to finish or settle its first attempt", func() bool {
				if !noticeEndedOf(t, pool, owner.Issue, 1).IsZero() {
					if !tc.restart {
						if err := pool.QueryRow(ctx, `select id, first_publish, refusals from ended_owner_notice where issue = $1`,
							owner.Issue).Scan(&rowID, &frozen, &refusals); err != nil {
							t.Fatal(err)
						}
					}
					return true
				}
				err := pool.QueryRow(ctx, `select id, created_at, first_publish, refusals, last_error from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' = $2 and attempts > 0 and lease_token = ''`,
					owner.Issue, string(record.OwnerStepNotice)).Scan(&rowID, &createdAt, &frozen, &refusals, &lastError)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				return err == nil
			})
			summary := noticeSummary(record.OwnerStepNotice, owner.Issue)
			if refused := selectOwnerNoticePublishes(r.notices.refusedOn(topic), summary); len(refused) != 0 || len(frozen) != 0 {
				t.Fatalf("the failed architect's owner notice sent %d requests and saved %s before placement", len(refused), frozen)
			}
			if refusals != 0 {
				t.Fatalf("owner notice %d counted %d refusals without a send", rowID, refusals)
			}
			ended := noticeEndedOf(t, pool, owner.Issue, 1)
			if got := len(launchesSince(r.rt, owner.Token, 0)); got != launches {
				t.Fatalf("the notice started the failed architect before a start was released: %d launches, want %d", got, launches)
			}
			if !tc.restart {
				if ended.IsZero() {
					t.Fatalf("without a coming architect, owner notice %d is still pending (%s), want its no-reader disposition", rowID, lastError)
				}
				if accepted := selectOwnerNoticePublishes(r.notices.acceptedOn(topic), summary); len(accepted) != 0 {
					t.Fatalf("Envoy accepted %+v for the failed architect", accepted)
				}
				return
			}
			if startID == 0 || rowID == 0 || !ended.IsZero() {
				t.Fatalf("with queued start %d, owner notice %d ended at %v, want it to wait unfrozen", startID, rowID, ended)
			}
			clock.pass(time.Hour)
			r.registerOwner(t, failed, waiting.repo, startID, waiting)
			r.notices.holds(string(owner.Token), owner.Session)
			waiting.registered.Store(true)
			testwait.Eventually(t, "the original notice to reach the restarted root architect", func() bool {
				return !noticeEndedOf(t, pool, owner.Issue, 1).IsZero()
			})
			accepted := selectOwnerNoticePublishes(r.notices.acceptedOn(topic), summary)
			want := "directory /legion/workspaces/" + waiting.repo + "/" + strings.ToLower(owner.Issue) + "."
			if len(accepted) != 1 || accepted[0].DedupeKey != record.OutboxPublishKey(rowID, createdAt) ||
				!strings.Contains(accepted[0].Payload, want) {
				t.Fatalf("the restarted architect received %+v, want one publication from row %d naming %q", accepted, rowID, want)
			}
		})
	}
}

func (r *scopedCodexTaskRig) drainFailedOwnerPrerequisite(t *testing.T, owner supervise.Claim, kind record.NoticeKind) {
	t.Helper()
	topic := notify.RoleTopicPrefix + string(owner.Token)
	summary := noticeSummary(kind, owner.Issue)
	var accepted []listenerPublish
	var pending []string
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		accepted = selectOwnerNoticePublishes(r.notices.acceptedOn(topic), summary)
		err := r.daemon.storePool().QueryRow(t.Context(), `select array(
			select format('row %s attempts=%s leased=%s last_error=%s', id, attempts, lease_token <> '', last_error)
			from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = $2 order by id
		)`, owner.Issue, string(kind)).Scan(&pending)
		if err != nil {
			t.Fatalf("read the pending %s rows: %v", kind, err)
		}
		return len(accepted) != 0 && len(pending) == 0
	}) {
		t.Fatalf("%s did not drain in 10s for %s: accepted=%d, pending=%q", kind, owner.Issue, len(accepted), pending)
	}
	for _, p := range accepted {
		if id, _, _, ok := record.ParseOutboxKey(p.DedupeKey); !ok || id == 0 {
			t.Fatalf("%s was accepted with a key that does not identify its outbox row: %q", kind, p.DedupeKey)
		}
	}
}

func (r *scopedCodexTaskRig) approveOwnerAcceptance(t *testing.T, c supervise.Claim) {
	t.Helper()
	pool := r.daemon.storePool()
	pool.UseProject(c.Project)
	records := record.NewStore()
	reviewer, err := claim.NewToken(c.Project, c.Issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	const number, head = 86, "code"
	cfg := engineConfig(r.daemon.cfg, "", nil)
	cfg.Repositories = servedRepositories{scopedTaskRepository: "main", scopedOwnerCorrectedRepo: "main"}
	engine := workflow.New(records, cfg, quietLogger(), workflowtest.Core)
	place, ok := record.PlaceOn(phase.Order, phase.Accepting)
	if !ok {
		t.Fatal("the retained workflow has no acceptance step")
	}

	// The fixture starts with a settled review and pull mirror. The retained core
	// door creates the acceptance run and its notice for the live outbox to deliver.
	if err := store.TransactScoped(engine.OpenFact(t.Context()), pool, "accept the scoped review", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, c.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Phase != phase.Reviewing {
			return fmt.Errorf("issue before the approved review = %+v, want reviewing", issue)
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen,
			Issue: c.Issue, Repo: issue.Repo, Number: number, Branch: claim.IssueBranch(c.Issue), Base: issue.DefaultBranch,
			HeadSHA: head, CheckedHead: head, Failing: []string{}, Generation: int64(issue.Generation), Snapshot: "settled",
			CheckRuns:    []record.AttemptRun{{Name: "pr-checks-result", ID: 1}, {Name: "review", ID: 2}},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, StateReadAt: time.Now(),
		}); err != nil {
			return err
		}
		approved := record.PhaseRow{Issue: c.Issue, Role: claim.RoleReviewer, Claim: reviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: head}}
		if err := records.PutPhase(ctx, tx, approved); err != nil {
			return err
		}
		started, err := engine.EnterStep(ctx, tx, *issue, "default", place, phase.Accepting, approved, false, "", record.ObligationRef{}, 0, time.Time{})
		if err != nil {
			return err
		}
		if !started {
			return fmt.Errorf("the approved review of %s did not start acceptance", c.Issue)
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("enter acceptance for the approved clean pull request: %v", err)
	}
	if issue := readIssue(t, pool, c.Issue); issue == nil || issue.Phase != phase.Accepting {
		t.Fatalf("the approved issue after the clean merge state = %+v, want accepting", issue)
	}
}

func TestQueuedOwnerAcceptanceKeepsItsFirstPhysicalWorkspaceAndPublishIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, physicalRepo   string
		virtual, missing     bool
		corrected, uncertain bool
		correctAfterQueue    bool
		correctAfterRefusal  bool
		withoutClaim         bool
	}{
		{name: "scoped", physicalRepo: scopedTaskRepository},
		{name: "scoped_alias", physicalRepo: "acme/Widgets"},
		{name: "virtual_sibling", physicalRepo: scopedTaskRepository, virtual: true},
		{name: "scoped_checkout_unknown", physicalRepo: scopedTaskRepository, missing: true},
		{name: "scoped_repository_correction", physicalRepo: scopedTaskRepository, corrected: true},
		{name: "scoped_repository_leaves_virtual_after_queueing", physicalRepo: scopedTaskRepository, corrected: true, correctAfterQueue: true},
		{name: "scoped_owner_start_without_claim", physicalRepo: scopedTaskRepository, corrected: true, withoutClaim: true},
		{name: "scoped_correction_after_refusal", physicalRepo: scopedTaskRepository, corrected: true, correctAfterRefusal: true},
		{name: "scoped_correction_after_uncertain_publish", physicalRepo: scopedTaskRepository, corrected: true, uncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			waiting := &waitingScopedOwner{
				virtual: tc.virtual, missing: tc.missing, repo: tc.physicalRepo, uncertain: tc.uncertain,
				refuseFirst:       tc.correctAfterRefusal,
				correctAfterQueue: tc.correctAfterQueue, withoutClaim: tc.withoutClaim,
			}
			if tc.corrected {
				waiting.destination = scopedOwnerCorrectedRepo
			}
			r := newScopedCodexTaskRig(t, claim.RoleArchitect, phase.Reviewing, waiting)
			key := r.selected
			root := "/legion/workspaces"
			if tc.virtual {
				key, root = r.sibling, "/vws/workspaces"
			}
			c := r.claims[key]
			topic := notify.RoleTopicPrefix + string(c.Token)
			summary := noticeSummary(record.OwnerStepNotice, key)
			held, found, err := r.st.ClaimOfProject(ctx, c.Project, c.Token)
			if tc.withoutClaim {
				if err != nil || found {
					t.Fatalf("claim before acceptance = %+v (found=%t, %v), want no architect claim", held, found, err)
				}
				r.queueMissingOwnerStart(t, c)
			} else if err != nil || !found || held.State != supervise.StateQueued || held.Session != c.Session || held.SessionFile != c.SessionFile ||
				held.Locator != nil || held.WorkingRepository != nil {
				t.Fatalf("claim before acceptance = %+v (found=%t, %v), want a queued architect with its recorded session and no locator or working repo", held, found, err)
			}
			r.checkOwnerPlacement(t, c, tc.virtual, tc.missing, tc.physicalRepo)
			if kept := r.pods.IssueVolumeRecovery(key, time.Now()).Kept; kept == tc.virtual {
				t.Fatalf("the queued architect's issue has a retained disk=%t, want retained=%t", kept, !tc.virtual)
			}
			pool := r.daemon.storePool()
			correctAfterSend := tc.uncertain || tc.correctAfterRefusal
			if tc.corrected && !correctAfterSend && !tc.correctAfterQueue {
				correctRecord(t, pool, record.NewStore(), key, waiting.destination, "main", time.Now())
			}
			if _, err := pool.Exec(ctx, `
				create table owner_notice_frozen (row_id bigint, envelope jsonb);
				create function record_frozen_owner_notice() returns trigger language plpgsql as $$
				begin
					insert into owner_notice_frozen values (new.id, new.first_publish);
					return new;
				end $$;
				create trigger owner_notice_frozen after update of first_publish on outbox for each row
					when ((old.first_publish - 'notice_recorded') is distinct from (new.first_publish - 'notice_recorded')
						and new.first_publish is not null)
					execute function record_frozen_owner_notice();
				create table owner_notice_attempts (row_id bigint);
				create function record_owner_notice_attempt() returns trigger language plpgsql as $$
				begin
					insert into owner_notice_attempts values (new.id);
					return new;
				end $$;
				create trigger owner_notice_attempts after update of attempts on outbox for each row
					when (old.lease_token <> '' and new.lease_token = '' and new.kind = 'notice')
					execute function record_owner_notice_attempt()`); err != nil {
				t.Fatalf("observe durable first-publish writes: %v", err)
			}
			var firstRegistration claim.RegisterResponse
			if correctAfterSend {
				firstRegistration = r.registerQueuedOwner(t, c, tc.physicalRepo)
				r.notices.holds(string(c.Token), c.Session)
			}
			r.approveOwnerAcceptance(t, c)
			var queuedID int64
			var queuedAt time.Time
			var oldDirectory string
			if tc.correctAfterQueue {
				k := r.daemon.cfg.Runtime.Kubernetes
				if !k.Sandbox.VirtualWorkspace(key, tc.physicalRepo) || k.Sandbox.VirtualWorkspace(key, waiting.destination) {
					t.Fatalf("the correction must move %s from virtual-default %s to nonvirtual %s", key, tc.physicalRepo, waiting.destination)
				}
				var original string
				var frozenBeforeCorrection []byte
				if err := pool.QueryRow(ctx, `select id, created_at, payload->>'reason', first_publish from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' = $2`, key, string(record.OwnerStepNotice)).Scan(&queuedID, &queuedAt, &original, &frozenBeforeCorrection); err != nil {
					t.Fatalf("read the owner notice queued before the correction: %v", err)
				}
				oldDirectory = "directory /vws/workspaces/" + tc.physicalRepo + "/" + strings.ToLower(key) + "."
				if len(frozenBeforeCorrection) != 0 || !strings.Contains(original, oldDirectory) {
					t.Fatalf("before correction, row %d had saved publication %q and reason %q, want an unfrozen task naming %q",
						queuedID, frozenBeforeCorrection, original, oldDirectory)
				}
				correctRecord(t, pool, record.NewStore(), key, waiting.destination, "main", time.Now())
				waiting.retryBeforeRegister.Store(true)
			}
			var rowID int64
			var createdAt time.Time
			var frozen []byte
			var refusals int
			testwait.Eventually(t, "the architect's first owner notice attempt to finish", func() bool {
				err := pool.QueryRow(ctx, `select id, created_at, first_publish, refusals from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' = $2 and lease_token = ''
					and exists (select 1 from owner_notice_attempts where row_id = outbox.id)`,
					key, string(record.OwnerStepNotice)).Scan(&rowID, &createdAt, &frozen, &refusals)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				return err == nil
			})
			if queuedID != 0 && (rowID != queuedID || !createdAt.Equal(queuedAt)) {
				t.Fatalf("after correction, owner notice %d created %v, want original row %d created %v", rowID, createdAt, queuedID, queuedAt)
			}
			t.Logf("owner notice row %d settled its first attempt (first publish saved=%t)", rowID, len(frozen) != 0)
			var queuedStartID int64
			if tc.withoutClaim {
				queuedStartID = r.missingOwnerStart(t, c)
			}
			refused := selectOwnerNoticePublishes(r.notices.refusedOn(topic), summary)
			if got := selectOwnerNoticePublishes(r.notices.acceptedOn(topic), summary); len(got) != 0 {
				t.Fatalf("Envoy accepted the owner notice before the fixture allowed delivery: %+v", got)
			}
			counted := tc.virtual || tc.correctAfterRefusal
			wantKey := record.OutboxPublishKey(rowID, createdAt)
			if counted && refusals != 1 || !counted && refusals != 0 {
				t.Fatalf("row %d has %d refusals, want a single counted refusal only for a definite rejection (counted=%t)", rowID, refusals, counted)
			}
			if !counted && !tc.uncertain {
				if len(refused) != 0 || len(frozen) != 0 {
					t.Errorf("before the queued owner had a verified checkout, the first attempt sent %d requests and saved %s, want the notice left unfrozen", len(refused), frozen)
				}
			} else {
				if counted {
					if len(frozen) != 0 {
						t.Fatalf("the refused owner notice kept its first publish: %s", frozen)
					}
					if err := pool.QueryRow(ctx, `select envelope from owner_notice_frozen where row_id = $1`, rowID).Scan(&frozen); err != nil {
						t.Fatalf("read the first publish before refusal: %v", err)
					}
				}
				var first record.FirstPublish
				if len(refused) != 1 || json.Unmarshal(frozen, &first) != nil {
					t.Fatalf("the first attempt has %d refused requests and first_publish %s, want one saved wire envelope", len(refused), frozen)
				}
				if first.DedupeKey == "" || first.DedupeKey != refused[0].DedupeKey ||
					first.Payload != refused[0].Payload || first.Message != refused[0].Message {
					t.Fatalf("first_publish %+v does not match the refused Envoy request %+v", first, refused[0])
				}
				if first.DedupeKey != wantKey {
					t.Fatalf("initial key %q, want %q for row %d", first.DedupeKey, wantKey, rowID)
				}
			}

			receivingRepo, wantRepo := tc.physicalRepo, tc.physicalRepo
			if tc.corrected {
				receivingRepo = waiting.destination
				if correctAfterSend {
					c = r.exitOwnerAfterNoticeAttempt(t, c, firstRegistration)
					correctRecord(t, pool, record.NewStore(), key, receivingRepo, "main", time.Now())
				}
				if !tc.uncertain {
					wantRepo = receivingRepo
				}
				r.replaceQueuedOwnerPod(t, c, receivingRepo)
			}
			const laterKind = record.NoticeKind("phase-finished")
			later := record.Notice{Kind: laterKind, Role: claim.RoleArchitect, Reason: "A later notice for the same architect."}
			// Through the daemon's own records, so that the commit wakes the sibling's lane. A raw
			// enqueue wakes no lane: the row would ride the lane's retry of the owner notice, and
			// without that retry it would wait for the rig's next sweep, an hour away.
			r.enqueueThroughDaemon(t, mustOutboxRow(t, key, later, time.Now()))
			if tc.corrected && !tc.uncertain {
				waiting.retryBeforeRegister.Store(true)
				testwait.Eventually(t, "the owner-step to retry after B is ready but before the owner registers", func() bool {
					var attempts int
					if err := pool.QueryRow(ctx, `select count(*) from owner_notice_attempts where row_id = $1`, rowID).Scan(&attempts); err != nil {
						t.Fatal(err)
					}
					return attempts >= 2
				})
				var beforeRegistration []byte
				if err := pool.QueryRow(ctx, `select first_publish from outbox where id = $1`, rowID).Scan(&beforeRegistration); err != nil {
					t.Fatal(err)
				}
				if attempts := selectOwnerNoticePublishes(r.notices.refusedOn(topic), summary); len(attempts) != len(refused) || len(beforeRegistration) != 0 {
					t.Errorf("before registration, refused attempts changed from %d to %d and first publish is %s, want no new send or saved envelope", len(refused), len(attempts), beforeRegistration)
				}
			}
			r.registerOwner(t, c, receivingRepo, queuedStartID, waiting)
			r.notices.holds(string(c.Token), c.Session)
			waiting.registered.Store(true)
			var accepted []listenerPublish
			laterSummary := noticeSummary(laterKind, key)
			testwait.Eventually(t, "the original owner notice and its later sibling to be accepted and finished", func() bool {
				accepted = selectOwnerNoticePublishes(r.notices.acceptedOn(topic), summary, laterSummary)
				accepted = slices.DeleteFunc(accepted, func(published listenerPublish) bool {
					return published.Message == laterSummary && strings.Contains(published.Payload, `"role":"reviewer","phase":"reviewing"`)
				})
				var rows int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice'
					and payload->>'kind' in ($2, $3)`, key, string(record.OwnerStepNotice), string(laterKind)).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return len(accepted) >= 2 && rows == 0
			})
			if len(accepted) != 2 || accepted[0].Message != summary || accepted[1].Message != laterSummary || !strings.Contains(accepted[1].Payload, later.Reason) {
				t.Fatalf("the architect accepted %+v, want the owner step once followed by the later notice", accepted)
			}
			wantSnapshots := 1
			if counted {
				wantKey += ":r1"
				wantSnapshots = 2
			}
			if accepted[0].DedupeKey != wantKey {
				t.Errorf("owner-step accepted with key %q, want %q", accepted[0].DedupeKey, wantKey)
			}
			if len(refused) == 1 {
				wantRetry := refused[0]
				wantRetry.DedupeKey = wantKey
				if tc.correctAfterRefusal {
					oldDirectory = "directory " + root + "/" + tc.physicalRepo + "/" + strings.ToLower(key) + "."
					if !strings.Contains(wantRetry.Payload, oldDirectory) {
						t.Fatalf("the refused attempt did not name its original checkout %q: %s", oldDirectory, wantRetry.Payload)
					}
					wantRetry.Payload = strings.ReplaceAll(wantRetry.Payload, oldDirectory,
						"directory "+root+"/"+wantRepo+"/"+strings.ToLower(key)+".")
				}
				if accepted[0] != wantRetry {
					t.Errorf("owner-step retry = %+v, want %+v", accepted[0], wantRetry)
				}
			}
			var snapshots int
			if err := pool.QueryRow(ctx, `select count(*) from owner_notice_frozen where row_id = $1`, rowID).Scan(&snapshots); err != nil || snapshots != wantSnapshots {
				t.Errorf("owner-step row %d froze %d distinct first publishes (%v), want %d", rowID, snapshots, err, wantSnapshots)
			}
			var saved record.FirstPublish
			if err := pool.QueryRow(ctx, `select envelope from owner_notice_frozen where row_id = $1 and envelope->>'dedupe_key' = $2`,
				rowID, wantKey).Scan(&saved); err != nil || saved.Message != accepted[0].Message || saved.Payload != accepted[0].Payload {
				t.Errorf("saved publication under %q = %+v (%v), want accepted notice %+v", wantKey, saved, err, accepted[0])
			}
			want := "directory " + root + "/" + wantRepo + "/" + strings.ToLower(key) + "."
			if !strings.Contains(accepted[0].Payload, want) {
				t.Errorf("the architect received %q from the original owner-step row, want it to name %q", accepted[0].Payload, want)
			}
			if oldDirectory != "" && strings.Contains(accepted[0].Payload, oldDirectory) {
				t.Errorf("the architect received the outdated directory %q beside its corrected checkout", oldDirectory)
			}
		})
	}
}

func selectOwnerNoticePublishes(publishes []listenerPublish, summaries ...string) []listenerPublish {
	var selected []listenerPublish
	for _, publish := range publishes {
		for _, summary := range summaries {
			if publish.Message == summary {
				selected = append(selected, publish)
			}
		}
	}
	return selected
}

type waitingScopedOwner struct {
	virtual, missing, uncertain     bool
	refuseFirst                     bool
	correctAfterQueue, withoutClaim bool
	failureClock                    *hourClock
	repo, destination               string
	registered, retryBeforeRegister atomic.Bool
	allowedStart                    atomic.Int64
}

const scopedOwnerCorrectedRepo = "acme/tools"

// The rig's daemon sweeps its outbox only at boot, and the rig returns only after that
// sweep has woken every lane of its fixture's issues (awaitBootSweep). So no sweep can
// stand in for the wake the daemon's own records give a row at commit: a queued start
// whose commit wakes no lane stays unrun, and queueOwnerStart fails. At the default
// 30 s sweep such a start only waited up to 30 s.
const scopedOwnerOutboxSweep = time.Hour

// scopedOwnerStartTaken bounds the wait for the daemon's lane to take a queued start,
// including each read of the start's row in that wait.
const scopedOwnerStartTaken = 10 * time.Second

// scopedOwnerQueryBound bounds each other SQL statement or transaction of the rig's
// start and sweep checks.
const scopedOwnerQueryBound = 10 * time.Second

// scopedOwnerBootSweep bounds the wait for the daemon's boot sweep to reach the rig's sentinel.
const scopedOwnerBootSweep = 30 * time.Second

// scopedOwnerSweepSentinel is the issue of the notice that newScopedCodexTaskRig writes before
// its daemon boots, with no wake, and that the rig's hold keeps unsent. Only the boot sweep
// wakes its lane. The sweep wakes the lanes it lists one at a time, sorted by issue key
// (record.UnfinishedLanes), and this key sorts after the fixture's two issues. So once the
// sentinel records the test hold, the boot sweep has listed the outbox and has woken each
// lane of the fixture's issues that it ever wakes.
func scopedOwnerSweepSentinel(project string) string {
	return project + "-9"
}

// plantSweepSentinel writes the sentinel through a bare record store, which wakes no lane.
func plantSweepSentinel(t *testing.T, pool *store.Pool, issue string) int64 {
	t.Helper()
	row := mustOutboxRow(t, issue, record.Notice{Kind: "phase-finished", Role: claim.RoleArchitect,
		Reason: "The sentinel of the rig's boot sweep, which the rig's hold keeps unsent."}, time.Now())
	ctx, cancel := context.WithTimeout(t.Context(), scopedOwnerQueryBound)
	defer cancel()
	var id int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("write the boot sweep's sentinel before the daemon boots: %v", err)
	}
	return id
}

// awaitBootSweep waits for the boot sweep to wake the sentinel's lane, then removes the
// sentinel so that its lane drains and ends.
func (r *scopedCodexTaskRig) awaitBootSweep(t *testing.T, sentinel int64) {
	t.Helper()
	pool := r.daemon.storePool()
	swept, cancel := context.WithTimeout(t.Context(), scopedOwnerBootSweep)
	defer cancel()
	var got outboxHoldReading
	var readErr error
	if !testwait.Holds(scopedOwnerBootSweep, 20*time.Millisecond, func() bool {
		reading, err := readOutboxHold(swept, pool, sentinel)
		if err != nil {
			readErr = err
			return false
		}
		got, readErr = reading, nil
		return got.held()
	}) {
		t.Fatalf("the daemon's boot sweep did not wake the lane of its sentinel row %d within %s: last reading %s (last read error %v)",
			sentinel, scopedOwnerBootSweep, got, readErr)
	}
	ctx, stop := context.WithTimeout(t.Context(), scopedOwnerQueryBound)
	defer stop()
	if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, sentinel); err != nil {
		t.Fatalf("remove the boot sweep's sentinel row %d: %v", sentinel, err)
	}
}

// outboxHoldReading is what an outbox row records of the rig's test hold.
type outboxHoldReading struct {
	attempts  int
	lastError string
	leased    bool
}

func readOutboxHold(ctx context.Context, pool *store.Pool, id int64) (outboxHoldReading, error) {
	var got outboxHoldReading
	err := pool.QueryRow(ctx, `select attempts, last_error, lease_token <> '' from outbox where id = $1`, id).
		Scan(&got.attempts, &got.lastError, &got.leased)
	return got, err
}

// held reports whether a lane ran the row into the rig's hold, which records an attempt and
// the hold's text and leases nothing (outbox.runRow).
func (h outboxHoldReading) held() bool {
	return h.attempts > 0 && h.lastError == errOutboxRowHeld.Error() && !h.leased
}

func (h outboxHoldReading) String() string {
	return fmt.Sprintf("attempts=%d leased=%t last_error=%q", h.attempts, h.leased, h.lastError)
}

func (r *scopedCodexTaskRig) daemonRecords(t *testing.T) record.Store {
	t.Helper()
	if r.records == nil {
		t.Fatal("the rig's daemon handed over no workflow records")
	}
	return r.records
}

// enqueueThroughDaemon writes row through the daemon's own records in a commit-scoped
// transaction, so that the commit wakes the row's lane as the daemon's own writes do.
func (r *scopedCodexTaskRig) enqueueThroughDaemon(t *testing.T, row record.OutboxRow) {
	t.Helper()
	records := r.daemonRecords(t)
	ctx, cancel := context.WithTimeout(t.Context(), scopedOwnerQueryBound)
	defer cancel()
	if err := store.Transact(ctx, r.daemon.storePool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("enqueue %s for %s through the daemon's records: %v", row.Kind, row.Issue, err)
	}
}

func (r *scopedCodexTaskRig) queueMissingOwnerStart(t *testing.T, c supervise.Claim) {
	t.Helper()
	queued := r.queueOwnerStart(t, c)
	if pending := r.missingOwnerStart(t, c); pending != queued {
		t.Fatalf("the absent architect's pending start is row %d, want row %d, which the workflow queued and the lane held", pending, queued)
	}
}

// queueOwnerStart queues the workflow's architect start through the daemon's own records and
// returns the one row that start inserted. That row must then record the rig's test hold,
// which only a lane run writes; the rig holds every start of its target until it allows one.
// The boot sweep was over before the rig returned and the next sweep is an hour away, so
// only a wake can start that run, and the commit of the start is the wake under test.
func (r *scopedCodexTaskRig) queueOwnerStart(t *testing.T, c supervise.Claim) int64 {
	t.Helper()
	records := r.daemonRecords(t)
	cfg := r.daemon.cfg
	engine := workflow.New(records, workflow.Config{Project: cfg.Project, Steps: cfg.Gates.Steps(),
		Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	pool := r.daemon.storePool()
	const starts = `from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start' and payload->>'role' = $3`
	args := []any{c.Issue, string(record.OutboxKindSupervise), string(claim.RoleArchitect)}
	write, cancel := context.WithTimeout(t.Context(), scopedOwnerQueryBound)
	defer cancel()
	var queued int64
	if err := store.Transact(write, pool, func(ctx context.Context, tx pgx.Tx) error {
		var before int64
		if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) `+starts, args...).Scan(&before); err != nil {
			return fmt.Errorf("read the architect starts before this one: %w", err)
		}
		issue, err := records.Issue(ctx, tx, c.Issue)
		if err != nil {
			return err
		}
		if issue == nil {
			return errors.New("the pending architect start has no issue")
		}
		if err := engine.StartArchitect(ctx, tx, *issue); err != nil {
			return err
		}
		var inserted []int64
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') `+starts+` and id > $4`,
			append(args, before)...).Scan(&inserted); err != nil {
			return fmt.Errorf("read the architect start this one inserted: %w", err)
		}
		if len(inserted) != 1 {
			return fmt.Errorf("the start left architect start rows %v after row %d, want exactly one", inserted, before)
		}
		queued = inserted[0]
		return nil
	}); err != nil {
		t.Fatalf("queue the workflow's architect start: %v", err)
	}
	taken, stop := context.WithTimeout(t.Context(), scopedOwnerStartTaken)
	defer stop()
	var got outboxHoldReading
	var readErr error
	if !testwait.Holds(scopedOwnerStartTaken, 20*time.Millisecond, func() bool {
		reading, err := readOutboxHold(taken, pool, queued)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("architect start row %d left the outbox before it recorded the rig's hold", queued)
		}
		if err != nil {
			readErr = err
			return false
		}
		got, readErr = reading, nil
		return got.held()
	}) {
		t.Fatalf("the daemon's lane did not take architect start row %d within %s of its commit: last reading %s (last read error %v); "+
			"want the rig's hold %q recorded, which only a lane woken by the commit of the daemon's records writes before the next sweep in %s",
			queued, scopedOwnerStartTaken, got, readErr, errOutboxRowHeld, scopedOwnerOutboxSweep)
	}
	return queued
}

func (r *scopedCodexTaskRig) missingOwnerStart(t *testing.T, c supervise.Claim) int64 {
	t.Helper()
	ctx := t.Context()
	pool := r.daemon.storePool()
	held, found, err := r.st.ClaimOfProject(ctx, c.Project, c.Token)
	if err != nil || found {
		t.Fatalf("the pending start already has an architect claim %+v (found=%t, %v)", held, found, err)
	}
	issue := readIssue(t, pool, c.Issue)
	if issue == nil {
		t.Fatalf("the architect's queued start has no issue record for %s", c.Issue)
	}
	var id int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.NewStore().RoleRun(ctx, tx, c.Token, *issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		if run.Claim != nil || !run.StartQueued() {
			return errors.New("the owning architect has no legitimate queued start without a claim")
		}
		for _, row := range run.Queued {
			if row.Request.Op == "start" {
				id = row.ID
				break
			}
		}
		if id == 0 {
			return errors.New("cannot find the owning architect's queued start row")
		}
		return nil
	}); err != nil {
		t.Fatalf("read the absent architect's pending start: %v", err)
	}
	return id
}

func (r *scopedCodexTaskRig) replaceQueuedOwnerPod(t *testing.T, c supervise.Claim, repo string) {
	t.Helper()
	ctx := t.Context()
	known := readIssue(t, r.daemon.storePool(), c.Issue)
	if known == nil || known.Repo != repo || known.RepoCorrection == nil || known.RepoCorrection.Before != scopedTaskRepository || known.Phase != phase.Accepting {
		t.Fatalf("the corrected issue = %+v, want the same acceptance on %s after leaving %s", known, repo, scopedTaskRepository)
	}
	uid, read := r.pods.IssuePod(c.Issue)
	if !read || uid == "" {
		t.Fatalf("the corrected issue's original pod = %q (read=%t), want the running checkout of %s", uid, read, scopedTaskRepository)
	}
	r.checkOwnerPlacement(t, c, false, false, scopedTaskRepository)
	destination := ghrepo.MustParse(repo)
	cacheGate := func(ctx context.Context) error {
		return r.pods.CheckIssueRepositoryCache(ctx, c.Issue, destination)
	}
	if err := r.pods.ReplaceIssuePod(ctx, c.Issue, uid, cacheGate); err == nil || !strings.Contains(err.Error(), repo) ||
		!strings.Contains(err.Error(), "repository cache") {
		t.Fatalf("replace the original pod with a cold destination cache = %v, want it refused for %s", err, repo)
	}
	if got, read := r.pods.IssuePod(c.Issue); !read || got != uid {
		t.Fatalf("cold-cache replacement changed the original pod %s to %q (read=%t)", uid, got, read)
	}
	r.kube.run(t)
	if err := r.pods.EnsureRepositoryCache(ctx, destination); err != nil {
		t.Fatalf("ensure the corrected repository's cache: %v", err)
	}
	testwait.Eventually(t, "the corrected repository's cache and its Service to become ready", func() bool {
		return cacheGate(ctx) == nil
	})
	if err := r.pods.ReplaceIssuePod(ctx, c.Issue, uid, cacheGate); err != nil {
		t.Fatalf("replace the original pod once the corrected repository's cache is ready: %v", err)
	}
	if got, read := r.pods.IssuePod(c.Issue); !read || got != "" {
		t.Fatalf("the real replacement did not remove the original pod %s: pod=%q (read=%t)", uid, got, read)
	}

	name := sandbox.SandboxName(c.Token)
	r.kube.mu.Lock()
	object := kubeClone(r.kube.objects["sandboxes"][name])
	spec := object["spec"].(map[string]any)
	spec["operatingMode"] = "Running"
	template := spec["podTemplate"].(map[string]any)["spec"].(map[string]any)
	init := template["initContainers"].([]any)[0].(map[string]any)
	init["command"] = []any{"legion", "workspace-init", "--repo", repo}
	r.kube.putLocked("sandboxes", name, object)
	r.kube.mu.Unlock()
	testwait.Eventually(t, "the fixture controller to create the corrected pod", func() bool {
		got, read := r.pods.IssuePod(c.Issue)
		return read && got != "" && got != uid
	})
	r.checkOwnerPlacement(t, c, false, false, repo)
}

func failFirstOwnerNoticePublish(listener *noticeListener, summary string, uncertain bool) http.Handler {
	var sent atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" || sent.Load() {
			listener.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var publish listenerPublish
		if err != nil || json.Unmarshal(body, &publish) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = r.Body.Close()
		if publish.Message != summary || !sent.CompareAndSwap(false, true) {
			r.Body = io.NopCloser(bytes.NewReader(body))
			listener.ServeHTTP(w, r)
			return
		}
		listener.mu.Lock()
		listener.refused = append(listener.refused, publish)
		listener.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !uncertain {
			writeUnclaimed(w, "no holder for role "+strings.TrimPrefix(publish.Topic, notify.RoleTopicPrefix))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeMaybeStored,
			Error: "envoy: the message bus did not acknowledge the publish; it may have been stored"})
	})
}

func (r *scopedCodexTaskRig) checkOwnerPlacement(t *testing.T, c supervise.Claim, virtual, missing bool, repo string) {
	t.Helper()
	uid, read := r.pods.IssuePod(c.Issue)
	if !read || (uid == "") != missing {
		t.Fatalf("the queued architect's Sandbox pod = %q (read=%t), missing=%t", uid, read, missing)
	}
	if missing {
		return
	}
	loc := scopedOwnerPodLocator(c, uid, c.Generation)
	got, err := r.pods.PodRepository(t.Context(), runtime.Known{Claim: c.Token, Locator: &loc})
	if err != nil || got != repo {
		t.Fatalf("the queued architect's pod records repository %q, %v, want physical checkout %q", got, err, repo)
	}
	if got, err := r.pods.VirtualWorkspaceOf(loc); err != nil || got != virtual {
		t.Fatalf("the queued architect's pod has virtual=%t, %v, want virtual=%t", got, err, virtual)
	}
}

func (r *scopedCodexTaskRig) exitOwnerAfterNoticeAttempt(t *testing.T, owner supervise.Claim, registration claim.RegisterResponse) supervise.Claim {
	t.Helper()
	status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
		ClaimToken: owner.Token, SessionID: owner.Session, Secret: registration.Secret,
		Generation: registration.Generation, Reason: "the architect's process ended before its repository changed",
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("exit the attached architect after the first publish attempt = %d %s", status, body)
	}
	r.notices.mu.Lock()
	delete(r.notices.holders, string(owner.Token))
	r.notices.mu.Unlock()
	var queued supervise.Claim
	testwait.Eventually(t, "the architect to leave A and keep its recorded session", func() bool {
		var found bool
		var err error
		queued, found, err = r.st.ClaimOfProject(t.Context(), owner.Project, owner.Token)
		if err != nil {
			t.Fatal(err)
		}
		return found && queued.State == supervise.StateQueued && queued.Locator == nil && queued.WorkingRepository == nil &&
			queued.Session == owner.Session && queued.SessionFile == owner.SessionFile
	})
	return queued
}

func (r *scopedCodexTaskRig) registerQueuedOwner(t *testing.T, c supervise.Claim, repo string) claim.RegisterResponse {
	t.Helper()
	return r.registerOwner(t, c, repo, 0, nil)
}

func (r *scopedCodexTaskRig) registerOwner(t *testing.T, c supervise.Claim, repo string, queuedStartID int64, waiting *waitingScopedOwner) claim.RegisterResponse {
	t.Helper()
	if !r.kube.pod(sandbox.SandboxName(c.Token)) {
		r.kube.mu.Lock()
		name := sandbox.SandboxName(c.Token)
		r.kube.createPodLocked(name, r.kube.objects["sandboxes"][name])
		r.kube.mu.Unlock()
	}
	var uid string
	testwait.Eventually(t, "the receiving Pod to be visible to Sandbox", func() bool {
		var read bool
		uid, read = r.pods.IssuePod(c.Issue)
		return read && uid != ""
	})
	loc := scopedOwnerPodLocator(c, uid, c.Generation+1)
	if queuedStartID != 0 {
		if c.State == supervise.StateFailed {
			r.rt.ScriptResume(fake.SpawnResult{Locator: loc})
		} else {
			loc = scopedOwnerPodLocator(c, uid, 1)
			r.rt.ScriptSpawn(fake.SpawnResult{Locator: loc})
		}
		waiting.allowedStart.Store(queuedStartID)
	} else {
		r.rt.ScriptResume(fake.SpawnResult{Locator: loc})
		if status, body := r.daemon.request(http.MethodPost, "/legion/v1/operator/claims/"+string(c.Token)+"/retry", nil, true); status/100 != 2 {
			t.Fatalf("retry the queued architect = %d %s", status, body)
		}
	}
	testwait.Eventually(t, "the architect's launch to record the receiving Pod before registration", func() bool {
		held, found, err := r.st.ClaimOfProject(t.Context(), c.Project, c.Token)
		if err != nil {
			t.Fatal(err)
		}
		return found && held.Locator != nil && held.Locator.Sandbox != nil && held.Locator.Sandbox.PodUID == uid &&
			held.Generation == loc.Sandbox.Generation
	})
	launch := lastLaunch(t, r.rt, c.Token)
	if recorded := readIssue(t, r.daemon.storePool(), c.Issue).Repo; launch.Repository.String() != recorded {
		t.Fatalf("the architect's launch prepared %s, want the issue's recorded repository %s for checkout %s", launch.Repository, recorded, repo)
	}
	status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: c.Session, OmpSessionFile: c.SessionFile,
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the returning architect = %d %s", status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.Token, SessionID: c.Session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready the architect after registration = %d %s", status, body)
	}
	if !r.logOwnerReceivingPlacement(t, c, repo) {
		t.Fatal("the architect's Ready response left no verified receiving checkout")
	}
	testwait.Eventually(t, "the architect's registration to persist the receiving checkout", func() bool {
		held, found, err := r.st.ClaimOfProject(t.Context(), c.Project, c.Token)
		if err != nil {
			t.Fatal(err)
		}
		return found && supervise.SaidReady(held.State) && held.Locator != nil && held.Locator.Sandbox != nil &&
			held.Locator.Sandbox.PodUID == uid && held.Session == c.Session && held.WorkingRepository != nil && held.WorkingRepository.String() == repo
	})
	return registered
}

func (r *scopedCodexTaskRig) logOwnerReceivingPlacement(t *testing.T, owner supervise.Claim, repo string) bool {
	t.Helper()
	ctx := t.Context()
	held, found, err := r.st.ClaimOfProject(ctx, owner.Project, owner.Token)
	if err != nil || !found {
		t.Fatalf("read the architect's claim at publication: found=%t, err=%v", found, err)
	}
	ready := supervise.SaidReady(held.State)
	loc := held.Locator
	pods, supportsPod := r.taskRuntime.(runtime.IssuePodReader)
	var uid string
	var known bool
	if supportsPod {
		uid, known = pods.IssuePod(owner.Issue)
	}
	if loc == nil || loc.Sandbox == nil {
		t.Logf("owner placement: state=%s SaidReady=%t claimGeneration=%d locator=%v IssuePod=%q known=%t",
			held.State, ready, held.Generation, loc, uid, known)
		return false
	}
	locErr := loc.Validate()
	process, probeErr := r.taskRuntime.Probe(ctx, *loc)
	physical, repoErr := r.taskRuntime.PodRepository(ctx, runtime.Known{Claim: owner.Token, Locator: loc})
	t.Logf("owner placement: state=%s SaidReady=%t claim=%s claimGeneration=%d locatorClaim=%s locatorGeneration=%d locatorUID=%s locatorError=%v IssuePod=%q known=%t ProbeKind=%s ProbeDetail=%q probeError=%v physicalRepo=%q repoError=%v",
		held.State, ready, held.Token, held.Generation, loc.Claim, loc.Sandbox.Generation, loc.Sandbox.PodUID,
		locErr, uid, known, process.Kind, process.Detail, probeErr, physical, repoErr)
	return ready && locErr == nil && loc.Claim == held.Token && loc.Sandbox.Generation == held.Generation &&
		known && uid == loc.Sandbox.PodUID && probeErr == nil && process.Kind == runtime.Alive && repoErr == nil && physical == repo
}

func scopedOwnerPodLocator(c supervise.Claim, pod string, generation uint64) runtime.Locator {
	loc := podUpdateLocator(c.Token, c.Issue, pod)
	loc.Sandbox.Name = sandbox.SandboxName(c.Token)
	loc.Sandbox.Generation = generation
	loc.Incarnation = runtime.SandboxIncarnation(pod, generation)
	return *loc
}

type scopedOwnerPodRuntime struct {
	resumeTaskPodRuntime
}

func (r scopedOwnerPodRuntime) IssuePod(issue string) (string, bool) {
	return r.pods.IssuePod(issue)
}

func (r scopedOwnerPodRuntime) IssueKeepsVolume(issue string, since time.Time) bool {
	return r.pods.IssueKeepsVolume(issue, since)
}

func (r scopedOwnerPodRuntime) IssueVolumeRecovery(issue string, since time.Time) runtime.IssueVolumeRecovery {
	return r.pods.IssueVolumeRecovery(issue, since)
}

func (r scopedOwnerPodRuntime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	return r.pods.PodRepository(ctx, k)
}

const (
	scopedTaskRepository = "acme/widgets"
	scopedTaskSecret     = "resume task fixture secret"
)

type scopedCodexTaskRig struct {
	daemon            *daemon
	kube              *issueSandboxAPI
	rt                *fake.Runtime
	taskRuntime       runtime.Runtime
	st                *store.Store
	pods              *sandbox.Runtime
	claims            map[string]supervise.Claim
	selected, sibling string
	logs              *syncBuffer
	notices           *noticeListener
	apply             func(context.Context, string, string, intake.Fact) (intake.Result, error)
	records           record.Store
	supervisor        *supervisor
}

type resumeTaskPodRuntime struct {
	*fake.Runtime
	pods *sandbox.Runtime
}

func (r resumeTaskPodRuntime) VirtualWorkspaceOf(loc runtime.Locator) (bool, error) {
	return r.pods.VirtualWorkspaceOf(loc)
}

func newScopedCodexTaskRig(t *testing.T, role claim.Role, at phase.Phase, owner ...*waitingScopedOwner) *scopedCodexTaskRig {
	t.Helper()
	ctx := t.Context()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
	selected, sibling := cfg.Project+"-1", cfg.Project+"-2"
	cfg.CodexIssues = []string{selected}
	var waiting *waitingScopedOwner
	target := selected
	if len(owner) > 0 {
		waiting = owner[0]
		if waiting.virtual {
			target = sibling
		}
	}
	if waiting != nil && waiting.failureClock != nil {
		cfg.LaunchFailureLimit = 1
	}
	repo := ghrepo.MustParse(scopedTaskRepository)
	k := cfg.Runtime.Kubernetes
	k.Sandbox = config.SandboxConfig{
		Type: config.SandboxMicroVM,
		MicroVM: &config.MicroVMConfig{
			ComputeClass:  "example-microvm",
			StorageClass:  "example-microvm-rwo",
			RuntimeClass:  "microvm",
			DefaultMemory: 4096,
		},
		Virtual: &config.VirtualConfig{Repositories: []string{scopedTaskRepository}, DiskSize: "20Gi",
			Listing: config.VirtualListingWhole, GitCache: "https://git-cache.example"},
	}
	if waiting != nil && waiting.destination != "" && !waiting.correctAfterQueue {
		k.Sandbox.Virtual.Repositories = append(k.Sandbox.Virtual.Repositories, waiting.destination)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	hash := sha256.Sum256([]byte(scopedTaskSecret))
	kube := newIssueSandboxAPI()
	claims := map[string]supervise.Claim{}
	ownerNotice := role == claim.RoleArchitect && at == phase.Reviewing
	for _, key := range []string{selected, sibling} {
		token, err := claim.NewToken(project, key, role)
		if err != nil {
			t.Fatal(err)
		}
		name := sandbox.SandboxName(token)
		podLabels := map[string]any{"legion.dev/project": project, "legion.dev/sandbox": name}
		object := issueSandbox(name, "sandbox-"+key, key, key)
		if key == selected {
			object = keptIssueSandbox(name, "sandbox-"+key, key, key, "Running")
			templates := object["spec"].(map[string]any)["volumeClaimTemplates"].([]any)
			labels := templates[0].(map[string]any)["metadata"].(map[string]any)["labels"].(map[string]any)
			labels["legion.dev/project"] = project
			labels["legion.dev/scoped-issue-volume"] = "true"
		} else {
			podLabels["legion.dev/workspace"] = "virtual"
		}
		object["metadata"].(map[string]any)["labels"].(map[string]any)["legion.dev/project"] = project
		if waiting != nil && key == target {
			object["metadata"].(map[string]any)["creationTimestamp"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		}
		object["spec"].(map[string]any)["podTemplate"] = map[string]any{
			"metadata": map[string]any{"labels": podLabels},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": runtime.IssuePodContainer}}},
		}
		if key == target && (waiting != nil || ownerNotice) {
			physicalRepo := scopedTaskRepository
			if waiting != nil {
				physicalRepo = waiting.repo
			}
			pod := object["spec"].(map[string]any)["podTemplate"].(map[string]any)["spec"].(map[string]any)
			pod["initContainers"] = []any{map[string]any{"name": "workspace-init", "image": "fixture",
				"command": []any{"legion", "workspace-init", "--repo", physicalRepo}}}
		}
		kube.putLocked("sandboxes", name, object)
		var loc *runtime.Locator
		if waiting == nil || key != target || !waiting.missing {
			uid := kube.createPodLocked(name, object)
			physical := scopedOwnerPodLocator(supervise.Claim{Token: token, Issue: key}, uid, 1)
			loc = &physical
		}
		c := supervise.Claim{
			Token: token, Project: project, Tree: key, Issue: key, Role: role,
			Generation: 1, ServingGeneration: 1, State: supervise.StateIdle,
			Session: "ses-" + key, SessionFile: "/sessions/" + key + ".jsonl",
			CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion(),
			Locator: loc, WorkingRepository: &repo,
		}
		if waiting != nil && key == target {
			c.State, c.Locator, c.WorkingRepository = supervise.StateQueued, nil, nil
		}
		c.SessionRun.Backend = runtime.BackendOmp
		if ownerNotice && key == target {
			c.LaunchProfile = runtime.RebuiltRoleProfile
			c.SessionRun.Profile = c.LaunchProfile
		}
		if key == selected && role == claim.RoleImplementer {
			c.SessionRun.Backend = runtime.BackendCodex
			c.Session = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
		}

		issue := record.Issue{Key: key, Tree: key, Project: cfg.Project, Repo: scopedTaskRepository, GitHubRepo: scopedTaskRepository,
			DefaultBranch: "main", Title: "Resume in the existing checkout", Phase: at, Generation: 1,
			Status: "in_progress", HandedOver: true, Rank: "U"}
		if at == phase.Reviewing {
			issue.Status = "needs_review"
		}
		if key == selected {
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.NewStore().MarkProcessed(ctx, tx, codexAdmissionSource(cfg.Project), key)
				return err
			}); err != nil {
				t.Fatalf("record the selected issue's first admission: %v", err)
			}
		}
		const entry = 1
		if role == claim.RoleImplementer {
			c.GivenEntry = entry
		}
		if waiting != nil && waiting.withoutClaim && key == target {
			seedWorkflowTreeIn(t, st, project, issue)
		} else {
			seedWorkflowTreeIn(t, st, project, issue, c)
			if c.LaunchProfile != "" {
				if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().KeepLaunch(ctx, tx, record.LaunchKey{Claim: c.Token, Generation: c.Generation}, c.LaunchProfile)
				}); err != nil {
					t.Fatalf("record the retained owner's launch: %v", err)
				}
			}
		}
		if role == claim.RoleImplementer {
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token}); err != nil {
					return err
				}
				_, err := recordtest.SeedEntry(ctx, tx, records, key, role, record.RunEntry{Entry: entry, Task: "Implement the issue."}, time.Now())
				return err
			}); err != nil {
				t.Fatalf("record the implementer's entry: %v", err)
			}
		}
		claims[key] = c
	}
	policy, err := readCodexIssuePolicy(ctx, cfg, st.Pool())
	if err != nil {
		t.Fatal(err)
	}
	if scoped, err := policy.admitted(ctx, selected); err != nil || !scoped {
		t.Fatalf("read the fixture's scoped admission for %s: selected=%t, err=%v", selected, scoped, err)
	}

	url := kube.serve(t)
	log := quietLogger()
	opts := issueSandboxOptions(t, st, log)
	opts.Conns = fake.NewConns()
	opts.Project, opts.DispatchProject = project, cfg.Project
	opts.Sandbox, err = sandboxConfig(k.Sandbox)
	if err != nil {
		t.Fatal(err)
	}
	opts.Sandbox.Virtual.MetadataDenialLabel = "example.org/metadata"
	pods, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	var taskRuntime runtime.Runtime = resumeTaskPodRuntime{Runtime: rt, pods: pods}
	if waiting != nil || ownerNotice {
		taskRuntime = scopedOwnerPodRuntime{resumeTaskPodRuntime{Runtime: rt, pods: pods}}
	}
	o := fakeRuntime(taskRuntime, &built{})
	if waiting != nil && waiting.failureClock != nil {
		o.clock = waiting.failureClock
	}
	o.workflowTokens = &workflowTokenRecorder{}
	sentinel := scopedOwnerSweepSentinel(cfg.Project)
	if at == phase.Reviewing {
		o.holdOutbox = func(row record.OutboxRow) bool {
			if waiting != nil && row.Issue == sentinel {
				return true
			}
			if row.Issue != target {
				return false
			}
			if row.Kind == record.OutboxKindStepRecord {
				return true
			}
			if waiting == nil {
				return false
			}
			return row.Kind == record.OutboxKindSupervise && row.ID != waiting.allowedStart.Load() ||
				row.Kind == record.OutboxKindNotice && !waiting.registered.Load() &&
					(row.Attempts > 0 || waiting.correctAfterQueue && ownerStepOfRow(row) != nil) &&
					(ownerStepOfRow(row) == nil || !waiting.retryBeforeRegister.CompareAndSwap(true, false))
		}
	}
	r := &scopedCodexTaskRig{pods: pods, kube: kube, rt: rt, taskRuntime: taskRuntime, st: st, claims: claims, selected: selected, sibling: sibling,
		logs: &syncBuffer{}, notices: newNoticeListener()}
	if waiting != nil {
		r.notices.refuseUnheldRoles()
	}
	var publisher http.Handler = r.notices
	if waiting != nil && (waiting.uncertain || waiting.refuseFirst) {
		publisher = failFirstOwnerNoticePublish(r.notices, noticeSummary(record.OwnerStepNotice, target), waiting.uncertain)
	}
	listener := httptest.NewServer(publisher)
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.supervisor = sup
		r.apply = apply
	}
	o.workflowRecords = func(records record.Store) { r.records = records }
	var sentinelRow int64
	if waiting != nil {
		o.outboxSweep = scopedOwnerOutboxSweep
		if at == phase.Reviewing {
			sentinelRow = plantSweepSentinel(t, st.Pool(), sentinel)
		}
	}
	r.daemon = startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	if sentinelRow != 0 {
		r.awaitBootSweep(t, sentinelRow)
	}
	return r
}

func testScopedCodexResumeTask(t *testing.T, role claim.Role, at phase.Phase, rule string) {
	t.Helper()
	r := newScopedCodexTaskRig(t, role, at)
	for _, tc := range []struct{ name, key, root string }{
		{"virtual_sibling", r.sibling, "/vws/workspaces"},
		{"selected_issue", r.selected, "/legion/workspaces"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := r.claims[tc.key]
			if virtual, err := r.pods.VirtualWorkspaceOf(*c.Locator); err != nil || virtual != (tc.key == r.sibling) {
				t.Fatalf("read the fixture's live workspace for %s: virtual=%t, err=%v", c.Token, virtual, err)
			}
			held := r.daemon.claim(c.Token)
			if held.State != string(api.ClaimRunning) || held.InTurn || held.Pending != nil {
				t.Fatalf("claim %s before the task request = %s, in turn %t, pending %+v, want running between turns with no pending delivery",
					c.Token, held.State, held.InTurn, held.Pending)
			}
			status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/task",
				api.ClaimTaskRequest{ClaimToken: c.Token, SessionID: c.Session, Secret: scopedTaskSecret}, false)
			if status != http.StatusOK {
				t.Fatalf("claims/task for %s answered %d %s, want 200", c.Token, status, body)
			}
			var answer api.ClaimTaskResponse
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			if answer.DeliveryID != "" || !strings.Contains(answer.Task, "Resume the existing phase work.") {
				t.Fatalf("claims/task for %s answered %+v, want a direct resume task without a delivery ID", c.Token, answer)
			}
			want := "directory " + tc.root + "/" + scopedTaskRepository + "/" + strings.ToLower(tc.key) + "."
			if !strings.Contains(answer.Task, want) {
				t.Errorf("claims/task for %s = %q, want it to name %q", c.Token, answer.Task, want)
			}
		})
	}
	if got := strings.Count(r.logs.String(), `"rule":"`+rule+`"`); got != len(r.claims) {
		t.Errorf("claims/task logged %d %s answers, want %d", got, rule, len(r.claims))
	}
}
