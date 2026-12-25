package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	dequeueReadLine    = "outbox merge-queue read:"
	dequeueReadQueued  = "workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once"
	dequeueByMerge     = "workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge"
	dequeueReadDropped = "workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read"
	dequeueMessageOwed = "workflow: the merger is owed word that its pull request left the merge queue"
	dequeueMergerEnded = "outbox merge-queue removal finished undelivered: the merger's claim has failed or retired"
	dequeueDelivered   = "outbox merge-queue removal delivered to the merger"
)

const (
	dequeueWait = 30 * time.Second
	dequeuePoll = 50 * time.Millisecond
)

const dequeueMergeEntry = 1

type dequeueRig struct {
	approvals *shownApprovals
	cfg       config.Config
	o         overrides
	project   string
	pool      *store.Pool
	records   *record.Postgres
	js        jetstream.JetStream
	github    *dequeueGitHub
	listener  *dequeueListener
	rt        *fake.Runtime
	logs      *syncBuffer
	engine    *workflow.Engine
	issues    []dequeueIssue
	d         *daemon
}

func (r *dequeueRig) registerWoken(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.await(t, "the runtime's resume of the woken merger", func() bool { return len(resumesOf(r.rt, issue.merger)) >= 1 })
	resumes := resumesOf(r.rt, issue.merger)
	launch := resumes[len(resumes)-1].Spec
	var held api.OperatorClaim
	r.await(t, "the woken merger's launch to record its process", func() bool {
		held = r.d.claim(issue.merger)
		return held.Generation == launch.Generation && held.Locator != nil
	})
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: held.Session, OmpSessionFile: held.SessionFile, AgentID: "agent-" + issue.key, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register the session %s of %s's woken merger = %d; body %s", held.Session, issue.key, status, body)
	}
}

type dequeueIssue struct {
	key    string
	number int
	head   string
	merger claim.Token
	topic  string
}

func (r *dequeueRig) seed(t *testing.T, stands phase.Phase, merger supervise.ClaimState, gateClosed bool) dequeueIssue {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	issue := dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index)}
	entry := int64(0)
	if stands == phase.Merging {
		entry = dequeueMergeEntry
	}
	claims := []supervise.Claim{r.claim(t, key, claim.RoleMerger, merger, entry)}
	issue.merger = claims[0].Token
	issue.topic = notify.RoleTopicPrefix + string(issue.merger)
	if stands == phase.Implementing {
		claims = append(claims, r.claim(t, key, claim.RoleImplementer, supervise.StateSuspended, 0))
	}
	seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, startedAgainIssue(r.cfg, key, key, stands), claims...)
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, openPullRequest(issue)); err != nil {
			return err
		}
		if !gateClosed {
			return nil
		}
		approved := 1
		r.approvals.approve("spec-"+key, approved, 2)
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "spec-" + key,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		return r.records.RaiseTold(ctx, tx, key, record.AudienceHolder, "", raisedTo(map[record.DesignStep]int{record.DesignStepSpec: approved}), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", key, err)
	}
	if stands == phase.Merging {
		r.seedGivenMerge(t, issue)
	}
	return r.track(issue)
}

func (r *dequeueRig) seedUnderSecondRoot(t *testing.T, lingering bool) dequeueIssue {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	rootKey := r.cfg.Project + "-" + strconv.Itoa(100+index)
	issue := dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index)}
	merger := r.claim(t, key, claim.RoleMerger, supervise.StateSuspended, dequeueMergeEntry)
	merger.Tree = rootKey
	issue.merger = merger.Token
	issue.topic = notify.RoleTopicPrefix + string(issue.merger)

	root := startedAgainIssue(r.cfg, rootKey, rootKey, phase.Merging)
	if lingering {
		root = closedAndLingering(root)
	}
	seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, root, merger)
	putOutboxIssue(t, r.pool, r.records, startedAgainIssue(r.cfg, key, rootKey, phase.Merging))
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(context.Background(), tx, openPullRequest(issue))
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", key, err)
	}
	r.seedGivenMerge(t, issue)
	return r.track(issue)
}

