package daemon

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The whole-daemon tests of the pull requests an issue links in Dispatch (dispatch://INFRA-5910
// D3, D4, D10): each boots the daemon in the test's process over a Postgres, the package's NATS,
// the real Dispatch behind a proxy that answers its webhook App check (behindTheWebhookCheck),
// publishing its events there or, where a test drops them, with its events off, and a fake GitHub
// of two repositories, acme/widgets and acme/deploy.

// pullRequestRekeyMigration and nextChangeFollowsRepoMigration are the two migrations this
// release adds to main's: the rekey of pull_requests by repository and number
// (20261204192929_pull_requests_by_repository_and_number.up.sql) and the repository of the merge
// an issue's next change follows (20261206031656_next_change_follows_repo.up.sql).
// dropOutboxKindsMigration (20261207062440_drop_outbox_kinds.up.sql) drops the table outbox_kinds,
// which the rekey inserts its two outbox kinds into. It merged after the rekey, so no store of a
// release before the rekey holds it.
const (
	pullRequestRekeyMigration      = 20261204192929
	nextChangeFollowsRepoMigration = 20261206031656
	dropOutboxKindsMigration       = 20261207062440
)

// migrateBeforePullRequestRekey migrates st as main's daemon left it: through every embedded
// migration but pullRequestRekeyMigration, nextChangeFollowsRepoMigration and
// dropOutboxKindsMigration, so the store keeps pull_requests keyed by the issue and the branch,
// has no issues.next_change_follows_repo and still holds outbox_kinds. It also skips this
// release's stepRunsMigration, legacyReviewerRunsMigration, generationBoundsMigration,
// signOffTimeMigration, noRoundCountMigration, ownerPlanSelectionMigration, treeFenceMigration,
// treeScopeHeadsMigration, treeLocksMigration, and daemonRecoveriesMigration.
// The step-run fill reads pull_requests.merged_as_own, which the rekey adds. The generation
// bounds and owner-plan selections read columns the step runs add, and the sign-off moment
// belongs to a table they make. The old writers still name the round counts. The tree fence
// protects pull_request_links, step_sign_offs, and experiment_owner_plan_selections. The tree
// scope and lock changes build on the fence, and daemon recovery uses its trigger function.
// The daemon's boot applies these missing migrations in version order.
// It does not stop at the rekey's version: a version is the moment its author made the migration,
// not the order main merged them in, and main holds migrations numbered above the rekey that a
// store of main's records and this release's writers need (20261205154717's claims.starting_since,
// which AdmitClaim writes, among them).
func migrateBeforePullRequestRekey(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	widened := false
	for _, migration := range all {
		switch migration.Version {
		case pullRequestRekeyMigration, nextChangeFollowsRepoMigration, dropOutboxKindsMigration, stepRunsMigration,
			legacyReviewerRunsMigration, generationBoundsMigration, signOffTimeMigration, noRoundCountMigration,
			ownerPlanSelectionMigration, treeFenceMigration, treeScopeHeadsMigration, treeLocksMigration, daemonRecoveriesMigration:
			continue
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
}

// linkInDispatch has a person link the walk's issue to pull request number of acme/deploy, which
// GitHub holds open on linkedBranch, writing more besides when more names fields; it answers the
// issue as Dispatch answered the write.
func (r *stepRecordsRig) linkInDispatch(number int, more map[string]any) createdIssue {
	r.t.Helper()
	r.github.openIn(linkedDeploy, linkedBranch, number)
	body := map[string]any{"external_links": []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", linkedDeploy, number)}}}
	for name, value := range more {
		body[name] = value
	}
	var linked createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, body, http.StatusOK, &linked)
	return linked
}

// seedAsMain records the walk's issue as main's daemon left it in a store of main's migrations,
// in the columns that release writes: the issue in at, with status, the rank and the sequence
// Dispatch gave; its approved design gate on spec; its implementer's phases row at stepRecordsHead;
// and its own pull request, the one row main keys by the issue and branch, open at stepRecordsHead
// and clean. It holds no link, since main's store has none.
func (r *stepRecordsRig) seedAsMain(at phase.Phase, status, rank string, seq int64, spec string) {
	r.t.Helper()
	ctx := context.Background()
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq,
				repo, default_branch, github_repo, handed_over)
			values ($1, $1, $2, $3, $4, 1, $5, $5, $6, $7, $8, 'main', $8, true)`,
			[]any{r.key, r.cfg.Project, r.title, string(at), status, rank, seq, liveRepo}},
		{`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
			values ($1, 'spec', $2, 1, 1, true)`,
			[]any{r.key, spec}},
		{`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry) values ($1, 'implementer', $2, $3, 1, '', 1)`,
			[]any{r.key, string(r.token(claim.RoleImplementer)), stepRecordsHead}},
		{`insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, failing, fix_attempts, blocked_attempts,
				check_runs, generation, snapshot, head_counted, state, merge_state)
			values ($1, $2, $3, 'legion/' || $1, 'main', $4, now(), '[]', 0, 0, '[]', 1, '', '', 'open', 'clean')`,
			[]any{r.key, liveRepo, r.number, stepRecordsHead}},
	} {
		if _, err := r.st.Pool().Exec(ctx, seed.sql, seed.args...); err != nil {
			r.t.Fatalf("record %s as main's daemon did: %v", r.key, err)
		}
	}
}

// seedArchitectAsMain records, as main's daemon did, what seedArchitect records through this
// release's writers: the issue's lifecycle under the workflow and its architect's claim a launch
// began and never recorded. The current writers need the tree lock functions and recovery
// columns that migrateBeforePullRequestRekey leaves for the upgrade.
func (r *stepRecordsRig) seedArchitectAsMain() {
	r.t.Helper()
	ctx := context.Background()
	architect := r.token(claim.RoleArchitect)
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, []any{r.project, r.key}},
		{`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures,
				prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, tree_epoch)
			values ($1, $2, $3, $3, 'architect', 1, '', '', $4, 0, 0, 0, 0, $5, 1)`,
			[]any{string(architect), r.project, r.key, string(supervise.StateLaunching), supervise.HashBootToken("interrupted-" + randomSuffix(r.t))}},
	} {
		if _, err := r.st.Pool().Exec(ctx, seed.sql, seed.args...); err != nil {
			r.t.Fatalf("record %s's architect as main's daemon did: %v", r.key, err)
		}
	}
	writePrompt(r.t, r.cfg, architect)
}

// implementerRow is the claim, the handoff commit and the entry of the issue's implementer's
// phases row.
func (r *stepRecordsRig) implementerRow() string {
	r.t.Helper()
	var row string
	if err := r.st.Pool().QueryRow(context.Background(), `select row(claim, handoff_commit, entry)::text from phases
		where issue = $1 and role = 'implementer'`, r.key).Scan(&row); err != nil {
		r.t.Fatalf("read the implementer's phases row of %s: %v", r.key, err)
	}
	return row
}

// pullRequestSet is each pull request the record holds of the issue, "<repo>#<number> <state>",
// in the order of their repositories and numbers.
func (r *stepRecordsRig) pullRequestSet() []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select repo || '#' || number || ' ' || state from pull_requests
		where issue = $1 order by lower(repo), number`, r.key)
	var set []string
	if err == nil {
		set, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		r.t.Fatalf("read the pull requests of %s: %v", r.key, err)
	}
	return set
}

