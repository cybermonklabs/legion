package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The publisher sends the stored controller identity to the client selected at boot.
func TestControllerPublicationSendsTheRegisteredSession(t *testing.T) {
	t.Parallel()
	const session = "controller-session"
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", session)
	var revision int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		_, revision, err = store.ControllerPublication(ctx, tx, "legion")
		return err
	}); err != nil {
		t.Fatalf("read the stored controller publication: %v", err)
	}
	runner := newOutbox(pool, record.NewStore(), &outboxDispatch{}, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
		"legion", "LEGION", t.TempDir(), "", nil, nil, false, quietLogger())
	sent := 0
	runner.putProjectController = func(_ context.Context, project string, controller *string, at int64) (dispatch.ProjectControllerRecord, error) {
		sent++
		if project != "LEGION" || controller == nil || *controller != session || at != revision {
			t.Errorf("publication = %s %v at %d, want %s %s at %d", project, controller, at, "LEGION", session, revision)
		}
		return dispatch.ProjectControllerRecord{Session: controller, Revision: &at}, nil
	}
	if err := runner.publishProjectController(t.Context(), "LEGION"); err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("published %d times, want one", sent)
	}
}
