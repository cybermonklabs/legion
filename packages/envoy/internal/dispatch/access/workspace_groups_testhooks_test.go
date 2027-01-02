//go:build testhooks

package access

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestPutGroupRefusesTheNameOfAWorkspaceGroup: only the group set from Google Workspace writes a
// group whose name begins with workspace., so a person's group write cannot give a workspace group
// members the feed did not send.
func TestPutGroupRefusesTheNameOfAWorkspaceGroup(t *testing.T) {
	t.Parallel()
	r := newWorkspaceRig(t)
	err := inTx(t, r.database, func(tx pgx.Tx) error {
		_, _, err := PutGroup(context.Background(), tx, r.broker, "workspace.crew", olga, []string{dave}, model.Actor{Kind: "user", ID: olga})
		return err
	})
	if !errors.Is(err, ErrPrincipalInput) {
		t.Fatalf("PutGroup of workspace.crew answered %v, want ErrPrincipalInput", err)
	}
	if members := r.stored("workspace.crew"); len(members) != 0 {
		t.Fatalf("workspace.crew holds %v after the refused write, want nobody", members)
	}
}
