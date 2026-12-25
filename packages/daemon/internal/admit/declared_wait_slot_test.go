package admit

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ciWait = "CI on head-42"

func TestADeclaredWaitKeepsTheSlotUntilItsNewsEndsIt(t *testing.T) {
	t.Parallel()
	const (
		filler = "LEGION-50"
		waiter = "LEGION-51"
		root   = "LEGION-60"
	)
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedStarted(t, pool, filler, phase.Implementing, nil)
	seedMirror(t, pool, filler, "in_progress")
	seedStarted(t, pool, waiter, phase.Implementing, nil)
	seedMirror(t, pool, waiter, "in_progress")
	pwPullRequest(t, pool, waiter, record.PullRequestOpen)
	implementer := putWorkerClaim(t, pool, waiter, waiter, claim.RoleImplementer, 1, supervise.StateIdle, "")
	session := pnSession(t, pool, implementer)
	seedWaiting(t, pool, root, "B")
	seedMirror(t, pool, root, "todo")

	tick(t, pool, admission, "before-the-wait")
	assertRowHolders(t, pool, filler, waiter)

	var run record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, waiter, 1, implementer)
		if err != nil || !found || run.Mark != record.RunOpen {
			t.Fatalf("the run %s works = %+v (found %t, %v), want its open implementing run", implementer, run, found, err)
		}
	})
	pwApplied(t, pool, admission, "api", "wait-declared:ci", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
		ID: "ci-wait", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})

	assertRowHolders(t, pool, filler, waiter)
	if kept := issue(t, pool, waiter); kept.ReleasedForWaitAt != nil {
		t.Fatalf("%s carries the release mark %v, want none: its declared wait keeps its slot", waiter, kept.ReleasedForWaitAt)
	}
	state := pnState(t, pool, admission)
	if by, listed := pnBlocked(state, waiter); listed {
		t.Fatalf("admission.blocked names %s blocked by %v, want no row: a declared wait is no issue", waiter, by)
	}
	if entry := spEntry(spLine(t, pool), waiter); entry != nil {
		t.Fatalf("the line holds %s as %+v, want it in no line: it keeps its slot through its worker's declared wait %q", waiter, entry, ciWait)
	}
	pwApplied(t, pool, admission, "github", "settled", intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: "head-42",
		Generation: 1, Snapshot: "settled-head-42", CheckRuns: []record.AttemptRun{{Name: "unit", ID: 70}}, Failing: []string{"unit"},
		Cancelled: []string{}})

	told := slices.ContainsFunc(pwPayloads[record.RoleMessage](t, pool, waiter), func(message record.RoleMessage) bool {
		return message.Role == string(implementer) && strings.Contains(message.Body, "unit")
	})
	if !told {
		t.Fatalf("the role messages of %s = %+v, want the settlement told to %s", waiter, pwPayloads[record.RoleMessage](t, pool, waiter), implementer)
	}
	assertRowHolders(t, pool, filler, waiter)

	pwApplied(t, pool, admission, "api", "wait-news:ci", intake.WaitNews{Issue: waiter, Claim: implementer, Session: session, ID: "ci-wait"})

	assertRowHolders(t, pool, filler, waiter)
	if back := issue(t, pool, waiter); back.ReleasedForWaitAt != nil || back.Phase != phase.Implementing {
		t.Fatalf("%s after its wait ended = phase %s, release mark %v; want implementing with no mark", waiter, back.Phase, back.ReleasedForWaitAt)
	}
	if holdsSlot(t, pool, root) {
		t.Fatalf("slots = %#v, want %s waiting: the cap stays full while %s keeps its slot", slots(t, pool), root, waiter)
	}
}
