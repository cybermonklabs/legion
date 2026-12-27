package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type detailDispatch struct {
	outboxDispatch
	mu        sync.Mutex
	resolved  map[string]string
	seq       int64
	failures  int
	reads     int
	withdrawn atomic.Bool
	events    shelvedEvents
}

func (d *detailDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	if d.failures > 0 {
		d.failures--
		return dispatch.Issue{}, errors.New("Dispatch is restarting")
	}
	if d.withdrawn.Load() {
		return dispatch.Issue{Key: key, Status: "backlog", Title: key, Rank: "A", ResolvedRepo: d.resolved[key], LastSeq: d.seq + 1}, nil
	}
	return dispatch.Issue{Key: key, Status: "todo", Title: key, Rank: "A", HandedOver: true, ResolvedRepo: d.resolved[key], LastSeq: d.seq}, nil
}

func (d *detailDispatch) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.events.readOr(ctx, key, id, d.outboxDispatch.IssueEvent)
}

func (d *detailDispatch) readCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

func retainedIssueEnvelope(t *testing.T, key string, id, seq int64, status string, actor map[string]string, resolvedRepo *string) []byte {
	t.Helper()
	issue := map[string]any{"key": key, "status": status, "title": key, "rank": "A", "parent": nil, "labels": []string{"legion"}}
	if resolvedRepo != nil {
		issue["resolved_repo"] = *resolvedRepo
	}
	event, err := json.Marshal(map[string]any{"id": id, "issue_key": key, "seq": seq, "type": "issue.updated", "actor": actor, "notify": true, "payload": issue})
	if err != nil {
		t.Fatal(err)
	}
	eventID := fmt.Sprintf("dispatch-%d", id)
	envelope, err := json.Marshal(map[string]any{"event_id": eventID, "source": "dispatch", "source_event_id": fmt.Sprint(id), "topic": "issue",
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": "retained event", "payload": string(event), "trace_id": "retained"})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}

func TestARetainedEventKeepsTheSessionFenceOfItsActor(t *testing.T) {
	t.Parallel()
	const project, session, repository = "LEGION", "outside-session", "acme/widgets"
	const initialTitle, editedTitle = "Original issue title", "Title edited by the session"
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	scratchProject(t, board.base, project, repository)
	key := createDispatchIssue(t, board.base, initialTitle, map[string]any{
		"project": project, "title": initialTitle, "labels": []string{"legion"},
	}, asPerson)
	before := movedByPerson(t, board.base, key, "in_progress")
	board.stop()
	board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+project)
	board.start()

	proofKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, project, false, keyThumbprint(t, proofKey))
	writer := &http.Client{Transport: cipherclient.NewDPoPTransport(proofKey, http.DefaultTransport)}
	path := "/api/v1/issues/" + key
	patchAsSession := func(fields map[string]any) (int, []byte) {
		t.Helper()
		return dispatchAnswerWithClient(t, writer, board.base, http.MethodPatch, path, fields, func(req *http.Request) {
			req.Header.Set("Authorization", "DPoP "+token)
		})
	}
	status, body := patchAsSession(map[string]any{"title": editedTitle, "expected_sequence": before.LastSeq})
	var edited scratchIssue
	if status != http.StatusOK || json.Unmarshal(body, &edited) != nil || edited.Status != before.Status || edited.LastSeq <= before.LastSeq {
		t.Fatalf("the authenticated session's title edit = %d %s; want a committed edit of %s at %s", status, body, key, before.Status)
	}
	events := scratchEventsOf(t, board.base, key)
	var edit scratchEvent
	for _, event := range events {
		if event.Seq == edited.LastSeq && event.Type == "issue.updated" {
			edit = event
			break
		}
	}
	if edit.ID == 0 || edit.Actor != (scratchActor{Kind: "session", ID: session}) {
		t.Fatalf("Dispatch stored the title edit as %+v; want an issue update by %s", edit, session)
	}
	status, body = patchAsSession(map[string]any{"status": "backlog", "expected_sequence": edited.LastSeq})
	refusedAs(t, "the authenticated session's attempt to park the root", status, body, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	if after := scratchIssueOf(t, board.base, key); after.Status != edited.Status || after.LastSeq != edited.LastSeq {
		t.Fatalf("the refused park left %s at %s with sequence %d, want %s at sequence %d", key, after.Status, after.LastSeq, edited.Status, edited.LastSeq)
	}
	requireEventsUnchanged(t, board.base, key, "the session's park was refused", events)

	dispatchClient := dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil))
	source, found, err := dispatchClient.IssueEvent(t.Context(), key, edit.ID)
	if err != nil || !found {
		t.Fatalf("read the committed title edit %d of %s: found=%t, %v", edit.ID, key, found, err)
	}
	var stored struct {
		Actor struct {
			Proven bool `json:"proven"`
		} `json:"actor"`
	}
	if err := json.Unmarshal(source, &stored); err != nil || !stored.Actor.Proven {
		t.Fatalf("the committed edit has no proven session actor: %s, %v", source, err)
	}

	parked := movedByPerson(t, board.base, key, "backlog")
	var park scratchEvent
	for _, event := range scratchEventsOf(t, board.base, key) {
		if event.Seq == parked.LastSeq && event.Type == "issue.updated" {
			park = event
			break
		}
	}
	if park.ID == 0 {
		t.Fatalf("Dispatch did not store the person's park of %s at sequence %d", key, parked.LastSeq)
	}
	change, _, err := intake.ReadTaskIssueLifecycle(t.Context(), dispatchClient.IssueEvent, intake.IssueHint{
		Issue: key, Revision: park.Seq, Event: park.ID, Kind: park.Type, Lifecycle: true,
	})
	if err != nil || change != (intake.TaskIssueLifecycle{Parked: true}) {
		t.Fatalf("the person's persisted park of %s gave lifecycle change %+v, %v", key, change, err)
	}

	for _, tc := range []struct {
		name     string
		retained bool
		prepared bool
	}{
		{"an event that names the repository", false, false},
		{"a retained event, applied from the record", true, false},
		{"a retained event, prepared by the daemon", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := record.Issue{Key: key, Tree: key, Project: project, Title: initialTitle, Phase: phase.Planning, Generation: 1, Status: before.Status,
				DispatchStatus: before.Status, Rank: "A", Repo: repository, DefaultBranch: "main", GitHubRepo: repository, HandedOver: true, LastDispatchSeq: before.LastSeq}
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, root, phase.Planning); err != nil {
					return err
				}
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()}); err != nil {
					return err
				}
				return openTreeTx(ctx, tx, project, key)
			}); err != nil {
				t.Fatal(err)
			}
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, project, quietLogger())
			js := workflowJetStream(t, workflowNATS(t))
			client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{key: "acme/gadgets"}}
			spec := intake.ConsumerSpec{Project: project,
				AckWait: hangGuardAckWait(t), Logger: quietLogger(), ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent}
			if tc.prepared {
				w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: newRepositories(project, ghrepo.Renames{})}
				spec.PrepareRepository = w.prepareRepository
			}
			consumers, err := intake.OpenConsumers(ctx, js, pool, spec)
			if err != nil {
				t.Fatal(err)
			}