// A linked pull request that joins the set of an issue that runs leaves its phase and its work as
// they were (dispatch://INFRA-5910 D10), whichever phase it stands in. The daemon boots over a store
// of main's migrations (migrateBeforePullRequestRekey), which the boot upgrades, holding one issue
// in reviewing and one in merging, each as main's daemon recorded it: its implementer's phases row
// and its own pull request on acme/widgets, and no link, since that store has none. Dispatch holds
// each issue linking an open pull request of acme/deploy. After the boot each issue stands in its
// phase, as GET /legion/v1/state shows it, with its status and its implementer's row as they were,
// and its set holds the linked pull request, open, beside its own.
func TestARunningIssueKeepsItsPhaseWhenALinkedPullRequestJoinsTheSet(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	proof := newLiveProofWith(t, natsURL, false, false)
	migrateBeforePullRequestRekey(t, proof.st)
	stands := []struct {
		at     phase.Phase
		status string
	}{{phase.Reviewing, "needs_review"}, {phase.Merging, "retro"}}
	before := map[string]string{}
	r := newStepRecordsRigSeeded(t, proof, behindTheWebhookCheck(t, startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})), len(stands),
		func(r *stepRecordsRig, created createdIssue, spec string) bool {
			stand := stands[len(before)]
			linked := r.linkInDispatch(r.linkedNumber(), nil)
			r.seedAsMain(stand.at, stand.status, created.Rank, linked.LastSeq, spec)
			r.seedArchitectAsMain()
			before[r.key] = r.implementerRow()
			return true
		})
	for place, stand := range stands {
		r.on(r.issues[place].key)
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the boot to read "+r.key+"'s linked pull request", func() bool {
			return r.pullState(linkedDeploy, r.linkedNumber()) == string(record.PullRequestOpen)
		})
		r.stands("the boot", stand.at)
		if got := linkedIssue(t, r.st.Pool(), r.key); got.Phase != stand.at || got.Status != stand.status {
			t.Errorf("%s is %s with status %q after the boot, want %s with %q, as it stood", r.key, got.Phase, got.Status, stand.at, stand.status)
		}
		if got := r.implementerRow(); got != before[r.key] {
			t.Errorf("%s's implementer's phases row (claim, handoff commit, entry) is %s after the boot, want %s, as it was", r.key, got, before[r.key])
		}
		want := []string{fmt.Sprintf("%s#%d open", linkedDeploy, r.linkedNumber()), fmt.Sprintf("%s#%d open", liveRepo, r.number)}
		if got := r.pullRequestSet(); !slices.Equal(got, want) {
			t.Errorf("the set of %s after the boot is %v, want %v: the linked pull request beside its own", r.key, got, want)
		}
	}
}

