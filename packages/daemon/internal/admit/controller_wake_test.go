package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// registerController records the project's controller the way the daemon does when
// `legion controller start` mints a capability and its session registers with it: through the
// store's own MintController and RegisterController, under the project token, never the Dispatch
// key.
func registerController(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}
}

func tick(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", eventID, intake.ReconcileTick{}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func unlabelledTodo(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: key, Rank: "M"}
}

func TestATodoOnAFreeSlotQueuesNoNotice(t *testing.T) {
	t.Parallel()
	const root, outside = "LEGION-ROOT", "LEGION-OUTSIDE"
	for _, direct := range []bool{true, false} {
		arm := "owed"
		if direct {
			arm = "direct"
		}
		t.Run(arm, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			registerController(t, pool)
			seedWaiting(t, pool, root, "A")
			seedMirror(t, pool, root, "todo")
			seedFixtureRank(t, pool, admission)

			fact := unlabelledTodo(outside)
			if direct {
				fact.Reread = map[string][]string{root: nil}
			}
			applyUnsettled(t, pool, "dispatch", "outside-todo", fact,
				blockers.NewMirror(record.NewStore(), testProject), engineStub{}, admission)
			if direct {
				if !holdsSlot(t, pool, root) {
					t.Fatal("the ancestry re-read did not admit the waiting root in its own transaction")
				}
			} else {
				if holdsSlot(t, pool, root) {
					t.Fatal("the outside todo admitted the waiting root before its owed pass")
				}
				assertControllerNotices(t, pool, nil)
				if passes := settleOwedPasses(t, pool, admission); passes != 1 {
					t.Fatalf("the outside todo owed %d passes, want one", passes)
				}
			}
			assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
			if got := maybeIssue(t, pool, outside); got != nil {
				t.Fatalf("the unlabelled todo was recorded: %#v", got)
			}
			assertControllerNotices(t, pool, nil)
		})
	}
}

func TestATickReconcilesAndWakesNobody(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-ROOT", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	seedWaiting(t, pool, root, "A")
	seedMirror(t, pool, root, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")
	seedFixtureRank(t, pool, admission)
	assertSlots(t, pool, nil)

	applyUnsettled(t, pool, "controller", "tick", intake.ReconcileTick{Observed: []intake.IssueStatus{
		{Key: blocker, Project: testProject, Status: "done", Seq: 2},
	}}, Handlers(record.NewStore(), testProject, admission.engine, admission)...)

	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	assertArchitectEntry(t, pool, root, 1)
	assertControllerNotices(t, pool, nil)
}