<<<<<<< HEAD
			raw := retainedSessionEdit(t, source, repository, tc.retained)
			subject := "notifications.dispatch.issue." + project + "." + key + ".issue.updated"
			envelope, err := json.Marshal(dispatchEnvelope(subject, edit.ID, raw))
||||||| merged common ancestors
			var resolved *string
			if !tc.retained {
				repo := "acme/widgets"
				resolved = &repo
			}
			ack, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-300.issue.updated",
				client.events.shelve(t, retainedIssueEnvelope(t, root.Key, 102, 2, "backlog", map[string]string{"kind": "session", "id": "outside-session"}, resolved)))
=======
			var resolved *string
			if !tc.retained {
				repo := "acme/widgets"
				resolved = &repo
			}
			ack, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-300.issue.updated",
				client.events.shelve(t, retainedIssueEnvelope(t, root.Key, 102, 2, "needs_review", map[string]string{"kind": "session", "id": "outside-session"}, resolved)))
>>>>>>> d4c493a1
			if err != nil {
				t.Fatal(err)
			}
<<<<<<< HEAD
			ack, err := js.Publish(ctx, subject, client.events.shelve(t, envelope))
			if err != nil {
				t.Fatal(err)
||||||| merged common ancestors
			reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{{Key: root.Key, Title: root.Title, Rank: "A", Status: "backlog", LastSeq: 2, HandedOver: true,
				ResolvedRepo: "acme/widgets"}}, int64(ack.Sequence), intake.DispatchConsumerPosition{})
			if !admission.Held() {
				t.Fatal("the boot summary is not held behind the retained event")
=======
			reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{{Key: root.Key, Title: root.Title, Rank: "A", Status: "needs_review", LastSeq: 2, HandedOver: true,
				ResolvedRepo: "acme/widgets"}}, int64(ack.Sequence), intake.DispatchConsumerPosition{})
			if !admission.Held() {
				t.Fatal("the boot summary is not held behind the retained event")
>>>>>>> d4c493a1
			}
			seen := make(chan intake.DispatchIssue, 1)
			observe := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
				if update, ok := fact.(intake.DispatchIssue); ok && update.Key == key {
					select {
					case seen <- update:
					default:
					}
				}
				return intake.Result{}, nil
			})
			run, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- consumers.Run(run, observe, engine, admission) }()
			t.Cleanup(func() {
				cancel()
				if err := testwait.Receive(t, "the consumers to return after the cancel", done); err != nil {
					t.Error(err)
				}
			})
			update := testwait.Receive(t, "the committed session edit", seen)
			if update.Seq != edit.Seq || update.Title != editedTitle || update.ActorSession != session ||
				update.PersonActor != "" || update.DaemonActor || update.StatusChanged || update.Status != root.Status {
				t.Fatalf("the retained edit was decoded as %+v; want the title edit by session %s at sequence %d", update, session, edit.Seq)
			}
			testwait.Eventually(t, "the Dispatch consumer to acknowledge the committed edit", func() bool {
				position, err := consumers.DispatchPosition(ctx)
				return err == nil && position.Idle && position.AckFloorStream >= int64(ack.Sequence)
			})
			var got *record.Issue
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = records.Issue(ctx, tx, key)
				return err
			}); err != nil {
				t.Fatal(err)
			}
