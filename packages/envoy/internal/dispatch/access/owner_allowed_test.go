package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOwnerAllowedReadRunsInAReadOnlyTransaction(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	for _, test := range []struct {
		owner string
		login string
	}{
		{"Carol@Example.com", carol},
		{bob, ""},
		{newbie, ""},
	} {
		login, err := OwnerAllowedRead(ctx, tx, test.owner)
		if test.login == "" {
			if login != "" || !errors.Is(err, ErrOwnerNotAllowed) {
				t.Errorf("OwnerAllowedRead(%q) = %q, %v, want ErrOwnerNotAllowed", test.owner, login, err)
			}
		} else if err != nil || login != test.login {
			t.Errorf("OwnerAllowedRead(%q) = %q, %v, want %q", test.owner, login, err, test.login)
		}
	}
}
