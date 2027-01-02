package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestQueuedEntriesKeepTheirPlaceWhileEachArchitectWaitsOutItsOwnDeadline runs two issue architects against a real
// Dispatch with a test clock, a GitHub stand-in that holds the merge queue, and no model. Each architect holds the
// launch of its issue's owner task and, through Dispatch's wait route and that launch's proof, waits for the
// pull_request.finalized of its own queued pull request until a time it picked. The entry of the first pull request
// cannot merge and stays as it is; a reviewer only comments on and labels the second one. The test reads the waits
// back from Dispatch, the queue's entries from the stand-in and every write that Legion sent to GitHub, a minute
// before the deadline, at it and three hours after it.
func TestQueuedEntriesKeepTheirPlaceWhileEachArchitectWaitsOutItsOwnDeadline(t *testing.T) {
	t.Parallel()
	r := newQueueStillRig(t)
	start := time.Now().UTC().Truncate(time.Microsecond)
	deadline := start.Add(3 * time.Hour)
	r.at(start)
	first := r.architect(t, "First queued change", "ses-queue-still-architect-one", "MQE_queue_still_entry_one", 51,
		"PR_queue_still_pull_51", strings.Repeat("d", 40), queueStillBlockedReadiness)
	second := r.architect(t, "Second queued change", "ses-queue-still-architect-two", "MQE_queue_still_entry_two", 53,
		"PR_queue_still_pull_53", strings.Repeat("e", 40), queueStillPendingReadiness)
	r.github.hold(
		queueStillEntry{ID: first.entry, Pull: first.pull, PullNode: first.pullNode, State: "UNMERGEABLE"},
		queueStillEntry{ID: second.entry, Pull: second.pull, PullNode: second.pullNode, State: "AWAITING_CHECKS"})
	architects := []*queueStillArchitect{first, second}

	var queued []queueStillEntry
	var blockedPull dispatch.WorkflowPull
	if !t.Run("each architect declares its queue wait from its own launch", func(t *testing.T) {
		queued = r.github.read(t)
		if len(queued) != 2 || queued[0].ID != first.entry || queued[1].ID != second.entry {
			t.Fatalf("the stand-in's queue holds %+v, want the entry %s of #%d and then the entry %s of #%d",
				queued, first.entry, first.pull, second.entry, second.pull)
		}
		if queued[0].State != "UNMERGEABLE" || queued[0].Pull != first.pull || queued[1].Pull != second.pull {
			t.Fatalf("the stand-in's queue holds %+v, want #%d queued but unable to merge and #%d queued behind it",
				queued, first.pull, second.pull)
		}
		blockedPull = r.pullOf(t, first)
		if blockedPull.GitHubReadiness == nil || blockedPull.GitHubReadiness.State != report.GitHubReadinessNo ||
			blockedPull.Head != first.head || blockedPull.State != "open" {
			t.Fatalf("Dispatch reads %s's pull request as %+v, want #%d open at %s with the readiness NO of an entry that cannot merge",
				first.issue, blockedPull, first.pull, first.head)
		}
		for _, a := range architects {
			r.declare(t, a, deadline)
		}
		for _, a := range architects {
			r.reconcile(t, a)
			if rows, due := r.deadlineRows(t, a); rows != 1 || due == nil || !due.Equal(deadline) {
				t.Fatalf("the daemon scheduled the wait %s of %s's architect %d times, due %v, want once at the deadline %s it picked",
					a.waitID, a.issue, rows, due, deadline)
			}
			a.row = r.scheduledRow(t, a)
		}
	}) {
		return
	}

	if !t.Run("a reviewer comments on and labels the second entry", func(t *testing.T) {
		r.at(start.Add(time.Hour))
		r.github.outside(t, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/comments", queueStillRepo, second.pull),
			map[string]any{"body": "Please keep the changelog entry short."})
		r.deliverToDispatch(t, "issue_comment", fmt.Sprintf("notifications.github.acme.widgets.pr.%d.comment", second.pull), map[string]string{
			"kind": "comment", "action": "created", "repo": queueStillRepo, "number": strconv.Itoa(second.pull), "title": second.title,
			"parent_kind": "pr", "author": "reviewer", "body": "Please keep the changelog entry short.",
		})
		r.reconcile(t, second)
		r.stillStanding(t, second, "after the reviewer's comment on #53")
		r.at(start.Add(2 * time.Hour))
		r.github.outside(t, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/labels", queueStillRepo, second.pull),
			map[string]any{"labels": []string{"needs-docs"}})
		r.deliverToDispatch(t, "pull_request", fmt.Sprintf("notifications.github.acme.widgets.pr.%d", second.pull), map[string]string{
			"kind": "pr", "action": "labeled", "repo": queueStillRepo, "number": strconv.Itoa(second.pull), "title": second.title,
			"author": "author", "sender": "reviewer", "head_sha": second.head, "head_ref": claim.IssueBranch(second.issue),
			"head_repo": queueStillRepo, "base_ref": "main", "state": "open", "draft": "false", "stack_read": "true", "merged": "false",
			"pull_repository_id": strconv.Itoa(queueStillRepositoryID), "pull_request_id": strconv.FormatInt(second.pullID, 10),
		})
		r.reconcile(t, second)
		r.stillStanding(t, second, "after the reviewer's label on #53")
		held := r.github.read(t)
		at := slices.IndexFunc(held, func(e queueStillEntry) bool { return e.ID == second.entry })
		if at < 0 || !slices.Equal(held[at].Comments, []string{"Please keep the changelog entry short."}) ||
			!slices.Equal(held[at].Labels, []string{"needs-docs"}) {
			t.Fatalf("the stand-in holds the second entry as %+v, want it queued with the reviewer's one comment and one label", held)
		}
	}) {
		return
	}

	if !t.Run("one minute before the deadline", func(t *testing.T) {
		const when = "one minute before the deadline"
		r.at(deadline.Add(-time.Minute))
		for _, a := range architects {
			r.reconcile(t, a)
		}
		r.noQueueWrites(t, when, architects)
		r.queueUnchanged(t, when, queued, first, blockedPull)
		for _, a := range architects {
			if err := r.runner.run(t.Context(), a.row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("%s the deadline row of %s's wait %s returned %v, want it to wait for its time", when, a.issue, a.waitID, err)
			}
			r.stillStanding(t, a, when)
		}
		if err := r.runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("%s the outbox sweep failed: %v", when, err)
		}
		if sent := r.messages(); len(sent) != 0 {
			t.Fatalf("%s the daemon sent %+v, want no message while neither wait is due", when, sent)
		}
		r.controllerSilent(t, when)
	}) {
		return
	}

	var ended map[string]report.TaskWait
	if !t.Run("at the deadline", func(t *testing.T) {
		const when = "at the deadline"
		r.at(deadline)
		for _, a := range architects {
			if err := r.runner.run(t.Context(), a.row); err != nil {
				t.Fatalf("%s the deadline row of %s's wait %s failed: %v", when, a.issue, a.waitID, err)
			}
		}
		for _, a := range architects {
			r.wokenDirectlyOnce(t, when, a)
		}
		ended = make(map[string]report.TaskWait)
		for _, a := range architects {
			ended[a.waitID] = r.endedAtDeadline(t, when, a)
		}
		r.controllerSilent(t, when)
		for _, a := range architects {
			r.reconcile(t, a)
		}
		r.noQueueWrites(t, when, architects)
		r.queueUnchanged(t, when, queued, first, blockedPull)
	}) {
		return
	}

	t.Run("three hours after the deadline", func(t *testing.T) {
		const when = "three hours after the deadline"
		r.at(deadline.Add(3 * time.Hour))
		for _, a := range architects {
			r.reconcile(t, a)
			if err := r.runner.run(t.Context(), a.row); err != nil {
				t.Fatalf("%s the delivered deadline row of %s's wait %s returned %v, want it done with nothing more to send",
					when, a.issue, a.waitID, err)
			}
		}
		if err := r.runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("%s the outbox sweep failed: %v", when, err)
		}
		r.noQueueWrites(t, when, architects)
		r.queueUnchanged(t, when, queued, first, blockedPull)
		for _, a := range architects {
			r.wokenDirectlyOnce(t, when, a)
			if got := r.endedAtDeadline(t, when, a); !got.EndedAt.Equal(*ended[a.waitID].EndedAt) {
				t.Fatalf("%s Dispatch shows %s's wait %s ended at %v, want the one end it had at the deadline, %v",
					when, a.issue, a.waitID, got.EndedAt, ended[a.waitID].EndedAt)
			}
		}
		if sent := r.messages(); len(sent) != len(architects) {
			t.Fatalf("%s the daemon has sent %+v, want only the %d deadline messages of the architects", when, sent, len(architects))
		}
		r.controllerSilent(t, when)
		if rows := r.otherRows(t, first.issue, second.issue); len(rows) != 0 {
			t.Fatalf("%s the outbox holds %v, want no notice, role message or status write for either issue", when, rows)
		}
		if requests := r.github.fromLegion(); len(requests) != 0 {
			t.Fatalf("%s the GitHub stand-in saw Legion send %v, want no request of Legion's at all", when, requests)
		}
		if closes := r.closeRequests(); len(closes) != 0 {
			t.Fatalf("%s the daemon asked Dispatch to close %v, want both issues left open", when, closes)
		}
		t.Logf("waits %s (%s, entry %s) and %s (%s, entry %s) were due %s and each reached only its architect; the queue kept both entries and Legion wrote nothing to it",
			first.waitID, first.issue, first.entry, second.waitID, second.issue, second.entry, deadline.Format(time.RFC3339Nano))
	})
}

