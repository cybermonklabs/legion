package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func registerController(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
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
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", eventID, intake.ControllerTick{}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func unlabelledTodo(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: key, Rank: "M"}
}

func TestATodoIssueNotHandedToLegionWakesTheControllerWhileASlotIsFree(t *testing.T) {
	t.Parallel()
	todo := func(issue string) []effect {
		return []effect{{kind: record.OutboxKindControllerNotice, issue: issue, payload: record.ControllerNotice{Kind: record.TodoNotice}}}
	}
	t.Run("no controller registered", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
		assertControllerNotices(t, pool, nil)
	})
	t.Run("a free slot, one wake for a burst", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-99999051", "A")
		apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
		apply(t, pool, admission, "todo-2", unlabelledTodo("LEGION-2"), engineStub{})
		assertControllerNotices(t, pool, todo("LEGION-1"))
		var due time.Time
		if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = $1", string(record.OutboxKindControllerNotice)).Scan(&due); err != nil {
			t.Fatalf("read the todo notice's due time: %v", err)
		}
		if !due.Equal(fixedNow.Add(todoWakeDelay)) {
			t.Fatalf("the todo notice is due %s, want %s: todoWakeDelay after the event", due, fixedNow.Add(todoWakeDelay))
		}
		if got := maybeIssue(t, pool, "LEGION-1"); got != nil {
			t.Fatalf("the unlabelled todo issue was recorded: %#v", got)
		}
	})
	t.Run("every slot taken or held for a waiting root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-99999051", "A")
		seedWaiting(t, pool, "LEGION-99999067", "B")
		apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
		assertControllerNotices(t, pool, nil)
	})
}

func TestTheControllerTickWakesARegisteredControllerWhateverTheSlots(t *testing.T) {
	t.Parallel()
	tickNotice := []effect{{kind: record.OutboxKindControllerNotice, issue: testProject, payload: record.ControllerNotice{Kind: record.TickNotice}}}
	t.Run("no controller registered", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		tick(t, pool, admission, "tick-1")
		assertControllerNotices(t, pool, nil)
	})
	t.Run("a free slot, one wake for repeated ticks", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		tick(t, pool, admission, "tick-1")
		tick(t, pool, admission, "tick-2")
		assertControllerNotices(t, pool, tickNotice)
	})
	t.Run("the only slot held by a tree whose root has not started", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-99999068", "A")
		for i := range 24 {
			tick(t, pool, admission, fmt.Sprintf("tick-%d", i))
		}
		assertControllerNotices(t, pool, tickNotice)
	})
	t.Run("the only slot held by a started tree", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-99999051", "A")
		running := issue(t, pool, "LEGION-99999051")
		running.Phase = phase.Planning
		putIssue(t, pool, running)
		tick(t, pool, admission, "tick-1")
		assertControllerNotices(t, pool, tickNotice)
	})
}

func TestTheTickAloneCarriesTheOpenCapabilities(t *testing.T) {
	t.Parallel()
	t.Run("a tick names the gaps, a todo wake does not", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
		admission.ReportCapabilities(func() []string { return []string{"secrets", "resource-limits"} })
		registerController(t, pool)
		apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
		tick(t, pool, admission, "tick-1")
		assertControllerNotices(t, pool, []effect{
			{kind: record.OutboxKindControllerNotice, issue: "LEGION-1", payload: record.ControllerNotice{Kind: record.TodoNotice}},
			{kind: record.OutboxKindControllerNotice, issue: testProject, payload: record.ControllerNotice{Kind: record.TickNotice, OpenCapabilities: []string{"secrets", "resource-limits"}}},
		})
	})
	t.Run("no gap, and no function registered", func(t *testing.T) {
		for name, report := range map[string]func() []string{"none open": func() []string { return nil }, "not registered": nil} {
			t.Run(name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				if report != nil {
					admission.ReportCapabilities(report)
				}
				registerController(t, pool)
				tick(t, pool, admission, "tick-1")
				assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: testProject, payload: record.ControllerNotice{Kind: record.TickNotice}}})
			})
		}
	})
}

func TestTheTickAloneCarriesWhatLegionWaitsOn(t *testing.T) {
	t.Parallel()
	t.Run("a tick names them, a todo wake does not", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-208", "A")
		seedWaiting(t, pool, "LEGION-211", "B")
		putIssue(t, pool, record.Issue{
			Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C",
		})
		seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
		seedMirror(t, pool, "LEGION-211", "todo", "LEGION-301")
		seedMirror(t, pool, "LEGION-300", "in_progress")

		apply(t, pool, admission, "todo-1", unlabelledTodo("LEGION-1"), engineStub{})
		tick(t, pool, admission, "tick-1")

		assertControllerNotices(t, pool, []effect{
			{kind: record.OutboxKindControllerNotice, issue: "LEGION-1", payload: record.ControllerNotice{Kind: record.TodoNotice}},
			{kind: record.OutboxKindControllerNotice, issue: testProject, payload: record.ControllerNotice{Kind: record.TickNotice, Blocked: []record.BlockedIssue{
				{Issue: "LEGION-209", BlockedBy: []string{"LEGION-300"}},
				{Issue: "LEGION-211", BlockedBy: []string{"LEGION-301"}},
			}, Held: []record.HeldIssue{
				{Issue: "LEGION-209", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-300"}},
			}}},
		})
	})
	t.Run("a slot-free wake does not", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-208", "A")
		seedWaiting(t, pool, "LEGION-211", "B")
		seedMirror(t, pool, "LEGION-211", "todo", "LEGION-301")

		apply(t, pool, admission, "phase-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-208", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-208"})

		assertControllerNotices(t, pool, []effect{
			{kind: record.OutboxKindControllerNotice, issue: "LEGION-208", payload: record.ControllerNotice{Kind: record.SlotFreeNotice}},
		})
	})
	t.Run("nothing blocked", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		registerController(t, pool)
		seedSlotted(t, pool, "LEGION-208", "A")

		tick(t, pool, admission, "tick-1")

		assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: testProject, payload: record.ControllerNotice{Kind: record.TickNotice}}})
	})
}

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

func TestASlotFreeWakeStaysOnePerProject(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 3)
	registerController(t, pool)
	seedSlotted(t, pool, "LEGION-208", "A")
	seedSlotted(t, pool, "LEGION-212", "B")

	apply(t, pool, admission, "first-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-208", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-208"})
	apply(t, pool, admission, "second-done", intake.DispatchIssue{Key: "LEGION-212", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "LEGION-212", Rank: "B", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-212"})

	assertControllerNotices(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-208", payload: record.ControllerNotice{Kind: record.SlotFreeNotice}},
	})
}
