package record_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func readVersion(t *testing.T, tx pgx.Tx, issue string, generation uint64) PlanVersion {
	t.Helper()
	plan := readPlan(t, tx, issue, generation)
	if plan == nil {
		t.Fatalf("%s holds no plan at generation %d", issue, generation)
	}
	return plan.Version
}

func addGiver(t *testing.T, tx pgx.Tx, issue string, generation uint64, version int, giver claim.Token, at time.Time, changed bool) {
	t.Helper()
	got, err := NewStore().AddPlanGiver(context.Background(), tx, issue, generation, version, giver, at)
	must(t, err)
	if got != changed {
		t.Fatalf("AddPlanGiver(%s) of version %d of %s at generation %d changed its row: %t, want %t", giver, version, issue, generation, got, changed)
	}
}

func TestTheGiversOfAPlanVersionAreASet(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	later := planGivenAt.Add(time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		addGiver(t, tx, planIssue, 1, 1, otherOwner, later, true)
	})
	want := v
	want.GivenBy, want.GivenAt, want.EarlierGivers = otherOwner, later, []claim.Token{planOwner}
	inTx(t, st, func(tx pgx.Tx) {
		if got := readVersion(t, tx, planIssue, 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("version 1 after another owner's give = %+v, want %+v", got, want)
		}
		var givenBy string
		must(t, tx.QueryRow(ctx, `select given_by from issue_plans where issue = $1 and generation = 1 and version = 1`, planIssue).Scan(&givenBy))
		if givenBy != string(otherOwner) {
			t.Fatalf("given_by = %s, want the last giver %s, which a release before reads", givenBy, otherOwner)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		addGiver(t, tx, planIssue, 1, 1, planOwner, later.Add(time.Hour), false)
		addGiver(t, tx, planIssue, 1, 1, otherOwner, later.Add(time.Hour), false)
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := readVersion(t, tx, planIssue, 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("version 1 after each giver gave it again = %+v, want %+v unchanged", got, want)
		}
	})

	inTx(t, st, func(tx pgx.Tx) { must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, false)) })
	carried := want
	carried.Generation = 2
	inTx(t, st, func(tx pgx.Tx) {
		if got := readVersion(t, tx, planIssue, 2); !reflect.DeepEqual(got, carried) {
			t.Fatalf("version 1 carried to generation 2 = %+v, want %+v, every giver with it", got, carried)
		}
	})
}

func TestAVersionIsItsOwnersWhileOneOfItsGiversOwnsTheIssue(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	member := issueFixture("LEGION-300")
	member.Tree = planIssue
	first, firstTasks, firstSteps := ownersPlan(planIssue, 0, 3, planOwner, planGivenAt)
	second, secondTasks, secondSteps := ownersPlan(planIssue, 1, 5, planOwner, planGivenAt.Add(time.Hour))
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, member, member.Phase)
		putPlan(t, tx, first, firstTasks, firstSteps)
		putPlan(t, tx, second, secondTasks, secondSteps)
		addGiver(t, tx, planIssue, 0, 3, otherOwner, planGivenAt.Add(2*time.Hour), true)
	})
	member.Tree = member.Key
	inTx(t, st, func(tx pgx.Tx) { must(t, recordtest.WriteIssue(ctx, tx, NewStore(), member)) })

	inTx(t, st, func(tx pgx.Tx) {
		earlier, err := PlansOfEarlierOwners(ctx, NewStore(), tx, issue)
		must(t, err)
		if len(earlier) != 0 {
			t.Errorf("the plans of earlier owners = %+v, want none: the root's architect gave each", earlier)
		}
		newest, err := OwnersNewestPlan(ctx, NewStore(), tx, issue)
		must(t, err)
		if newest == nil || newest.Version.Generation != 0 || newest.Version.Version != 3 {
			t.Errorf("the owners' newest plan = %+v, want version 3 of generation 0, given last after version 5", newest)
		}
	})
}