func (r *dequeueRig) seedGivenMerge(t *testing.T, issue dequeueIssue) {
	t.Helper()
	task := fmt.Sprintf("Merge pull request #%d.", issue.number)
	entry := record.RunEntry{Entry: dequeueMergeEntry, Task: task, Given: task}
	run := seedEntryRun(t, r.pool, issue.key, claim.RoleMerger, entry, time.Time{})
	if run.Mark != record.RunOpen || run.Claim != issue.merger || !run.PullRequest.Names(startedAgainRepo, issue.number) {
		t.Fatalf("queue fixture %s: merge run %+v, want %s's open run bound to #%d", issue.key, run, issue.merger, issue.number)
	}
	held, err := store.ReadOnly(t.Context(), r.pool, "read the seeded merger claim", func(ctx context.Context, tx pgx.Tx) (supervise.Claim, error) {
		return store.ClaimTx(ctx, tx, issue.merger)
	})
	if err != nil || held.GivenEntry != run.Entry.Entry || held.ServedEntry != run.Entry.Entry ||
		held.ServingGeneration != run.Ref.Generation() {
		t.Fatalf("queue fixture %s: claim %+v, error %v; want it given run generation %d entry %d before boot",
			issue.key, held, err, run.Ref.Generation(), run.Entry.Entry)
	}
}

func closedAndLingering(root record.Issue) record.Issue {
	until := time.Now().Add(time.Hour)
	root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "done", "done", &until
	return root
}

func (r *dequeueRig) closeTree(t *testing.T, issue dequeueIssue) {
	t.Helper()
	member := readIssue(t, r.pool, issue.key)
	if member == nil || member.Tree == issue.key {
		t.Fatalf("the record holds %+v for %s, want a member of another root", member, issue.key)
	}
	root := readIssue(t, r.pool, member.Tree)
	if root == nil {
		t.Fatalf("the record holds no root %s for %s", member.Tree, issue.key)
	}
	putOutboxIssue(t, r.pool, r.records, closedAndLingering(*root))
}

func openPullRequest(issue dequeueIssue) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: issue.key, Repo: startedAgainRepo,
		Number: issue.number, Branch: claim.IssueBranch(issue.key), Base: "main", HeadSHA: issue.head, Failing: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
}

func (r *dequeueRig) track(issue dequeueIssue) dequeueIssue {
	r.github.serve(issue)
	r.listener.unheld(issue.topic)
	r.issues = append(r.issues, issue)
	return issue
}

func (r *dequeueRig) oweNews(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(_ context.Context, tx pgx.Tx) error {
		ctx := context.Background()
		approved := 2
		r.approvals.approve("spec-"+issue.key, approved, 2)
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + issue.key,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		return r.records.RaiseTold(ctx, tx, issue.key, record.AudienceHolder, "", raisedTo(map[record.DesignStep]int{record.DesignStepSpec: 1}), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record the news %s's merger is owed: %v", issue.key, err)
	}
}

func (r *dequeueRig) recordChanges(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutDesignChanges(context.Background(), tx, record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: "spec-" + issue.key, From: 1, To: 2}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Scope", Change: "changed"}}, ReadAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("record what changed in the spec of %s: %v", issue.key, err)
	}
}

func (r *dequeueRig) closePullRequest(t *testing.T, issue dequeueIssue) {
	t.Helper()
	r.recordPullRequest(t, issue, func(pr *record.PullRequest) { pr.State = record.PullRequestClosed })
}

func (r *dequeueRig) recordPullRequest(t *testing.T, issue dequeueIssue, change func(*record.PullRequest)) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestOnBranch(ctx, tx, issue.key, claim.IssueBranch(issue.key))
		if err != nil {
			return err
		}
		if pr == nil {
			return fmt.Errorf("the record holds no pull request for %s", issue.key)
		}
		change(pr)
		return r.records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", issue.key, err)
	}
}

