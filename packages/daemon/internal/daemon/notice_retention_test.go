package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
)

func TestAMissingNoticeRouteRetainsLegacyNoticeAndStatusRows(t *testing.T) {
	t.Parallel()
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_TEST_HOOKS=1"}})
	createScratchDispatchIssue(t, scratch.base)
	database, err := pgxpool.New(context.Background(), scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	fixture := retentionFixture{
		scratch:  scratch,
		pool:     isolatedOutboxPool(t),
		database: database,
		signed:   signedScratchDaemonTransport(t, "LEGION", nil),
	}
	for _, fault := range []string{"keyed_handler_refusal", "router_no_route", "render_failure", "decoder_metadata"} {
		t.Run(fault, func(t *testing.T) {
			for _, kind := range []string{"notice", "status"} {
				t.Run(kind, func(t *testing.T) {
					run := fixture.scenario(t, kind, fault == "decoder_metadata" && kind == "notice")
					switch fault {
					case "keyed_handler_refusal":
						run.refuseNotice(true)
						t.Cleanup(func() { run.refuseNotice(false) })
					case "router_no_route", "render_failure", "decoder_metadata":
						run.transport.setFault(fault)
					}
					run.start()
					run.retained(1)
					run.unchangedContent()
					run.status("in_progress")
					run.laterPending()
					wantStatus, wantCode := http.StatusForbidden, "ACTOR_SESSION_MISMATCH"
					switch fault {
					case "router_no_route":
						wantStatus, wantCode = http.StatusNotFound, "NO_ROUTE"
					case "render_failure":
						wantStatus, wantCode = http.StatusInternalServerError, "NOTICE_RENDER_FAILED"
					case "decoder_metadata":
						wantStatus, wantCode = http.StatusBadRequest, "NOTICE_ARTIFACT_REFUSAL_INVALID"
					}
					calls := run.transport.forMarker(run.row.marker())
					run.answer(calls, 0, wantStatus, wantCode, "")
					if fault == "router_no_route" && !dispatch.NoRoute(&dispatch.Error{Status: calls[0].status, Code: calls[0].code, Message: calls[0].message}) {
						t.Fatalf("the real router answered %d %s %q, want genuine no-route", calls[0].status, calls[0].code, calls[0].message)
					}
					var saved retentionRequestKey
					if fault == "keyed_handler_refusal" {
						saved = run.requestKey(http.StatusForbidden)
						run.refuseNotice(false)
					} else {
						run.noKey()
					}
					run.independentWork()
					afterIndependent := run.content()
					switch fault {
					case "keyed_handler_refusal":
						run.retry()
						run.retained(2)
						wantStatus := "in_progress"
						if kind == "notice" {
							wantStatus = "testing"
						}
						run.status(wantStatus)
						run.laterPending()
						calls = run.transport.forMarker(run.row.marker())
						run.answer(calls, 1, http.StatusForbidden, "ACTOR_SESSION_MISMATCH", "?1")
						if got := run.content(); got != afterIndependent {
							t.Fatalf("replayed refusal wrote content/events/recipients: before=%+v after=%+v", afterIndependent, got)
						}
						if again := run.requestKey(http.StatusForbidden); again != saved {
							t.Fatalf("replay changed the stored refusal: before=%+v after=%+v", saved, again)
						}
						run.expireKey()
						if old := run.requestKey(http.StatusForbidden); !old.created.Before(time.Now().Add(-24*time.Hour)) || old.digest != saved.digest {
							t.Fatalf("aged key = %+v, want the original digest older than 24 hours", old)
						}
					default:
						run.transport.setFault("")
					}
					run.retry()
					run.finished(true)
					calls = run.transport.forMarker(run.row.marker())
					last := 1
					if fault == "keyed_handler_refusal" {
						last = 2
					}
					run.answer(calls, last, http.StatusCreated, "", "")
					if len(calls) != last+1 {
						t.Fatalf("notice HTTP attempts = %d, want %d", len(calls), last+1)
					}
					for _, call := range calls {
						if call.original != calls[0].original {
							t.Fatal("retry changed the original request bytes")
						}
						if fault == "keyed_handler_refusal" && call.sent != calls[0].sent {
							t.Fatal("the keyed-handler replay changed request bytes")
						}
					}
					run.requestKey(http.StatusCreated)
					if fault == "decoder_metadata" {
						var first, repaired map[string]json.RawMessage
						if err := json.Unmarshal([]byte(calls[0].sent), &first); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal([]byte(calls[1].sent), &repaired); err != nil {
							t.Fatal(err)
						}
						if bytes.Equal(first["artifact_refusal"], repaired["artifact_refusal"]) {
							t.Fatal("the decoder repair changed no metadata")
						}
						delete(first, "artifact_refusal")
						delete(repaired, "artifact_refusal")
						firstBase, err := json.Marshal(first)
						if err != nil {
							t.Fatal(err)
						}
						repairedBase, err := json.Marshal(repaired)
						if err != nil {
							t.Fatal(err)
						}
						if !bytes.Equal(firstBase, repairedBase) {
							t.Fatal("the decoder fault changed something other than metadata")
						}
					}
				})
			}
		})
	}
	t.Run("invalid_local_metadata", func(t *testing.T) {
		for _, row := range []struct{ name, code string }{
			{"invalid_token", "INVALID-TOKEN"},
			{"code_129", strings.Repeat("A", 129)},
		} {
			t.Run(row.name, func(t *testing.T) {
				run := fixture.scenario(t, "notice", true)
				run.client.setArtifactCode(row.code)
				run.start()
				run.retained(1)
				run.unchangedContent()
				run.noKey()
				run.status("in_progress")
				if calls := run.client.noticeCalls(run.row.marker()); len(calls) != 0 {
					t.Fatalf("invalid local metadata sent %d notice requests, want zero", len(calls))
				}
				run.independentWork()
				run.client.setArtifactCode("CAP_EXCEEDED")
				run.retry()
				run.finished(true)
				calls := run.transport.forMarker(run.row.marker())
				run.answer(calls, 0, http.StatusCreated, "", "")
				if len(calls) != 1 {
					t.Fatalf("repaired local metadata sent %d requests, want one", len(calls))
				}
				var sent struct {
					Refusal dispatchbody.ArtifactRefusal `json:"artifact_refusal"`
				}
				if err := json.Unmarshal([]byte(calls[0].sent), &sent); err != nil || sent.Refusal.Status != 400 || sent.Refusal.Code != "CAP_EXCEEDED" {
					t.Fatalf("repaired metadata = %+v (%v), want the complete valid annotation facts", sent.Refusal, err)
				}
			})
		}
	})
	t.Run("decoder_before_key_direct", func(t *testing.T) {
		for _, kind := range []string{"notice", "status"} {
			t.Run(kind, func(t *testing.T) {
				run := fixture.scenario(t, kind, false)
				run.annotation = true
				run.directMetadata("INVALID-TOKEN", http.StatusBadRequest, "NOTICE_ARTIFACT_REFUSAL_INVALID")
				run.unchangedContent()
				run.noKey()
				run.status("in_progress")
				run.row.unchanged(t, fixture.pool)
				run.laterPending()
				run.directMetadata("CAP_EXCEEDED", http.StatusCreated, "")
				run.requestKey(http.StatusCreated)
				run.start()
				run.finished(false)
				if calls := run.client.noticeCalls(run.row.marker()); len(calls) != 0 {
					t.Fatalf("marker recovery posted the original row %d more times, want none", len(calls))
				}
			})
		}
	})
	t.Run("handler_404_is_not_no_route", func(t *testing.T) {
		for _, kind := range []string{"notice", "status"} {
			t.Run(kind, func(t *testing.T) {
				run := fixture.scenario(t, kind, false)
				run.transport.setFault("handler_404")
				run.start()
				testwait.Eventually(t, "the missing-issue request to receive its answer", func() bool {
					return len(run.transport.forMarker(run.row.marker())) != 0
				})
				calls := run.transport.forMarker(run.row.marker())
				run.answer(calls, 0, http.StatusNotFound, "ISSUE_NOT_FOUND", "")
				testwait.Eventually(t, "the handler refusal to finish the original row", func() bool {
					return !run.exists(run.row.id)
				})
				if kind == "status" {
					testwait.Eventually(t, "the unchanged permanent reason refusal to allow the statuses", func() bool {
						return !run.exists(run.later.id)
					})
					run.status("testing")
				}
				calls = run.transport.forMarker(run.row.marker())
				refusal := &dispatch.Error{Status: calls[0].status, Code: calls[0].code, Message: calls[0].message}
				if dispatch.NoRoute(refusal) {
					t.Fatalf("a real handler's missing issue was classified as no-route: %v", refusal)
				}
				if _, permanent := dispatch.PermanentRefusal(refusal); !permanent {
					t.Fatalf("the handler's 404 stopped being a shared permanent refusal: %v", refusal)
				}
				var comments int
				if err := fixture.database.QueryRow(context.Background(), "select count(*) from comments where issue_key = $1", run.issue).Scan(&comments); err != nil || comments != 0 {
					t.Fatalf("handler-refused comments = %d (%v), want zero", comments, err)
				}
			})
		}
	})
	t.Run("key_used_by_an_ordinary_comment", func(t *testing.T) {
		for _, kind := range []string{"notice", "status"} {
			t.Run(kind, func(t *testing.T) {
				run := fixture.scenario(t, kind, false)
				if err := run.client.PostComment(context.Background(), run.issue, "An ordinary comment under the row's key.", run.row.key()); err != nil {
					t.Fatal(err)
				}
				run.before = run.content()
				run.start()
				run.retained(1)
				run.unchangedContent()
				run.status("in_progress")
				run.laterPending()
				run.answer(run.transport.forMarker(run.row.marker()), 0, http.StatusUnprocessableEntity, dispatch.IdempotencyKeyReused, "")
				run.expireKey()
				run.retry()
				run.finished(false)
				run.repeatedOnce()
				run.requestKey(http.StatusCreated)
			})
		}
	})
	t.Run("set_back_fence", func(t *testing.T) {
		run := fixture.scenario(t, "set_back", false)
		run.transport.setFault("router_no_route")
		run.start()
		run.retained(1)
		run.unchangedContent()
		run.noKey()
		run.status("in_progress")
		calls := run.transport.forMarker(run.row.marker())
		run.answer(calls, 0, http.StatusNotFound, "NO_ROUTE", "")
		run.body = strings.TrimSuffix(calls[0].body, "\n\n"+run.row.marker())
		run.escaped = run.body
		run.transport.setFault("")
		run.retry()
		run.finished(false)
		run.repeatedOnce()
	})
}

type retentionFixture struct {
	scratch  *scratchDispatch
	pool     *store.Pool
	database *pgxpool.Pool
	signed   http.RoundTripper
}

type retentionRow struct {
	id      int64
	issue   string
	kind    record.OutboxKind
	payload string
	created time.Time
}

func (row retentionRow) marker() string {
	return "<!-- legion-outbox:" + strconv.FormatInt(row.id, 10) + " -->"
}

func (row retentionRow) key() string {
	return "legion-LEGION-outbox-" + strconv.FormatInt(row.id, 10)
}

func (row retentionRow) unchanged(t *testing.T, pool *store.Pool) {
	t.Helper()
	var got retentionRow
	if err := pool.QueryRow(context.Background(), "select id, issue, kind, payload::text, created_at from outbox where id = $1", row.id).
		Scan(&got.id, &got.issue, &got.kind, &got.payload, &got.created); err != nil {
		t.Fatalf("original legacy row %d was lost: %v", row.id, err)
	}
	if got != row {
		t.Fatalf("retained row %d changed its ID, issue, kind, raw payload or creation time", row.id)
	}
}

type retentionRun struct {
	t                          *testing.T
	fixture                    *retentionFixture
	issue, kind, body, escaped string
	annotation                 bool
	clock                      *heldClock
	row, later                 retentionRow
	rows                       []retentionRow
	transport                  *retentionTransport
	client                     *retentionDispatch
	publisher                  *outboxPublisher
	runner                     *outbox
	before                     retentionContent
	eventFloor                 int64
	stop                       func()
}

func (fixture *retentionFixture) scenario(t *testing.T, kind string, artifact bool) *retentionRun {
	t.Helper()
	var issue struct {
		Key string `json:"key"`
	}
	dispatchCall(t, fixture.scratch.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": t.Name()}, &issue)
	setDispatchStatus(t, fixture.scratch.base, issue.Key, "in_progress")
	if _, err := fixture.database.Exec(context.Background(), "update projects set gated_steps = '{}' where key = 'LEGION'"); err != nil {
		t.Fatal(err)
	}
	run := &retentionRun{
		t: t, fixture: fixture, issue: issue.Key, kind: kind, clock: microClock(),
		body:       "Legacy raw intent: " + strings.Repeat("dispatch://role/a ", 1750) + "end.",
		escaped:    "Legacy raw intent: " + strings.Repeat(`dispatch\://role/a `, 1750) + "end.",
		annotation: artifact,
		publisher:  &outboxPublisher{},
	}
	payload := map[string]any{"body": run.body}
	rowKind := record.OutboxKindDispatchMessage
	switch {
	case kind == "status":
		payload = map[string]any{"kind": "ordinary", "status": "needs_review", "observedStatus": "in_progress", "reason": run.body}
		rowKind = record.OutboxKindDispatchStatus
	case kind == "set_back":
		reading, err := dispatch.New(fixture.scratch.base, api.DaemonAPIVersion(), fixture.signed).IssueRow(context.Background(), run.issue)
		if err != nil {
			t.Fatal(err)
		}
		payload = map[string]any{"kind": "reassert", "status": "in_progress", "observedStatus": "testing", "observedSeq": reading.LastSeq}
		rowKind = record.OutboxKindDispatchStatus
	case artifact:
		payload["artifact"] = map[string]string{"name": "legacy-full-list", "content": "The original supplementary list."}
	}
	run.row = run.seed(run.issue, rowKind, payload)
	if kind == "status" {
		run.later = run.seed(run.issue, record.OutboxKindDispatchStatus,
			map[string]string{"kind": "ordinary", "status": "testing", "observedStatus": "needs_review"})
	}
	run.transport = &retentionTransport{
		t: t, base: fixture.signed, key: run.row.key(), marker: run.row.marker(),
		missingIssue: dispatch.BearerTransport(fixture.scratch.token, nil),
	}
	run.client = &retentionDispatch{
		Client: dispatch.New(fixture.scratch.base, api.DaemonAPIVersion(), run.transport),
		issue:  run.issue, artifactCode: "CAP_EXCEEDED",
	}
	run.runner = &outbox{
		dispatchProject: "LEGION", pool: fixture.pool, records: record.NewStore(), dispatch: run.client,
		notices: run.publisher, log: quietLogger(), now: run.clock.Now, coreNow: run.clock.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
	}
	run.before = run.content()
	if err := fixture.database.QueryRow(context.Background(), "select coalesce(max(id), 0) from events where issue_key = $1", run.issue).Scan(&run.eventFloor); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if run.stop != nil {
			run.stop()
		}
		if _, err := fixture.pool.Exec(context.Background(), "delete from outbox where issue = $1", run.issue); err != nil {
			t.Errorf("remove this subcase's rows: %v", err)
		}
	})
	return run
}