const (
	queueStillRepo         = "acme/widgets"
	queueStillRepositoryID = 7316
)

type queueStillRig struct {
	board      *scratchDispatch
	natsURL    string
	client     *dispatch.HTTPClient
	st         *store.Store
	work       *workflowRuntime
	runner     *outbox
	github     *queueStillGitHub
	traffic    *queueStillTraffic
	roles      *outboxPublisher
	controller string

	mu     sync.Mutex
	now    time.Time
	sent   []notify.Message
	closes []string
}

type queueStillArchitect struct {
	issue, title, session string
	token                 claim.Token
	take                  store.SavedTaskTake
	launch                store.SavedTaskLaunch
	task                  string
	entry, pullNode, head string
	pull                  int
	pullID                int64
	waitID, waitingOn     string
	declared              report.TaskWait
	row                   record.OutboxRow
}

func newQueueStillRig(t *testing.T) *queueStillRig {
	t.Helper()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := newQueueStillGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github.dispatch})
	scratchProject(t, board.base, "LEGION", queueStillRepo)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	r := &queueStillRig{board: board, natsURL: natsURL, st: st, controller: "ses-queue-still-controller", roles: &outboxPublisher{},
		github: github}
	registerProjectControllerAs(t, st.Pool().Config().ConnString(), "LEGION", r.controller)
	r.roles.holds(string(claim.ControllerToken("legion")), r.controller)
	cfg := config.Config{Project: "LEGION", DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	r.traffic = &queueStillTraffic{next: transport}
	r.client = daemonDispatchClient(cfg, r.traffic, "")
	records := record.NewStore()
	r.work = &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, dispatch: r.client, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: r.clock, githubAPI: r.github.legion,
		requestClose: func(_ context.Context, issue string, _ dispatch.CloseRequest) (dispatch.CloseRecord, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.closes = append(r.closes, issue)
			return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING"}
		}}
	r.runner = &outbox{pool: st.Pool(), records: records, now: r.clock, project: "legion", dispatchProject: "LEGION",
		dispatch: r.client, log: quietLogger(), githubAPI: r.github.legion, notices: r.roles,
		reportSender: func(_ context.Context, msg notify.Message) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.sent = append(r.sent, msg)
			return nil
		}}
	return r
}