func (r *dequeueRig) leaveWorkflow(t *testing.T, issue dequeueIssue) {
	t.Helper()
	recorded := readIssue(t, r.pool, issue.key)
	if recorded == nil {
		t.Fatalf("the record holds no issue %s", issue.key)
	}
	recorded.Status, recorded.DispatchStatus = "backlog", "backlog"
	putOutboxIssue(t, r.pool, r.records, *recorded)
}

func (r *dequeueRig) claim(t *testing.T, key string, role claim.Role, state supervise.ClaimState, entry int64) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	held := supervise.Claim{Token: token, Project: r.project, Tree: key, Issue: key, Role: role, Generation: 1, ServingGeneration: 1,
		GivenEntry: entry, ServedEntry: entry,
		State: state, Session: "ses_" + string(role) + "_" + key, SessionFile: filepath.Join(r.cfg.StateDir, key+"-"+string(role)+".jsonl")}
	if state == supervise.StateSuspended {
		held.SuspendedBy = supervise.SuspendedByReleased
	}
	return held
}

func dequeueHead(number int) string {
	return fmt.Sprintf("%040x", 0xc0ffee0000+number)
}

func (r *dequeueRig) boot(t *testing.T) {
	t.Helper()
	r.d = startDaemonLogging(t, r.cfg, r.o, slog.New(slog.NewJSONHandler(r.logs, nil)))
	t.Cleanup(func() {
		if t.Failed() {
			log := r.logs.String()
			t.Logf("the end of the daemon's log:\n%s", log[max(0, len(log)-idleRigLogTailBytes):])
		}
	})
	r.await(t, "the start read's boot_read_summary line (readIssuesAtStart)", func() bool {
		return len(loggedMessages(t, r.logs.String(), "boot_read_summary")) == 1
	})
}

func (r *dequeueRig) await(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, what, condition)
}

func (r *dequeueRig) publish(t *testing.T, issue dequeueIssue, head string) int {
	t.Helper()
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, head, nil)
}

func (r *dequeueRig) publishReason(t *testing.T, issue dequeueIssue, head, reason string) int {
	t.Helper()
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, head, map[string]string{"reason": reason})
}

func (r *dequeueRig) publishMerged(t *testing.T, issue dequeueIssue, mergeCommit string) {
	t.Helper()
	r.publishAs(t, r.cfg.Project+"-merged-"+issue.key, issue, issue.head, mergedKeys("closed", mergeCommit))
}

func (r *dequeueRig) publishMergeRemoval(t *testing.T, issue dequeueIssue, mergeCommit string) int {
	t.Helper()
	change := mergedKeys("dequeued", mergeCommit)
	change["reason"] = intake.DequeuedByMerge
	return r.publishAs(t, r.cfg.Project+"-dequeued-"+issue.key, issue, issue.head, change)
}

func mergedKeys(action, mergeCommit string) map[string]string {
	return map[string]string{"action": action, "merged": "true", "merge_commit_sha": mergeCommit,
		"merged_by": "github-merge-queue[bot]", "merged_at": time.Now().UTC().Format(time.RFC3339)}
}

func (r *dequeueRig) pullRequest(t *testing.T, issue dequeueIssue) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestByNumber(ctx, tx, startedAgainRepo, issue.number)
		return err
	}); err != nil || pr == nil {
		t.Fatalf("read the pull request of %s: %v (found %t)", issue.key, err, pr != nil)
	}
	return *pr
}

func (r *dequeueRig) processed(t *testing.T, eventID string) bool {
	t.Helper()
	var applied bool
	if err := r.pool.QueryRow(context.Background(),
		`select exists(select 1 from processed_events where source = 'github' and event_id = $1)`, eventID).Scan(&applied); err != nil {
		t.Fatalf("read whether the event %s was applied: %v", eventID, err)
	}
	return applied
}

