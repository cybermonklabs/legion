//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type SweepRig struct {
	T        *testing.T
	Database *store.Store
}

func (rig SweepRig) Exec(sql string, args ...any) {
	rig.T.Helper()
	if _, err := rig.Database.Pool.Exec(context.Background(), sql, args...); err != nil {
		rig.T.Fatalf("seed the sweep: %v\n%s", err, sql)
	}
}

func (rig SweepRig) Count(sql string, args ...any) int {
	rig.T.Helper()
	var count int
	if err := rig.Database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		rig.T.Fatalf("count: %v\n%s", err, sql)
	}
	return count
}

func (rig SweepRig) StrandKeyedSends(issue string, count int, ago string) []string {
	rig.T.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		with made as (
			insert into messages (issue_key, author, body, target)
			select $1, '{"kind":"user","id":"alice"}', 'Keyed ' || n, 'session:s1' from generate_series(1, $2) n
			returning id
		)
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, recovery, created_at)
		select 'alice', 'stranded-' || id, 'digest', 'POST', '/api/v1/issues/' || $1 || '/messages',
		       now() - $3::interval, jsonb_build_object('message_id', id, 'delivery', 'steer'), now() - $3::interval
		from made
		returning recovery ->> 'message_id'
	`, issue, count, ago)
	if err != nil {
		rig.T.Fatalf("strand keyed sends: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.T.Fatalf("strand keyed sends: %v", err)
	}
	return ids
}

func (rig SweepRig) StrandMentions(issue string, count int, ago string, mentioned bool) []string {
	rig.T.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', '@s1 look ' || n from generate_series(1, $2) n
		returning id::text
	`, issue, count)
	if err != nil {
		rig.T.Fatalf("strand mentions: %v", err)
	}
	return rig.strandMentionAttempts(rows, ago, mentioned)
}

func (rig SweepRig) StrandDocumentMentions(document string, count int, ago string) []string {
	rig.T.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		insert into comments (artifact_id, author, body)
		select $1::uuid, '{"kind":"user","id":"alice"}', '@s1 look ' || n from generate_series(1, $2) n
		returning id::text
	`, document, count)
	if err != nil {
		rig.T.Fatalf("strand document mentions: %v", err)
	}
	return rig.strandMentionAttempts(rows, ago, true)
}

func (rig SweepRig) strandMentionAttempts(rows pgx.Rows, ago string, mentioned bool) []string {
	rig.T.Helper()
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.T.Fatalf("strand mentions: %v", err)
	}
	if mentioned {
		rig.Exec(`
			insert into comment_mentions (comment_id, target, delivery)
			select id::uuid, 'session:s1', 'steer' from unnest($1::text[]) id
		`, ids)
	}
	rig.Exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		select id::uuid, 'session:s1', 1, 'steer', 's1', 'pending', now() - $2::interval, now() - $2::interval
		from unnest($1::text[]) id
	`, ids, ago)
	return ids
}

func (rig SweepRig) StrandSideQuestions(document string, count int, ago string) []string {
	rig.T.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		select gen_random_uuid(), 'alice', $1::uuid, array['word ' || n], 's1', 'What is word ' || n || '?', true,
		       now() - $3::interval
		from generate_series(1, $2) n
		returning id::text
	`, document, count, ago)
	if err != nil {
		rig.T.Fatalf("strand side questions: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		rig.T.Fatalf("strand side questions: %v", err)
	}
	return ids
}

func (rig SweepRig) StrandStoppedDefine(document string) string {
	rig.T.Helper()
	var id string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into definitions (id, person, artifact_id, words, attempts, started_at, heartbeat_at, created_at)
		values (gen_random_uuid(), 'alice', $1::uuid, array['word'], 1, now() - $2::interval, now() - $2::interval, now() - $2::interval)
		returning id::text
	`, document, conversationkit.IntervalOfForTest(askrows.RewriteHeartbeatLapse+5*time.Second)).Scan(&id); err != nil {
		rig.T.Fatalf("strand a stopped Define: %v", err)
	}
	return id
}

func (rig SweepRig) DefineRun(id string) string {
	rig.T.Helper()
	var attempts int
	var heartbeat time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select attempts, heartbeat_at from definitions where id = $1::uuid`, id).Scan(&attempts, &heartbeat); err != nil {
		rig.T.Fatalf("read Define %s's run: %v", id, err)
	}
	return fmt.Sprintf("attempt %d with its heartbeat at %s", attempts, heartbeat.Format(time.RFC3339Nano))
}