func (r *queueStillRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *queueStillRig) at(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

func (r *queueStillRig) messages() []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func (r *queueStillRig) closeRequests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.closes)
}

const (
	queueStillBlockedReadiness = `{"review":"REVIEW_REQUIRED","conflict":"MERGEABLE","open_review_requests":1}`
	queueStillPendingReadiness = `{"review":"APPROVED","conflict":"MERGEABLE","open_review_requests":0}`
)

func (r *queueStillRig) architect(t *testing.T, title, session, entry string, pull int, pullNode, head, readiness string) *queueStillArchitect {
	t.Helper()
	ctx := t.Context()
	var created scratchIssue
	dispatchCall(t, r.board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LEGION", "title": title, "labels": []string{"legion"}}, &created)
	if created.Key == "" {
		t.Fatalf("scratch Dispatch created %q without a key", title)
	}
	setDispatchStatus(t, r.board.base, created.Key, "in_progress")
	a := &queueStillArchitect{issue: created.Key, title: title, session: session, entry: entry, pull: pull, pullNode: pullNode,
		head: head, pullID: int64(880000 + pull)}
	if _, err := r.st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, $2, 'implementing', 1, 'in_progress', $3, 1)`, a.issue, title, fmt.Sprintf("Q%03d", pull)); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", a.issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	a.token = token
	if err := r.client.PutRoleHolders(ctx, a.issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: session, Claim: string(token)}}); err != nil {
		t.Fatalf("publish the architect of %s: %v", a.issue, err)
	}
	if _, err := r.client.PutTaskPlan(ctx, a.issue, workflow.PlanID(a.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: "build", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true)},
			{ID: "accept", Role: "acceptance", Agent: "owner", Needs: []string{}, Merges: new(false)},
		},
	}); err != nil {
		t.Fatalf("select the plan of %s: %v", a.issue, err)
	}
	planned := readTypedPlan(t, r.client, a.issue)
	a.task = typedPlanSlot(t, planned, "build").Key
	owned := typedPlanSlot(t, planned, "accept")
	take, err := r.st.ReserveTaskTake(ctx, a.issue, owned.Key, owned.ReadinessRevision)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := r.client.TakeTask(ctx, a.issue, owned.Key, dispatch.TaskTake{
		TeamRun: take.TeamRun, RequestID: take.RequestID, ReadinessRevision: take.ReadinessRevision,
	})
	if err != nil {
		t.Fatalf("take the owner task %s of %s for its architect: %v", owned.Key, a.issue, err)
	}
	if err := r.st.RecordTaskTake(ctx, take, grant.Attempt); err != nil {
		t.Fatal(err)
	}
	a.take = take
	launch, err := r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: a.issue, Task: owned.Key, Attempt: grant.Attempt, Launch: 1}, grant.TeamRun, token)
	if err != nil {
		t.Fatalf("reserve the architect launch of %s: %v", a.issue, err)
	}
	taken := typedPlanSlot(t, readTypedPlan(t, r.client, a.issue), "accept")
	if taken.Attempt != grant.Attempt {
		t.Fatalf("Dispatch shows the owner task of %s as %+v after the take, want attempt %s", a.issue, taken, grant.Attempt)
	}
	if _, err := r.client.ConfirmTaskLaunch(ctx, a.issue, grant.Attempt, 1, report.Binding{
		TeamRun: grant.TeamRun, BindingID: launch.BindingID, Session: session, ReadinessRevision: taken.ReadinessRevision,
	}); err != nil {
		t.Fatalf("confirm the architect launch of %s on Dispatch at readiness %d: %v", a.issue, taken.ReadinessRevision, err)
	}
	if err := r.st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	launch.Session = session
	a.launch = launch
	r.seedPull(t, a, readiness)
	r.github.knowPull(a)
	return a
}

func (r *queueStillRig) seedPull(t *testing.T, a *queueStillArchitect, readiness string) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, r.board.database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	var facts map[string]any
	if err := json.Unmarshal([]byte(readiness), &facts); err != nil {
		t.Fatal(err)
	}
	facts["head"], facts["base_ref"], facts["repository_id"], facts["pull_id"] = a.head, "main", queueStillRepositoryID, a.pullID
	facts["read_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, '{}', now()) on conflict do nothing`, queueStillRepo, strings.Repeat("0", 40)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, queueStillRepo); err != nil {
			return err
		}
		branch := claim.IssueBranch(a.issue)
		if _, err := tx.Exec(ctx, `insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, attribution_complete,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
			pull_repository_id, pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
			values ($1, $2, $3, $4, 'main', 'open', $5, now(), now(), true, $1, $3, now(), $6, $7, $6, $7)`,
			queueStillRepo, a.pull, a.head, branch, a.issue, queueStillRepositoryID, a.pullID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
			values ($1, $2, $3, $4, $5, $6, $7)`, queueStillRepo, a.pull, a.issue, a.task, branch, queueStillRepositoryID, a.pullID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, github_readiness) values ($1, $2, $3, $4)`,
			queueStillRepo, a.pull, a.head, facts)
		return err
	}); err != nil {
		t.Fatalf("record #%d of %s on scratch Dispatch: %v", a.pull, a.issue, err)
	}
}

