package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestATaskWaitKeepsAdmissionForAnotherRunningOrReadyTask(t *testing.T) {
	t.Parallel()
	runTaskWaitCapacity(t, "backlog", false)
}

func TestAdmissionKeepsADispatchWaitBeforeItsLocalDeadlineExists(t *testing.T) {
	runTaskWaitCapacity(t, "backlog", true)
}

func TestRetainedPositionalTaskWaitKeepsAdmission(t *testing.T) {
	runTaskWaitCapacity(t, "", false)
}

func TestClosingAWaitingIssueReleasesItsAdmissionSlot(t *testing.T) {
	runTaskWaitCapacity(t, record.DoneStatus, false)
}

func TestNativeReturnWithEarlierRankWinsAdmission(t *testing.T) {
	testReturnedTaskCapacity(t, returnBeforeFresh)
}

func TestChildrenWaitForDispatchEligibilityInTheirAdoptedTree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 4
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Child eligibility"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": "acme/widgets"}, nil)
	// Keep the blocker outside the daemon's project listing while Dispatch still resolves the link.
	blockerProject := "B" + cfg.Project[1:]
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": blockerProject, "name": "External blocker"}, nil)
	root := createBlockersIssue(t, board.base, cfg.Project, "The live parent", "", nil)
	setDispatchStatus(t, board.base, root, "in_progress")
	blocker := createUnhandedIssue(t, board.base, blockerProject, "The unfinished blocker")
	adopted := createBlockersIssue(t, board.base, cfg.Project, "The previously queued root", root, []string{blocker})
	fresh := createBlockersIssue(t, board.base, cfg.Project, "The newly recorded child", root, []string{blocker})
	free := createBlockersIssue(t, board.base, cfg.Project, "The child with no blocker", root, nil)
	const eligibilityChanged = "issue.eligibility_changed"
	const observation = time.Minute
	js := workflowJetStream(t, natsURL)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	eventOn := func(t *testing.T, subject string, event scratchEvent) *jetstream.RawStreamMsg {
		t.Helper()
		var found *jetstream.RawStreamMsg
		testwait.WithinPolling(t, observation, testwait.Poll, "read "+event.factID()+" on "+subject, func() bool {
			msg, err := stream.GetLastMsgForSubject(t.Context(), subject)
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				return false
			}
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				ID string `json:"event_id"`
			}
			if err := json.Unmarshal(msg.Data, &envelope); err != nil {
				t.Fatal(err)
			}
			found = msg
			return envelope.ID == event.factID()
		})
		return found
	}
	losePublication := func(t *testing.T, project, key string, event scratchEvent) {
		t.Helper()
		for _, subject := range []string{dispatchSubject(key, event.Type), dispatchSubject(project+"."+key, event.Type)} {
			msg := eventOn(t, subject, event)
			if err := stream.DeleteMsg(t.Context(), msg.Sequence); err != nil {
				t.Fatalf("lose %s on %s: %v", event.factID(), subject, err)
			}
			if _, err := stream.GetMsg(t.Context(), msg.Sequence); !errors.Is(err, jetstream.ErrMsgNotFound) {
				t.Fatalf("lost publication of %s is still on %s at %d: %v", event.factID(), subject, msg.Sequence, err)
			}
		}
	}
	blockerEvents := scratchEventsOf(t, board.base, blocker)
	if len(blockerEvents) != 1 || blockerEvents[0].Type != "issue.created" {
		t.Fatalf("the unhanded blocker must have only its creation event before intake starts: %+v", blockerEvents)
	}
	losePublication(t, blockerProject, blocker, blockerEvents[0])
	client := typedPlanDispatchClient(t, cfg)
	todoRevision := make(map[string]int64)
	for _, key := range []string{fresh, free} {
		setDispatchStatus(t, board.base, key, "backlog")
		row, err := client.IssueRow(ctx, key)
		if err != nil || row.Status != "backlog" {
			t.Fatalf("read the committed backlog placement of %s: %+v (%v)", key, row, err)
		}
	}
	for _, key := range []string{adopted, fresh, free} {
		setDispatchStatus(t, board.base, key, "todo")
		row, err := client.IssueRow(ctx, key)
		if err != nil || row.Status != "todo" || row.LastSeq == 0 {
			t.Fatalf("read the committed todo of %s: %+v (%v)", key, row, err)
		}
		todoRevision[key] = row.LastSeq
	}
	dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+adopted,
		map[string]any{"rank": map[string]string{"before": free}}, nil)
	plan := func(issue string, tasks ...dispatch.WorkflowTask) {
		t.Helper()
		if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select the native plan for %s: %v", issue, err)
		}
	}
	var delegates []dispatch.WorkflowTask
	for i, key := range []string{adopted, fresh, free} {
		plan(key, dispatch.WorkflowTask{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)})
		delegates = append(delegates, dispatch.WorkflowTask{ID: "child-" + string(rune('a'+i)), ChildIssue: key,
			Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)})
	}
	plan(root, delegates...)
	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	rankReads := make(chan dispatch.RankOrder, 1)
	proxy := httputil.NewSingleHostReverseProxy(origin)
	toDispatch := proxy.Director
	proxy.Director = func(req *http.Request) {
		toDispatch(req)
		req.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.Request.Method != http.MethodGet || res.Request.URL.Path != "/api/v2/projects/"+cfg.Project+"/rank-order" ||
			res.StatusCode != http.StatusOK {
			return nil
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		res.Body = io.NopCloser(bytes.NewReader(body))
		var order dispatch.RankOrder
		if err := json.Unmarshal(body, &order); err != nil {
			return err
		}
		select {
		case rankReads <- order:
		default:
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	board.acceptProofsAt(front.URL)
	cfg.DispatchURL = front.URL
	type todoDelivery struct {
		event scratchEvent
		wire  *jetstream.RawStreamMsg
	}
	todos := make(map[string]todoDelivery)
	for _, key := range []string{fresh, free} {
		events := scratchEventsOf(t, board.base, key)
		at := slices.IndexFunc(events, func(event scratchEvent) bool {
			return event.Seq == todoRevision[key] && event.Type == "issue.updated" && event.status() == "todo"
		})
		if at < 0 || events[at].ID == 0 {
			t.Fatalf("no committed todo event for %s at revision %d", key, todoRevision[key])
		}
		event := events[at]
		todos[key] = todoDelivery{event: event, wire: eventOn(t, dispatchSubject(key, event.Type), event)}
	}
	projectTopic := "notifications.dispatch.project." + cfg.Project + "."
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:        "legion-go-" + cfg.Project + "-dispatch",
		DeliverPolicy:  jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:    min(todos[fresh].wire.Sequence, todos[free].wire.Sequence),
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        cfg.WorkerRPCTimeout,
		FilterSubjects: []string{"notifications.dispatch.issue.>", projectTopic + "project.updated", projectTopic + "project.access_changed"},
	}); err != nil {
		t.Fatalf("retain the Dispatch cursor at the first committed child todo: %v", err)
	}
	waitingRank := readTypedPlan(t, client, adopted).Admission.Rank
	freeRank := readTypedPlan(t, client, free).Admission.Rank
	if waitingRank == nil || freeRank == nil || *waitingRank >= *freeRank {
		t.Fatalf("Dispatch must rank the blocked child %s ahead of the free child %s", adopted, free)
	}
	parentIsBound := func(view dispatch.WorkflowSnapshot) bool {
		return view.Parent != nil && view.Parent.Issue == root && view.Parent.TaskKey != ""
	}
	for _, key := range []string{adopted, fresh, free} {
		view := readTypedPlan(t, client, key)
		if !parentIsBound(view) || view.Status != "todo" || view.Admission.Eligible != (key == free) ||
			key != free && !slices.Equal(view.Admission.BlockedBy, []string{blocker}) {
			t.Fatalf("%s does not have the intended Dispatch binding and eligibility: %+v", key, view)
		}
	}
	retained := func(key, status string, revision int64) record.Issue {
		return record.Issue{Key: key, Project: cfg.Project, Tree: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Title: key, Generation: 1, Phase: phase.Admitted, Status: status,
			DispatchStatus: status, Rank: "A", LastDispatchSeq: revision, HandedOver: true}
	}
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{retained(root, "in_progress", readTypedPlan(t, client, root).Revision), retained(adopted, "todo", 1)},
		slots:  []string{root}, claims: []supervise.Claim{previousClaim(t, cfg, root, root, claim.RoleArchitect, supervise.StateQueued)},
	})
	previous, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(previous.Close)
	if err := store.Transact(ctx, previous.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "approved-spec",
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `create table tested_child_slot_grants (
				issue text not null, committed_order jsonb, rank_unread boolean not null);
			create function observe_child_slot_grant() returns trigger language plpgsql as $$
			begin
				insert into tested_child_slot_grants (issue, committed_order, rank_unread)
				select new.issue, rank.decision->'committed', coalesce(rank.unread <> 'null'::jsonb, false)
				from issues left join admission_rank rank on rank.project = issues.project
				where issues.key = new.issue;
				return null;
			end $$;
			create trigger observe_child_slot_grant after insert on slots
				for each row execute function observe_child_slot_grant()`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `create table tested_dispatch_mirror_writes (issue text not null);
			create function observe_dispatch_mirror_write() returns trigger language plpgsql as $$
			begin
				insert into tested_dispatch_mirror_writes values (new.key);
				return null;
			end $$;
			create trigger observe_dispatch_mirror_write after insert or update on dispatch_issues
				for each row execute function observe_dispatch_mirror_write()`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	recordOutboxWrites(t, previous.Pool())
	stored := func(t *testing.T, st *store.Store, key string) *record.Issue {
		t.Helper()
		row, err := store.ReadOnly(t.Context(), st.Pool(), "read the recorded child",
			func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
				return record.NewStore().Issue(ctx, tx, key)
			})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	if row := stored(t, previous, adopted); row == nil || row.Tree != adopted || row.Parent != nil || row.Generation != 1 || row.Status != "todo" {
		t.Fatalf("the previous run must record %s as a queued root at generation one: %+v", adopted, row)
	}
	for _, key := range []string{fresh, free, blocker} {
		if row := stored(t, previous, key); row != nil {
			t.Fatalf("the previous run already recorded %s: %+v", key, row)
		}
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	built := &built{}
	opts := fakeRuntime(rt, built)
	opts.githubAPI, opts.workflowTokens = github, &workflowTokenRecorder{}
	opts.outboxSweep = 100 * time.Millisecond
	d := startDaemon(t, cfg, opts)
	starts := func(key string, role claim.Role) []fake.Call {
		var started []fake.Call
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key && (role == "" || call.Spec.Role == role) {
				started = append(started, call)
			}
		}
		return started
	}
	grants := func(t *testing.T, key string) int {
		t.Helper()
		count, err := store.ReadOnly(t.Context(), built.store.Pool(), "read committed child slot grants",
			func(ctx context.Context, tx pgx.Tx) (int, error) {
				var count int
				err := tx.QueryRow(ctx, `select count(*) from tested_child_slot_grants where issue = $1`, key).Scan(&count)
				return count, err
			})
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	member := func(row *record.Issue, generation uint64, status string) bool {
		return row != nil && row.Tree == root && row.Parent != nil && *row.Parent == root &&
			row.Generation == generation && row.Status == status
	}
	assertHeld := func(t *testing.T, key string, generation uint64) {
		t.Helper()
		testwait.Eventually(t, "record the waiting child "+key, func() bool { return stored(t, built.store, key) != nil })
		row, view := stored(t, built.store, key), readTypedPlan(t, client, key)
		if !member(row, generation, "todo") || row.Phase != phase.Admitted || !parentIsBound(view) || view.Admission.Eligible ||
			view.Status != "todo" || !slices.Equal(view.Admission.BlockedBy, []string{blocker}) || len(view.Attempts) != 0 {
			t.Fatalf("waiting child %s has wrong custody or eligibility: record=%+v Dispatch=%+v", key, row, view)
		}
		if granted, launched := grants(t, key), len(starts(key, "")); granted != 0 || launched != 0 {
			t.Fatalf("waiting child %s got %d grants and %d process starts; want zero of each", key, granted, launched)
		}
	}
	assertStarted := func(t *testing.T, key string, generation uint64) runtime.Locator {
		t.Helper()
		project, err := claim.ProjectToken(cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		var started supervise.Claim
		testwait.WithinPolling(t, observation, testwait.Poll, "record the admitted architect's process for "+key, func() bool {
			c, found, err := built.store.ReadClaim(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			started = c
			return found && c.Locator != nil && len(starts(key, claim.RoleArchitect)) != 0
		})
		row, view := stored(t, built.store, key), readTypedPlan(t, client, key)
		if !member(row, generation, "in_progress") || !parentIsBound(view) || view.Status != "in_progress" ||
			!view.Admission.Eligible || len(view.Admission.BlockedBy) != 0 {
			t.Fatalf("started child %s has wrong custody or admission: record=%+v Dispatch=%+v", key, row, view)
		}
		launches := starts(key, claim.RoleArchitect)
		if granted := grants(t, key); granted != 1 || len(launches) != 1 {
			t.Fatalf("child %s got %d grants and %d architect starts; want one of each", key, granted, len(launches))
		}
		if launch := launches[0].Spec; launch.Claim != token || launch.Generation != started.Generation ||
			(launch.Tree != key && launch.Tree != root) || started.Issue != key || started.Role != claim.RoleArchitect ||
			started.Locator.Claim != token {
			t.Fatalf("start of %s used claim %s/%d in %s; stored architect is %s/%d, locator %+v, parent %s",
				key, launch.Claim, launch.Generation, launch.Tree, token, started.Generation, started.Locator, root)
		}
		return *started.Locator
	}
	requireOriginalTodo := func(t *testing.T, key string) {
		t.Helper()
		todo := todos[key]
		eventID := todo.event.factID()
		dispatchHandled(t, js, cfg.Project, todo.wire.Sequence)
		testwait.WithinPolling(t, observation, testwait.Poll, "intake to apply the original "+eventID, func() bool {
			seen, err := intake.Applied(t.Context(), built.store.Pool(), "dispatch", []string{eventID})
			if err != nil {
				t.Fatal(err)
			}
			return seen[eventID]
		})
	}
	assertReplay := func(t *testing.T, key string, generation uint64) {
		t.Helper()
		locator := assertStarted(t, key, generation)
		processGeneration := starts(key, claim.RoleArchitect)[0].Spec.Generation
		assertLive := func(when string) {
			t.Helper()
			live, found, err := rt.FindTaskProcess(t.Context(), locator.Claim, processGeneration)
			if err != nil || !found || !reflect.DeepEqual(live, locator) {
				t.Fatalf("%s, the original architect process of %s is not live at its exact locator: want %+v at process generation %d, found %+v (live %t, error %v)",
					when, key, locator, processGeneration, live, found, err)
			}
		}
		todo := todos[key]
		eventID := todo.event.factID()
		fact, err := intake.ReadTaskIssueFact(t.Context(), client.IssueEvent, intake.IssueHint{
			Issue: key, Kind: todo.event.Type, Event: todo.event.ID, Revision: todo.event.Seq,
		})
		moved, ok := fact.(intake.DispatchIssue)
		if err != nil || !ok || !moved.StatusChanged || moved.Key != key || moved.Seq != todo.event.Seq || moved.Status != "todo" || moved.Parent != root {
			t.Fatalf("read the exact committed todo move of %s at revision %d: %+v (%v)", key, todo.event.Seq, fact, err)
		}
		requireOriginalTodo(t, key)
		before := stored(t, built.store, key)
		if before.LastDispatchSeq < todo.event.Seq {
			t.Fatalf("intake marked %s applied, but %s is only at revision %d", eventID, key, before.LastDispatchSeq)
		}
		assertLive("before replay")
		type effects struct{ starts, stops, suspensions, childStatus, statusWrites int }
		outboxEffects := func() effects {
			got, err := store.ReadOnly(t.Context(), built.store.Pool(), "read the child's replay effects", func(ctx context.Context, tx pgx.Tx) (effects, error) {
				var got effects
				err := tx.QueryRow(ctx, `select
					count(*) filter (where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'),
					count(*) filter (where issue = $1 and kind = 'supervise' and
						payload->>'op' in ('end_session', 'step_stop', 'pause_stop', 'issue_close', 'tree_close')),
					count(*) filter (where issue = $1 and kind = 'issue_suspend'),
					count(*) filter (where kind = 'notice' and payload->>'kind' = 'child-status' and
						(issue = $1 or issue = $2 and position($1 in payload->>'reason') > 0)),
					count(*) filter (where issue = $1 and kind = 'dispatch_status')
					from outbox_written`, key, root).Scan(&got.starts, &got.stops, &got.suspensions, &got.childStatus, &got.statusWrites)
				return got, err
			})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		original := outboxEffects()
		if original.starts == 0 || original.childStatus == 0 {
			t.Fatalf("the initial admission of %s left no start request or child-status notice in the outbox audit: %+v", key, original)
		}
		for delivery := 1; delivery <= 2; delivery++ {
			ack, err := js.Publish(t.Context(), todo.wire.Subject, todo.wire.Data)
			if err != nil || ack.Duplicate {
				t.Fatalf("publish delivery %d of %s to intake: %+v (%v)", delivery, eventID, ack, err)
			}
			dispatchHandled(t, js, cfg.Project, ack.Sequence)
			if after := outboxEffects(); after != original {
				t.Fatalf("delivery %d of %s changed persisted start, stop, suspension, child-status or Dispatch status effects from %+v to %+v",
					delivery, eventID, original, after)
			}
			assertLive(fmt.Sprintf("after acknowledgement of delivery %d of %s", delivery, eventID))
		}
		after := stored(t, built.store, key)
		if after == nil || after.LastDispatchSeq < before.LastDispatchSeq {
			t.Fatalf("replayed todo moved the recorded revision of %s back from %d: %+v", key, before.LastDispatchSeq, after)
		}
		if current := assertStarted(t, key, generation); current.Claim != locator.Claim || current.Incarnation != locator.Incarnation {
			t.Fatalf("replayed todo changed the architect process of %s from %+v to %+v", key, locator, current)
		}
		t.Logf("%s remained at one slot grant and one architect process after both replays of %s; outbox effects stayed %+v", key, eventID, original)
	}

	t.Run("later-ranked-free-child-starts", func(t *testing.T) {
		order := testwait.ReceiveWithin(t, observation, "the daemon's committed Dispatch rank read", "admit the eligible child", rankReads)
		waiting, available := slices.Index(order.Keys, adopted), slices.Index(order.Keys, free)
		if order.Project != cfg.Project || order.Revision <= 0 || waiting < 0 || available < 0 || waiting >= available {
			t.Fatalf("the daemon read rank order %+v, want blocked child %s ahead of free child %s", order, adopted, free)
		}
		assertStarted(t, free, 1)
		type rankAtGrant struct {
			Order  *record.CommittedOrder
			Unread bool
		}
		audit, err := store.ReadOnly(t.Context(), built.store.Pool(), "read the rank applied at the free child's grant",
			func(ctx context.Context, tx pgx.Tx) ([]rankAtGrant, error) {
				rows, err := tx.Query(ctx, `select committed_order, rank_unread from tested_child_slot_grants where issue = $1`, free)
				if err != nil {
					return nil, err
				}
				return pgx.CollectRows(rows, pgx.RowToStructByPos[rankAtGrant])
			})
		if err != nil || len(audit) != 1 {
			t.Fatalf("read the free child %s's one committed slot grant: got %d rows (%v)", free, len(audit), err)
		}
		applied := audit[0]
		if applied.Order == nil || applied.Unread {
			t.Fatalf("the free child %s received a slot before Dispatch rank revision %d and order %v were applied: persisted order=%+v, unread=%t",
				free, order.Revision, order.Keys, applied.Order, applied.Unread)
		}
		if applied.Order.Revision != order.Revision || !slices.Equal(applied.Order.Keys, order.Keys) {
			t.Fatalf("the free child %s received a slot with applied rank revision %d and order %v, want Dispatch revision %d and order %v",
				free, applied.Order.Revision, applied.Order.Keys, order.Revision, order.Keys)
		}
		for _, key := range []string{adopted, fresh} {
			if got := grants(t, key); got != 0 {
				t.Fatalf("child %s got %d grants before the blocker closed while its free sibling started", key, got)
			}
		}
	})
	t.Run("adopted-root-waits-in-parent-tree", func(t *testing.T) {
		testwait.Eventually(t, "adopt the previous queued root under "+root, func() bool {
			row := stored(t, built.store, adopted)
			return row != nil && row.Tree == root
		})
		assertHeld(t, adopted, 2)
	})
	t.Run("fresh-child-waits-on-dispatch-only-blocker", func(t *testing.T) {
		assertHeld(t, fresh, 1)
		if row := stored(t, built.store, blocker); row != nil {
			t.Fatalf("the blocker %s is already a managed issue: %+v", blocker, row)
		}
		rows, err := store.ReadOnly(t.Context(), built.store.Pool(), "read the native children's local blocker links",
			func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
				return record.NewStore().DispatchIssuesOf(ctx, tx, []string{adopted, fresh, blocker})
			})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("want both children in the local mirror with no blocker links: %+v", rows)
		}
		for _, row := range rows {
			if len(row.Blockers) != 0 {
				t.Fatalf("Dispatch's blocker on %s already appears in the local mirror: %+v", row.Key, row)
			}
		}
		writes, err := store.ReadOnly(t.Context(), built.store.Pool(), "read the blocker's mirror write audit", func(ctx context.Context, tx pgx.Tx) (int, error) {
			var writes int
			err := tx.QueryRow(ctx, `select count(*) from tested_dispatch_mirror_writes where issue = $1`, blocker).Scan(&writes)
			return writes, err
		})
		if err != nil || writes != 0 {
			t.Fatalf("the daemon wrote the unobserved blocker %s to its mirror %d times (%v)", blocker, writes, err)
		}
	})
	t.Run("backlog-child-todo-replays-once", func(t *testing.T) {
		assertReplay(t, free, 1)
	})

	t.Run("a-completed-blocker-releases-both-children", func(t *testing.T) {
		assertHeld(t, adopted, 2)
		assertHeld(t, fresh, 1)
		requireOriginalTodo(t, fresh)
		d.stop()
		closed := movedByPerson(t, board.base, blocker, "done")
		closedEvents := scratchEventsOf(t, board.base, blocker)
		at := slices.IndexFunc(closedEvents, func(event scratchEvent) bool {
			return event.Seq == closed.LastSeq && event.Type == "issue.closed"
		})
		if at < 0 {
			t.Fatalf("Dispatch recorded no close of blocker %s at revision %d", blocker, closed.LastSeq)
		}
		losePublication(t, blockerProject, blocker, closedEvents[at])
		for _, key := range []string{adopted, fresh} {
			view := readTypedPlan(t, client, key)
			if !parentIsBound(view) || view.Status != "todo" || !view.Admission.Eligible || len(view.Admission.BlockedBy) != 0 {
				t.Fatalf("Dispatch did not clear the blocker of %s while leaving the child in todo: %+v", key, view)
			}
			events := scratchEventsOf(t, board.base, key)
			at := slices.IndexFunc(events, func(event scratchEvent) bool {
				return event.Seq == view.Revision && event.Type == eligibilityChanged
			})
			if at < 0 {
				t.Fatalf("Dispatch committed no eligibility wake for %s at revision %d", key, view.Revision)
			}
			losePublication(t, cfg.Project, key, events[at])
		}
		rebindHeldPorts(t, &cfg)
		startDaemon(t, cfg, opts)
		t.Run("adopted", func(t *testing.T) { assertStarted(t, adopted, 2) })
		t.Run("fresh", func(t *testing.T) { assertReplay(t, fresh, 1) })
		t.Run("parent-stop-reaches-the-adopted-child-process", func(t *testing.T) {
			locator := assertStarted(t, adopted, 2)
			if before, err := rt.Probe(t.Context(), locator); err != nil || before.Kind != runtime.Alive {
				t.Fatalf("the adopted child's process was not running before the parent stopped: %+v (%v)", before, err)
			}
			setDispatchStatus(t, board.base, root, "backlog")
			testwait.WithinPolling(t, observation, testwait.Poll, "the parent's stop to end the adopted child's process", func() bool {
				row := stored(t, built.store, adopted)
				seen, err := rt.Probe(t.Context(), locator)
				if err != nil {
					t.Fatal(err)
				}
				return row != nil && row.StoppedBy == root && seen.Kind == runtime.Gone
			})
		})
	})
}

func TestHigherRankedFreshChildWinsAdmission(t *testing.T) {
	testReturnedTaskCapacity(t, freshRankedHigher)
}

func TestNativeReturnWinsAnEqualCommittedAdmissionRank(t *testing.T) {
	testReturnedTaskCapacity(t, activeWinsTie)
}

func TestStaleReturningGrantLeavesTheSlotForTheNextIssue(t *testing.T) {
	testReturnedTaskCapacity(t, returnEditedBeforeGrant)
}

func TestStopBeforeReturningGrantLeavesTheSlotForTheNextIssue(t *testing.T) {
	testReturnedTaskCapacity(t, returnParkedBeforeGrant)
}

func TestStopAfterReturningRevisionCheckPreventsTheFirstTaskLaunch(t *testing.T) {
	testReturnedTaskCapacity(t, returnParkedAfterCheck)
}

func TestNativeMergerGetsCapacityForAnUnboundRetainedMerge(t *testing.T) {
	testReturnedTaskCapacity(t, nativeMergerReturns)
}

func TestReopenedDependencyInvalidatesAdmissionByItsEligibilityEvent(t *testing.T) {
	testFreshGrantAfterDispatchChange(t, reopenBeforeGrant)
}

func TestStopAfterFreshRevisionCheckPreventsTheFirstArchitectStart(t *testing.T) {
	testFreshGrantAfterDispatchChange(t, parkBeforeGrantReply)
}

func TestStopAtTheFirstArchitectProcessGateRefusesSpawn(t *testing.T) {
	testFreshGrantAfterDispatchChange(t, parkBeforeProcess)
}

func TestStoppedArchitectRetryRequiresOwnResume(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := &workflowRuntime{pool: pool, records: record.NewStore()}
	for _, tc := range []struct {
		name, issue, status, stoppedBy string
	}{
		{name: "stopped by its own issue", issue: "LEGION-901", status: "backlog", stoppedBy: "LEGION-901"},
		{name: "stopped by its ancestor", issue: "LEGION-902", status: "backlog", stoppedBy: "LEGION-900"},
		{name: "its stop was cleared", issue: "LEGION-903", status: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if _, err := pool.Exec(ctx, `insert into issues
				(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by)
				values ($1, $1, 'LEGION', 'Architect retry', 'done', 1, $2, 'A', 10, $3)`,
				tc.issue, tc.status, tc.stoppedBy); err != nil {
				t.Fatal(err)
			}
			start := supervise.Claim{
				Token: mustClaimToken(t, tc.issue, claim.RoleArchitect), Project: "legion",
				Tree: tc.issue, Issue: tc.issue, Role: claim.RoleArchitect,
				Generation: 3, State: supervise.StateLaunching,
			}
			err := w.checkArchitectProcessStart(ctx, start)
			if tc.stoppedBy != "" {
				if !errors.Is(err, supervise.ErrLaunchWaits) {
					t.Fatalf("new architect process returned %v while the stop from %s still holds", err, tc.stoppedBy)
				}
			} else if err != nil {
				t.Fatalf("the cleared stop still refuses the architect process: %v", err)
			}
		})
	}
}

func TestArchitectStartOrdersTheLocalChildStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	w := &workflowRuntime{pool: pool}
	w.records = projectRecords{Store: record.NewStore(), starts: &w.architectStarts}
	const root, child = "LEGION-910", "LEGION-911"
	for _, key := range []string{root, child} {
		if _, err := pool.Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $2, 'LEGION', 'Architect start', 'admitted', 1, 'in_progress', 'A', 10)`, key, root); err != nil {
			t.Fatal(err)
		}
	}
	var revoked int
	rootFinish, err := w.orderArchitectStart(ctx, root, func(ctx context.Context) (bool, error) {
		revoked++
		_, err := pool.Exec(ctx, `select key from issues where key = $1 for update nowait`, root)
		return err == nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	unanswered := errors.New("the launcher could not confirm its stop")
	var resolved bool
	finish, err := w.orderArchitectStart(ctx, child, nil)
	if err != nil {
		t.Fatal(err)
	}
	finish(func(context.Context) error {
		if !resolved {
			return unanswered
		}
		return nil
	})
	stop := func() error {
		_, err := intake.ApplyFact(ctx, pool, "dispatch", "local-child-stop", intake.ControllerTick{},
			taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
				_, err := w.records.MarkStopped(ctx, tx, []string{root}, root)
				return err
			}),
			taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
				_, err := w.records.MarkStopped(ctx, tx, []string{child}, root)
				return err
			}))
		return err
	}
	if err := stop(); !errors.Is(err, unanswered) {
		t.Fatalf("stop with no launcher acknowledgment = %v", err)
	}
	if revoked != 1 {
		t.Fatalf("the stop revoked the pending root %d times", revoked)
	}
	rootFinish(nil)
	retry, err := w.orderArchitectStart(ctx, root, nil)
	if err != nil {
		t.Fatalf("the rolled-back stop still holds the root: %v", err)
	}
	retry(nil)
	for _, key := range []string{root, child} {
		if got := readIssue(t, pool, key).StoppedBy; got != "" {
			t.Fatalf("the failed stop committed %s on %s", got, key)
		}
	}
	if _, err := w.orderArchitectStart(ctx, child, nil); !errors.Is(err, unanswered) || !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("replacement before the earlier generation settled = %v", err)
	}
	resolved = true
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{root, child} {
		if got := readIssue(t, pool, key).StoppedBy; got != root {
			t.Fatalf("the retried stop of %s recorded %q", key, got)
		}
		if _, err := w.orderArchitectStart(ctx, key, nil); !errors.Is(err, supervise.ErrLaunchWaits) {
			t.Fatalf("start after stop of %s = %v", key, err)
		}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := w.records.ResumeStopped(ctx, tx, child)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	finish, err = w.orderArchitectStart(ctx, child, nil)
	if err != nil {
		t.Fatalf("start after the child's own resume = %v", err)
	}
	finish(nil)
}

func TestRevokedNativeSlotRefusesTheQueuedArchitectAtProcessStart(t *testing.T) {
	testFreshGrantAfterDispatchChange(t, revokeBeforeProcess)
}

func TestSlottedArchitectKeepsItsOwedStartWithAnIssueBlocker(t *testing.T) {
	testFreshGrantAfterDispatchChange(t, owedStartWithBlocker)
}

type freshGrantCase int

const (
	reopenBeforeGrant freshGrantCase = iota
	parkBeforeGrantReply
	parkBeforeProcess
	revokeBeforeProcess
	owedStartWithBlocker
)

func testFreshGrantAfterDispatchChange(t *testing.T, probe freshGrantCase) {
	t.Helper()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 1
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Changed grant dependency"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": "acme/widgets"}, nil)
	blocker := createBlockersIssue(t, board.base, cfg.Project, "An issue dependency", "", nil)
	setDispatchStatus(t, board.base, blocker, "done")
	dependencies := []string{blocker}
	atProcessGate := probe == parkBeforeProcess || probe == revokeBeforeProcess
	if atProcessGate || probe == owedStartWithBlocker {
		dependencies = nil
	}
	candidate := createBlockersIssue(t, board.base, cfg.Project, "First competing issue", "", dependencies)
	setDispatchStatus(t, board.base, candidate, "todo")
	next := createBlockersIssue(t, board.base, cfg.Project, "Next competing issue", "", nil)
	if !atProcessGate {
		setDispatchStatus(t, board.base, next, "todo")
	} else {
		setDispatchStatus(t, board.base, next, "triage")
	}
	client := typedPlanDispatchClient(t, cfg)
	before := readTypedPlan(t, client, candidate)
	rankedAfter := readTypedPlan(t, client, next)
	if !before.Admission.Eligible || !atProcessGate && (!rankedAfter.Admission.Eligible || before.Admission.Rank == nil ||
		rankedAfter.Admission.Rank == nil || *before.Admission.Rank >= *rankedAfter.Admission.Rank) {
		t.Fatalf("the candidate must be eligible and rank before the competitor: %+v and %+v", before.Admission, rankedAfter.Admission)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, board.base+"/api/v1/issues/"+candidate,
		strings.NewReader(fmt.Sprintf(`{"expected_sequence":%d,"check_admission":true}`, before.Revision)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "smoke")
	personCheck, err := scratchDispatchClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer personCheck.Body.Close()
	if personCheck.StatusCode != http.StatusForbidden {
		detail, _ := io.ReadAll(personCheck.Body)
		t.Fatalf("a person checked the daemon's admission authority: %s %s", personCheck.Status, detail)
	}
	changeIssue, change, wantAnswer := blocker, `{"status":"in_progress"}`, http.StatusConflict
	if probe == parkBeforeGrantReply {
		changeIssue, change, wantAnswer = candidate, `{"status":"backlog"}`, http.StatusOK
	}
	var checked <-chan int
	if probe == reopenBeforeGrant || probe == parkBeforeGrantReply {
		checked = interceptReturnedGrant(t, &cfg, board, candidate, changeIssue, change, probe == parkBeforeGrantReply)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	built := &built{}
	o := fakeRuntime(rt, built)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	gateResult := make(chan error, 1)
	if atProcessGate {
		apply := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
		o.supervising = func(_ *supervisor, fact func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			apply <- fact
		}
		o.dropConsumedEvent = func(fact intake.Fact) bool {
			issue, ok := fact.(intake.DispatchIssue)
			return ok && issue.Key == candidate && issue.Status == "backlog"
		}
		o.bootSupervisor = func(s *supervisor) {
			check := s.deps.CheckProcessStart
			var entered atomic.Bool
			s.deps.CheckProcessStart = func(ctx context.Context, c supervise.Claim) error {
				if c.Issue != candidate || c.Role != claim.RoleArchitect || !entered.CompareAndSwap(false, true) {
					return check(ctx, c)
				}
				beforePark := readTypedPlan(t, client, candidate)
				if beforePark.Status != "in_progress" {
					t.Errorf("at the candidate's process gate Dispatch has %s, want in_progress", beforePark.Status)
				}
				parked := probe == parkBeforeProcess
				if parked {
					setDispatchStatus(t, board.base, candidate, "backlog")
				} else {
					if err := store.Transact(ctx, built.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						_, err := record.NewStore().MarkStopped(ctx, tx, []string{candidate}, candidate)
						return err
					}); err != nil {
						t.Errorf("record the stop before the process starts: %v", err)
						return err
					}
					pay := testwait.ReceiveWithin(t, taskCutoverObservation, "the admission writer", "pay the committed stop", apply)
					if _, err := pay(ctx, "controller", "test-revoke-architect-slot", intake.ControllerTick{}); err != nil {
						t.Errorf("release the stopped issue through admission: %v", err)
						return err
					}
				}
				stillSlotted, err := store.ReadOnly(ctx, built.store.Pool(), "read the slot before launching its architect",
					func(ctx context.Context, tx pgx.Tx) (bool, error) {
						var held bool
						err := tx.QueryRow(ctx, `select exists (select 1 from slots join issues on issues.key = slots.issue
							where slots.issue = $1 and issues.status = 'in_progress')`, candidate).Scan(&held)
						return held, err
					})
				if err != nil || stillSlotted != parked {
					t.Errorf("at the final process gate, a stop in Dispatch alone leaves the local slot and a committed local stop revokes it: held=%t, remote-only=%t, err=%v",
						stillSlotted, parked, err)
				}
				err = check(ctx, c)
				gateResult <- err
				return err
			}
		}
	}
	heldStart := make(chan struct{}, 1)
	var releaseStart atomic.Bool
	if probe == owedStartWithBlocker {
		o.holdOutbox = func(row record.OutboxRow) bool {
			if releaseStart.Load() || row.Issue != candidate || row.Kind != record.OutboxKindSupervise {
				return false
			}
			var start record.SuperviseRequest
			if err := json.Unmarshal(row.Payload, &start); err != nil || start.Op != "start" || start.Role != claim.RoleArchitect {
				return false
			}
			select {
			case heldStart <- struct{}{}:
			default:
			}
			return true
		}
		o.dropConsumedEvent = func(fact intake.Fact) bool {
			issue, ok := fact.(intake.DispatchIssue)
			return ok && issue.Key == candidate && slices.Contains(issue.Blockers, blocker)
		}
	}
	startDaemon(t, cfg, o)
	if probe == owedStartWithBlocker {
		testwait.ReceiveWithin(t, taskCutoverObservation, "the slotted issue's owed architect", "hold its start until the issue has a blocker", heldStart)
		slot := func() time.Time {
			t.Helper()
			at, err := store.ReadOnly(t.Context(), built.store.Pool(), "read the owed architect's slot", func(ctx context.Context, tx pgx.Tx) (time.Time, error) {
				var at time.Time
				err := tx.QueryRow(ctx, `select admitted_at from slots where issue = $1`, candidate).Scan(&at)
				return at, err
			})
			if err != nil {
				t.Fatal(err)
			}
			return at
		}
		original := slot()
		testwait.Eventually(t, "the accepted in-progress status before the owed start", func() bool {
			current, err := client.WorkflowSnapshot(t.Context(), candidate)
			return err == nil && current.Status == "in_progress"
		})
		setDispatchStatus(t, board.base, blocker, "in_progress")
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+candidate, map[string]any{"blocked_by": []string{blocker}}, nil)
		if current := readTypedPlan(t, client, candidate); current.Status != "in_progress" || current.Admission.Eligible ||
			!slices.Contains(current.Admission.BlockedBy, blocker) {
			t.Fatalf("the held slot's active issue must be blocked from new admission: %+v", current.Admission)
		}
		releaseStart.Store(true)
		testwait.Eventually(t, "the already-admitted issue to launch its owed architect", func() bool {
			return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
				return call.Spec.Issue == candidate && call.Spec.Role == claim.RoleArchitect
			})
		})
		if at := slot(); !at.Equal(original) {
			t.Fatalf("the owed start changed its existing slot from %s to %s", original, at)
		}
		return
	}
	if atProcessGate {
		err := testwait.ReceiveWithin(t, 20*time.Second, "the first architect's final launch check", "stop after the ordinary preflight", gateResult)
		architectSpawned := func() bool {
			return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
				return call.Spec.Issue == candidate && call.Spec.Role == claim.RoleArchitect
			})
		}
		if err == nil {
			testwait.Eventually(t, "the unsafe architect spawn when the gate allows it", architectSpawned)
			t.Fatalf("the final launch check allowed a first architect for the parked issue %s", candidate)
		}
		if !errors.Is(err, supervise.ErrLaunchWaits) || architectSpawned() {
			t.Fatalf("the final launch check returned %v, want a refusal before any spawn", err)
		}
		return
	}
	answer := testwait.ReceiveWithin(t, 20*time.Second, "the issue admission check", "the original issue revision had been read", checked)
	after := readTypedPlan(t, client, candidate)
	if probe == parkBeforeGrantReply {
		if after.Revision <= before.Revision || after.Status != "backlog" || after.Admission.Eligible {
			t.Fatalf("the later stop did not park the candidate at its new revision: %+v", after)
		}
	} else if after.Revision != before.Revision+1 || after.Admission.Eligible || !slices.Contains(after.Admission.BlockedBy, blocker) {
		t.Fatalf("reopening the dependency must move the candidate one revision and block it: wanted revision %d and blocker %s, got revision %d and %+v",
			before.Revision+1, blocker, after.Revision, after.Admission)
	} else {
		onlyEligibilityMoved(t, board.base, candidate, blocker, before.Revision)
	}
	if answer != wantAnswer {
		t.Fatalf("Dispatch answered the earlier grant for revision %d with %d, want %d", before.Revision, answer, wantAnswer)
	}
	testwait.Eventually(t, "the eligible competitor to take the only slot", func() bool {
		return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Issue == next && call.Spec.Role == claim.RoleArchitect
		})
	})
	if slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Issue == candidate }) {
		t.Fatalf("the blocked candidate %s started after the admission refusal", candidate)
	}
}

type capacityRankCase int

const (
	returnBeforeFresh capacityRankCase = iota
	freshRankedHigher
	activeWinsTie
	returnEditedBeforeGrant
	returnParkedBeforeGrant
	returnParkedAfterCheck
	nativeMergerReturns
)

func testReturnedTaskCapacity(t *testing.T, rankCase capacityRankCase) {
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 3
	if rankCase != returnBeforeFresh {
		cfg.AdmissionCap = 2
	}
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Returned task capacity"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": "acme/widgets"}, nil)
	create := func(title, parent, status string) string {
		t.Helper()
		body := map[string]any{"project": cfg.Project, "title": title, "labels": []string{"legion"}}
		if parent != "" {
			body["parent"] = parent
		}
		var made scratchIssue
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", body, &made)
		setDispatchStatus(t, board.base, made.Key, status)
		return made.Key
	}
	root := create("Retained root", "", "in_progress")
	var returned, fresh string
	if rankCase == activeWinsTie {
		fresh = create("Older todo tester at equal rank", root, "todo")
		returned = create("Newer active tester at equal rank", root, "in_progress")
		conn, err := pgx.Connect(ctx, board.database)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, `update issues set rank = (select rank from issues where key = $1) where key = $2`,
			fresh, returned); err != nil {
			t.Fatalf("seed the committed tie: %v", err)
		}
	} else {
		returned = create("Returning test task", root, "in_progress")
		fresh = create("Fresh test task", root, "todo")
	}
	if rankCase == freshRankedHigher {
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+fresh,
			map[string]any{"rank": map[string]string{"before": returned}}, nil)
	}
	parked := create("Parked test task", root, "backlog")
	idle := create("No selected work", root, "in_progress")
	client := typedPlanDispatchClient(t, cfg)
	plan := func(issue string, tasks ...dispatch.WorkflowTask) {
		t.Helper()
		if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select plan for %s: %v", issue, err)
		}
	}
	at, returningRole := phase.Testing, claim.RoleTester
	for _, key := range []string{returned, fresh, parked} {
		task := dispatch.WorkflowTask{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}
		if rankCase == nativeMergerReturns && key == returned {
			at, returningRole = phase.Merging, claim.RoleMerger
			task.Role, task.Type, task.Agent = string(returningRole), "merge", "merger"
		}
		plan(key, task)
	}
	var delegates []dispatch.WorkflowTask
	for i, key := range []string{returned, fresh, parked, idle} {
		delegates = append(delegates, dispatch.WorkflowTask{ID: "child-" + string(rune('a'+i)), ChildIssue: key,
			Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)})
	}
	plan(root, delegates...)
	retained := func(key, status string, stands phase.Phase) record.Issue {
		t.Helper()
		row, err := client.IssueRow(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var parent *string
		if key != root {
			parent = &root
		}
		return record.Issue{Key: key, Project: cfg.Project, Tree: root, Parent: parent, Repo: "acme/widgets",
			GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: row.Title, Generation: 1, Phase: stands,
			Status: status, DispatchStatus: status, Rank: row.Rank, LastDispatchSeq: row.LastSeq, HandedOver: true}
	}
	before := readTypedPlan(t, client, returned)
	if !before.Admission.Eligible || !typedPlanSlot(t, before, "check").Ready {
		t.Fatalf("the returning member has no eligible ready Dispatch task: %+v", before)
	}
	if before.Parent == nil || before.Parent.Issue != root || before.Parent.TaskKey == "" {
		t.Fatalf("the returning member's canonical parent = %+v, want its binding under %s", before.Parent, root)
	}
	if before := readTypedPlan(t, client, fresh); !before.Admission.Eligible || before.Status != "todo" ||
		before.Parent == nil || before.Parent.Issue != root || before.Parent.TaskKey == "" {
		t.Fatalf("the fresh child has no current first-work grant: %+v", before)
	}
	wantLaunches := []string{returned, fresh}
	switch rankCase {
	case freshRankedHigher:
		freshRead := readTypedPlan(t, client, fresh)
		if freshRead.Admission.Rank == nil || before.Admission.Rank == nil || *freshRead.Admission.Rank >= *before.Admission.Rank {
			t.Fatalf("Dispatch ranks fresh %v and returning %v, want the fresh child committed ahead", freshRead.Admission.Rank, before.Admission.Rank)
		}
		wantLaunches = []string{fresh}
	case activeWinsTie:
		older, err := client.IssueRow(ctx, fresh)
		if err != nil {
			t.Fatal(err)
		}
		newer, err := client.IssueRow(ctx, returned)
		if err != nil {
			t.Fatal(err)
		}
		if older.Rank == "" || older.Rank != newer.Rank || !older.CreatedAt.Before(newer.CreatedAt) {
			t.Fatalf("want older todo against newer active at the same committed rank, got %+v and %+v", older, newer)
		}
		wantLaunches = []string{returned}
	case returnEditedBeforeGrant, returnParkedBeforeGrant, returnParkedAfterCheck:
		wantLaunches = []string{fresh}
	case nativeMergerReturns:
		wantLaunches = []string{returned}
	}
	if before := readTypedPlan(t, client, idle); !before.Admission.Eligible || len(before.Tasks) != 0 {
		t.Fatalf("the no-work control did not have an eligible issue with zero ready tasks: %+v", before)
	}
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{retained(root, "in_progress", phase.Admitted), retained(returned, "in_progress", at),
			retained(fresh, "todo", phase.Admitted), retained(parked, "in_progress", phase.Testing), retained(idle, "in_progress", phase.Testing)},
		slots: []string{root}, claims: []supervise.Claim{previousClaim(t, cfg, root, root, claim.RoleArchitect, supervise.StateQueued)},
	})
	previous, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(previous.Close)
	if err := store.Transact(ctx, previous.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "previously-approved-spec",
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	}); err != nil {
		t.Fatal(err)
	}
	if rankCase == nativeMergerReturns {
		if _, err := previous.Pool().Exec(ctx, `insert into task_issue_custody (issue) values ($1)`, returned); err != nil {
			t.Fatal(err)
		}
	}
	var refused <-chan int
	if rankCase == returnEditedBeforeGrant || rankCase == returnParkedBeforeGrant || rankCase == returnParkedAfterCheck {
		if _, err := previous.Pool().Exec(ctx, `
			create table tested_slot_reservations (issue text not null);
			create function observe_tested_slot_reservation() returns trigger language plpgsql as $$
			begin
				insert into tested_slot_reservations values (new.issue);
				return null;
			end $$;
			create trigger observe_tested_slot_reservation after insert on slots
				for each row execute function observe_tested_slot_reservation()`); err != nil {
			t.Fatal(err)
		}
		var edit string
		if rankCase != returnEditedBeforeGrant {
			edit = `{"status":"backlog"}`
		} else {
			edit = `{"title":"The retained issue changed before its grant"}`
		}
		refused = interceptReturnedGrant(t, &cfg, board, returned, returned, edit, rankCase == returnParkedAfterCheck)
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	built := &built{}
	o := fakeRuntime(rt, built)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	startDaemon(t, cfg, o)
	launched := func(key string) bool {
		role := claim.RoleTester
		if key == returned {
			role = returningRole
		}
		return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Issue == key && call.Spec.Role == role
		})
	}
	readSlots := func() []string {
		t.Helper()
		keys, err := store.ReadOnly(ctx, built.store.Pool(), "read slot order after the typed launches",
			func(ctx context.Context, tx pgx.Tx) ([]string, error) {
				var keys []string
				err := tx.QueryRow(ctx, `select array_agg(issue order by index) from slots`).Scan(&keys)
				return keys, err
			})
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	if refused != nil {
		want := http.StatusConflict
		if rankCase == returnParkedAfterCheck {
			want = http.StatusOK
		}
		select {
		case got := <-refused:
			if got != want {
				t.Fatalf("Dispatch answered the grant revision check with %d, want %d", got, want)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("the retained grant did not reach the authoritative Dispatch revision check; current slot holders %v", readSlots())
		}
	}
	for _, key := range wantLaunches {
		if !testwait.Holds(25*time.Second, 25*time.Millisecond, func() bool { return launched(key) }) {
			current := readTypedPlan(t, client, key)
			adapter := workflowRuntime{pool: built.store.Pool(), bootStore: built.store}
			ready, readyErr := adapter.taskWorkNeedsSlot(ctx, current)
			stored, err := store.ReadOnly(ctx, built.store.Pool(), "read the issue missing its typed launch",
				func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
					return record.NewStore().Issue(ctx, tx, key)
				})
			t.Fatalf("%s did not launch. Dispatch status=%s revision=%d admission=%+v parent=%+v slots=%+v. "+
				"Readiness=%t (%v). Local issue=%+v (%v)", key, current.Status, current.Revision, current.Admission,
				current.Parent, current.Tasks, ready, readyErr, stored, err)
		}
	}
	indexes := readSlots()
	if want := append([]string{root}, wantLaunches...); !slices.Equal(indexes, want) {
		t.Fatalf("slot holders in order = %v, want %v", indexes, want)
	}
	if launched(parked) || launched(idle) || !slices.Contains(wantLaunches, returned) && launched(returned) ||
		!slices.Contains(wantLaunches, fresh) && launched(fresh) {
		t.Fatal("a parked issue, issue without ready work, or issue waiting behind a higher ranked grant launched its worker")
	}
	if refused != nil {
		// Count inserts that committed even when a later stop removed the slot.
		reservations, err := store.ReadOnly(ctx, built.store.Pool(), "read committed test reservations",
			func(ctx context.Context, tx pgx.Tx) ([2]int, error) {
				var counts [2]int
				err := tx.QueryRow(ctx, `select count(*) filter (where issue = $1),
					count(*) filter (where issue = $2) from tested_slot_reservations`, returned, fresh).
					Scan(&counts[0], &counts[1])
				return counts, err
			})
		if err != nil {
			t.Fatal(err)
		}
		returningReservations, freshReservations := reservations[0], reservations[1]
		t.Logf("committed slot reservations after the race: returning %d, fresh %d", returningReservations, freshReservations)
		if freshReservations != 1 || rankCase != returnParkedAfterCheck && returningReservations != 0 {
			t.Fatalf("unexpected slot reservations: returning %d, fresh %d", returningReservations, freshReservations)
		}
		if got := readTypedPlan(t, client, returned); len(got.Attempts) != 0 {
			t.Fatalf("the superseded grant wrote a Dispatch task attempt: %+v", got.Attempts)
		}
	}
	for _, key := range wantLaunches {
		view := readTypedPlan(t, client, key)
		slot := typedPlanSlot(t, view, "check")
		if slot.Attempt == "" || len(view.Attempts) != 1 {
			t.Fatalf("%s after promotion has attempts %+v, want one Dispatch attempt for its tester", key, view.Attempts)
		}
	}
}

func onlyEligibilityMoved(t *testing.T, baseURL, issue, blocker string, revision int64) {
	t.Helper()
	var events []scratchEvent
	dispatchCall(t, baseURL, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil, &events)
	moved := slices.DeleteFunc(events, func(event scratchEvent) bool { return event.Seq != revision+1 })
	var eligibility struct {
		Key           string   `json:"key"`
		Eligible      *bool    `json:"eligible"`
		UnmetBlockers []string `json:"unmet_blockers"`
	}
	if len(moved) != 1 || moved[0].Seq != revision+1 || moved[0].Type != "issue.eligibility_changed" ||
		json.Unmarshal(moved[0].Payload, &eligibility) != nil || eligibility.Key != issue ||
		eligibility.Eligible == nil || *eligibility.Eligible || !slices.Equal(eligibility.UnmetBlockers, []string{blocker}) {
		t.Fatalf("the events of %s at revision %d = %+v, want one issue.eligibility_changed naming %s as its one unmet blocker",
			issue, revision+1, moved, blocker)
	}
}

func interceptReturnedGrant(t *testing.T, cfg *config.Config, board *scratchDispatch, issue, changeKey, edit string, afterCheck bool) <-chan int {
	t.Helper()
	results := make(chan int, 1)
	endpoint, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(endpoint)
	path := "/api/v1/issues/" + issue
	var intercepted atomic.Bool
	changeIssue := func(ctx context.Context) error {
		change, err := http.NewRequestWithContext(ctx, http.MethodPatch, board.base+"/api/v1/issues/"+changeKey, strings.NewReader(edit))
		if err != nil {
			return err
		}
		change.Header.Set("Content-Type", "application/json")
		change.Header.Set("X-Dispatch-User", "smoke")
		edited, err := scratchDispatchClient.Do(change)
		if err != nil {
			return err
		}
		defer edited.Body.Close()
		if edited.StatusCode != http.StatusOK {
			detail, _ := io.ReadAll(edited.Body)
			return fmt.Errorf("the intervening issue change returned %s: %s", edited.Status, detail)
		}
		return nil
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.Header.Get("X-Test-Observe-Grant") == "1" {
			if afterCheck {
				if err := changeIssue(response.Request.Context()); err != nil {
					return err
				}
			}
			results <- response.StatusCode
		}
		return nil
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPatch && request.URL.Path == path && intercepted.CompareAndSwap(false, true) {
			if !afterCheck {
				if err := changeIssue(request.Context()); err != nil {
					t.Errorf("write the intervening issue change: %v", err)
					http.Error(w, "could not write issue change", http.StatusInternalServerError)
					return
				}
			}
			request.Header.Set("X-Test-Observe-Grant", "1")
		}
		proxy.ServeHTTP(w, request)
	}))
	t.Cleanup(front.Close)
	board.acceptProofsAt(front.URL)
	cfg.DispatchURL = front.URL
	return results
}

func runTaskWaitCapacity(t *testing.T, terminalStatus string, missingDeadline bool) {
	t.Helper()
	retained := terminalStatus == ""
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 1
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := newNoticeListener()
	type sentWait struct {
		request listenerwire.SendRequest
		at      time.Time
	}
	sent := make(chan sentWait, 8)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sent <- sentWait{request: message, at: time.Now()}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		listener.ServeHTTP(w, r)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL

	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Task wait capacity"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": "acme/widgets"}, nil)
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "Run independent checks", "labels": []string{"legion"}}, &issue)

	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(origin)
	toOrigin := proxy.Director
	proxy.Director = func(req *http.Request) {
		toOrigin(req)
		req.Header.Del("Accept-Encoding")
	}
	ready := make(chan dispatch.WorkflowTaskSlot, 1)
	resume := make(chan struct{})
	resumeRead := sync.OnceFunc(func() { close(resume) })
	var held atomic.Bool
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.Request.Method != http.MethodGet || res.Request.URL.Path != "/api/v2/issues/"+issue.Key+"/workflow" ||
			res.StatusCode != http.StatusOK || held.Load() {
			return nil
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return err
		}
		res.Body = io.NopCloser(bytes.NewReader(body))
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(body, &snapshot); err != nil {
			return err
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID == "c" && slot.Ready && slot.Attempt == "" && held.CompareAndSwap(false, true) {
				ready <- slot
				select {
				case <-resume:
				case <-res.Request.Context().Done():
					return res.Request.Context().Err()
				}
				break
			}
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	defer resumeRead()
	board.acceptProofsAt(front.URL)

	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.DispatchURL = front.URL
	var tasks []dispatch.WorkflowTask
	for _, id := range []string{"a", "b", "c", "prerequisite"} {
		task := dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id, Needs: []string{}, Merges: new(false)}
		if id == "c" {
			task.Needs = []string{"prerequisite"}
		}
		if id == "prerequisite" {
			task.Role, task.Type, task.Agent = "planner", "planning", "planner"
		}
		tasks = append(tasks, task)
	}
	if _, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatal(err)
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	built := &built{}
	o := fakeRuntime(rt, built)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	o.supervising = func(_ *supervisor, facts func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		apply = facts
	}
	d := startDaemon(t, cfg, o)
	setDispatchStatus(t, board.base, issue.Key, "todo")
	var generation uint64
	var standing string
	testwait.Eventually(t, "the issue to receive its only admission slot", func() bool {
		err := store.TransactWith(ctx, built.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				select i.generation, i.phase from issues i join slots s on s.issue = i.key
				where i.key = $1 and not exists (
					select 1 from slots other join issues j on j.key = other.issue
					where j.project = i.project and other.issue <> i.key
				)`, issue.Key).Scan(&generation, &standing)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
	t.Logf("initial admission = [%s], phase = %s", issue.Key, standing)
	type admissionSlot struct {
		index    int
		admitted time.Time
		writer   string
	}
	readSlot := func() (admissionSlot, error) {
		return store.ReadOnly(ctx, built.store.Pool(), "read the task-wait slot", func(ctx context.Context, tx pgx.Tx) (admissionSlot, error) {
			var slot admissionSlot
			err := tx.QueryRow(ctx, `select index, admitted_at, xmin::text from slots where issue = $1`,
				issue.Key).Scan(&slot.index, &slot.admitted, &slot.writer)
			return slot, err
		})
	}
	original, err := readSlot()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("initial slot row = index %d, admitted %s, transaction %s", original.index, original.admitted.Format(time.RFC3339Nano), original.writer)
	var competitor scratchIssue
	var blocker scratchIssue
	if terminalStatus == "backlog" {
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": cfg.Project, "title": "An unfinished ordinary issue dependency"}, &blocker)
		setDispatchStatus(t, board.base, blocker.Key, "in_progress")
	}
	if !retained {
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": cfg.Project, "title": "Compete for the only slot", "labels": []string{"legion"}}, &competitor)
		setDispatchStatus(t, board.base, competitor.Key, "todo")
		view := readTypedPlan(t, client, competitor.Key)
		if view.Status != "todo" || !view.Admission.Eligible {
			t.Fatalf("the competing issue is not eligible for the slot: %+v", view.Admission)
		}
	}

	slotOf := func(id string) dispatch.WorkflowTaskSlot {
		t.Helper()
		snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID == id {
				return slot
			}
		}
		t.Fatalf("Dispatch workflow for %s has no task %s", issue.Key, id)
		return dispatch.WorkflowTaskSlot{}
	}
	type worker struct {
		request api.WaitRequest
		launch  store.SavedTaskLaunch
		shim    *shim
		prompt  shimwire.Prompt
	}
	startWork := func(id string) worker {
		t.Helper()
		var saved store.SavedTaskLaunch
		testwait.Eventually(t, "the daemon to start task "+id, func() bool {
			slot := slotOf(id)
			if slot.Attempt == "" {
				return false
			}
			launch, found, err := built.store.LatestTaskLaunch(ctx, issue.Key, slot.Key, slot.Attempt)
			if err != nil {
				t.Fatal(err)
			}
			if !found || launch.ProcessGeneration == 0 {
				return false
			}
			saved = launch
			return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == saved.Claim })
		})
		token := saved.Claim
		launch := lastLaunch(t, rt, token)
		sh := dialShim(t, built.address, launch.BootToken)
		session, secret := registerLaunch(t, d, launch)
		status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation,
		}, false)
		if status != http.StatusNoContent {
			t.Fatalf("ready %s = %d %s", token, status, body)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "the working claim of tester "+id, func() bool {
			worker, found, err := built.store.ReadClaim(ctx, token)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.State == supervise.StateWorking
		})
		t.Logf("task %s has working claim %s, Dispatch attempt %s, delivery %s", id, token, slotOf(id).Attempt, prompt.DeliveryID)
		saved.Session = session
		return worker{launch: saved, shim: sh, prompt: prompt, request: api.WaitRequest{ClaimToken: token, SessionID: session, Secret: secret,
			WaitingOn: "the check result", WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}}
	}
	a, b := startWork("a"), startWork("b")
	request := a.request
	if c := slotOf("c"); c.Ready || c.Attempt != "" {
		t.Fatalf("task c before its prerequisite report: ready %t, attempt %s", c.Ready, c.Attempt)
	}
	wrong := request
	wrong.SessionID += "-wrong"
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/wait", wrong, false); status != claim.SameAgentRefusal.Status {
		t.Fatalf("another session can declare the wait: %d %s", status, body)
	}
	prerequisite := startWork("prerequisite")
	saved := prerequisite.launch
	receipt, err := client.SubmitRunReport(ctx, issue.Key, saved.Attempt, report.Submission{
		Launch: saved.Launch, BindingID: saved.BindingID, Session: saved.Session,
		Facts: report.Facts{Summary: "Recorded the prerequisite for tester C.", Body: `{"note":"The prerequisite is complete."}`},
	})
	if err != nil || !receipt.ForLaunch(issue.Key, saved.Attempt, saved.Launch, saved.Session) {
		t.Fatalf("report the prerequisite: receipt %+v, error %v", receipt, err)
	}
	prerequisite.shim.send(shimwire.AgentEnd{})
	prerequisite.shim.send(shimwire.PromptResult{ID: prerequisite.prompt.ID, AgentInvoked: true})
	c := testwait.ReceiveWithin(t, taskCutoverObservation, "the real workflow snapshot with C ready", "hold the response before the daemon can take C", ready)

	bClaim, found, err := built.store.ReadClaim(ctx, b.request.ClaimToken)
	if err != nil || !found || bClaim.State != supervise.StateWorking {
		t.Fatalf("while C is ready, B claim = %s, found %t, error %v", bClaim.State, found, err)
	}
	t.Logf("B remains working on attempt %s while C is ready at revision %d with no attempt", b.launch.Attempt, c.ReadinessRevision)
	var status int
	var body []byte
	var waitID string
	deadline := time.Now().UTC().Truncate(time.Second).Add(30 * time.Second)
	request.WakeAt = deadline.Format(time.RFC3339)
	if retained {
		declareRetainedWait(t, built.store.Pool(), apply, issue.Key, generation, request)
	} else {
		status, body = d.request(http.MethodPost, "/legion/v1/claims/wait", request, false)
		if status == http.StatusOK {
			var declared api.WaitResponse
			if err := json.Unmarshal(body, &declared); err != nil || declared.Wait == nil || declared.Wait.TaskAttempt != a.launch.Attempt ||
				declared.Wait.TaskLaunch != a.launch.Launch {
				t.Fatalf("wait response must name A's exact current launch: %s, error %v", body, err)
			}
			snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool {
				return wait.ID == declared.Wait.ID && wait.Task == a.launch.Task && wait.Attempt == a.launch.Attempt &&
					wait.Launch == a.launch.Launch && wait.Session == a.launch.Session && wait.Current
			}) {
				t.Fatalf("Dispatch did not record A's exact task wait %s in the current workflow", declared.Wait.ID)
			}
			waitID = declared.Wait.ID
			if !declared.Wait.WakeAt.Equal(deadline) {
				t.Fatalf("the returned wait deadline %s differs from %s", declared.Wait.WakeAt, deadline)
			}
			a.shim.send(shimwire.AgentEnd{})
			a.shim.send(shimwire.PromptResult{ID: a.prompt.ID, AgentInvoked: true})
		}
	}
	if !retained && status == http.StatusOK && os.Getenv("LEGION_TEST_TASK_WAIT_SLOT_REPLACEMENT_CONTROL") == "1" {
		records := record.NewStore()
		if err := store.TransactScoped(ctx, built.store.Pool(), "plant a release and regrant of the identical slot", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := records.ReleaseSlotForWait(ctx, tx, issue.Key, time.Now()); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: original.index, AdmittedAt: original.admitted}); err != nil {
				return err
			}
			return records.ClearReleasedForWait(ctx, tx, issue.Key)
		}); err != nil {
			t.Fatal(err)
		}
	}
	after, readErr := readSlot()
	if errors.Is(readErr, pgx.ErrNoRows) {
		marked, err := store.ReadOnly(ctx, built.store.Pool(), "read the release for the retained wait", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var marked bool
			err := tx.QueryRow(ctx, `select released_for_wait_at is not null from issues where key = $1`, issue.Key).Scan(&marked)
			return marked, err
		})
		t.Fatalf("the real admission store released slot %d while B worked and C was ready; released_for_wait_at set = %t, read error = %v", original.index, marked, err)
	}
	if readErr != nil || after != original {
		t.Fatalf("slot changed during the wait request: before %+v, after %+v, read error %v", original, after, readErr)
	}
	resumeRead()
	third := startWork("c")
	after, readErr = readSlot()
	if readErr != nil || after != original {
		t.Fatalf("slot changed across C's start: before %+v, after %+v, read error %v", original, after, readErr)
	}
	t.Logf("C started under the original slot %d from transaction %s", after.index, after.writer)
	if retained {
		checkRetainedWaitNews(t, d, built.store.Pool(), issue.Key, cfg.Project, a.request)
		return
	}
	if status != http.StatusOK {
		t.Fatalf("declare the current task's actual wait: got %d %s, want 200", status, body)
	}
	finishWork := func(worker worker) {
		t.Helper()
		saved := worker.launch
		receipt, err := client.SubmitRunReport(ctx, issue.Key, saved.Attempt, report.Submission{
			Launch: saved.Launch, BindingID: saved.BindingID, Session: saved.Session,
			Facts: report.Facts{Summary: "The independent check's work is complete.", Verdict: "pass", Body: `{}`},
		})
		if err != nil || !receipt.ForLaunch(issue.Key, saved.Attempt, saved.Launch, saved.Session) {
			t.Fatalf("record the bound tester report: receipt %+v, error %v", receipt, err)
		}
		worker.shim.send(shimwire.AgentEnd{})
		worker.shim.send(shimwire.PromptResult{ID: worker.prompt.ID, AgentInvoked: true})
	}
	finishWork(b)
	if held, err := readSlot(); err != nil || held != original {
		t.Fatalf("ending B while C is working changed the slot from %+v to %+v (%v)", original, held, err)
	}
	finishWork(third)
	slotOfCompetitor := func() bool {
		t.Helper()
		slotted, err := store.ReadOnly(ctx, built.store.Pool(), "read the competing issue's admission",
			func(ctx context.Context, tx pgx.Tx) (bool, error) {
				var slotted bool
				err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, competitor.Key).Scan(&slotted)
				return slotted, err
			})
		if err != nil {
			t.Fatal(err)
		}
		return slotted
	}
	assertWaitKeepsSlot := func(when string) {
		t.Helper()
		if held, err := readSlot(); err != nil || held != original || slotOfCompetitor() {
			t.Fatalf("%s: waiting issue has slot %+v (%v), competitor has slot %t, want the original slot %+v held through the wait",
				when, held, err, slotOfCompetitor(), original)
		}
	}
	assertWaitKeepsSlot("after all other current tasks reported")
	for _, id := range []string{"b", "c"} {
		if slot := slotOf(id); slot.Ready || slot.LaunchReady {
			t.Fatalf("the idle issue still has due work for %s: %+v", id, slot)
		}
	}
	t.Logf("the admitted issue kept slot %d after B and C reported", original.index)

	type wakeRow struct {
		id int64
		at time.Time
	}
	readWake := func() wakeRow {
		t.Helper()
		row, err := store.ReadOnly(ctx, built.store.Pool(), "read the original task wait deadline", func(ctx context.Context, tx pgx.Tx) (wakeRow, error) {
			var row wakeRow
			err := tx.QueryRow(ctx, `select id, next_at from outbox where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`,
				issue.Key, waitID).Scan(&row.id, &row.at)
			return row, err
		})
		if err != nil || !row.at.Equal(deadline) {
			t.Fatalf("deadline outbox row %+v, error %v, want the original %s", row, err, deadline)
		}
		return row
	}
	beforeRestart := readWake()
	if !time.Now().Before(deadline) {
		t.Fatal("the deadline arrived before the daemon could be restarted")
	}
	d.stop()
	if blocker.Key != "" {
		stopped, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stopped.Close)
		tag, err := stopped.Pool().Exec(ctx, `update issues set phase = $2 where key = $1 and phase = $3`,
			issue.Key, phase.Testing, phase.Admitted)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("retain the earlier testing phase beside the native wait: updated %d issues, error %v", tag.RowsAffected(), err)
		}
		if missingDeadline {
			if err := store.Transact(ctx, stopped.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				// Recreate the crash boundary after the remote wait committed and before this local transaction.
				tag, err := tx.Exec(ctx, `delete from outbox where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, issue.Key, waitID)
				if err != nil || tag.RowsAffected() != 1 {
					return fmt.Errorf("remove the test's persisted deadline: deleted %d rows, error %v", tag.RowsAffected(), err)
				}
				tag, err = tx.Exec(ctx, `delete from processed_events where source = 'task-wait-deadline' and event_id = $1`, waitID)
				if err != nil || tag.RowsAffected() != 1 {
					return fmt.Errorf("remove the test's persisted deadline identity: deleted %d rows, error %v", tag.RowsAffected(), err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"blocked_by": []string{blocker.Key}}, nil)
		view := readTypedPlan(t, client, issue.Key)
		if !slices.Contains(view.Admission.BlockedBy, blocker.Key) ||
			!slices.ContainsFunc(view.TaskWaits(), func(wait report.TaskWait) bool {
				return wait.ID == waitID && wait.EndedAt == nil && wait.Attempt == a.launch.Attempt && wait.Launch == a.launch.Launch
			}) {
			t.Fatalf("cold boot requires both the exact unended native wait %s and Dispatch blocker %s, got %+v and %+v",
				waitID, blocker.Key, view.TaskWaits(), view.Admission)
		}
	}
	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	if !missingDeadline {
		if afterRestart := readWake(); afterRestart.id != beforeRestart.id {
			t.Fatalf("restart changed the original deadline row from %d to %d", beforeRestart.id, afterRestart.id)
		}
	}
	assertWaitKeepsSlot("after restarting the daemon during the wait")
	if blocker.Key != "" {
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"blocked_by": []string{}}, nil)
	}
	select {
	case message := <-sent:
		t.Fatalf("a deadline message arrived before the retry window: %+v", message)
	default:
	}
	message := testwait.ReceiveWithin(t, time.Until(deadline)+taskCutoverObservation, "the original task deadline delivery", "the daemon restarted while the wait stood", sent)
	if message.at.Before(deadline) || message.request.TargetSession != a.launch.Session ||
		!strings.Contains(message.request.Message, waitID) || message.request.Handoff == nil || *message.request.Handoff || message.request.IdempotencyKey == "" {
		t.Fatalf("deadline message changed time, session, identity or delivery mode: %+v, want deadline %s and wait %s", message, deadline, waitID)
	}
	testwait.Eventually(t, "Dispatch to settle the same task wait", func() bool {
		snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(snapshot.TaskWaits(), func(wait report.TaskWait) bool {
			return wait.ID == waitID && wait.EndedAt != nil && !wait.Current
		})
	})
	assertWaitKeepsSlot("after the current task's wait ended")
	select {
	case duplicate := <-sent:
		t.Fatalf("the deadline was delivered again: %+v", duplicate)
	default:
	}
	setDispatchStatus(t, board.base, issue.Key, terminalStatus)
	testwait.Eventually(t, "the issue moving to "+terminalStatus+" to release capacity to the competing issue", func() bool {
		_, err := readSlot()
		return errors.Is(err, pgx.ErrNoRows) && slotOfCompetitor() && slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Issue == competitor.Key && call.Spec.Role == claim.RoleArchitect
		})
	})
	t.Logf("daemon restart preserved the admitted issue's slot and delivered deadline %s to %s", waitID, a.launch.Session)
}

func declareRetainedWait(t *testing.T, pool *store.Pool, apply func(context.Context, string, string, intake.Fact) (intake.Result, error),
	issue string, generation uint64, request api.WaitRequest,
) {
	t.Helper()
	ctx := t.Context()
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const legacyTask = "a"
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	var run record.Run
	err := store.TransactScoped(ctx, pool, "seed the retained wait's positional run", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: "retained-plan", Source: record.PlanSourceDefault,
			GivenBy: request.ClaimToken, GivenAt: now}
		tasks := []record.PlanTask{{Issue: issue, Generation: generation, Task: legacyTask, PlanVersion: 1,
			BlockText: "Retained tester A.", State: record.TaskRunning, Place: place}}
		steps := []record.PlanStep{{Issue: issue, Generation: generation, Task: legacyTask, Position: 1, Role: "tester", Type: "testing"}}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps,
			map[string]record.RunEntry{legacyTask: {Entry: 1, Task: "Retained tester A."}},
			map[string]claim.Token{legacyTask: request.ClaimToken}); err != nil {
			return err
		}
		var found bool
		var err error
		run, found, err = records.RunOfClaim(ctx, tx, issue, generation, request.ClaimToken)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen {
			return errors.New("the retained tester has no open positional run")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := apply(ctx, "api", "wait-declared:retained-a", intake.WaitDeclared{
		Run: run.Ref, Claim: request.ClaimToken, Session: request.SessionID, ID: "retained-a",
		WaitingOn: request.WaitingOn, WakeAt: now.Add(time.Hour), At: now, TakenEntry: run.Entry.Entry,
	})
	if err != nil || result.Refusal != nil || result.Wait == nil {
		t.Fatalf("declare the retained positional wait: result %+v, error %v", result, err)
	}
	t.Logf("the legacy wait writer recorded %s on retained run %v while the current B/C workflow was unchanged", result.Wait.Wait.ID, run.Ref)
	if _, err := apply(ctx, "daemon", "task-wait-capacity:retained-pass", intake.ControllerTick{}); err != nil {
		t.Fatalf("run the admission pass with the retained wait standing: %v", err)
	}
}

func checkRetainedWaitNews(t *testing.T, d *daemon, pool *store.Pool, issue, project string, worker api.WaitRequest) {
	t.Helper()
	request := api.WaitNewsRequest{ClaimToken: worker.ClaimToken, SessionID: worker.SessionID, Secret: worker.Secret, WaitID: "retained-a"}
	ask := func() bool {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/claims/wait-news", request, false)
		var answer api.WaitNewsResponse
		if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK {
			t.Fatalf("wait news for %s = %d %s, error %v", request.WaitID, status, body, err)
		}
		return answer.Ended
	}
	if ask() {
		t.Fatal("an exact native worker ended a positional wait with no matching Dispatch wait or import record")
	}
	if err := store.TransactScoped(t.Context(), pool, "stage the exact retained wait for import", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
			select s.issue, $2, gen_random_uuid(), s.generation, '[]'::jsonb,
			       jsonb_build_object('runs', jsonb_build_array(to_jsonb(s))), now()
			from step_starts s
			where s.issue = $1 and s.claim = $3 and s.declared_wait->>'id' = $4 and not (s.declared_wait ? 'endedAt')`,
			issue, project, worker.ClaimToken, request.WaitID)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("the original wait was not still standing when its retained import was recorded")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !ask() {
		t.Fatal("the same worker could not end the exact positional wait backed by its retained import")
	}
	t.Log("wait news left the unproved positional wait open and ended it once its exact retained import stood")
}

func TestAParkedQueuedRootAdoptsItsLiveParentBeforeItsOldLingerExpires(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 4
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.Linger = time.Hour
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Parked root adoption"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": "acme/widgets"}, nil)
	parent := createBlockersIssue(t, board.base, cfg.Project, "The destination tree", "", nil)
	blocker := createUnhandedIssue(t, board.base, cfg.Project, "The unfinished blocker")
	child := createBlockersIssue(t, board.base, cfg.Project, "The queued root", "", []string{blocker})
	client := typedPlanDispatchClient(t, cfg)
	setPlan := func(issue string, tasks ...dispatch.WorkflowTask) {
		t.Helper()
		if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select the task plan of %s: %v", issue, err)
		}
	}
	move := func(status string) scratchEvent {
		t.Helper()
		var row scratchIssue
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": status}, &row)
		var events []scratchEvent
		dispatchCall(t, board.base, http.MethodGet, "/api/v1/issues/"+child+"/events", nil, &events)
		for _, event := range events {
			if row.Status == status && event.ID > 0 && event.Seq == row.LastSeq && event.Type == "issue.updated" &&
				event.status() == status && event.Actor.Kind == "user" {
				return event
			}
		}
		t.Fatalf("Dispatch recorded no person's move of %s to %s at revision %d", child, status, row.LastSeq)
		return scratchEvent{}
	}
	check := dispatch.WorkflowTask{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}
	firstTodo := move("todo")
	setPlan(child, check)
	view := readTypedPlan(t, client, child)
	if view.Plan == nil || view.PositionalPlan() || view.Parent != nil || view.Status != "todo" || len(view.Attempts) != 0 ||
		view.Admission.Eligible || !slices.Equal(view.Admission.BlockedBy, []string{blocker}) {
		t.Fatalf("initial task workflow of %s = %+v, want a blocked standalone todo", child, view)
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	rig := &built{}
	opts := fakeRuntime(rt, rig)
	opts.githubAPI, opts.workflowTokens = github, &workflowTokenRecorder{}
	opts.outboxSweep = 100 * time.Millisecond
	var heldLingerID, cleanupID atomic.Int64
	opts.holdOutbox = func(row record.OutboxRow) bool {
		if row.ID == heldLingerID.Load() {
			return true
		}
		if row.Kind != record.OutboxKindWorkspaceRemove && row.Kind != record.OutboxKindSupervise {
			return false
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Errorf("decode cleanup candidate %d for %s: %v", row.ID, row.Issue, err)
			return false
		}
		var tree string
		switch request := payload.(type) {
		case record.WorkspaceRemove:
			tree = request.Tree
		case record.SuperviseRequest:
			if request.Op != "tree_close" {
				return false
			}
			tree = request.Tree
		}
		if row.Issue == child || row.Issue == parent || tree == child || tree == parent {
			cleanupID.Store(row.ID)
		}
		return false
	}
	d := startDaemon(t, cfg, opts)
	pool, records := rig.store.Pool(), record.NewStore()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	read := func(issue string) *record.Issue {
		t.Helper()
		row, err := store.ReadOnly(ctx, pool, "read the daemon's issue record", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return records.Issue(ctx, tx, issue)
		})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	waitChild := func(what string, matches func(*record.Issue) bool) *record.Issue {
		t.Helper()
		var row *record.Issue
		defer func() {
			if t.Failed() {
				t.Logf("last record of %s while waiting for %s: %+v", child, what, row)
			}
		}()
		testwait.Eventually(t, what, func() bool {
			row = read(child)
			return row != nil && matches(row)
		})
		return row
	}
	applied := func(source, id string) bool {
		t.Helper()
		taken, err := intake.Applied(ctx, pool, source, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		return taken[id]
	}
	assertNoOwnTree := func() {
		t.Helper()
		found, err := store.ReadOnly(ctx, pool, "read whether the queued issue opened a tree or took a slot", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			_, lifecycle, err := records.TreeLifecycle(ctx, tx, project, child)
			if err != nil || lifecycle {
				return lifecycle, err
			}
			var slotted bool
			err = tx.QueryRow(ctx, `select exists(select 1 from slots where issue = $1)`, child).Scan(&slotted)
			return slotted, err
		})
		if err != nil || found {
			t.Fatalf("the queued root %s opened a tree or took a slot: %t, %v", child, found, err)
		}
	}
	parentLive := func() bool {
		t.Helper()
		open, err := store.ReadOnly(ctx, pool, "read the destination tree lifecycle", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			lifecycle, found, err := records.TreeLifecycle(ctx, tx, project, parent)
			return found && lifecycle.OpenUnderWorkflow() && !lifecycle.CleanupStarted, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return open
	}
	queued := waitChild("the initial todo to be recorded as a queued root", func(row *record.Issue) bool {
		return row.Tree == child && row.Parent == nil && row.Status == "todo" && row.Phase == phase.Admitted &&
			row.LastDispatchSeq >= firstTodo.Seq
	})
	if queued.Generation != 1 {
		t.Fatalf("queued root %s is at generation %d, want generation 1 before parking", child, queued.Generation)
	}
	assertNoOwnTree()

	park := move("backlog")
	parked := waitChild("the issue worker to apply the committed backlog", func(row *record.Issue) bool {
		return row.Status == "backlog" && row.DispatchStatus == "backlog" && row.Tree == child && row.Parent == nil &&
			row.Phase == phase.Done && row.StoppedBy == child && row.StopSeq == park.Seq && row.Lingers() &&
			applied("dispatch", park.factID())
	})
	if parked.Generation != queued.Generation {
		t.Fatalf("parking %s changed generation from %d to %d", child, queued.Generation, parked.Generation)
	}
	assertNoOwnTree()
	var lingerID int64
	var oldLinger record.LingerClose
	var due time.Time
	if _, err := store.ReadOnly(ctx, pool, "read the original linger row", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		err := tx.QueryRow(ctx, `select id, payload, next_at from outbox where issue = $1 and kind = 'linger_close'`, child).
			Scan(&lingerID, &oldLinger, &due)
		return struct{}{}, err
	}); err != nil {
		t.Fatalf("read the linger expiry queued for %s: %v", child, err)
	}
	if oldLinger.Generation != parked.Generation || oldLinger.RetrosEnded != nil || !due.Equal(*parked.LingerUntil) {
		t.Fatalf("linger row %d for %s = %+v due at %v, want generation %d and deadline %v",
			lingerID, child, oldLinger, due, parked.Generation, *parked.LingerUntil)
	}
	heldLingerID.Store(lingerID)

	dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": parent}, nil)
	setPlan(parent, check, dispatch.WorkflowTask{ID: "delegate", ChildIssue: child,
		Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)})
	setDispatchStatus(t, board.base, parent, "todo")
	testwait.Eventually(t, "the destination parent to open a live tree", parentLive)
	view = readTypedPlan(t, client, child)
	if view.Plan == nil || view.PositionalPlan() || view.Parent == nil || view.Parent.Issue != parent || view.Parent.TaskKey == "" ||
		view.Status != "backlog" {
		t.Fatalf("reparented task workflow of %s = %+v, want backlog under the live parent %s", child, view, parent)
	}

	d.stop()
	rebindHeldPorts(t, &cfg)
	startDaemon(t, cfg, opts)
	pool = rig.store.Pool()
	if afterBoot := read(child); afterBoot == nil || afterBoot.Tree != child || afterBoot.Status != "backlog" ||
		afterBoot.StoppedBy != child || afterBoot.StopSeq != park.Seq || afterBoot.Generation != parked.Generation ||
		!afterBoot.Lingers() || !afterBoot.LingerUntil.Equal(due) {
		t.Fatalf("parked root after restart = %+v, want its recorded park and deadline from %+v", afterBoot, parked)
	}
	testwait.Eventually(t, "the destination parent to be live after restart", parentLive)

	todo := move("todo")
	adopted := waitChild("the issue worker to resume the root and admission to adopt it", func(row *record.Issue) bool {
		return row.Tree == parent && row.Parent != nil && *row.Parent == parent &&
			row.LastDispatchSeq >= todo.Seq && row.Status == "todo" && row.DispatchStatus == "todo" && row.StoppedBy == "" &&
			!row.Lingers() && applied("dispatch", todo.factID())
	})
	if adopted.Generation != 3 || adopted.Phase != phase.Admitted {
		t.Fatalf("adopted issue %s is %s at generation %d, want admitted at generation 3", child, adopted.Phase, adopted.Generation)
	}
	assertNoOwnTree()

	expiryID := workflow.LingerEventID(child, oldLinger.Generation)
	if applied("outbox", expiryID) {
		t.Fatalf("linger expiry %s was applied before row %d was released", expiryID, lingerID)
	}
	heldLingerID.Store(0)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update outbox set next_at = now() where id = $1 and issue = $2 and kind = 'linger_close'`, lingerID, child)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("changed %d rows, want 1", tag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatalf("make the original linger row %d due: %v", lingerID, err)
	}
	testwait.Eventually(t, fmt.Sprintf("the lifecycle worker to retire linger row %d", lingerID), func() bool {
		present, err := store.ReadOnly(ctx, pool, "read the exact linger row", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var present bool
			err := tx.QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, lingerID).Scan(&present)
			return present, err
		})
		if err != nil {
			t.Fatalf("read whether linger row %d remains: %v", lingerID, err)
		}
		return !present
	})
	if !applied("outbox", expiryID) {
		t.Fatalf("linger row %d retired without applying expiry %s", lingerID, expiryID)
	}
	cleanup, err := store.ReadOnly(ctx, pool, "read cleanup queued for the former root or its new tree", func(ctx context.Context, tx pgx.Tx) (int, error) {
		var count int
		err := tx.QueryRow(ctx, `select count(*) from outbox where (issue in ($1, $2) or payload->>'tree' in ($1, $2))
			and (kind = 'workspace_remove' or (kind = 'supervise' and payload->>'op' = 'tree_close'))`, child, parent).Scan(&count)
		return count, err
	})
	if seen := cleanupID.Load(); err != nil || cleanup != 0 || seen != 0 {
		t.Fatalf("the old linger expiry queued a tree close or workspace removal: %d pending, last seen row %d, error %v", cleanup, seen, err)
	}
	if after := read(child); after == nil || after.Tree != adopted.Tree || after.Parent == nil || *after.Parent != parent ||
		after.Generation != adopted.Generation || after.LastDispatchSeq != adopted.LastDispatchSeq || after.Phase != adopted.Phase ||
		after.Status != adopted.Status || after.DispatchStatus != adopted.DispatchStatus || after.Lingers() || after.StoppedBy != "" || !parentLive() {
		t.Fatalf("the old linger expiry changed custody: before %+v, after %+v", adopted, after)
	}
}
