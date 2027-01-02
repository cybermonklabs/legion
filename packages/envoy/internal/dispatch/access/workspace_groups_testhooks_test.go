//go:build testhooks

package access

import (
	"context"
	"errors"
	"testing"
	"time"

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

// TestDeleteGroupRefusesTheNameOfAWorkspaceGroup gives the feed's group a member and checks that
// DeleteGroup refuses its name and keeps the member. A manually managed group can still be deleted.
func TestDeleteGroupRefusesTheNameOfAWorkspaceGroup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newWorkspaceRig(t)
	read := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	if _, err := r.put(read, read, map[string][]string{workspaceReaders: {carol}}); err != nil {
		t.Fatalf("put the workspace group: %v", err)
	}
	deleteGroup := func(name string) error {
		return inTx(t, r.database, func(tx pgx.Tx) error {
			_, err := DeleteGroup(ctx, tx, r.broker, name, model.Actor{Kind: "user", ID: olga})
			return err
		})
	}
	if err := deleteGroup(workspaceReaders); !errors.Is(err, ErrPrincipalInput) {
		t.Fatalf("DeleteGroup of %s returned %v, want ErrPrincipalInput", workspaceReaders, err)
	}
	if members := r.stored(workspaceReaders); len(members) != 1 || members[0] != carol {
		t.Fatalf("%s holds %v after the refused delete, want [%s]", workspaceReaders, members, carol)
	}
	if err := deleteGroup("crew"); err != nil {
		t.Fatalf("delete the manual group crew: %v", err)
	}
	if _, err := ReadGroup(ctx, r.database.Pool, "crew"); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("ReadGroup of crew after deletion returned %v, want ErrGroupNotFound", err)
	}
}