func (r *queueStillRig) publishToDispatch(t *testing.T, event, topic string, payload map[string]string) (jetstream.JetStream, *jetstream.PubAck, string) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	delivery := uuid.NewString()
	data, err := json.Marshal(listenerwire.Envelope{EventID: uuid.NewString(), Source: "github", SourceEventID: delivery, Topic: topic, GithubEvent: event,
		DedupeKey: "github." + delivery, IssuedAt: time.Now().UnixMilli(), PayloadSummary: payload["kind"] + " " + payload["action"] + " on #" + payload["number"],
		Payload: string(body), TraceID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(testnats.Connect(t, r.natsURL))
	if err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(t.Context(), topic, data)
	if err != nil {
		t.Fatalf("publish the GitHub delivery on %s: %v", topic, err)
	}
	t.Logf("published the GitHub %s delivery %s on %s as stream %s sequence %d", payload["kind"], delivery, topic, ack.Stream, ack.Sequence)
	return js, ack, delivery
}

func (r *queueStillRig) deliverToDispatch(t *testing.T, event, topic string, payload map[string]string) {
	t.Helper()
	ctx := t.Context()
	js, ack, delivery := r.publishToDispatch(t, event, topic, payload)
	stream, err := js.Stream(ctx, ack.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var taken, seen []string
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		taken, seen = nil, nil
		waiting := false
		consumers := stream.ListConsumers(ctx)
		for info := range consumers.Info() {
			seen = append(seen, fmt.Sprintf("%s %q %q through %d", info.Name, info.Config.FilterSubject, info.Config.FilterSubjects, info.AckFloor.Stream))
			if info.Name != consumernames.DispatchDeliveryDurable || !queueStillFilters(info.Config, topic) {
				continue
			}
			taken = append(taken, fmt.Sprintf("%s through %d", info.Name, info.AckFloor.Stream))
			waiting = waiting || info.AckFloor.Stream < ack.Sequence
		}
		if err := consumers.Err(); err != nil {
			t.Fatal(err)
		}
		return len(taken) != 0 && !waiting
	}) {
		t.Fatalf("Dispatch's delivery intake did not take the delivery on %s (stream %s sequence %d); consumers: %v",
			topic, ack.Stream, ack.Sequence, seen)
	}
	t.Logf("Dispatch's intake took the %s delivery %s on %s (stream %s sequence %d): %v; Dispatch's App has asked GitHub %v",
		event, delivery, topic, ack.Stream, ack.Sequence, taken, r.github.fromDispatch())
}

func queueStillFilters(config jetstream.ConsumerConfig, subject string) bool {
	filters := config.FilterSubjects
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
	}
	return slices.ContainsFunc(filters, func(filter string) bool {
		want, got := strings.Split(filter, "."), strings.Split(subject, ".")
		for i, token := range want {
			switch {
			case token == ">":
				return len(got) > i
			case i >= len(got) || token != "*" && token != got[i]:
				return false
			}
		}
		return len(want) == len(got)
	})
}

func (r *queueStillRig) pullOf(t *testing.T, a *queueStillArchitect) dispatch.WorkflowPull {
	t.Helper()
	for _, pull := range readTypedPlan(t, r.client, a.issue).PullRequests {
		if pull.Number == a.pull && strings.EqualFold(pull.Repository, queueStillRepo) {
			return pull
		}
	}
	t.Fatalf("Dispatch's workflow of %s has no pull request #%d", a.issue, a.pull)
	return dispatch.WorkflowPull{}
}

