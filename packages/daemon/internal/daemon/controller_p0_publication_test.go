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

// A controller publication sends the registered controller's session to Dispatch at the stored
// revision, with no setting to turn it off: Dispatch admits that session's broker credential to its
// own project's settings and P0 writes only while it holds the binding, so every start publishes
// it. A project with no registered controller sends null in its place.
func TestControllerPublicationSendsTheRegisteredSession(t *testing.T) {
	t.Parallel()
	const session = "controller-session"
	pool := isolatedOutboxPool(t)
	read := func(t *testing.T) int64 {
		t.Helper()
		var revision int64
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			_, revision, err = store.ControllerPublication(ctx, tx, "legion")
			return err
		}); err != nil {
			t.Fatalf("read the stored controller publication: %v", err)
		}
		return revision
	}
	publish := func(t *testing.T) (*string, int64) {
		t.Helper()
		runner := newOutbox(pool, record.NewStore(), &outboxDispatch{}, nil, nil, nil, nil, nil, tellCoreNothing, refuseCorePoint, time.Now, nil,
			"legion", "LEGION", t.TempDir(), "", nil, nil, false, quietLogger())
		type publication struct {
			project  string
			session  *string
			revision int64
		}
		var sent []publication
		runner.putProjectController = func(_ context.Context, project string, controller *string, revision int64) (dispatch.ProjectControllerRecord, error) {
			sent = append(sent, publication{project: project, session: controller, revision: revision})
			return dispatch.ProjectControllerRecord{Session: controller, Revision: &revision}, nil
		}
		if err := runner.publishProjectController(t.Context(), "LEGION"); err != nil {
			t.Fatalf("publish the controller: %v", err)
		}
		if len(sent) != 1 || sent[0].project != "LEGION" {
			t.Fatalf("publications %+v, want one of LEGION", sent)
		}
		return sent[0].session, sent[0].revision
	}

	t.Run("no controller", func(t *testing.T) {
		if got, revision := publish(t); got != nil || revision != read(t) {
			t.Fatalf("published session %v at revision %d, want null at %d", got, revision, read(t))
		}
	})
	registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", session)
	t.Run("registered controller", func(t *testing.T) {
		if got, revision := publish(t); got == nil || *got != session || revision != read(t) {
			t.Fatalf("published session %v at revision %d, want %q at %d", got, revision, session, read(t))
		}
	})
}