// An issue an earlier daemon closed is not reopened by its links (dispatch://INFRA-5910 D10). The
// daemon boots over a store that holds one issue done, its own pull request merged, which Dispatch
// holds done and linking an open pull request of acme/deploy (Dispatch refuses any edit of a done
// issue, ISSUE_CLOSED, so the link is written before it is done). Once the boot's fact is applied
// the issue is still done, with its status as it was, and the boot read nothing of it: the record
// holds no link of it and no row of the linked pull request.
func TestAClosedIssueIsNotReopenedByItsLinks(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	r := newStepRecordsRigSeeded(t, newLiveProofWith(t, natsURL, false, true),
		behindTheWebhookCheck(t, startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})), 1,
		func(r *stepRecordsRig, created createdIssue, _ string) bool {
			linked := r.linkInDispatch(r.linkedNumber(), map[string]any{"status": "done"})
			if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
					Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
					Title: r.title, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done",
					Rank: created.Rank, LastDispatchSeq: linked.LastSeq, HandedOver: true,
				}, phase.Done); err != nil {
					return err
				}
				pr := stepRecordsPullRequest(r.key, r.number)
				pr.State, pr.MergeSHA = record.PullRequestMerged, "merge-"+stepRecordsHead
				return r.records.PutPullRequest(ctx, tx, pr, record.PullRequestWritePut)
			}); err != nil {
				t.Fatalf("record %s done: %v", r.key, err)
			}
			return false
		})
	r.github.merged(r.number)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon to apply its boot's fact", func() bool {
		var booted bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from processed_events
			where source = 'daemon' and event_id like 'boot:%')`).Scan(&booted); err != nil {
			t.Fatalf("read the boot's processed event: %v", err)
		}
		return booted
	})
	if got := linkedIssue(t, r.st.Pool(), r.key); got.Phase != phase.Done || got.Status != "done" {
		t.Errorf("%s is %s with status %q after the boot, want it done: a done issue is never reopened by its links", r.key, got.Phase, got.Status)
	}
	var links int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from pull_request_links where issue = $1`, r.key).Scan(&links); err != nil {
		t.Fatalf("count the links of %s: %v", r.key, err)
	}
	if got := r.pullState(linkedDeploy, r.linkedNumber()); links != 0 || got != "" {
		t.Errorf("the boot recorded %d links of the done issue and its linked acme/deploy#%d as %q, want it to read nothing of a done issue", links, r.linkedNumber(), got)
	}
}

