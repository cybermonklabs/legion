package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func pendingNewsOf(t *testing.T, machine *supervise.Machine) record.DeliveryNews {
	t.Helper()
	var news record.DeliveryNews
	return news
}

func TestAnOpeningOwedAfterAHoldersTaskWasComposedIsToldByThatTaskOnce(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		changes := documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}
		if pair.To == 4 {
			changes = documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
				Sections: []documents.ArtifactSectionChange{{Heading: "Design", Change: documents.ChangeChanged}}}
		}
		return changes, nil
	}
	token := mustClaimToken(t, pathRoot, claim.RoleReviewer)

	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleReviewer, false))
	reviewer, conn := r.connect(pathRoot, claim.RoleReviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	r.wantTold("after the reviewer's phase task", pathRoot, record.AudienceHolder, 3, false)

	ownTurn(r.ctx, t, reviewer, token)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || news.Items[0].To != 4 || len(news.Openings) != 0 {
		t.Fatalf("the reviewer's news task carries %+v, want the item of version 4 and no opening", news)
	}

	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.run(ofKind(record.OutboxKindRoleMessage))
	closed := r.publishedTo(token)
	if len(closed) != 1 || !strings.HasPrefix(closed[0], "The design gate of LEGION-800 closed") {
		t.Fatalf("the reviewer's role messages after the changes request = %q, want the one closed message", closed)
	}

	mark, before := r.lastRowID(), len(conn.Prompts())
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.wantTold("at the opening", pathRoot, record.AudienceHolder, 3, true)
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))

	endTurn(r.ctx, t, reviewer, token)
	prompted := promptsAfter(conn, before)
	if len(prompted) != 1 {
		t.Fatalf("the reviewer's prompts after the opening = %+v, want the news task, once", prompted)
	}
	const opened = "The design gate of LEGION-800 opened: a person approved version 4 of its spec document (artifact-800)"
	if strings.Count(prompted[0].Message, opened) != 1 || !strings.Contains(prompted[0].Message, "version 4, since version 3, which your phase last took") {
		t.Fatalf("the reviewer's news task = %q, want it to lead with the opening once, %q, and tell version 4", prompted[0].Message, opened)
	}
	r.startTurn(reviewer)
	r.wantTold("after the news task's confirmation", pathRoot, record.AudienceHolder, 4, false)
	if addressed := r.seenSince(mark, addressedTo(pathRoot, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer since the approval = %+v, want none: the task it held is the opening's one delivery", addressed)
	}
	if published := r.publishedTo(token); len(published) != 1 {
		t.Fatalf("the reviewer's role topic carried %q, want the closed message alone", published)
	}
	endTurn(r.ctx, t, reviewer, token)

	mark, before = r.lastRowID(), len(conn.Prompts())
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after version 5 = %d, want the one its approval queued", len(got))
	}
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathRoot, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer after a carried ask-only version = %+v, want none", addressed)
	}
	if prompted := promptsAfter(conn, before); len(prompted) != 0 {
		t.Fatalf("the reviewer's prompts after a carried ask-only version = %+v, want none", prompted)
	}
	r.wantTold("after the carried ask-only version", pathRoot, record.AudienceHolder, 5, false)
}

