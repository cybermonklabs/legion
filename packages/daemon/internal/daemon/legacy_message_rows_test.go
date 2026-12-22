package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// legacyMessageKindNames is every outbox kind the release before queued a message to an agent
// under, agent_message among them, as an outbox row of the release before names it.
var legacyMessageKindNames = []string{"notice", "controller_notice", "role_message", "phase_ended", "hook_prompt",
	"update_ask", "merge_queue_removal", "merge_forward", "cap_prompt", "agent_message"}

// The first boot of a release whose outbox keeps no message carries each message row the release
// before left in the outbox once, under the row's own id, before any lane runs it, and deletes
// the agent_message rows, which no release runs any more. The row's words then reach its
// recipient once, as the row's did, and nothing of it stands once the recipient takes it: no
// outbox row, no raise, no message on its issue and no alert.
func TestTheMessageRowsTheReleaseBeforeQueuedAreCarriedOnceAtBoot(t *testing.T) {
	t.Parallel()
	r := newNoticeShutdownRig(t)
	issue, recipient := r.issueAndRecipient("Volume warning the release before queued")
	queued := time.Now().UTC().Truncate(time.Microsecond)
	notice := mustOutboxRow(t, issue, record.Notice{Kind: record.VolumeNearFullNotice, Role: claim.RoleArchitect,
		Reason: "The volume of the issue's pod is nearly full: " + shutdownWords(issue),
		Volume: &record.VolumeNearFull{PodUID: "legacy-pod", Trimmer: "shutdown-trimmer", Episode: 1, RaisedBy: "first",
			UsedBytes: 970, FreeBytes: 30, StopReason: shutdownWords(issue)}}, queued)
	notice.CreatedAt = queued
	agentMessage := record.OutboxRow{Kind: "agent_message", Issue: issue, NextAt: queued, CreatedAt: queued,
		Payload: json.RawMessage(`{"role":"implementer","session":"ses_legacy_implementer","text":"A person's answer the release before queued."}`)}
	ids := r.queueLegacyRows(notice, agentMessage)
	if got := r.outboxMessageRows(); !slices.Equal(got, []string{fmt.Sprintf("notice %d", ids[0]), fmt.Sprintf("agent_message %d", ids[1])}) {
		t.Fatalf("control: before boot the outbox holds message rows %v, want the two the release before queued", got)
	}

	release := t.TempDir()
	proxy := newShutdownProxy(t, r.listener.url, []string{issue}, nil, false)
	r.cfg.EnvoyURL = proxy.url
	socket := takeHeldSocket(t, fmt.Sprintf("127.0.0.1:%d", r.cfg.Port))
	p := bootShutdownChild(t, socket, shutdownChildConfig{Daemon: r.cfg, GitHub: r.github, BeforeSend: []string{issue}, ReleaseDir: release})
	testwait.Eventually(t, "the queued notice of "+issue+" to reach the hold before its first attempt", func() bool {
		return heldBeforeAttempt(p, issue)
	})
	if held := slices.Compact(shutdownHeldRows(p, issue)); !slices.Equal(held, []int64{ids[0]}) {
		t.Errorf("the lane listed the notice of %s as %v; want it under the id of the row the release before queued, %d", issue, held, ids[0])
	}
	if got := r.outboxMessageRows(); len(got) != 0 {
		t.Errorf("once the boot served, the outbox still holds message rows %v; want each carried out of it before any lane runs it", got)
	}
	if r.raisesKept() {
		var kind, raisedIssue string
		if err := r.pool.QueryRow(t.Context(), `select kind, issue from message_raises where id = $1`, ids[0]).Scan(&kind, &raisedIssue); err != nil || kind != "notice" || raisedIssue != issue {
			t.Errorf("the raise of row %d: kind %q, issue %q, %v; want a notice raise of %s under the row's id", ids[0], kind, raisedIssue, err, issue)
		}
		var raisedAgentMessages int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from message_raises where kind = 'agent_message'`).Scan(&raisedAgentMessages); err != nil || raisedAgentMessages != 0 {
			t.Errorf("agent_message raises: %d, %v; want none, since nothing runs the kind", raisedAgentMessages, err)
		}
	}

	releaseShutdownHold(t, release, issue)
	awaitShutdownWords(t, recipient, issue)
	r.awaitSettled(issue)
	if got := proxy.observed(issue, true); len(got) != 1 {
		t.Errorf("Envoy accepted the words of %s %d times; want once", issue, len(got))
	}
	if bodies := r.messages(issue); len(bodies) != 0 {
		t.Errorf("%s got issue-page messages %q; want none, since its words reached its recipient", issue, bodies)
	}
	if alerts := shutdownAlertKeys(p, issue); len(alerts) != 0 {
		t.Errorf("%s got alerts %v; want none", issue, alerts)
	}
	if got := r.outboxMessageRows(); len(got) != 0 {
		t.Errorf("after the delivery the outbox holds message rows %v; want none", got)
	}
	r.controllerCanary("after")
	r.noControllerCopy(issue)
}

// queueLegacyRows writes rows into the outbox as the release before queued them, and answers
// their ids, taken from the outbox's own sequence. The check that refuses an outbox row of a
// message kind (outbox_keeps_no_message) is not valid over the rows its migration found; the
// rows are written with the check lifted and the check put back as it stood, so the database is
// the one that migration leaves over them. Where the database has no such check, as on a release
// before the carrier, the rows are written as they are.
func (r *noticeShutdownRig) queueLegacyRows(rows ...record.OutboxRow) []int64 {
	r.t.Helper()
	ids := make([]int64, len(rows))
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var check string
		if err := tx.QueryRow(ctx, `select coalesce((select pg_get_constraintdef(oid) from pg_constraint
			where conrelid = 'outbox'::regclass and conname = 'outbox_keeps_no_message'), '')`).Scan(&check); err != nil {
			return err
		}
		if check != "" {
			if !strings.HasSuffix(check, " NOT VALID") {
				return fmt.Errorf("outbox_keeps_no_message is %q, want a check that is not valid over the rows it found", check)
			}
			if _, err := tx.Exec(ctx, `alter table outbox drop constraint outbox_keeps_no_message`); err != nil {
				return err
			}
		}
		for i, row := range rows {
			if err := tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
				values ($1, $2, $3::jsonb, 0, $4, '', $5) returning id`, string(row.Kind), row.Issue, string(row.Payload), row.NextAt, row.CreatedAt).Scan(&ids[i]); err != nil {
				return fmt.Errorf("queue the %s row of %s: %w", row.Kind, row.Issue, err)
			}
		}
		if check != "" {
			if _, err := tx.Exec(ctx, `alter table outbox add constraint outbox_keeps_no_message `+check); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("queue the rows of the release before: %v", err)
	}
	return ids
}

// outboxMessageRows is each outbox row of a kind the release before queued messages under, as
// "<kind> <id>", in id order.
func (r *noticeShutdownRig) outboxMessageRows() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select kind || ' ' || id from outbox where kind = any($1) order by id`, legacyMessageKindNames)
	if err != nil {
		r.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// shutdownHeldRows is the id of each listing of issue's notices the child's hold kept from its
// attempt (shutdownHeld), in order.
func shutdownHeldRows(p *shutdownProcess, issue string) []int64 {
	var held []int64
	for line := range strings.Lines(p.log.String()) {
		var entry struct {
			Message string `json:"msg"`
			Issue   string `json:"issue"`
			Row     int64  `json:"row"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == shutdownHeld && entry.Issue == issue {
			held = append(held, entry.Row)
		}
	}
	return held
}
