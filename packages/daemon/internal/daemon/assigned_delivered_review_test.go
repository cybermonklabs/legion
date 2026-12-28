package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAssignedDeliveredReviewStartsAtItsRecordedHead(t *testing.T) {
	t.Parallel()
	r := newOneStartRig(t)
	const repo = "acme/widgets"
	const number = 42
	const merged = "da7e000000000000000000000000000000000042"
	w := readRuntime(r.pool, assignedPullsGitHub(t, assignedHead), quietLogger())
	w.records = record.NewStore()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		reviewCommits: w.reviewCommits, repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse(repo), DefaultBranch: "main"}, nil
		}}
	r.sup.deps.StepStands = w.stepStands
	r.sup.deps.ReviewHead = w.reviewHead
	writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		now := time.Now().Add(-time.Hour).UTC()
		issue, err := records.Issue(ctx, tx, r.issue.Key)
		if err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, *issue, phase.Merging); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issue.Key, 1, issue.Tree, now, true); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issue.Key, 1, stepplan.DefaultTask, ownHead); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, issue.Key, 1, stepplan.DefaultTask, ownHead, nil); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Task: stepplan.DefaultTask, Repo: repo, Number: number,
			State: record.PullRequestOpen, Base: "main", Branch: claim.IssueBranch(issue.Key), HeadSHA: ownHead, Failing: []string{}})
	})
	if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "assigned-launch-merge", intake.PullRequestMerged{Repo: repo, Number: number,
		HeadSHA: assignedHead, MergeSHA: merged, Base: "main", MergedAt: time.Now().UTC()}, r.engine); err != nil || result.Refusal != nil {
		t.Fatalf("observe the merge: %+v, %v", result, err)
	}
	var row record.OutboxRow
	var token claim.Token
	queue := func() {
		writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue, err := records.Issue(ctx, tx, r.issue.Key)
			if err != nil {
				return err
			}
			if issue.Phase != phase.Verifying || issue.Merge.SHA != merged {
				t.Fatalf("after the observed merge %s has phase %s and merge %+v", issue.Key, issue.Phase, issue.Merge)
			}
			a := record.ReviewAssignment{Issue: issue.Key, Generation: 1, TreeGeneration: issue.TreeRun(), Repo: repo,
				Number: number, OwnPullRequest: number, Head: assignedHead, AssignedBy: string(mustClaimToken(t, issue.Key, claim.RoleArchitect)), AssignedAt: time.Now().UTC()}
			delivered := *issue
			delivered.CloseWait = nil
			a.Delivered, err = record.ReviewOfDelivery(ctx, records, tx, delivered, a, ghrepo.Renames{})
			if err != nil {
				return err
			}
			if a.Delivered == nil {
				t.Fatalf("the verifying merge yielded no review scope; wait %s", issue.CloseWait)
			}
			token = a.Delivered.Worker
			row, err = record.NewOutboxRow(issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleReviewer,
				Claim: token, Agent: a.Delivered.SessionAgent(), Task: "Review the delivered implementation.", Generation: 1, DeliveredReview: true}, a.AssignedAt)
			if err != nil {
				return err
			}
			row.ID, err = records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			a.Delivered.Entry = row.ID
			return records.PutReviewAssignment(ctx, tx, a)
		})
	}
	queue()
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("execute the assigned review start: %v", err)
	}
	m, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("assigned row %d created no reviewer claim", row.ID)
	}
	testwait.Returns(t, "the reviewer's launch to settle", m.Wait)
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.ReviewHead != assignedHead || calls[0].Spec.ReviewBase != assignedBase {
		t.Fatalf("reviewer spawns = %+v, want one for %s..%s", calls, assignedBase, assignedHead)
	}
	c := m.Claim()
	if d := c.Pending; d == nil || d.Entry != row.ID || d.ID != record.OutboxDeliveryID(row.ID) || d.Phase != phase.Reviewing || !strings.Contains(d.Task, "delivered implementation") {
		t.Fatalf("assigned start %d left pending %+v", row.ID, d)
	}
	if got := readIssue(t, r.pool, r.issue.Key); got.Phase != phase.Verifying {
		t.Fatalf("the reviewer launch moved %s to %s, want verifying", got.Key, got.Phase)
	}
	if stands, err := w.stepStands(t.Context(), c, *c.Pending); err != nil || !stands {
		t.Fatalf("the actual role delivery is fenced out: stands %t, error %v", stands, err)
	}
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("replay the same assigned start: %v", err)
	}
	testwait.Returns(t, "the replayed launch decision to settle", m.Wait)
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || m.Claim().Generation != c.Generation {
		t.Fatalf("replaying the same row reset its session: %d launches, generation %d", len(spawns), m.Claim().Generation)
	}
	const oldSession = "ses-original-review"
	if err := m.Handle(t.Context(), supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: oldSession,
		SessionFile: "/sessions/original-review.jsonl", PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("original-review-secret")}); err != nil {
		t.Fatalf("register the original reviewer: %v", err)
	}
	if err := m.Handle(t.Context(), supervise.RequestReady{Claim: token, Generation: c.Generation, Session: oldSession}); err != nil {
		t.Fatalf("ready the original reviewer: %v", err)
	}
	c = m.Claim()
	if c.Session != oldSession {
		t.Fatalf("the original claim has no registered session: %+v", c)
	}
	if c.Pending == nil {
		t.Fatal("the original reviewer lost its assigned delivery before replacement")
	}
	writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		stored, err := records.Plan(ctx, tx, r.issue.Key, 1)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("no plan for the replacement review of %s", r.issue.Key)
		}
		pins, ready := stored.JoinInputs(stepplan.DefaultTask)
		if !ready {
			return fmt.Errorf("the replacement review of %s has no ready task inputs", r.issue.Key)
		}
		answer := maps.Clone(pins)
		answer[record.HeadReadKey(stepplan.DefaultTask)] = assignedHead
		joined := record.ReadAnswered(answer, stepplan.DefaultTask, pins)
		return records.SetJoinedHeads(ctx, tx, r.issue.Key, 1, stepplan.DefaultTask, assignedHead, joined)
	})
	if stands, err := w.stepStands(t.Context(), c, *c.Pending); err != nil || stands {
		t.Fatalf("the original delivery still stands after recording a fresh joined read: %t, error %v", stands, err)
	}
	verifying := readIssue(t, r.pool, r.issue.Key)
	writeStatus := func(status, dispatchStatus string) {
		t.Helper()
		writeRecords(t, r.pool, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
			_, err := tx.Exec(ctx, `update issues set status=$2, dispatch_status=$3 where key=$1`, r.issue.Key, status, dispatchStatus)
			return err
		})
	}
	writeStatus("backlog", "backlog")
	if err := r.runner.runRow(t.Context(), row); err != nil {
		t.Fatalf("run the stale review entry %d while parked: %v", row.ID, err)
	}
	var pending bool
	if err := r.pool.QueryRow(t.Context(), `select exists(select 1 from outbox where id=$1)`, row.ID).Scan(&pending); err != nil || pending {
		t.Fatalf("stale review entry %d while parked: pending=%t error=%v, want the outbox to finish it", row.ID, pending, err)
	}
	t.Logf("%s generation %d in backlog finished stale entry %d after a new join read at %s",
		r.issue.Key, verifying.Generation, row.ID, assignedHead)
	writeStatus(verifying.Status, verifying.DispatchStatus)
	queue()
	if stands, err := w.stepStands(t.Context(), c, *c.Pending); err != nil || stands {
		t.Fatalf("the replaced role delivery still stands: %t, error %v", stands, err)
	}
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("execute the replacement at the same head: %v", err)
	}
	testwait.Returns(t, "the replacement launch to settle", m.Wait)
	got := m.Claim()
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 2 || len(r.rt.CallsOf("Resume")) != 0 ||
		got.Session == oldSession || got.Pending == nil || got.Pending.Entry != row.ID || got.State != supervise.StateLaunching {
		t.Fatalf("the replacement reused the first reviewer session: %d launches, %d resumes, claim %+v",
			len(spawns), len(r.rt.CallsOf("Resume")), got)
	}
	const replacementSession = "ses-replacement-review"
	const replacementFile = "/sessions/replacement-review.jsonl"
	if err := m.Handle(t.Context(), supervise.RequestRegister{Claim: token, Generation: got.Generation, Session: replacementSession,
		SessionFile: replacementFile, PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("replacement-review-secret")}); err != nil {
		t.Fatalf("register the replacement reviewer: %v", err)
	}
	if err := m.Handle(t.Context(), supervise.RequestEnd{Claim: token, Reason: "exercise retry before the assignment was served"}); err != nil {
		t.Fatalf("stop the registered replacement before it acknowledges the task: %v", err)
	}
	testwait.Returns(t, "the reviewer to stop before replay", m.Wait)
	stopped := m.Claim()
	if stopped.State != supervise.StateQueued || stopped.LastStartRow != row.ID ||
		stopped.Session != replacementSession || stopped.ServedEntry == row.ID {
		t.Fatalf("the stopped reviewer does not retain its registered session and unserved entry %d: %+v", row.ID, stopped)
	}
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("redeliver the same assignment before it was served: %v", err)
	}
	testwait.Returns(t, "the same review entry to recover", m.Wait)
	resumes := r.rt.CallsOf("Resume")
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 2 || len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != replacementFile {
		t.Fatalf("redelivery discarded the registered session for entry %d: %d spawns, resumes %+v",
			row.ID, len(spawns), resumes)
	}
}