func (r *dequeueRig) publishAs(t *testing.T, eventID string, issue dequeueIssue, head string, change map[string]string) int {
	t.Helper()
	reads := r.github.reads(issue.number)
	fields := map[string]string{
		"kind": "pr", "action": "dequeued", "repo": startedAgainRepo, "number": strconv.Itoa(issue.number),
		"title": "the issue the merge queue let go", "author": "legion-implement[bot]",
		"url":      fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, issue.number),
		"head_sha": head, "before": "", "sender": "github-merge-queue[bot]", "head_ref": claim.IssueBranch(issue.key),
		"head_repo": startedAgainRepo, "base_ref": "main", "merged": "false", "merge_commit_sha": "", "merged_by": "",
		"updated_at": time.Now().UTC().Format(time.RFC3339), "body": "Dispatch: " + issue.key,
	}
	maps.Copy(fields, change)
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the %s payload: %v", fields["action"], err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(startedAgainRepo, "/", "."), issue.number)
	publishDaemonGrantEnvelope(t, r.js, subject, "github", eventID, string(payload))
	return reads
}

func (r *dequeueRig) dropped(t *testing.T, issue dequeueIssue, head, why string) {
	t.Helper()
	reads := r.publish(t, issue, head)
	r.await(t, "the workflow's drop of the removal", func() bool {
		return len(r.logged(t, dequeueReadDropped, issue.key)) == 1
	})
	if line := r.logged(t, dequeueReadDropped, issue.key)[0]; !strings.Contains(fmt.Sprint(line["why"]), why) {
		t.Fatalf("the drop says %v, want it to name %s", line["why"], why)
	}
	if queued := r.logged(t, dequeueReadQueued, issue.key); len(queued) != 0 {
		t.Fatalf("the workflow queued the read %v, want none", queued)
	}
	r.readsWere(t, issue, reads, 0)
	r.nothingOwed(t, issue)
	r.nothingPublished(t, issue)
	r.nobodyWoken(t, issue)
}

func (r *dequeueRig) queuedBeforeItLeft(t *testing.T, issue dequeueIssue, leave func(*testing.T, dequeueIssue)) {
	t.Helper()
	release := r.github.holdRead(issue.number)
	t.Cleanup(release)
	reads := r.publish(t, issue, issue.head)
	r.await(t, "GitHub holding the read of the first removal", func() bool {
		return r.github.heldReads(issue.number) == 1
	})
	r.publishAs(t, r.cfg.Project+"-dequeued-again-"+issue.key, issue, issue.head, nil)
	r.await(t, "the second removal's read queued behind the held one", func() bool {
		return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRead) == 2
	})
	leave(t, issue)
	release()
	r.await(t, "both reads' rows to finish", func() bool {
		return outboxRowsOfKind(t, r.pool, issue.key, record.OutboxKindMergeQueueRead) == 0
	})
	r.readsWere(t, issue, reads, 1)
	r.nothingOwed(t, issue)
	r.nothingPublished(t, issue)
	r.nobodyWoken(t, issue)
}

func (r *dequeueRig) nobodyWoken(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if resumed, resumes := podResumes(t, r.pool, issue.key), len(resumesOf(r.rt, issue.merger)); resumed != 0 || resumes != 0 {
		t.Fatalf("%d resumes are recorded for %s and the runtime resumed its merger %d times, want neither", resumed, issue.key, resumes)
	}
}

func (r *dequeueRig) readsWere(t *testing.T, issue dequeueIssue, mark, want int) {
	t.Helper()
	read := r.github.reads(issue.number) - mark
	lines := len(r.logged(t, dequeueReadLine, issue.key))
	if read != want || lines != want {
		t.Fatalf("GitHub was read %d times for %s's pull request and the read executor logged %d reads, want %d of each",
			read, issue.key, lines, want)
	}
}