func (run *retentionRun) seed(issue string, kind record.OutboxKind, payload any) retentionRow {
	run.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		run.t.Fatal(err)
	}
	row := retentionRow{issue: issue, kind: kind}
	if err := run.fixture.pool.QueryRow(context.Background(), `
		insert into outbox(issue, kind, payload, created_at, attempts, next_at, last_error)
		values($1, $2, $3::jsonb, $4, 0, $4, '')
		returning id, payload::text, created_at`, issue, string(kind), raw, run.clock.Now()).
		Scan(&row.id, &row.payload, &row.created); err != nil {
		run.t.Fatal(err)
	}
	run.rows = append(run.rows, row)
	return row
}

func (run *retentionRun) start() {
	run.t.Helper()
	run.stop = runLanes(run.t, run.runner, run.clock)
}

func (run *retentionRun) exists(id int64) bool {
	run.t.Helper()
	var exists bool
	if err := run.fixture.pool.QueryRow(context.Background(), "select exists(select from outbox where id = $1)", id).Scan(&exists); err != nil {
		run.t.Fatal(err)
	}
	return exists
}

func (run *retentionRun) retained(attempts int) {
	run.t.Helper()
	testwait.Eventually(run.t, "the original row to retain a settled failed attempt", func() bool {
		run.row.unchanged(run.t, run.fixture.pool)
		state := rowStateOf(run.t, run.fixture.pool, run.row.id)
		return state.attempts == attempts && state.leaseUntil == nil && state.nextAt.After(run.clock.Now())
	})
}