<<<<<<< HEAD
			if got == nil || got.Title != editedTitle || got.LastDispatchSeq != edit.Seq || got.Status != root.Status ||
				got.Phase != root.Phase || got.Generation != root.Generation || got.LingerUntil != nil || got.Repo != repository {
				t.Fatalf("after the session's title edit: %+v; want the edit recorded at %d and the root still running on %s", got, edit.Seq, repository)
			}
			var holdsSlot bool
			if err := pool.QueryRow(ctx, `select exists(select 1 from slots where issue = $1 and index = 0)`, key).Scan(&holdsSlot); err != nil || !holdsSlot {
				t.Fatalf("the root's slot remains after the retained edit = %t, %v; want slot zero held", holdsSlot, err)
||||||| merged common ancestors
			if got.Status != root.Status || got.Phase != root.Phase || got.LingerUntil != nil || got.Repo != "acme/widgets" {
				t.Fatalf("after the session's backlog: status %s, phase %s, linger %v, repo %s; want the root running on acme/widgets",
					got.Status, got.Phase, got.LingerUntil, got.Repo)
=======
			if got.Status != root.Status || got.Phase != root.Phase || got.LingerUntil != nil || got.Repo != "acme/widgets" ||
				got.DispatchStatus != "needs_review" || got.LastDispatchSeq != 2 {
				t.Fatalf("after the session's needs_review: status %s, phase %s, linger %v, repo %s, Dispatch's %s at %d; "+
					"want the root running on acme/widgets with the session's needs_review kept at 2",
					got.Status, got.Phase, got.LingerUntil, got.Repo, got.DispatchStatus, got.LastDispatchSeq)
>>>>>>> d4c493a1
			}
			if reads := client.readCount(); reads != 0 {
				t.Fatalf("Dispatch was read %d times for a recorded issue, want none", reads)
			}
		})
	}
}

