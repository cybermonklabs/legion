//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const CounterSession = "s1"

const (
	FrozenInsertMessage = `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`
	FrozenReadMark = `
			insert into user_agent_read (login, session_id, read_through)
			values ($1, $2, least($3::timestamptz, now()))
			on conflict (login, session_id) do update set
				read_through = greatest(user_agent_read.read_through, excluded.read_through)
		`
)

type UnreadPair struct{ Login, Session string }

func (p UnreadPair) String() string { return p.Login + "/" + p.Session }

func SameCount(a, b int) bool { return a == b }

func InsertReplyAs(t *testing.T, runner FrozenRunner, parent model.Message, at time.Time) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := runner.Exec(context.Background(), FrozenInsertMessage, id, nil, SessionActorJSON(CounterSession),
		"Answered as the base build answers.", "session:"+CounterSession, parent.ID, nil, nil, nil, at); err != nil {
		t.Fatalf("insert s1's reply under %s in the base build's statement text: %v", parent.ID, err)
	}
	return id
}

func MovedPairs(named ...string) []UnreadPair {
	moved := make([]UnreadPair, 0, len(named)/2)
	for index := 0; index+1 < len(named); index += 2 {
		moved = append(moved, UnreadPair{named[index], named[index+1]})
	}
	return moved
}