func (run *retentionRun) laterPending() {
	run.t.Helper()
	if run.kind != "status" || run.later.id == 0 {
		return
	}
	run.later.unchanged(run.t, run.fixture.pool)
	if state := rowStateOf(run.t, run.fixture.pool, run.later.id); state.attempts != 0 || state.leaseUntil != nil {
		run.t.Fatalf("later same-issue status was attempted before the original reason: %+v", state)
	}
}

func (run *retentionRun) laneIdle() bool {
	run.runner.mu.Lock()
	defer run.runner.mu.Unlock()
	lane, ok := run.runner.lanes[record.LaneKey{Issue: run.issue, Lane: record.LaneBoard}]
	return ok && lane.waiting
}

func (run *retentionRun) retry() {
	run.t.Helper()
	state := rowStateOf(run.t, run.fixture.pool, run.row.id)
	delay := state.nextAt.Sub(run.clock.Now())
	testwait.Eventually(run.t, "the idle lane to hold its retry timer", func() bool {
		live, _ := run.clock.armed(delay)
		return run.laneIdle() && live > 0
	})
	run.clock.advance(delay)
	if fired := run.clock.fire(delay); fired == 0 {
		run.t.Fatal("the ordinary retry timer did not fire")
	}
}

func (run *retentionRun) status(want string) {
	run.t.Helper()
	var got string
	if err := run.fixture.database.QueryRow(context.Background(), "select status from issues where key = $1", run.issue).Scan(&got); err != nil || got != want {
		run.t.Fatalf("receiver status = %q (%v), want %s", got, err, want)
	}
}