func (r *dequeueRig) nothingOwed(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if owed := r.logged(t, dequeueMessageOwed, issue.key); len(owed) != 0 {
		t.Fatalf("the workflow owed %s's merger a message %v, want none", issue.key, owed)
	}
	if written := outboxWrites(t, r.pool, issue.key, record.OutboxKindMergeQueueRemoval); written != 0 {
		t.Fatalf("%d merge-queue removal rows of %s were written, want none", written, issue.key)
	}
}

func (r *dequeueRig) nothingPublished(t *testing.T, issue dequeueIssue) {
	t.Helper()
	if delivered, refused := r.listener.accepted(issue.topic), r.listener.refused(issue.topic); len(delivered) != 0 || refused != 0 {
		t.Fatalf("the merger's topic was delivered %v and refused %d publishes, want nothing published to it", delivered, refused)
	}
}

func (r *dequeueRig) told(t *testing.T, issue dequeueIssue, unread bool) {
	t.Helper()
	delivered := r.listener.accepted(issue.topic)
	want := record.MergeQueueRemoval{Number: issue.number, Head: issue.head, Unread: unread}.Message(issue.key, startedAgainRepo)
	if len(delivered) != 1 || delivered[0].Message != want {
		t.Fatalf("the merger's topic was delivered %v, want exactly one message, %q", delivered, want)
	}
}

func (r *dequeueRig) wokenOnce(t *testing.T, issue dequeueIssue) {
	t.Helper()
	wakes, resumed, resumes := r.wakes(t, issue.key), podResumes(t, r.pool, issue.key), len(resumesOf(r.rt, issue.merger))
	if wakes != 1 || resumed != 1 || resumes != 1 {
		t.Fatalf("%s holds %d delivery wakes of its merger among %d resumes, and the runtime resumed the merger %d times; want one of each",
			issue.key, wakes, resumed, resumes)
	}
}

func (r *dequeueRig) logged(t *testing.T, msg, issue string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, r.logs.String(), msg), func(entry map[string]any) bool {
		return entry["issue"] != issue
	})
}

func (r *dequeueRig) attempts(t *testing.T, issue string, kind record.OutboxKind) int {
	t.Helper()
	var attempts int
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(attempts), 0) from outbox where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&attempts); err != nil {
		t.Fatalf("read the tries of %s's %s row: %v", issue, kind, err)
	}
	return attempts
}

func (r *dequeueRig) lastError(t *testing.T, issue string, kind record.OutboxKind) string {
	t.Helper()
	var last string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(last_error), '') from outbox where issue = $1 and kind = $2`,
		issue, string(kind)).Scan(&last); err != nil {
		t.Fatalf("read the last error of %s's %s row: %v", issue, kind, err)
	}
	return last
}

func (r *dequeueRig) wakes(t *testing.T, issue string) int {
	t.Helper()
	var wakes int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1 and role = $2 and kind = $3`,
		issue, string(claim.RoleMerger), pods.WakeDelivery).Scan(&wakes); err != nil {
		t.Fatalf("read the delivery wakes of %s: %v", issue, err)
	}
	return wakes
}

func podResumes(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var resumes int
	if err := pool.QueryRow(context.Background(), `select count(*) from pod_resumes where issue = $1`, issue).Scan(&resumes); err != nil {
		t.Fatalf("read the resumes of %s: %v", issue, err)
	}
	return resumes
}

func (r *dequeueRig) slots(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select index, admitted_at from slots where issue = $1 order by index`, issue)
	if err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	defer rows.Close()
	var slots []string
	for rows.Next() {
		var index int
		var admitted time.Time
		if err := rows.Scan(&index, &admitted); err != nil {
			t.Fatalf("read the slots of %s: %v", issue, err)
		}
		slots = append(slots, fmt.Sprintf("%d at %s", index, admitted.UTC().Format(time.RFC3339Nano)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	return slots
}

func (r *dequeueRig) phase(t *testing.T, key string) phase.Phase {
	t.Helper()
	issue := readIssue(t, r.pool, key)
	if issue == nil {
		t.Fatalf("read the phase of %s: the record does not hold it", key)
	}
	return issue.Phase
}