func (r *queueStillRig) declare(t *testing.T, a *queueStillArchitect, deadline time.Time) {
	t.Helper()
	a.waitID = uuid.NewString()
	a.waitingOn = fmt.Sprintf("pull_request.finalized of %s#%d while it stands in the merge queue as %s", queueStillRepo, a.pull, a.entry)
	declared, err := r.client.DeclareTaskWait(t.Context(), a.issue, a.waitID, report.TaskWaitDeclaration{
		TaskWaitProof: a.launch.TaskWaitProof(), WaitingOn: a.waitingOn, WakeAt: deadline,
	})
	if err != nil {
		t.Fatalf("declare the queue wait of %s's architect through Dispatch: %v", a.issue, err)
	}
	if declared.ID != a.waitID || !declared.Current || declared.Task != a.launch.Task || declared.Attempt != a.launch.Attempt ||
		declared.Launch != 1 || declared.Session != a.session || declared.WaitingOn != a.waitingOn || !declared.WakeAt.Equal(deadline) {
		t.Fatalf("Dispatch took the wait of %s's architect as %+v, want the current wait %s of launch 1 of task %s attempt %s for session %s on %q until %s",
			a.issue, declared, a.waitID, a.launch.Task, a.launch.Attempt, a.session, a.waitingOn, deadline)
	}
	a.declared = declared
	read := r.waitOf(t, a)
	if !read.Current || read.EndedAt != nil || read.WaitingOn != a.waitingOn || !read.WakeAt.Equal(deadline) ||
		read.Session != a.session || read.Attempt != a.launch.Attempt {
		t.Fatalf("reading %s back from Dispatch gives the wait %+v, want its target %q and its deadline %s as the architect declared them",
			a.issue, read, a.waitingOn, deadline)
	}
}

func (r *queueStillRig) waitOf(t *testing.T, a *queueStillArchitect) report.TaskWait {
	t.Helper()
	for _, held := range readTypedPlan(t, r.client, a.issue).TaskWaits() {
		if held.ID == a.waitID {
			return held
		}
	}
	t.Fatalf("Dispatch's workflow of %s has no wait %s", a.issue, a.waitID)
	return report.TaskWait{}
}

func (r *queueStillRig) reconcile(t *testing.T, a *queueStillArchitect) {
	t.Helper()
	if err := r.work.applyTaskSnapshot(t.Context(), readTypedPlan(t, r.client, a.issue), r.client, nil); err != nil {
		t.Fatalf("the daemon's read of %s failed: %v", a.issue, err)
	}
}

func (r *queueStillRig) deadlineRows(t *testing.T, a *queueStillArchitect) (int, *time.Time) {
	t.Helper()
	var rows int
	var due *time.Time
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, a.issue, a.waitID).Scan(&rows, &due); err != nil {
		t.Fatal(err)
	}
	return rows, due
}

