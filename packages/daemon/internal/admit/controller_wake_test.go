package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// tellOfProviderErrors is the supervisor telling the controller that one claim's turns keep
// ending in a provider error, as internal/daemon's providerErrorRunReached does: outside any
// fact, in a transaction of the caller's own (TellController).
func tellOfProviderErrors(t *testing.T, pool *pgxpool.Pool, admission *Admission, issue string, role claim.Role) {
	t.Helper()
	ctx := context.Background()
	notice := record.ControllerNotice{Kind: record.ProviderErrorsNotice, Role: role,
		Reason: "6 turns in a row ended in a provider error"}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return admission.TellController(ctx, tx, notice, issue)
	}); err != nil {
		t.Fatalf("tell the controller of %s's %s provider errors: %v", issue, role, err)
	}
}

// A provider-errors notice is one claim's, so one stands per claim: in an outage every claim's
// turns fail, and the machine tells at exactly the sixth turn in a row and once for each run
// (supervise.Claim's ProviderErrorRun says what ends a run), so a second claim's notice dropped
// behind the first claim's would never be sent at all. Two claims of one issue — its architect and
// its worker — are two such claims, so the issue alone is not the key. One claim that keeps
// failing still tells once: a second notice for the same issue and role finds the first one
// waiting.
func TestEachClaimsProviderErrorsNoticeStandsWhileAnothersWaits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	registerController(t, pool)
	notice := func(issue string, role claim.Role) effect {
		return effect{kind: record.OutboxKindControllerNotice, issue: issue, payload: record.ControllerNotice{
			Kind: record.ProviderErrorsNotice, Role: role,
			Reason: "6 turns in a row ended in a provider error"}}
	}

	tellOfProviderErrors(t, pool, admission, "LEGION-209", claim.RoleImplementer)
	tellOfProviderErrors(t, pool, admission, "LEGION-210", claim.RoleImplementer)
	tellOfProviderErrors(t, pool, admission, "LEGION-209", claim.RoleArchitect)
	tellOfProviderErrors(t, pool, admission, "LEGION-209", claim.RoleImplementer)

	assertControllerNotices(t, pool, []effect{
		notice("LEGION-209", claim.RoleImplementer),
		notice("LEGION-210", claim.RoleImplementer),
		notice("LEGION-209", claim.RoleArchitect),
	})
}

// Two claims can hold one role of an issue: a keyed agent on a step of another role, here the
// agent `implementer` on the tester's step, beside the tester's own claim from an earlier version
// of the plan. Each is a claim of its own whose turns can keep failing, so the keyed agent's notice
// names its claim (record.Notice.Claim), the tester's own names none, as a row the release before
// wrote names none, and the claim is the key: each of the two gets its notice, and the same claim
// failing again finds its own notice waiting.
func TestTwoClaimsOfOneRoleEachGetTheirProviderErrorsNotice(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	registerController(t, pool)
	const keyed = claim.Token("legion-legion-legion-209-implementer")
	notice := func(named claim.Token) record.ControllerNotice {
		return record.ControllerNotice{Kind: record.ProviderErrorsNotice, Role: claim.RoleTester, Claim: named,
			Reason: "6 turns in a row ended in a provider error"}
	}
	tell := func(named claim.Token) {
		t.Helper()
		ctx := context.Background()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return admission.TellController(ctx, tx, notice(named), "LEGION-209")
		}); err != nil {
			t.Fatalf("tell the controller of the provider errors of the claim named %q: %v", named, err)
		}
	}

	tell(keyed)
	tell("")
	tell(keyed)
	tell("")

	assertControllerNotices(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-209", payload: notice(keyed)},
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-209", payload: notice("")},
	})
}
