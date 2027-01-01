package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planwords "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

const inFlightPlanMigration = "_issue_plans.up.sql"

const stepRunsMigrationSuffix = "_step_runs.up.sql"
const planStepAgentMigrationSuffix = "_plan_step_agent.up.sql"

type inFlightIssue struct {
	walkIssue
	stands   phase.Phase
	sessions map[claim.Role]inFlightSession
}

type inFlightSession struct {
	id, file string
}

type inFlightRig struct {
	*stepRecordsRig
	walks   []*inFlightIssue
	control *inFlightIssue
}

var inFlightTitles = []string{"Planner drafts outline", "Implementer writes code", "Tester checks behaviour",
	"Reviewer reads diff", "Owner accepts result", "Retrospective records lessons", "Merger lands branch", "Control seeds nothing"}

func (r *inFlightRig) wentOn(issue *inFlightIssue) error {
	r.t.Helper()
	stood := issue.stands
	launches := r.launchesOf(issue.key)
	if stood != phase.Planning {
		for _, launch := range launches {
			if launch.Spec.Role == claim.RolePlanner {
				return fmt.Errorf("%s, left in %s by the release before, started again from its first step: the daemon launched its planner (%s)",
					issue.key, stood, launch.Method)
			}
		}
	}
	first := recordtest.LineRole(stood)
	var resumed *fake.Call
	for i := range launches {
		if launches[i].Spec.Role == first {
			resumed = &launches[i]
			break
		}
		if launches[i].Spec.Role != claim.RoleArchitect {
			return fmt.Errorf("%s, left in %s, first launched its %s, want its %s", issue.key, stood, launches[i].Spec.Role, first)
		}
	}
	session := issue.sessions[first]
	if resumed == nil || resumed.Method != "Resume" || resumed.Spec.ResumeSessionFile != session.file {
		return fmt.Errorf("%s, left in %s, launched its %s as %+v, want a resume of the session file %s the release before recorded",
			issue.key, stood, first, resumed, session.file)
	}
	for role, kept := range issue.sessions {
		if role == claim.RoleMerger {
			continue
		}
		if got := r.d.claim(r.tokenOf(issue.key, role)).Session; got != kept.id {
			return fmt.Errorf("%s's %s holds the session %q, want %q, the one the release before recorded", issue.key, role, got, kept.id)
		}
	}
	var stored *record.StoredPlan
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Plan(context.Background(), tx, issue.key, 1)
		return err
	}); err != nil {
		return fmt.Errorf("read the plan of %s: %w", issue.key, err)
	}
	if stored == nil || stored.Version.Source != record.PlanSourceDefault || stored.Version.Version != 0 ||
		len(stored.Tasks) != 1 || stored.Tasks[0].Task != planwords.DefaultTask || stored.Tasks[0].Branch != claim.IssueBranch(issue.key) {
		return fmt.Errorf("%s, left in %s, lacks its backfilled default plan and original branch: %+v", issue.key, stood, stored)
	}
	steps := stored.Steps[planwords.DefaultTask]
	if len(steps) != len(record.TodaysSteps) {
		return fmt.Errorf("%s's backfilled default plan has %d steps, want %d", issue.key, len(steps), len(record.TodaysSteps))
	}
	for i, step := range steps {
		want := record.TodaysSteps[i]
		if step.Position != want.Position || step.Role != want.Role || step.AgentKey != want.AgentKey || step.Type != want.Type {
			return fmt.Errorf("%s's backfilled step %d is %+v, want today's step %+v", issue.key, i+1, step, want)
		}
	}
	return nil
}

func (r *stepRecordsRig) launchesOf(issue string) []fake.Call {
	var launches []fake.Call
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			launches = append(launches, call)
		}
	}
	return launches
}

func storeBeforeThePlans(t *testing.T) (*store.Store, string) {
	t.Helper()
	return storeBefore(t, migrationsFrom(t, inFlightPlanMigration)...)
}

func storeBefore(t *testing.T, lacks ...string) (*store.Store, string) {
	t.Helper()
	dsn := testdb.Database(t, "legion_in_flight")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store the release before leaves: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	lacked := func(migration migrations.Migration) bool {
		return slices.ContainsFunc(lacks, func(suffix string) bool { return strings.HasSuffix(migration.Name, suffix) })
	}
	for _, suffix := range lacks {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) }) {
			t.Fatalf("no embedded migration ends %s", suffix)
		}
	}
	var before []migrations.Migration
	for _, migration := range all {
		if !lacked(migration) {
			before = append(before, migration)
		}
	}
	slices.SortFunc(before, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	applyMigrationsByHand(t, st, before)
	return st, dsn
}