func (r *queueStillRig) scheduledRow(t *testing.T, a *queueStillArchitect) record.OutboxRow {
	t.Helper()
	rows, err := r.runner.listDue(t.Context(), a.issue, []record.OutboxKind{record.OutboxKindWaitDue}, r.clock().Add(1000*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var due record.WaitDue
		if json.Unmarshal(row.Payload, &due) == nil && due.ID == a.waitID {
			return row
		}
	}
	t.Fatalf("the outbox holds no deadline row of the wait %s of %s: %+v", a.waitID, a.issue, rows)
	return record.OutboxRow{}
}

func (r *queueStillRig) stillStanding(t *testing.T, a *queueStillArchitect, when string) {
	t.Helper()
	got := r.waitOf(t, a)
	want := a.declared
	want.Current = true
	if !got.Current || got.EndedAt != nil || got.EndReason != "" || got.ID != want.ID || got.Session != want.Session ||
		got.Attempt != want.Attempt || got.Launch != want.Launch || got.WaitingOn != want.WaitingOn || !got.WakeAt.Equal(want.WakeAt) {
		t.Fatalf("%s the wait of %s's architect reads %+v in Dispatch, want it still standing as declared, %+v", when, a.issue, got, want)
	}
	if ends := r.traffic.ends(a.issue, a.waitID); len(ends) != 0 {
		t.Fatalf("%s the daemon sent Dispatch %d ends of %s's wait %s (%v), want none before its deadline", when, len(ends), a.issue, a.waitID, ends)
	}
	if rows, due := r.deadlineRows(t, a); rows != 1 || due == nil || !due.Equal(a.declared.WakeAt) {
		t.Fatalf("%s %s's wait %s has %d deadline rows due %v, want its one row at %s", when, a.issue, a.waitID, rows, due, a.declared.WakeAt)
	}
}

func (r *queueStillRig) wokenDirectlyOnce(t *testing.T, when string, a *queueStillArchitect) {
	t.Helper()
	var got []notify.Message
	for _, msg := range r.messages() {
		if strings.Contains(msg.Text, a.waitID) {
			got = append(got, msg)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%s the deadline of %s's wait %s produced %d messages %+v, want exactly one", when, a.issue, a.waitID, len(got), got)
	}
	if got[0].Target != a.session {
		t.Fatalf("%s the deadline of %s's wait %s was sent to %q, want it sent straight to that issue's architect session %q",
			when, a.issue, a.waitID, got[0].Target, a.session)
	}
	text := "The time of your wait " + a.waitID + " came.\nYou waited on this: " + a.waitingOn +
		"\nContinue the work as it stands. If you must wait more, declare a new wait."
	if got[0].Text != text || got[0].SourceSession != dispatch.DaemonSession("LEGION") || !got[0].LiveOnly ||
		got[0].IdempotencyKey != "legion-task-wait/"+a.waitID {
		t.Fatalf("%s the deadline message of %s is %+v, want %q from the daemon, live only and keyed by the wait", when, a.issue, got[0], text)
	}
}

func (r *queueStillRig) endedAtDeadline(t *testing.T, when string, a *queueStillArchitect) report.TaskWait {
	t.Helper()
	got := r.waitOf(t, a)
	if got.Current || got.EndedAt == nil || got.EndReason != report.WaitEndDeadline {
		t.Fatalf("%s Dispatch shows %s's wait %s as %+v, want it ended by its deadline", when, a.issue, a.waitID, got)
	}
	ends := r.traffic.ends(a.issue, a.waitID)
	want := report.TaskWaitEnd{TaskWaitProof: a.launch.TaskWaitProof(), EndReason: report.WaitEndDeadline}
	if len(ends) != 1 || ends[0] != want {
		t.Fatalf("%s the daemon sent Dispatch the ends %+v of %s's wait %s, want one end by the deadline with the architect's launch proof %+v",
			when, ends, a.issue, a.waitID, want)
	}
	return got
}

func (r *queueStillRig) controllerSilent(t *testing.T, when string) {
	t.Helper()
	token := claim.ControllerToken("legion")
	topic := notify.RoleTopicPrefix + string(token)
	var told []string
	for _, msg := range r.messages() {
		if msg.Target == r.controller || msg.Target == string(token) || msg.Target == topic {
			told = append(told, "message to "+msg.Target+": "+msg.Text)
		}
	}
	for _, published := range r.roles.publishes() {
		if published.topic == topic {
			told = append(told, "publish on "+published.topic+": "+published.message)
		}
	}
	var queued int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = $1`,
		string(record.OutboxKindControllerNotice)).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if len(told) != 0 || queued != 0 {
		t.Fatalf("%s the project controller (session %s, claim %s) got %q and has %d controller notices queued, want no copy of any deadline",
			when, r.controller, token, told, queued)
	}
}

func (r *queueStillRig) noQueueWrites(t *testing.T, when string, architects []*queueStillArchitect) {
	t.Helper()
	for _, a := range architects {
		if writes := r.github.legionWritesTo(a.entry); len(writes) != 0 {
			t.Fatalf("%s the GitHub stand-in recorded Legion's writes %v on the queue entry %s of #%d, want none: no entry leaves the queue or comes back",
				when, writes, a.entry, a.pull)
		}
	}
	if writes := r.github.legionWrites(); len(writes) != 0 {
		t.Fatalf("%s the GitHub stand-in recorded Legion's writes %v, want no write to GitHub at all", when, writes)
	}
}

func (r *queueStillRig) queueUnchanged(t *testing.T, when string, queued []queueStillEntry, blocked *queueStillArchitect, pull dispatch.WorkflowPull) {
	t.Helper()
	held := r.github.read(t)
	if len(held) != len(queued) {
		t.Fatalf("%s the stand-in's queue holds %+v, want both entries %+v still in it", when, held, queued)
	}
	for i, entry := range queued {
		if held[i].ID != entry.ID || held[i].Pull != entry.Pull || held[i].Position != entry.Position || held[i].State != entry.State {
			t.Fatalf("%s the stand-in's queue holds %+v, want entry %s of #%d still at position %d in state %s",
				when, held, entry.ID, entry.Pull, entry.Position, entry.State)
		}
	}
	first := held[slices.IndexFunc(held, func(e queueStillEntry) bool { return e.ID == blocked.entry })]
	if len(first.Comments) != 0 || len(first.Labels) != 0 {
		t.Fatalf("%s the entry %s of #%d reads %+v, want it untouched", when, blocked.entry, blocked.pull, first)
	}
	if now := r.pullOf(t, blocked); now.Head != pull.Head || now.State != pull.State || now.GitHubReadiness == nil ||
		now.GitHubReadiness.State != pull.GitHubReadiness.State {
		t.Fatalf("%s Dispatch reads #%d as %+v, want it as it was, %+v", when, blocked.pull, now, pull)
	}
}

func (r *queueStillRig) otherRows(t *testing.T, issues ...string) []string {
	t.Helper()
	rows, err := r.st.Pool().Query(t.Context(), `select issue || ' ' || kind from outbox
		where issue = any($1) and kind <> 'wait_due' order by id`, issues)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

type queueStillTraffic struct {
	next http.RoundTripper
	mu   sync.Mutex
	sent []queueStillEnd
}

type queueStillEnd struct {
	issue, wait string
	end         report.TaskWaitEnd
}

var queueStillEndPath = regexp.MustCompile(`^/api/v2/issues/([^/]+)/workflow/waits/([^/]+)/acknowledgement$`)

func (q *queueStillTraffic) RoundTrip(req *http.Request) (*http.Response, error) {
	if match := queueStillEndPath.FindStringSubmatch(req.URL.Path); match != nil && req.Method == http.MethodPut && req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
		var sent struct {
			Wait report.TaskWaitEnd `json:"task_wait"`
		}
		_ = json.Unmarshal(body, &sent)
		q.mu.Lock()
		q.sent = append(q.sent, queueStillEnd{issue: match[1], wait: match[2], end: sent.Wait})
		q.mu.Unlock()
	}
	return q.next.RoundTrip(req)
}

func (q *queueStillTraffic) ends(issue, id string) []report.TaskWaitEnd {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ends []report.TaskWaitEnd
	for _, sent := range q.sent {
		if sent.issue == issue && sent.wait == id {
			ends = append(ends, sent.end)
		}
	}
	return ends
}

type queueStillEntry struct {
	ID       string
	Pull     int
	PullNode string
	State    string
	Position int
	Comments []string
	Labels   []string
}

type queueStillWrite struct {
	Request string
	Entries []string
}

type queueStillGitHub struct {
	legion, reader, dispatch string

	mu       sync.Mutex
	known    []queueStillEntry
	entries  []queueStillEntry
	comments map[int][]string
	labels   map[int][]string
	requests []string
	writes   []queueStillWrite
	asked    []string
	pulls    map[int]map[string]any
}

func newQueueStillGitHub(t *testing.T) *queueStillGitHub {
	t.Helper()
	g := &queueStillGitHub{comments: map[int][]string{}, labels: map[int][]string{}, pulls: map[int]map[string]any{}}
	g.legion = githubtest.Server(t, githubtest.Spec{Handle: g.serve(true)})
	g.reader = githubtest.Server(t, githubtest.Spec{Handle: g.serve(false)})
	g.dispatch = githubtest.Server(t, githubtest.Spec{Handle: g.serveApp(t)})
	return g
}

func (g *queueStillGitHub) knowPull(a *queueStillArchitect) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[a.pull] = map[string]any{"id": a.pullID, "node_id": a.pullNode, "number": a.pull, "state": "open", "title": a.title,
		"draft": false, "merged": false, "user": map[string]string{"login": "author"},
		"head": map[string]any{"sha": a.head, "ref": claim.IssueBranch(a.issue), "repo": map[string]any{"full_name": queueStillRepo}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"id": queueStillRepositoryID, "full_name": queueStillRepo}}}
}

func (g *queueStillGitHub) serveApp(t *testing.T) http.HandlerFunc {
	queue := g.serve(false)
	return func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		g.asked = append(g.asked, req.Method+" "+req.URL.Path)
		pull := -1
		if match := queueStillIssuePath.FindStringSubmatch(req.URL.Path); match != nil && match[2] == "" {
			pull, _ = strconv.Atoi(match[1])
		}
		known := g.pulls[pull]
		g.mu.Unlock()
		switch {
		case req.URL.Path == "/graphql":
			body, _ := io.ReadAll(req.Body)
			if bytes.Contains(body, []byte("mutation")) {
				g.mu.Lock()
				g.writes = append(g.writes, queueStillWrite{Request: "Dispatch POST /graphql", Entries: slices.Clone(g.entriesNamedIn(string(body)))})
				g.mu.Unlock()
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			queue(w, req)
		case req.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"id":1,"slug":"queue-still-app"}`)
		case req.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[{"id":1,"account":{"login":"acme"}}]`)
		case req.URL.Path == "/app/installations/1" || req.URL.Path == "/repos/"+queueStillRepo+"/installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": parentWaitReads})
		case req.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "queue-still-app-token", parentWaitReads)
		case req.URL.Path == "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
		case req.URL.Path == "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"id":`+strconv.Itoa(queueStillRepositoryID)+`,"full_name":"`+queueStillRepo+`"}]}`)
		case req.Method == http.MethodGet && req.URL.Path == "/repos/"+queueStillRepo:
			_, _ = io.WriteString(w, `{"id":`+strconv.Itoa(queueStillRepositoryID)+`,"full_name":"`+queueStillRepo+`","default_branch":"main"}`)
		case req.Method == http.MethodGet && known != nil:
			_ = json.NewEncoder(w).Encode(known)
		default:
			t.Logf("the GitHub stand-in answered 404 to Dispatch's %s %s", req.Method, req.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}
}