// The set of an issue's pull requests is found again at a boot, from the links Dispatch holds and
// the branch of its plan task (dispatch://INFRA-5910 D3, D2). The whole daemon boots with a
// Postgres, the package's NATS, a fake GitHub (githubtest) of acme/widgets and acme/deploy, and
// Dispatch with its events off behind a proxy that answers its webhook App check
// (behindTheWebhookCheck), so a change in Dispatch reaches the daemon by a read alone. The walk's
// issue stands in implementing with a plan of one task, a on legion/<KEY>, begun, and the record
// holds neither pull request before the restart. The daemon is stopped, and while it is down GitHub
// opens the task's pull request on its branch and a person links the issue to an open pull request
// of acme/deploy in Dispatch: neither webhook reaches the daemon. The daemon is started again. The
// record then holds both pull requests, each open at the head GitHub shows, and the repositories
// GitHub intake hears hold acme/deploy, which only the link names.
//
// The fault it catches: a boot that looks at the task's branch alone or skips an issue whose
// implementer has not handed off, under which the record lacks one or both pull requests, or
// GitHub intake does not hear acme/deploy.
//
//nolint:paralleltest // it stops and starts a daemon over the scratch-Dispatch rig, which holds the boot, Dispatch's readiness (2 min) and each read of the record (stepRecordsWait) to fixed spans that the load of rigs running beside it can push it past.
func TestTheSetIsFoundAgainAtBoot(t *testing.T) {
	r := newStepRecordsRigSeeded(t, newLiveProofOn(t, workflowNATS(t)), behindTheWebhookCheck(t, startScratchDispatchOn(t, scratchDispatchOptions{})), 1,
		func(r *stepRecordsRig, created createdIssue, spec string) bool {
			// Close the rig's default pull request on GitHub before the first boot so the record
			// holds neither pull request before the restart.
			r.github.closedUnmerged(r.number)
			approved := 1
			if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
					Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
					Title: r.title, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
					Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
				}); err != nil {
					return err
				}
				if err := r.records.PutGate(ctx, tx, record.DesignGate{
					Issue: r.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
				}); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenAt: time.Now()}
				tasks := []record.PlanTask{{Issue: r.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.",
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
				steps := []record.PlanStep{{Issue: r.key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}}
				return r.records.PutPlan(ctx, tx, version, tasks, steps)
			}); err != nil {
				t.Fatalf("record %s with its one task and no pull request: %v", r.key, err)
			}
			r.seedArchitect()
			return true
		})
	own, linked := r.number+1, r.linkedNumber()
	if got := r.pullRequestSet(); len(got) != 0 {
		t.Fatalf("the record of %s after the first boot holds %v, want neither pull request recorded before the restart", r.key, got)
	}

	r.restartWith(func() {
		r.github.open(claim.IssueBranch(r.key), own)
		r.linkInDispatch(linked, nil)
	})
	want := []string{fmt.Sprintf("%s#%d open", linkedDeploy, linked), fmt.Sprintf("%s#%d open", liveRepo, own)}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return slices.Equal(r.pullRequestSet(), want) }) {
		t.Fatalf("the record of %s after the restart holds %v, want %v: the task's pull request from its branch and the one Dispatch links", r.key, r.pullRequestSet(), want)
	}
	for _, pull := range []struct {
		repo, branch string
		number       int
	}{{liveRepo, claim.IssueBranch(r.key), own}, {linkedDeploy, linkedBranch, linked}} {
		if got := linkedRow(t, r.st.Pool(), pull.repo, pull.number); got == nil || got.Issue != r.key || got.Branch != pull.branch || got.HeadSHA != stepRecordsHead {
			t.Errorf("after the restart the record holds %s#%d as %+v, want it %s's on %s at %s, the head GitHub shows", pull.repo, pull.number, got, r.key, pull.branch, stepRecordsHead)
		}
	}
	if got := linkedRow(t, r.st.Pool(), liveRepo, own); got == nil || got.Linked {
		t.Errorf("%s#%d is %+v, want the task's pull request, which the issue does not link", liveRepo, own, got)
	}
	if got := linkedRow(t, r.st.Pool(), linkedDeploy, linked); got == nil || !got.Linked {
		t.Errorf("%s#%d is %+v, want a pull request %s links", linkedDeploy, linked, got, r.key)
	}
	subject := "notifications.github." + strings.ReplaceAll(linkedDeploy, "/", ".") + ".pr.>"
	var heard []string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		heard = r.githubFilterSubjects()
		return slices.Contains(heard, subject)
	}) {
		t.Fatalf("GitHub intake hears %v after the restart, want %s among them: %s is named by a link alone", heard, subject, linkedDeploy)
	}
}

// githubFilterSubjects is the filter subjects of the daemon's GitHub consumer on the walk's broker:
// for each repository it hears, a pair for each GitHub kind but ci.
func (r *stepRecordsRig) githubFilterSubjects() []string {
	r.t.Helper()
	ctx := context.Background()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the stream of notifications: %v", err)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-"+r.cfg.Project+"-github")
	if err != nil {
		r.t.Fatalf("read the GitHub consumer of %s: %v", r.cfg.Project, err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		r.t.Fatalf("read the GitHub consumer of %s: %v", r.cfg.Project, err)
	}
	return info.Config.FilterSubjects
}