func migrationsFrom(t *testing.T, suffix string) []string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) })
	if at < 0 {
		t.Fatalf("no embedded migration ends %s", suffix)
	}
	var names []string
	for _, migration := range all {
		if migration.Version >= all[at].Version {
			names = append(names, migration.Name)
		}
	}
	return names
}

func (r *inFlightRig) seedInFlight(issue *inFlightIssue, seeded phase.Phase, status string, created createdIssue, spec string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in the columns of the release before: %v", what, err)
		}
	}
	key := issue.key
	exec("the root "+key, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $1, $2, $3, $4, 1, $5, $6, $7, true, $5, $8, 'main', $8)`,
		key, r.cfg.Project, issue.title, string(issue.stands), status, created.Rank, created.LastSeq, liveRepo)
	exec("the tree of "+key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, key)
	exec("the design gate of "+key, `insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
		values ($1, $2, 1, 1, true, 'spec')`, key, spec)
	order := slices.Index(phase.Order, seeded)
	if record.MainRule.PhaseKeepsSlot(seeded) {
		exec("the slot of "+key, `insert into slots (issue, index, admitted_at) values ($1, $2, now() - interval '1 day')`,
			key, len(r.issues))
	}
	if order > slices.Index(phase.Order, phase.Implementing) {
		exec("the pull request of "+key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
			values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
			key, liveRepo, issue.number, claim.IssueBranch(key), stepRecordsHead)
		counts := 0
		if seeded == phase.Reviewing {
			counts = 1
		}
		if seeded != phase.Retro {
			exec("the implementer's row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, pass, verdict, summary,
				last_handoff, completed_at) values ($1, 'implementer', $2, $3, $4, $4, '', 'implemented', $5, now() - interval '2 hours')`,
				key, string(r.tokenOf(key, claim.RoleImplementer)), stepRecordsHead, counts, "implement-record-"+key)
		}
	}
	working := recordtest.LineRole(seeded)
	if working != claim.RoleArchitect {
		handoff, last := "", ""
		if seeded == phase.Retro {
			handoff, last = stepRecordsHead, "implement-record-"+key
		}
		resume := fmt.Sprintf("Continue %s. Issue: %s. Phase: %s. Resume the existing phase work.", issue.title, key, seeded)
		exec("the "+string(working)+"'s row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
			last_handoff, entry, entry_task, entry_raised_at) values ($1, $2, $3, $4, 0, '', '', $5, 1, $6, now() - interval '1 hour')`,
			key, string(working), string(r.tokenOf(key, working)), handoff, last, resume)
	}
	claims := []claim.Role{claim.RoleArchitect}
	if working != claim.RoleArchitect {
		claims = append(claims, working)
	}
	for _, role := range claims {
		token := r.tokenOf(key, role)
		kept := inFlightSession{id: "ses_" + string(role) + "_" + strings.ToLower(key), file: filepath.Join(r.cfg.StateDir, key+"-"+string(role)+".jsonl")}
		issue.sessions[role] = kept
		exec("the "+string(role)+"'s claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
			session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation,
			tree_epoch, plugin_contract) values ($1, $2, $3, $3, $4, 1, $5, $6, 'launching', 0, 0, 0, 0, $7, 1, 1, $8)`,
			string(token), r.project, key, string(role), kept.id, kept.file, supervise.HashBootToken("interrupted-"+string(token)),
			api.OwnerPlanContract-1)
		writePrompt(t, r.cfg, token)
	}
}

func (r *inFlightRig) resume(issue *inFlightIssue, role claim.Role) *stepClaimant {
	t := r.t
	t.Helper()
	token := r.tokenOf(issue.key, role)
	kept := issue.sessions[role]
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	if launch.ResumeSessionFile != kept.file {
		t.Fatalf("the boot launched %s with the session file %q, want a resume of %s, the one the release before recorded", token, launch.ResumeSessionFile, kept.file)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: issue.key, tree: issue.key, role: role, session: kept.id, model: stepRecordsModel,
		bootToken: launch.BootToken, sh: dialShimUntilAcked(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: kept.id, OmpSessionFile: kept.file, AgentID: kept.id, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s in its session %s = %d %s, want 200", token, kept.id, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	c.secret = registered.Secret
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: kept.id, Secret: c.secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	r.claims[token] = c
	return c
}