func (g *queueStillGitHub) entriesNamedIn(body string) []string {
	var named []string
	for _, entry := range g.known {
		if strings.Contains(body, entry.ID) || strings.Contains(body, entry.PullNode) {
			named = append(named, entry.ID)
		}
	}
	return named
}

func (g *queueStillGitHub) fromDispatch() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked)
}

func (g *queueStillGitHub) hold(entries ...queueStillEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.known = append(g.known, entries...)
	g.entries = append(g.entries, entries...)
}

var queueStillIssuePath = regexp.MustCompile(`^/repos/` + regexp.QuoteMeta(queueStillRepo) + `/(?:issues|pulls)/([0-9]+)(/.*)?$`)

func (g *queueStillGitHub) serve(legion bool) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		g.mu.Lock()
		defer g.mu.Unlock()
		request := req.Method + " " + req.URL.Path
		if legion {
			g.requests = append(g.requests, request)
		}
		if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
			var call struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.Unmarshal(body, &call)
			if strings.HasPrefix(strings.TrimSpace(call.Query), "mutation") {
				named := g.entriesNamed(call.Variables)
				if legion {
					g.writes = append(g.writes, queueStillWrite{Request: request + " " + queueStillOperation(call.Query), Entries: named})
				}
				g.apply(call.Query, named)
				_, _ = io.WriteString(w, `{"data":{}}`)
				return
			}
			if strings.Contains(call.Query, "mergeQueue") && !legion {
				_ = json.NewEncoder(w).Encode(g.membership())
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		match := queueStillIssuePath.FindStringSubmatch(req.URL.Path)
		if req.Method == http.MethodGet || match == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		number, _ := strconv.Atoi(match[1])
		var named []string
		for _, entry := range g.known {
			if entry.Pull == number {
				named = append(named, entry.ID)
			}
		}
		if legion {
			g.writes = append(g.writes, queueStillWrite{Request: request, Entries: named})
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch match[2] {
		case "/comments":
			var comment struct {
				Body string `json:"body"`
			}
			_ = json.Unmarshal(body, &comment)
			g.comments[number] = append(g.comments[number], comment.Body)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":1}`)
		case "/labels":
			var labels struct {
				Labels []string `json:"labels"`
			}
			_ = json.Unmarshal(body, &labels)
			g.labels[number] = append(g.labels[number], labels.Labels...)
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func queueStillOperation(query string) string {
	_, rest, _ := strings.Cut(query, "{")
	name, _, _ := strings.Cut(strings.TrimSpace(rest), "(")
	return strings.TrimSpace(name)
}

func (g *queueStillGitHub) entriesNamed(variables map[string]any) []string {
	var named []string
	for _, value := range variables {
		text := fmt.Sprint(value)
		for _, entry := range g.known {
			if text == entry.ID || text == entry.PullNode || text == strconv.Itoa(entry.Pull) {
				named = append(named, entry.ID)
			}
		}
	}
	return named
}

func (g *queueStillGitHub) apply(query string, named []string) {
	switch queueStillOperation(query) {
	case "dequeuePullRequest":
		g.entries = slices.DeleteFunc(g.entries, func(e queueStillEntry) bool { return slices.Contains(named, e.ID) })
	case "enqueuePullRequest":
		for _, id := range named {
			at := slices.IndexFunc(g.known, func(e queueStillEntry) bool { return e.ID == id })
			if at >= 0 && !slices.ContainsFunc(g.entries, func(e queueStillEntry) bool { return e.ID == id }) {
				entry := g.known[at]
				entry.State = "QUEUED"
				g.entries = append(g.entries, entry)
			}
		}
	}
}

func (g *queueStillGitHub) membership() map[string]any {
	nodes := make([]map[string]any, 0, len(g.entries))
	for i, entry := range g.entries {
		nodes = append(nodes, map[string]any{
			"id": entry.ID, "position": i + 1, "state": entry.State,
			"pullRequest": map[string]any{"id": entry.PullNode, "number": entry.Pull,
				"comments": g.comments[entry.Pull], "labels": g.labels[entry.Pull]},
		})
	}
	return map[string]any{"data": map[string]any{"repository": map[string]any{"mergeQueue": map[string]any{
		"entries": map[string]any{"nodes": nodes}}}}}
}

func (g *queueStillGitHub) read(t *testing.T) []queueStillEntry {
	t.Helper()
	query := `query { repository(owner: "acme", name: "widgets") { mergeQueue(branch: "main") { entries(first: 100) {
		nodes { id position state pullRequest { id number comments labels } } } } } }`
	encoded, err := json.Marshal(map[string]any{"query": query})
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(g.reader+"/graphql", "application/json", bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("read the merge queue from the GitHub stand-in: %v", err)
	}
	defer response.Body.Close()
	var answer struct {
		Data struct {
			Repository struct {
				MergeQueue struct {
					Entries struct {
						Nodes []struct {
							ID          string `json:"id"`
							Position    int    `json:"position"`
							State       string `json:"state"`
							PullRequest struct {
								ID       string   `json:"id"`
								Number   int      `json:"number"`
								Comments []string `json:"comments"`
								Labels   []string `json:"labels"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("the GitHub stand-in answered the merge queue read with %s (%v)", response.Status, err)
	}
	var entries []queueStillEntry
	for _, node := range answer.Data.Repository.MergeQueue.Entries.Nodes {
		entries = append(entries, queueStillEntry{ID: node.ID, Pull: node.PullRequest.Number, PullNode: node.PullRequest.ID,
			State: node.State, Position: node.Position, Comments: node.PullRequest.Comments, Labels: node.PullRequest.Labels})
	}
	return entries
}

func (g *queueStillGitHub) outside(t *testing.T, method, path string, body any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, g.reader+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s on the GitHub stand-in: %v", method, path, err)
	}
	_ = response.Body.Close()
	if response.StatusCode/100 != 2 {
		t.Fatalf("%s %s on the GitHub stand-in answered %s", method, path, response.Status)
	}
}

func (g *queueStillGitHub) fromLegion() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *queueStillGitHub) legionWrites() []queueStillWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.writes)
}

func (g *queueStillGitHub) legionWritesTo(entry string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var writes []string
	for _, write := range g.writes {
		if slices.Contains(write.Entries, entry) {
			writes = append(writes, write.Request)
		}
	}
	return writes
}