type retentionContent struct {
	comments, messages, events, recipients int
}

func (run *retentionRun) content() retentionContent {
	run.t.Helper()
	var got retentionContent
	if err := run.fixture.database.QueryRow(context.Background(), `
		select (select count(*) from comments where issue_key = $1),
		       (select count(*) from messages where issue_key = $1),
		       (select count(*) from events where issue_key = $1),
		       (select count(*) from comment_mentions m join comments c on c.id = m.comment_id where c.issue_key = $1)
		       + (select count(*) from comment_deliveries d join comments c on c.id = d.comment_id where c.issue_key = $1)
		       + (select count(*) from item_person_mentions p join comments c on c.id = p.comment_id where c.issue_key = $1)`,
		run.issue).Scan(&got.comments, &got.messages, &got.events, &got.recipients); err != nil {
		run.t.Fatal(err)
	}
	return got
}

func (run *retentionRun) unchangedContent() {
	run.t.Helper()
	if got := run.content(); got != run.before {
		run.t.Fatalf("refusal changed receiver content/event/recipient rows: before=%+v after=%+v", run.before, got)
	}
}

func (run *retentionRun) noKey() {
	run.t.Helper()
	var count int
	if err := run.fixture.database.QueryRow(context.Background(),
		"select count(*) from request_keys where idempotency_key = $1", run.row.key()).Scan(&count); err != nil || count != 0 {
		run.t.Fatalf("original request key has %d rows (%v), want no claim or cached answer", count, err)
	}
}