func TestAssignedDeliveredReviewSurvivesParkingBeforeStart(t *testing.T) {
	r, number, head := deliveredReviewActor(t)
	key := r.key
	active := readIssue(t, r.st.Pool(), key)
	owner := r.worker(claim.RoleArchitect)
	request := api.ReviewAssignRequest{Issue: key, Repo: liveRepo, PullRequest: number, Head: head}
	assign := func(req api.ReviewAssignRequest) (int, string) {
		t.Helper()
		req.GrantID = owner.grant()
		status, body := r.d.request(http.MethodPost, "/legion/v1/reviews/assign", req, false)
		return status, string(body)
	}

	r.exec(`create table delivered_review_starts (id bigint primary key, issue text not null, leases integer not null default 0)`)
	r.exec(`create function observe_delivered_review_start() returns trigger language plpgsql as $$
		begin
			if new.kind = 'supervise' and new.payload->>'op' = 'start' and new.payload->>'deliveredReview' = 'true' then
				if tg_op = 'INSERT' then
					insert into delivered_review_starts(id, issue) values (new.id, new.issue);
					new.next_at := now() + interval '1 hour';
				elsif old.lease_token = '' and new.lease_token <> '' then
					update delivered_review_starts set leases = leases + 1 where id = new.id;
				end if;
			end if;
			return new;
		end $$`)
	r.exec(`create trigger observe_delivered_review_start before insert or update of lease_token on outbox
		for each row execute function observe_delivered_review_start()`)

	pool := r.st.Pool()
	ctx := t.Context()
	var entry int64
	var reviewerToken claim.Token
	checkAssignment := func() {
		t.Helper()
		var saved, first int64
		var count int
		var generation, treeRun uint64
		var worker, savedHead string
		err := pool.QueryRow(ctx, `select (delivered_review->>'Entry')::bigint, delivered_review->>'Worker',
			head, generation, tree_generation, (select count(*) from delivered_review_starts where issue=$1),
			(select min(id) from delivered_review_starts where issue=$1)
			from review_assignments where issue=$1`, key).Scan(&saved, &worker, &savedHead, &generation, &treeRun, &count, &first)
		if entry == 0 {
			entry, reviewerToken = saved, claim.Token(worker)
		}
		if err != nil || entry <= 0 || reviewerToken == "" || saved != entry || worker != string(reviewerToken) ||
			savedHead != head || generation != active.Generation || treeRun != active.TreeRun() || count != 1 || first != entry {
			t.Fatalf("assignment for %s: generation=%d tree run=%d head=%s saved entry=%d worker=%s inserts=%d first=%d error=%v; want generation=%d tree run=%d head=%s one insert at entry=%d worker=%s",
				key, generation, treeRun, savedHead, saved, worker, count, first, err, active.Generation, active.TreeRun(), head, entry, reviewerToken)
		}
	}
	status, initial := assign(request)
	if status != http.StatusOK {
		t.Fatalf("assign delivered review: HTTP %d %s", status, initial)
	}
	checkAssignment()
	var gated bool
	if err := pool.QueryRow(ctx, `select next_at > now() and lease_token = '' and attempts = 0 from outbox where id=$1`, entry).Scan(&gated); err != nil || !gated {
		t.Fatalf("entry %d was not gated before its first lease: gated=%t error=%v", entry, gated, err)
	}

	controller := &doneByChecksRig{stepRecordsRig: r.stepRecordsRig}
	controller.registerController()
	move := func(requested, wanted string) {
		t.Helper()
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the controller to write "+requested+" to Dispatch for "+key, func() bool {
			shown := scratchIssueOf(t, r.dispatch.base, key)
			status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
				api.GrantRequest{SessionID: controller.controllerSession, Secret: controller.controllerSecret}, false)
			var granted api.GrantResponse
			if status != http.StatusOK || json.Unmarshal(body, &granted) != nil || granted.GrantID == "" {
				t.Fatalf("mint the controller grant: HTTP %d %s", status, body)
			}
			status, body = r.d.request(http.MethodPost, "/legion/v1/issues/status",
				api.IssueStatusRequest{Issue: key, Status: requested, ExpectedSequence: shown.LastSeq, GrantID: granted.GrantID}, false)
			if status == http.StatusConflict && strings.Contains(string(body), `"code":"ISSUE_CHANGED"`) {
				t.Logf("Dispatch changed after sequence %d while the controller was writing %s to %s", shown.LastSeq, requested, key)
				return false
			}
			if status != http.StatusOK {
				t.Fatalf("controller status %s of %s: HTTP %d %s", requested, key, status, body)
			}
			return true
		})
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, key+" to record the Dispatch move to "+wanted, func() bool {
			issue := readIssue(t, pool, key)
			if issue.Status != wanted || issue.DispatchStatus != wanted {
				return false
			}
			if issue.Phase != phase.Verifying || issue.Generation != active.Generation ||
				issue.Tree != active.Tree || issue.TreeRun() != active.TreeRun() {
				t.Fatalf("move to %s changed live review scope: issue=%s root=%s phase=%s generation=%d root run=%d",
					requested, key, issue.Tree, issue.Phase, issue.Generation, issue.TreeRun())
			}
			t.Logf("Dispatch move committed: issue=%s root=%s phase=%s status=%s generation=%d root run=%d entry=%d",
				key, issue.Tree, issue.Phase, issue.Status, issue.Generation, issue.TreeRun(), entry)
			return true
		})
	}
	move("backlog", "backlog")
	tag, err := pool.Exec(ctx, `update outbox set next_at=now() where id=$1 and next_at>now() and lease_token='' and attempts=0`, entry)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("open the first-lease gate for entry %d: %v %v", entry, tag, err)
	}
	var leases, attempts int
	var pending, leased bool
	var lastError string
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the daemon to settle the original entry's lease while parked", func() bool {
		err := pool.QueryRow(ctx, `select starts.leases, o.id is not null, coalesce(o.lease_token <> '', false),
			coalesce(o.attempts, 0), coalesce(o.last_error, '')
			from delivered_review_starts starts left join outbox o using (id) where starts.id=$1`, entry).
			Scan(&leases, &pending, &leased, &attempts, &lastError)
		if err != nil {
			t.Fatal(err)
		}
		return leases > 0 && !leased && (!pending || attempts > 0)
	})
	_, claimed, err := r.st.ReadClaim(ctx, reviewerToken)
	if launches := launchesOfToken(r.rt, reviewerToken); err != nil || claimed || launches != 0 {
		t.Fatalf("reviewer started while %s was parked at entry %d: claim=%t launches=%d error=%v", key, entry, claimed, launches, err)
	}
	t.Logf("parked entry %d settled: leases=%d pending=%t attempts=%d error=%q; zero reviewer claims and launches",
		entry, leases, pending, attempts, lastError)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the park to end the architect's session", func() bool {
		held, found, err := r.st.ReadClaim(ctx, owner.token)
		if err != nil {
			t.Fatal(err)
		}
		return found && held.State == supervise.StateQueued
	})

	other := r.issues[1].key
	r.on(other)
	r.giveTasksPlan(tasksPlan{order: []string{"b"}, steps: map[string]string{"b": "implementer"}})
	r.openGate(phase.Implementing)
	otherWorker := r.token(claim.RoleImplementer)
	var otherEntry int64
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the other issue's workflow start to launch", func() bool {
		held, found, err := r.st.ReadClaim(ctx, otherWorker)
		if err != nil {
			t.Fatal(err)
		}
		otherEntry = held.LastStartRow
		return found && otherEntry > 0 && launchesOfToken(r.rt, otherWorker) == 1
	})
	if issue := readIssue(t, pool, key); !record.VerificationParked(*issue) || launchesOfToken(r.rt, reviewerToken) != 0 {
		t.Fatalf("the original issue %s stopped waiting while %s launched entry %d", key, other, otherEntry)
	}
	t.Logf("while review entry %d was parked, %s launched its implementer at entry %d", entry, other, otherEntry)
	r.on(key)

	move("todo", workflow.PhaseStatus(phase.Verifying))
	ownerLaunches := launchesOfToken(r.rt, owner.token)
	retryStatus, retryBody := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(owner.token)+"/retry", nil, true)
	if retryStatus != http.StatusAccepted && retryStatus != http.StatusOK {
		t.Fatalf("retry the parked architect's claim after resume: HTTP %d %s", retryStatus, retryBody)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the architect to return after unpark", func() bool {
		return launchesOfToken(r.rt, owner.token) > ownerLaunches
	})
	owner.relaunched()
	t.Logf("architect %s registered after resume; reviewer launches=%d", owner.token, launchesOfToken(r.rt, reviewerToken))
	retry := func() {
		t.Helper()
		status, body := assign(request)
		t.Logf("identical architect request: HTTP %d %s, original entry=%d", status, body, entry)
		if status != http.StatusOK || body != initial {
			t.Fatalf("identical architect request = HTTP %d %s, want HTTP 200 %s", status, body, initial)
		}
		checkAssignment()
	}
	retry()
	if !pending {
		t.Fatalf("entry %d was deleted after %d real leases while parked; after resume HTTP 200 still names the deleted start", entry, leases)
	}

	reviewer := r.worker(claim.RoleReviewer)
	prompt := reviewer.take()
	pull := fmt.Sprintf("%s#%d", liveRepo, number)
	namesDelivery := slices.ContainsFunc(strings.Split(prompt.Message, "\n"), func(line string) bool {
		return strings.Contains(line, head) && strings.Contains(line, pull)
	})
	if reviewer.token != reviewerToken || prompt.DeliveryID != record.OutboxDeliveryID(entry) || !namesDelivery {
		t.Fatalf("reviewer %s received delivery %q with prompt %q, want %s at %s for %s at %s",
			reviewer.token, prompt.DeliveryID, prompt.Message, reviewerToken, record.OutboxDeliveryID(entry), pull, head)
	}
	held, found, err := r.st.ReadClaim(ctx, reviewerToken)
	generation, served := held.ServingAt(active.Generation, phase.Reviewing, claim.RoleReviewer)
	launch := lastLaunch(t, r.rt, reviewerToken)
	if err != nil || !found || generation != active.Generation || served != entry || held.Session != reviewer.session ||
		launch.ReviewHead != head || launch.PrepareBranch != "" {
		t.Fatalf("entry %d served by generation=%d entry=%d session=%q found=%t error=%v; launch head=%q prepares=%q",
			entry, generation, served, held.Session, found, err, launch.ReviewHead, launch.PrepareBranch)
	}
	t.Logf("worker accepted %s: root=%s phase=%s generation=%d reviewer=%s session=%s head=%s",
		prompt.DeliveryID, active.Tree, phase.Reviewing, generation, reviewer.token, reviewer.session, launch.ReviewHead)
	retry()
	retry()
	changed := request
	changed.Head = r.repo.Head(t, "main")
	if changed.Head == request.Head {
		t.Fatalf("changed request needs a different commit, got %s", changed.Head)
	}
	status, body := assign(changed)
	t.Logf("changed architect request: HTTP %d %s, original entry=%d", status, body, entry)
	if status != http.StatusConflict || !strings.Contains(body, "ASSIGNED_REVIEW_IN_PROGRESS") {
		t.Fatalf("changed architect request = HTTP %d %s, want 409 ASSIGNED_REVIEW_IN_PROGRESS", status, body)
	}
	checkAssignment()
	testwait.Eventually(t, "the original launched entry to finish", func() bool {
		err := pool.QueryRow(ctx, `select leases, exists(select 1 from outbox where id=$1)
			from delivered_review_starts where id=$1`, entry).Scan(&leases, &pending)
		if err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	if launches := launchesOfToken(r.rt, reviewerToken); launches != 1 || leases < 2 {
		t.Fatalf("entry %d finished after %d leases and %d launches, want a parked lease and one live launch", entry, leases, launches)
	}
	t.Logf("one committed start, entry %d finished after %d leases and one launch", entry, leases)
}

func deliveredReviewActor(t *testing.T) (*tasksRig, int, string) {
	t.Helper()
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 2, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer"}})
	r.exec(`insert into run_retros (issue,generation,tree,started_at,retro_beside_merge,task_attestations)
		values ($1,1,$1,now(),true,true)
		on conflict (issue,generation) do update set task_attestations=true`, r.key)
	r.openGate(phase.Implementing)
	implementer, work := r.nextStep("the implementer's step")
	if work.task != "a" || implementer.role != claim.RoleImplementer {
		t.Fatalf("first runnable step was %+v as %s", work, implementer.role)
	}
	r.implement(implementer, work)
	number := r.openPullOf(work.branch)
	if number <= 0 {
		t.Fatalf("no external pull request on %s", work.branch)
	}
	r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
	head := r.repo.Head(t, work.branch)
	var merged struct {
		SHA string `json:"sha"`
	}
	r.hub("external", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{
		"base": "main", "head": work.branch, "commit_message": fmt.Sprintf("Merge pull request #%d", number),
	}, http.StatusCreated, &merged)
	r.hub("external", http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merged.SHA
	r.githubMu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "merged": "true",
		"merge_commit_sha": merged.SHA, "head_sha": head, "base_ref": "main", "head_ref": work.branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", fmt.Sprintf("independent-pr-%d-merged", number), string(payload)))
	r.waitPhase(phase.Verifying)
	var attesting bool
	var closeWait string
	var open, reports int
	err = r.st.Pool().QueryRow(t.Context(), `select run.task_attestations, coalesce(i.close_wait::text,''),
		(select count(*) from step_starts where issue=$1 and run='open' and role in ('tester','reviewer')),
		(select count(*) from assigned_review_reports where issue=$1)
		from issues i join run_retros run on run.issue=i.key and run.generation=i.generation where i.key=$1`, r.key).
		Scan(&attesting, &closeWait, &open, &reports)
	if err != nil || !attesting || !strings.Contains(closeWait, `"independentPassesOwed"`) || open != 0 || reports != 0 {
		t.Fatalf("observed merge %s did not leave one owed review without an open reporter: attesting=%t wait=%s open=%d reports=%d error=%v",
			merged.SHA, attesting, closeWait, open, reports, err)
	}
	return r, number, head
}
