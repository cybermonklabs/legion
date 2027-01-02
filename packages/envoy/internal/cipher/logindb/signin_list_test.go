package logindb_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSignInListKeepsItsFirstEndsAndItsStop(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	s.exec(t, `insert into signin_list_positions (source, history, number, entry, state, sent_at) values ('example-signin', 'h1', 0, '', 'signed', now())`)
	s.exec(t, `update signin_list_positions set number = 7, entry = 'e7', stopped_at = now(), stopped_why = 'an unknown kind'`)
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
	require.Equal(t, "an unknown kind", read[string](t, s, `select stopped_why from signin_list_positions where number = 7`), "the stop after the next start")
	require.Equal(t, "h1", read[string](t, s, `select history from signin_list_ends where kind = 'token' and record = 'r1'`), "the first end of a record")
	require.Equal(t, 7, read[int](t, s, `select count(*) from signin_list_ends`))
}