type retentionRequestKey struct {
	login, digest, path string
	status              int
	created             time.Time
}

func (run *retentionRun) requestKey(wantStatus int) retentionRequestKey {
	run.t.Helper()
	var got retentionRequestKey
	if err := run.fixture.database.QueryRow(context.Background(), `
		select login, request_digest, path, status, created_at from request_keys
		where login = $1 and idempotency_key = $2`, scratchBrokerOperator, run.row.key()).
		Scan(&got.login, &got.digest, &got.path, &got.status, &got.created); err != nil {
		run.t.Fatalf("read the original receiver key: %v", err)
	}
	if got.status != wantStatus || got.path != "/api/v2/issues/"+run.issue+"/notice-comments" {
		run.t.Fatalf("original receiver key = %+v, want status %d on the notice route", got, wantStatus)
	}
	return got
}

func (run *retentionRun) expireKey() {
	run.t.Helper()
	aged, err := run.fixture.database.Exec(context.Background(),
		"update request_keys set created_at = created_at - interval '25 hours' where login = $1 and idempotency_key = $2",
		scratchBrokerOperator, run.row.key())
	if err != nil || aged.RowsAffected() != 1 {
		run.t.Fatalf("age only the original key: %d rows, %v; want one", aged.RowsAffected(), err)
	}
}

func (run *retentionRun) repeatedOnce() {
	run.t.Helper()
	calls := run.transport.forMarker(run.row.marker())
	run.answer(calls, 1, http.StatusCreated, "", "")
	if len(calls) != 2 || calls[1].original != calls[0].original {
		run.t.Fatalf("the row sent %d requests, want the refused one and one repeat of its bytes", len(calls))
	}
}

