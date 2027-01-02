package logindb_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestTheOldPathHasOneRowThatSaysWhoEndedIt(t *testing.T) {
	t.Parallel()
	s := signingInTogether(t)
	require.Equal(t, 1, read[int](t, s, `select count(*) from old_path where not ended and changed_at is null`), "the row of a new database")
	for name, statement := range map[string]string{
		"a second row":                   `insert into old_path default values`,
		"a second row under another key": `insert into old_path (id) values (false)`,
		"an end that nobody made":        `update old_path set ended = true`,
		"an end without its time":        `update old_path set ended = true, changed_by = 'example-pod'`,
		"a change without its maker":     `update old_path set changed_at = now()`,
	} {
		_, err := s.login.Pool.Exec(testwait.Context(t), statement)
		require.Error(t, err, name)
	}
	s.exec(t, `update old_path set ended = true, changed_at = now(), changed_by = 'example-pod'`)
	s.exec(t, `update old_path set ended = false, changed_at = now(), changed_by = 'person:example-operator'`)
	require.NoError(t, s.login.Migrate(testwait.Context(t)))
	require.Equal(t, "person:example-operator", read[string](t, s, `select changed_by from old_path`), "who changed it last, after the next start")
}