func retainedSessionEdit(t *testing.T, source json.RawMessage, repository string, omitRepository bool) json.RawMessage {
	t.Helper()
	var event map[string]json.RawMessage
	var issue map[string]json.RawMessage
	if err := json.Unmarshal(source, &event); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(event["payload"], &issue); err != nil {
		t.Fatal(err)
	}
	if omitRepository {
		delete(issue, "resolved_repo")
	} else {
		encoded, err := json.Marshal(repository)
		if err != nil {
			t.Fatal(err)
		}
		issue["resolved_repo"] = encoded
	}
	payload, err := json.Marshal(issue)
	if err != nil {
		t.Fatal(err)
	}
	event["payload"] = payload
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestARetainedEventOfAnUnrecordedIssueReadsItsRepositoryFromDispatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{"LEGION-301": "acme/widgets"}, seq: 4, failures: 1}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@release/v7.1"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION",
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-301.issue.updated",
		client.events.shelve(t, retainedIssueEnvelope(t, "LEGION-301", 103, 4, "todo", map[string]string{"kind": "user", "id": "a-person"}, nil))); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, engine, admission) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the consumers to return after the cancel", done); err != nil {
			t.Error(err)
		}
	})
	var got *record.Issue
	testwait.Eventually(t, "the retained event records its issue", func() bool {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got, err = records.Issue(ctx, tx, "LEGION-301")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got != nil
	})
	if got.Repo != "acme/widgets" || got.DefaultBranch != "release/v7.1" || got.LastDispatchSeq != 4 {
		t.Fatalf("recorded %s on %s@%s at seq %d, want acme/widgets@release/v7.1 at the event's sequence 4", got.Key, got.Repo, got.DefaultBranch, got.LastDispatchSeq)
	}
	if reads := client.readCount(); reads != 2 {
		t.Fatalf("Dispatch was read %d times, want the failed read and its retry", reads)
	}
}

func TestAnAdmissionWhoseApplyFailedIsAppliedAsDispatchNowShowsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	client := &detailDispatch{outboxDispatch: outboxDispatch{t: t}, resolved: map[string]string{"LEGION-310": "acme/widgets"}, seq: 5}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main"})
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: w, Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	var mu sync.Mutex
	var applied []intake.DispatchIssue
	failOnce := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		issue, _ := fact.(intake.DispatchIssue)
		mu.Lock()
		defer mu.Unlock()
		applied = append(applied, issue)
		if len(applied) == 1 {
			client.withdrawn.Store(true)
			return intake.Result{}, errors.New("the database is restarting")
		}
		return intake.Result{}, nil
	})
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION",
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), PrepareRepository: w.prepareRepository,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent})
	if err != nil {
		t.Fatal(err)
	}
	resolved := "acme/widgets"
	if _, err := js.Publish(ctx, "notifications.dispatch.issue.LEGION-310.issue.updated",
		client.events.shelve(t, retainedIssueEnvelope(t, "LEGION-310", 110, 5, "todo", map[string]string{"kind": "user", "id": "a-person"}, &resolved))); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, failOnce, engine, admission) }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			cancel()
			testwait.Receive(t, "the consumers to return after the cancel", done)
		}
	})
	testwait.Eventually(t, "the event applied again after its failed apply", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(applied) >= 2
	})
	cancel()
	if err := testwait.Receive(t, "the consumers to return after the cancel", done); err != nil {
		t.Fatal(err)
	}
	stopped = true
	mu.Lock()
	again := applied[1]
	mu.Unlock()
	if again.Status != "backlog" || again.HandedOver || again.Seq != 6 {
		t.Fatalf("the redelivery applied %s handed over %t at seq %d, want backlog, the label off, at seq 6, as Dispatch now shows it", again.Status, again.HandedOver, again.Seq)
	}
	var got *record.Issue
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = records.Issue(ctx, tx, "LEGION-310")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("LEGION-310 = %s %s, want nothing recorded: the person withdrew it before its event was applied", got.Status, got.Phase)
	}
}

func hangGuardAckWait(t *testing.T) time.Duration {
	deadline, bounded := t.Deadline()
	if !bounded {
		return 2 * testwait.DefaultSpan
	}
	return time.Until(deadline)
}

type applyFunc func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error)

func (f applyFunc) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return f(ctx, tx, fact)
}