func (run *retentionRun) refuseNotice(refuse bool) {
	run.t.Helper()
	dispatchCall(run.t, run.fixture.scratch.base, http.MethodPost, "/api/v1/writes/_test/slow",
		map[string]any{"method": "POST", "path": "/api/v2/issues/" + run.issue + "/notice-comments", "delay_ms": 0, "refuse_notice": refuse}, nil)
}

func (run *retentionRun) independentWork() {
	run.t.Helper()
	notice := run.seed(run.issue, record.OutboxKindDispatchMessage, map[string]string{"body": "Independent due notice."})
	role := run.seed(run.issue, record.OutboxKindRoleMessage, map[string]string{"role": "retention-role", "body": "Independent due role work."})
	publication := run.seed(run.issue, record.OutboxKindGatedStepsPublish,
		map[string]any{"project": "LEGION", "steps": []string{"criteria", "spec"}})
	var statuses []retentionRow
	if run.kind == "notice" {
		statuses = append(statuses, run.seed(run.issue, record.OutboxKindDispatchStatus,
			map[string]string{"kind": "ordinary", "status": "needs_review", "observedStatus": "in_progress"}))
		run.later = run.seed(run.issue, record.OutboxKindDispatchStatus,
			map[string]string{"kind": "ordinary", "status": "testing", "observedStatus": "needs_review"})
		statuses = append(statuses, run.later)
	}
	run.runner.wake(run.issue, record.OutboxKindDispatchMessage)
	testwait.Eventually(run.t, "same-issue notice, role and publication work to finish beside the retained row", func() bool {
		if run.exists(notice.id) || run.exists(role.id) || run.exists(publication.id) {
			return false
		}
		for _, row := range statuses {
			if run.exists(row.id) {
				return false
			}
		}
		return true
	})
	run.row.unchanged(run.t, run.fixture.pool)
	if run.kind == "status" {
		run.status("in_progress")
		run.laterPending()
	} else {
		run.status("testing")
	}
	var body string
	if err := run.fixture.database.QueryRow(context.Background(), "select body from comments where issue_key = $1", run.issue).Scan(&body); err != nil ||
		body != "Independent due notice.\n\n"+notice.marker() {
		run.t.Fatalf("independently due comment = %q (%v), want its complete marked body", body, err)
	}
	published := run.publisher.publishes()
	if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+"retention-role" ||
		published[0].message != "Independent due role work." || published[0].key != record.OutboxPublishKey(role.id, role.created) {
		run.t.Fatalf("independently due role publications = %+v, want its one original keyed publication", published)
	}
	var steps []string
	if err := run.fixture.database.QueryRow(context.Background(), "select gated_steps from projects where key = 'LEGION'").Scan(&steps); err != nil ||
		!slices.Equal(steps, []string{"criteria", "spec"}) {
		run.t.Fatalf("receiver's independently published steps = %q (%v)", steps, err)
	}
}

func (run *retentionRun) finished(companions bool) {
	run.t.Helper()
	testwait.Eventually(run.t, "the original IDs and later statuses to settle", func() bool {
		for _, row := range run.rows {
			if run.exists(row.id) {
				return false
			}
		}
		return true
	})
	wantStatus := "in_progress"
	if run.kind == "status" || companions {
		wantStatus = "testing"
	}
	run.status(wantStatus)
	want := run.escaped
	if run.annotation {
		want += "\n\nDispatch refused the full list that this comment links, with status 400 and code CAP_EXCEEDED."
	}
	want += "\n\n" + run.row.marker()
	var commentID, body string
	if err := run.fixture.database.QueryRow(context.Background(),
		"select id::text, body from comments where issue_key = $1 and position($2 in body) > 0", run.issue, run.row.marker()).
		Scan(&commentID, &body); err != nil {
		run.t.Fatalf("find the original row's stored comment: %v", err)
	}
	if body != want || strings.Count(body, run.row.marker()) != 1 {
		run.t.Fatalf("row %d did not preserve the complete independent source and its one original marker", run.row.id)
	}
	var comments, events int
	if err := run.fixture.database.QueryRow(context.Background(), `
		select (select count(*) from comments where issue_key = $1 and position($2 in body) > 0),
		       (select count(*) from events where issue_key = $1 and type = 'comment.created' and payload->>'id' = $3)`,
		run.issue, run.row.marker(), commentID).Scan(&comments, &events); err != nil || comments != 1 || events != 1 {
		run.t.Fatalf("original marker comments=%d created events=%d (%v), want one of each", comments, events, err)
	}
	if got := run.content(); got.recipients != 0 || got.messages != 0 {
		run.t.Fatalf("final receiver recipient/message writes = %+v, want neither", got)
	}
	for _, call := range run.client.noticeCalls(run.row.marker()) {
		if call.key != run.row.key() || call.body != run.body+"\n\n"+run.row.marker() {
			run.t.Fatalf("retry changed the original key or raw marker-bearing body: key=%q", call.key)
		}
	}
	if wantStatus == "testing" {
		var statuses []string
		if err := run.fixture.database.QueryRow(context.Background(), `
			select coalesce(array_agg(payload->>'status' order by seq), '{}')
			from events where issue_key = $1 and id > $2 and type = 'issue.updated' and payload->'changed' ? 'status'`,
			run.issue, run.eventFloor).Scan(&statuses); err != nil || !slices.Equal(statuses, []string{"needs_review", "testing"}) {
			run.t.Fatalf("status events = %q (%v), want needs_review then testing exactly once", statuses, err)
		}
	}
	run.stop()
}

