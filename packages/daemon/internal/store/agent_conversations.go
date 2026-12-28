package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type ConversationSource string

const (
	ConversationRegistered ConversationSource = "register"
	ConversationScanned    ConversationSource = "scan"
)

type AgentConversation struct {
	Session    string
	Project    string
	Issue      string
	Role       claim.Role
	Token      claim.Token
	Harness    runtime.Backend
	Location   string
	StartedAt  time.Time
	Source     ConversationSource
	RecordedAt time.Time
	// StartEstimated marks a start the boot's restore estimated, which the session's next
	// registration replaces. Only ScanConversations writes it; no read returns it.
	StartEstimated bool
}

const conversationColumns = `session, project, issue, role, token, harness, location, started_at, source, recorded_at`

func (s *Store) RegisterConversation(ctx context.Context, c AgentConversation) (AgentConversation, error) {
	var written []AgentConversation
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `insert into agent_conversations (`+conversationColumns+`)
			values ($1, $2, $3, $4, $5, $6, $7, $8, 'register', $9)
			on conflict (session) do update set project = excluded.project, issue = excluded.issue,
				role = excluded.role, token = excluded.token, harness = excluded.harness, location = excluded.location,
				started_at = case when agent_conversations.source = 'register' and not agent_conversations.start_estimated
					then agent_conversations.started_at else excluded.started_at end,
				source = 'register', start_estimated = false, recorded_at = excluded.recorded_at
			returning `+conversationColumns,
			c.Session, c.Project, c.Issue, string(c.Role), string(c.Token), string(c.Harness), c.Location, c.StartedAt, c.RecordedAt)
		if err != nil {
			return err
		}
		written, err = scanConversations(rows)
		return err
	})
	if err != nil {
		return AgentConversation{}, fmt.Errorf("record the conversation %s of %s: %w", c.Session, c.Token, err)
	}
	if len(written) != 1 {
		return AgentConversation{}, fmt.Errorf("record the conversation %s of %s: %d rows written, want 1", c.Session, c.Token, len(written))
	}
	return written[0], nil
}

func (s *Store) ScanConversations(ctx context.Context, cs []AgentConversation) (recorded int, err error) {
	if len(cs) == 0 {
		return 0, nil
	}
	var sessions, projects, issues, roles, tokens, harnesses, locations, sources []string
	var started, recordedAt []time.Time
	var estimated []bool
	for _, c := range cs {
		sessions, projects, issues = append(sessions, c.Session), append(projects, c.Project), append(issues, c.Issue)
		roles, tokens, harnesses = append(roles, string(c.Role)), append(tokens, string(c.Token)), append(harnesses, string(c.Harness))
		locations, started, recordedAt = append(locations, c.Location), append(started, c.StartedAt), append(recordedAt, c.RecordedAt)
		source := ConversationScanned
		if c.Source == ConversationRegistered {
			source = ConversationRegistered
		}
		sources, estimated = append(sources, string(source)), append(estimated, c.StartEstimated)
	}
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into agent_conversations (`+conversationColumns+`, start_estimated)
			select session, project, issue, role, token, harness, location, started_at, source, recorded_at, start_estimated
			from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::timestamptz[], $9::timestamptz[], $10::text[], $11::boolean[])
				with ordinality as c(session, project, issue, role, token, harness, location, started_at, recorded_at, source, start_estimated, n)
			order by n
			on conflict (session) do nothing`,
			sessions, projects, issues, roles, tokens, harnesses, locations, started, recordedAt, sources, estimated)
		recorded = int(tag.RowsAffected())
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("record %d scanned conversations: %w", len(cs), err)
	}
	return recorded, nil
}

func (s *Store) AgentConversation(ctx context.Context, session string) (AgentConversation, bool, error) {
	var found []AgentConversation
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+conversationColumns+` from agent_conversations where session = $1`, session)
		if err != nil {
			return err
		}
		found, err = scanConversations(rows)
		return err
	})
	if err != nil {
		return AgentConversation{}, false, fmt.Errorf("read the conversation %s: %w", session, err)
	}
	if len(found) == 0 {
		return AgentConversation{}, false, nil
	}
	return found[0], true, nil
}

func (s *Store) RoleConversations(ctx context.Context, token claim.Token) ([]AgentConversation, error) {
	var found []AgentConversation
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+conversationColumns+` from agent_conversations where token = $1
			order by source = 'register' desc, started_at desc, session`, string(token))
		if err != nil {
			return err
		}
		found, err = scanConversations(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the conversations of %s: %w", token, err)
	}
	return found, nil
}

func (s *Store) AgentConversations(ctx context.Context, project string) ([]AgentConversation, error) {
	var found []AgentConversation
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+conversationColumns+` from agent_conversations where project = $1
			order by started_at, session`, project)
		if err != nil {
			return err
		}
		found, err = scanConversations(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the conversations of project %s: %w", project, err)
	}
	return found, nil
}

func scanConversations(rows pgx.Rows) ([]AgentConversation, error) {
	defer rows.Close()
	var found []AgentConversation
	for rows.Next() {
		var c AgentConversation
		var role, token, harness, source string
		if err := rows.Scan(&c.Session, &c.Project, &c.Issue, &role, &token, &harness, &c.Location, &c.StartedAt, &source, &c.RecordedAt); err != nil {
			return nil, err
		}
		c.Role, c.Token, c.Harness, c.Source = claim.Role(role), claim.Token(token), runtime.Backend(harness), ConversationSource(source)
		found = append(found, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return found, nil
}
