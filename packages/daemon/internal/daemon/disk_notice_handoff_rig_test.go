package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type unheardListener struct {
	mu        sync.Mutex
	holders   map[string][2]string
	refusals  map[string]error
	delivered []outboxPublish
}

func (l *unheardListener) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	return "", l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)})
}

func (l *unheardListener) PublishKept(_ context.Context, topic, message string, payload any, key string) (bool, string, error) {
	return false, "", l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
}

func (l *unheardListener) answer(published outboxPublish) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refusals[published.topic]; err != nil {
		return err
	}
	l.delivered = append(l.delivered, published)
	return nil
}

func (l *unheardListener) RoleHolder(_ context.Context, role string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	holder := l.holders[role]
	return holder[0], holder[1], nil
}

func (l *unheardListener) refuse(topic string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusals[topic] = err
}

func (l *unheardListener) taken(topic string, kind record.NoticeKind) []record.Notice {
	l.mu.Lock()
	defer l.mu.Unlock()
	var notices []record.Notice
	for _, published := range l.delivered {
		if notice, ok := published.payload.(record.Notice); ok && published.topic == topic && notice.Kind == kind {
			notices = append(notices, notice)
		}
	}
	return notices
}

func unheardNoHolder(topic string) error {
	return fmt.Errorf("publish notice to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", topic, notify.ErrNoHolder)
}

type unheardOptions struct {
	lingers bool
}

type unheardRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	records    record.Store
	listener   *unheardListener
	dispatch   *postingDispatch
	topic      *pubsubStandin
	logged     bytes.Buffer
	runner     *outbox
	clock      time.Time
	messageIDs []int64
	alertIDs   []int64
}

func newUnheardRig(t *testing.T, opts unheardOptions) *unheardRig {
	t.Helper()
	r := &unheardRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		listener: &unheardListener{holders: map[string][2]string{legionController: {"ses_controller", notify.StateLive}}, refusals: map[string]error{}},
		dispatch: &postingDispatch{t: t}, topic: &pubsubStandin{}, clock: time.Now().UTC().Truncate(time.Microsecond)}
	noticeTree(t, r.pool, r.records, opts.lingers)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", "ses_controller")
	r.runner = &outbox{log: slog.New(slog.NewJSONHandler(&r.logged, nil)), pool: r.pool, dispatchProject: "LEGION",
		records: r.records, notices: r.listener, dispatch: r.dispatch, project: "legion", now: func() time.Time { return r.clock },
		alerts: alertRouteTo(t, &r.logged, r.topic)}
	r.withClaims(nil)
	return r
}

func (r *unheardRig) withClaims(claims []supervise.Claim) {
	r.t.Helper()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	for _, c := range claims {
		c.Project, c.Generation, c.SessionFile = "legion", 1, "/sessions/"+c.Session+".jsonl"
		if _, _, err := createPinnedForTest(r.t, sup, r.ctx, c); err != nil {
			r.t.Fatalf("create %s: %v", c.Token, err)
		}
	}
	r.runner.supervisor = sup
}

func (r *unheardRig) architectOf(issue string, state supervise.ClaimState) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(r.t, issue, claim.RoleArchitect), Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect,
		State: state, Session: "ses_architect_" + strings.ToLower(issue)}
}

func (r *unheardRig) queue(issue string, notice record.Notice) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, issue, notice, r.clock)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		row.ID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("enqueue %s's %s row: %v", issue, notice.Kind, err)
	}
	return row
}

func (r *unheardRig) runLost(row record.OutboxRow) {
	r.t.Helper()
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	_ = r.runner.execute(r.ctx, row)
	if _, err := r.pool.Exec(r.ctx, "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		r.t.Fatalf("lift the lease of outbox row %d: %v", row.ID, err)
	}
	r.note()
}

func (r *unheardRig) drain(rounds int) {
	r.t.Helper()
	for range rounds {
		r.note()
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("drain the outbox: %v", err)
		}
		r.clock = r.clock.Add(2 * time.Minute)
	}
	r.note()
}

func (r *unheardRig) note() {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, "select id from outbox where kind = $1 order by id", string(record.OutboxKindDispatchMessage))
	if err != nil {
		r.t.Fatalf("read the message rows: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the message rows: %v", err)
	}
	r.messageIDs = append(r.messageIDs, ids...)
	rows, err = r.pool.Query(r.ctx, "select id, payload->>'kind' from outbox where kind = $1 order by id", string(record.OutboxKindControllerNotice))
	if err != nil {
		r.t.Fatalf("read the controller notice rows: %v", err)
	}
	alerts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (int64, error) {
		var id int64
		var kind record.NoticeKind
		if err := row.Scan(&id, &kind); err != nil {
			return 0, err
		}
		if class, _ := record.ControllerNoticeClass(kind); class == record.ClassAlert {
			return id, nil
		}
		return 0, nil
	})
	if err != nil {
		r.t.Fatalf("read the controller notice rows: %v", err)
	}
	for _, id := range alerts {
		if id != 0 {
			r.alertIDs = append(r.alertIDs, id)
		}
	}
}

func (r *unheardRig) wantNoUnheard() {
	r.t.Helper()
	r.note()
	r.dispatch.mu.Lock()
	posts := len(r.dispatch.posted)
	r.dispatch.mu.Unlock()
	if len(r.messageIDs) != 0 || posts != 0 {
		r.t.Errorf("Dispatch message rows %v and posts on %d issues, want none", r.messageIDs, posts)
	}
	lines := loggedMessages(r.t, r.logged.String(), alertline.Message)
	_, taken := r.topic.state()
	if len(r.alertIDs) != 0 || len(lines) != 0 || len(taken) != 0 {
		r.t.Errorf("alert rows %v, alert lines %v and alerts published %v, want none", r.alertIDs, lines, taken)
	}
}