func (run *retentionRun) answer(calls []retentionHTTPCall, index, status int, code, replay string) {
	run.t.Helper()
	if len(calls) <= index {
		run.t.Fatalf("notice HTTP attempts = %d, want attempt %d", len(calls), index+1)
	}
	call := calls[index]
	if call.status != status || call.code != code || call.replay != replay || call.key != run.row.key() {
		run.t.Fatalf("notice attempt %d = status %d code %s replay %q key %q, want %d %s replay %q original key",
			index+1, call.status, call.code, call.replay, call.key, status, code, replay)
	}
	if status == http.StatusCreated && call.echo != run.row.key() {
		run.t.Fatalf("successful receiver answer echoed %q, want the original key", call.echo)
	}
}

func (run *retentionRun) directMetadata(code string, status int, refusal string) {
	run.t.Helper()
	raw, err := json.Marshal(map[string]any{
		"body":             run.body + "\n\n" + run.row.marker(),
		"actor":            map[string]string{"kind": "session", "id": "legion-daemon:LEGION"},
		"artifact_refusal": map[string]any{"status": 400, "code": code},
	})
	if err != nil {
		run.t.Fatal(err)
	}
	ctx, cancel := replyContext(run.t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		run.fixture.scratch.base+"/api/v2/issues/"+run.issue+"/notice-comments", bytes.NewReader(raw))
	if err != nil {
		run.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", run.row.key())
	response, err := (&http.Client{Transport: run.fixture.signed}).Do(request)
	if err != nil {
		run.t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			run.t.Errorf("close direct metadata response: %v", err)
		}
	}()
	answer, err := io.ReadAll(response.Body)
	var decoded struct {
		Code string `json:"code"`
	}
	if err != nil {
		run.t.Fatal(err)
	}
	if err := json.Unmarshal(answer, &decoded); err != nil {
		run.t.Fatalf("decode direct receiver answer: %v", err)
	}
	if response.StatusCode != status || decoded.Code != refusal || response.Header.Get("Idempotency-Replayed") != "" {
		run.t.Fatalf("direct metadata request answered %d %s replay=%q, want %d %s without replay",
			response.StatusCode, decoded.Code, response.Header.Get("Idempotency-Replayed"), status, refusal)
	}
	if status == http.StatusCreated && response.Header.Get("Idempotency-Key") != run.row.key() {
		run.t.Fatal("the direct repaired request did not succeed under the original row key")
	}
}

type retentionNoticeCall struct{ body, key string }

type retentionDispatch struct {
	dispatch.Client
	mu                  sync.Mutex
	issue, artifactCode string
	calls               []retentionNoticeCall
}

func (client *retentionDispatch) setArtifactCode(code string) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.artifactCode = code
}

func (client *retentionDispatch) Artifacts(ctx context.Context, issue string) ([]dispatch.Artifact, error) {
	client.mu.Lock()
	code, target := client.artifactCode, client.issue
	client.mu.Unlock()
	if issue == target {
		return nil, &dispatch.Error{Status: http.StatusBadRequest, Code: code, Message: "the supplementary artifact list was refused"}
	}
	return client.Client.Artifacts(ctx, issue)
}