func TestAMemberThatLeftAcceptingBeforeItsArchitectsSendIsToldByItsMerger(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Implementing}, pathMember{key: pathChild, parent: pathRoot, at: phase.Reviewing})
	r.told(pathRoot, record.AudienceHolder, 5)
	r.told(pathChild, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 5)
	architectToken := mustClaimToken(t, pathRoot, claim.RoleArchitect)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot,
		Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	r.run(startOf(pathRoot, claim.RoleArchitect, false))
	architect, architectConn := r.connect(pathRoot, claim.RoleArchitect)
	ownTurn(r.ctx, t, architect, architectToken)

	r.complete(pathChild)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move into accepting = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleArchitect, true)); len(got) != 1 {
		t.Fatalf("the root architect's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	if news := pendingNewsOf(t, architect); len(news.Items) != 1 || news.Items[0].Issue != pathChild || news.Items[0].Audience != record.AudienceHolder {
		t.Fatalf("the architect's news task carries %+v, want the holder item of %s", news, pathChild)
	}

	var entry record.StepEntry
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := record.NewStore().Issue(r.ctx, tx, pathChild)
		if err != nil || recorded == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", pathChild, err, recorded != nil)
		}
		entry, err = record.NewStore().OpenStep(r.ctx, tx, pathChild, recorded.Generation, "")
		return err
	}); err != nil {
		t.Fatalf("read %s's run of accepting: %v", pathChild, err)
	}
	signOff := intake.SignOff{Issue: pathChild, By: architectToken, Generation: readIssue(t, r.pool, pathChild).Generation, Entry: entry}
	applyFact(t, r.pool, "api", "sign-off-"+pathChild, signOff, r.engine, r.admission)
	r.complete(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase != phase.Merging {
		t.Fatalf("%s stands in %s after its retro's completion, want merging", pathChild, issue.Phase)
	}
	if got := r.run(startOf(pathChild, claim.RoleMerger, false)); len(got) != 1 {
		t.Fatalf("the merger's start rows = %d, want the one the move wrote", len(got))
	}

	endTurn(r.ctx, t, architect, architectToken)
	if err := architect.Handle(r.ctx, supervise.StreamTurnStart{Claim: architectToken}); err != nil {
		t.Fatalf("start the architect's next turn: %v", err)
	}

	merger, mergerConn := r.connect(pathChild, claim.RoleMerger)
	prompted := mergerConn.Prompts()
	if len(prompted) != 1 {
		t.Fatalf("the merger's prompts = %+v, want its task, once", prompted)
	}
	for _, want := range []string{"version 5, since version 4, which your phase last took", `"Design" changed`, `"r2" changed`} {
		if !strings.Contains(prompted[0].Message, want) {
			t.Fatalf("the merger's task = %q, want it to say %q: the architect's task never told the member's news", prompted[0].Message, want)
		}
	}
	if got := architectConn.Prompts(); len(got) != 0 {
		t.Fatalf("the architect's prompts = %+v, want none: its task named only a member it no longer holds", got)
	}
	r.wantTold("before the merger's turn took its task", pathChild, record.AudienceHolder, 4, false)
	r.startTurn(merger)
	r.wantTold("after the merger's turn confirmed its task", pathChild, record.AudienceHolder, 5, false)
}

func TestAProviderErrorInTheTurnANewsOnlyStartReachedSendsThePhaseTaskAgain(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	clock := &heldClock{}
	r.sup.deps.Clock = clock
	token := mustClaimToken(t, pathRoot, claim.RoleTester)

	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleTester, false))
	tester, conn := r.connect(pathRoot, claim.RoleTester)
	r.startTurn(tester)

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	newsStarts := r.run(startOf(pathRoot, claim.RoleTester, true))
	if len(newsStarts) != 1 {
		t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(newsStarts))
	}

	if err := tester.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the tester's turn: %v", err)
	}

	r.later(time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); !still {
		t.Fatal("the tester's news-only start finished while the tester owes its phase task, want it waiting")
	}

	if fired := clock.fire(30 * time.Second); fired != 1 {
		t.Fatalf("the ladder's first wait fired %d timers, want the one the provider error armed", fired)
	}
	testwait.Eventually(t, "the phase task sent again", func() bool { return len(conn.Prompts()) == 2 })
	_ = conn.Prompts()[1]

	r.startTurn(tester)
	endTurn(r.ctx, t, tester, token)
	r.later(2 * time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); still {
		t.Fatal("the tester's news-only start still waits once the tester holds no task, want it run")
	}
	if prompted := conn.Prompts(); len(prompted) != 3 || !strings.Contains(prompted[2].Message, "version 5, since version 4, which your phase last took") {
		t.Fatalf("the tester's prompts = %+v, want the news task third, telling version 5", prompted)
	}
}
