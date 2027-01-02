package logindb_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSignInListKeepsItsFirstEndsAndItsStop(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.exec(t, `insert into signin_list_positions (source, history, number, entry, state, sent_at) values ('example-signin', 'h1', 0, '', 'signed', now())`)
	s.exec(t, `update signin_list_positions set number = 7, entry = 'e7', stopped_at = now(), stopped_why = 'a gap'`)
	for _, kind := range []string{"token", "credential", "signin", "registration", "binding", "person", "service"} {
		s.exec(t, `insert into signin_list_ends values ('`+kind+`', 'r1', 'example-signin', 'h1', 7, 'e7', now())`)
	}
	s.exec(t, `insert into signin_list_ends values ('token', 'r1', 'example-signin', 'h2', 1, 'e1', now()) on conflict (kind, record) do nothing`)

	for name, statement := range map[string]string{
		"a second position of one source":     `insert into signin_list_positions (source, history, number, entry, state, sent_at) values ('example-signin', 'h2', 1, 'e1', 'signed', now())`,
		"a negative position":                 `update signin_list_positions set number = -1`,
		"a position with no entry":            `update signin_list_positions set entry = ''`,
		"an entry of an empty history":        `update signin_list_positions set number = 0`,
		"a position with no state":            `update signin_list_positions set state = ''`,
		"a stop with no reason":               `update signin_list_positions set stopped_why = null`,
		"a reason with no stop":               `update signin_list_positions set stopped_at = null`,
		"an end of an unknown kind":           `insert into signin_list_ends values ('room', 'r1', 'example-signin', 'h1', 8, 'e8', now())`,
		"an end at number 0":                  `insert into signin_list_ends values ('token', 'r2', 'example-signin', 'h1', 0, 'e0', now())`,
		"an end of no record":                 `insert into signin_list_ends values ('token', '', 'example-signin', 'h1', 8, 'e8', now())`,
		"a second end of one record and kind": `insert into signin_list_ends values ('token', 'r1', 'example-signin', 'h1', 8, 'e8', now())`,
	} {
		_, err := s.login.Pool.Exec(testwait.Context(t), statement)
		require.Error(t, err, name)
	}

	require.NoError(t, s.login.Migrate(testwait.Context(t)))
	require.Equal(t, "a gap", read[string](t, s, `select stopped_why from signin_list_positions where number = 7`), "the stop after the next start")
	require.Equal(t, "h1", read[string](t, s, `select history from signin_list_ends where kind = 'token' and record = 'r1'`), "the first end of a record")
	require.Equal(t, 7, read[int](t, s, `select count(*) from signin_list_ends`))
}

func TestTheSignInListKeepsEachPositionItHasSeen(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.exec(t, `insert into signin_list_seen values
		('example-signin', 'h1', 9, 'e9'), ('example-signin', 'h1', 9, 'other'), ('example-signin', 'h1', 12, 'e12'),
		('example-signin', 'h2', 0, ''), ('example-signin', 'h2', 9, 'e9'), ('example-signin', 'h2', 12, 'e9'),
		('example-other', 'h1', 9, 'e9')`)
	require.Equal(t, 0, read[int](t, s, `select count(*) from signin_list_positions`))

	for name, statement := range map[string]string{
		"a position that was seen before": `insert into signin_list_seen values ('example-signin', 'h1', 9, 'e9')`,
		"a position whose entry is null":  `insert into signin_list_seen values ('example-signin', 'h1', 1, null)`,
		"a position of no source":         `insert into signin_list_seen values ('', 'h1', 1, 'e1')`,
		"a position of no history":        `insert into signin_list_seen values ('example-signin', '', 1, 'e1')`,
		"a negative position":             `insert into signin_list_seen values ('example-signin', 'h1', -1, 'e1')`,
		"a position with no entry":        `insert into signin_list_seen values ('example-signin', 'h1', 1, '')`,
		"an entry of an empty history":    `insert into signin_list_seen values ('example-signin', 'h1', 0, 'e0')`,
	} {
		_, err := s.login.Pool.Exec(testwait.Context(t), statement)
		require.Error(t, err, name)
	}

	require.NoError(t, s.login.Migrate(testwait.Context(t)))
	require.Equal(t, []string{"9 e9", "9 other", "12 e12"},
		read[[]string](t, s, `select array_agg(number || ' ' || entry order by number, entry) from signin_list_seen where source = 'example-signin' and history = 'h1'`),
		"all three positions after the next start")
}

func TestFinishedRowsAreRemovedByTheirCause(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.exec(t, `insert into nats_cuts (kind, record, cause, finished_at) values
		('credential', 'r1', 'the broker', now() - interval '2 days'),
		('credential', 'r1', 'the list', now() - interval '2 days'),
		('credential', 'r2', 'the list', now())`)
	removal := `delete from nats_cuts where cause = 'the list' and finished_at <= now() - interval '1 day' and kind not in ('token', 'path')`

	ctx := testwait.Context(t)
	tx, err := s.login.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, `set local enable_seqscan = off`)
	require.NoError(t, err)
	var plan string
	require.NoError(t, tx.QueryRow(ctx, `explain (format json) `+removal).Scan(&plan))
	require.Contains(t, plan, "nats_cuts_swept_by_cause")
	_, err = tx.Exec(ctx, removal)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	require.Equal(t, []string{"r1 of the broker", "r2 of the list"},
		read[[]string](t, s, `select array_agg(record || ' of ' || cause order by number) from nats_cuts`))
}