func (client *retentionDispatch) PostNoticeComment(ctx context.Context, issue, body, key string, refusal *dispatchbody.ArtifactRefusal) error {
	client.mu.Lock()
	client.calls = append(client.calls, retentionNoticeCall{body: body, key: key})
	client.mu.Unlock()
	return client.Client.PostNoticeComment(ctx, issue, body, key, refusal)
}

func (client *retentionDispatch) noticeCalls(marker string) []retentionNoticeCall {
	client.mu.Lock()
	defer client.mu.Unlock()
	var calls []retentionNoticeCall
	for _, call := range client.calls {
		if strings.Contains(call.body, marker) {
			calls = append(calls, call)
		}
	}
	return calls
}

type retentionHTTPCall struct {
	key, body, original, sent, code, message, replay, echo string
	status                                                 int
}

type retentionTransport struct {
	t            *testing.T
	base         http.RoundTripper
	missingIssue http.RoundTripper
	key          string
	marker       string
	mu           sync.Mutex
	fault        string
	calls        []retentionHTTPCall
}

func (transport *retentionTransport) setFault(fault string) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	transport.fault = fault
}

func (transport *retentionTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || !strings.HasSuffix(request.URL.Path, "/notice-comments") {
		return transport.base.RoundTrip(request)
	}
	raw, err := io.ReadAll(request.Body)
	closeErr := request.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	var input struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return nil, fmt.Errorf("decode outgoing notice request: %w", err)
	}
	transport.mu.Lock()
	fault := transport.fault
	transport.mu.Unlock()
	sent := raw
	target := strings.Contains(input.Body, transport.marker)
	if target && request.Header.Get("Idempotency-Key") != transport.key {
		transport.t.Errorf("original row's outgoing notice request used Idempotency-Key %q, want %q",
			request.Header.Get("Idempotency-Key"), transport.key)
	}
	if target && fault == "decoder_metadata" {
		if bytes.Contains(raw, []byte(`"artifact_refusal":`)) {
			sent = bytes.Replace(raw, []byte(`"code":"CAP_EXCEEDED"`), []byte(`"code":"INVALID-TOKEN"`), 1)
		} else {
			sent = append(bytes.Clone(raw[:len(raw)-1]), []byte(`,"artifact_refusal":{"status":400,"code":"INVALID-TOKEN"}}`)...)
		}
		if bytes.Equal(sent, raw) {
			return nil, errors.New("the decoder metadata fault changed no metadata")
		}
	}
	cloned := request.Clone(request.Context())
	cloned.Body = io.NopCloser(bytes.NewReader(sent))
	cloned.ContentLength = int64(len(sent))
	cloned.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(sent)), nil }
	if target {
		switch fault {
		case "router_no_route":
			cloned.URL.Path += "-not-served"
		case "handler_404":
			parts := strings.Split(cloned.URL.Path, "/")
			parts[4], parts[5] = "LEGION-999999", "comments"
			cloned.URL.Path = strings.Join(parts, "/")
		}
	}
	next := transport.base
	if target && fault == "handler_404" {
		next = transport.missingIssue
	}
	var response *http.Response
	if target && fault == "render_failure" {
		response = &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {request.Header.Get("Idempotency-Key")}},
			Body:       io.NopCloser(strings.NewReader(`{"code":"NOTICE_RENDER_FAILED","error":"the generated source holds a delivering party"}`)),
			Request:    cloned,
		}
	} else if response, err = next.RoundTrip(cloned); err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(response.Body)
	closeErr = response.Body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	response.Body = io.NopCloser(bytes.NewReader(answer))
	var decoded struct {
		Code    string `json:"code"`
		Message string `json:"error"`
	}
	if err := json.Unmarshal(answer, &decoded); err != nil {
		return nil, fmt.Errorf("decode actual notice receiver answer: %w", err)
	}
	transport.mu.Lock()
	transport.calls = append(transport.calls, retentionHTTPCall{
		key: request.Header.Get("Idempotency-Key"), body: input.Body, original: string(raw), sent: string(sent),
		status: response.StatusCode, code: decoded.Code, message: decoded.Message,
		replay: response.Header.Get("Idempotency-Replayed"), echo: response.Header.Get("Idempotency-Key"),
	})
	transport.mu.Unlock()
	return response, nil
}

func (transport *retentionTransport) forMarker(marker string) []retentionHTTPCall {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var calls []retentionHTTPCall
	for _, call := range transport.calls {
		if strings.Contains(call.body, marker) {
			calls = append(calls, call)
		}
	}
	return calls
}
