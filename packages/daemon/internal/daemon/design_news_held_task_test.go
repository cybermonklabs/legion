package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func pendingNewsOf(t *testing.T, machine *supervise.Machine) record.DeliveryNews {
	t.Helper()
	held := machine.Claim().Pending
	if held == nil || len(held.News) == 0 {
		t.Fatalf("%s holds %+v, want a task carrying news", machine.Claim().Token, held)
	}
	var news record.DeliveryNews
	if err := json.Unmarshal(held.News, &news); err != nil {
		t.Fatalf("decode the news %s holds: %v", machine.Claim().Token, err)
	}
	return news
}

func wantHolderSpecNews(t *testing.T, delivery supervise.Delivery, issue string, from, to int) record.DeliveryNews {
	t.Helper()
	var news record.DeliveryNews
	if err := json.Unmarshal(delivery.News, &news); err != nil {
		t.Fatalf("decode news of delivery %s: %v", delivery.ID, err)
	}
	if len(news.Items) != 1 {
		t.Fatalf("delivery %s has news items %+v, want one item for %s", delivery.ID, news.Items, issue)
	}
	item := news.Items[0]
	if item.Issue != issue || item.Audience != record.AudienceHolder || item.Step != record.DesignStepSpec ||
		item.Artifact != pathDoc || item.From == nil || *item.From != from || item.To != to || item.HistoryUnread != nil {
		t.Fatalf("delivery %s has item %+v, want the holder of %s to receive %s from version %d to %d",
			delivery.ID, item, issue, pathDoc, from, to)
	}
	return news
}

func wantHolderOpening(t *testing.T, news record.DeliveryNews, issue string, seq int, closed bool) {
	t.Helper()
	if seq <= 0 || len(news.Openings) != 1 || news.Openings[0].Issue != issue ||
		news.Openings[0].Audience != record.AudienceHolder || news.Openings[0].Seq != seq || news.Openings[0].Closed != closed {
		t.Fatalf("delivery has openings %+v, want one opening of %s's holder with sequence %d and closed %t",
			news.Openings, issue, seq, closed)
	}
}

func wantNewsPrompt(t *testing.T, prompts []fake.Prompt, sent supervise.Delivery, markers ...string) {
	t.Helper()
	if len(prompts) != 1 || prompts[0].DeliveryID != sent.ID || prompts[0].SendID == "" || prompts[0].SendID != sent.MarkedBy {
		t.Fatalf("prompts = %+v, want one prompt for delivery %s acknowledged by send %s", prompts, sent.ID, sent.MarkedBy)
	}
	for _, marker := range markers {
		if !strings.Contains(prompts[0].Message, marker) {
			t.Fatalf("prompt of delivery %s = %q, want fixture marker %q", sent.ID, prompts[0].Message, marker)
		}
	}
}

func TestAnOpeningOwedAfterAHoldersTaskWasComposedIsToldByThatTaskOnce(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	const changedSection = "widget load envelope"
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		changes := dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}
		if pair.To == 4 {
			changes = dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
				Sections: []dispatch.SectionChange{{Heading: changedSection, Change: dispatch.ChangeChanged}}}
		}
		return changes, nil
	}
	token := mustClaimToken(t, pathRoot, claim.RoleReviewer)

	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleReviewer, false))
	reviewer, conn := r.connect(pathRoot, claim.RoleReviewer)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	r.wantTold("after the reviewer's phase task", pathRoot, record.AudienceHolder, 3, false)

	ownTurn(r.ctx, t, reviewer, token)
	r.holdTaskLaunches()
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	composed := reviewer.Claim().Pending
	if composed == nil || !composed.DeliveredAt.IsZero() {
		t.Fatalf("the reviewer holds %+v, want an unsent news task", composed)
	}
	if news := wantHolderSpecNews(t, *composed, pathRoot, 3, 4); len(news.Openings) != 0 {
		t.Fatalf("the reviewer's news task carries %+v, want the item of version 4 and no opening", news)
	}

	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.wantGateRevision(record.DesignStepSpec, pathDoc, 4, 0)
	r.publishGateMessage(pathRoot, token, pathDoc)

	mark, before := r.lastRowID(), len(conn.Prompts())
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.wantTold("at the opening", pathRoot, record.AudienceHolder, 3, true)
	r.wantGateRevision(record.DesignStepSpec, pathDoc, 4, 4)
	opening := r.toldOf(pathRoot, record.AudienceHolder).Opening
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))

	endTurn(r.ctx, t, reviewer, token)
	sent := r.delivered(reviewer)
	prompted := promptsAfter(conn, before)
	wantNewsPrompt(t, prompted, sent, changedSection)
	if sent.ID != composed.ID {
		t.Fatalf("the reviewer got delivery %s, want the held task %s", sent.ID, composed.ID)
	}
	wantHolderOpening(t, wantHolderSpecNews(t, sent, pathRoot, 3, 4), pathRoot, opening, false)
	r.wantTold("after the news task was sent, before its turn", pathRoot, record.AudienceHolder, 3, true)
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
	r.wantWorkUnchanged(4, 5, false)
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
	sent := r.delivered(merger)
	prompted := mergerConn.Prompts()
	if len(prompted) != 1 || prompted[0].DeliveryID != sent.ID {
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
	const title = "widget provider retry"
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, title: title, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	clock := &heldClock{}
	r.sup.deps.Clock = clock
	token := mustClaimToken(t, pathRoot, claim.RoleTester)

	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleTester, false))
	tester, conn := r.connect(pathRoot, claim.RoleTester)
	phaseTask := r.delivered(tester)
	r.startTurn(tester)

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.holdTaskLaunches()
	r.run(ofKind(record.OutboxKindDesignChanges))
	newsStarts := r.run(startOf(pathRoot, claim.RoleTester, true))
	if len(newsStarts) != 1 {
		t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(newsStarts))
	}

	if err := tester.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the tester's turn: %v", err)
	}
	if err := tester.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: phaseTask.ID, AgentInvoked: true,
		Error: "overloaded_error", HTTPStatus: 529}); err != nil {
		t.Fatalf("report the provider error of the tester's turn: %v", err)
	}
	owed := tester.Claim().Pending
	if owed == nil || owed.Phase != phase.Testing || owed.Generation != phaseTask.Generation || owed.Entry != phaseTask.Entry ||
		owed.NewsOnly || !owed.ConfirmedAt.IsZero() || owed.ProviderErrorRetries != 1 {
		t.Fatalf("the tester holds %+v after the provider error, want its phase task taken back to be sent again", owed)
	}

	r.later(time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); !still {
		t.Fatal("the tester's news-only start finished while the tester owes its phase task, want it waiting")
	}
	if held := tester.Claim().Pending; held == nil || held.ID != owed.ID {
		t.Fatalf("the tester holds %+v after its news-only start ran again, want the phase task %s the ladder sends again", held, owed.ID)
	}

	if fired := clock.fire(30 * time.Second); fired != 1 {
		t.Fatalf("the ladder's first wait fired %d timers, want the one the provider error armed", fired)
	}
	testwait.Eventually(t, "the phase task sent again", func() bool { return len(conn.Prompts()) == 2 })
	retried := conn.Prompts()
	if retried[1].DeliveryID != owed.ID || retried[1].SendID == "" || retried[1].SendID == retried[0].SendID ||
		!strings.Contains(retried[1].Message, title) {
		t.Fatalf("the tester's second prompt = %+v, want its phase task again under %s with title %q", retried[1], owed.ID, title)
	}

	r.delivered(tester)
	r.startTurn(tester)
	endTurn(r.ctx, t, tester, token)
	r.later(2 * time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); still {
		t.Fatal("the tester's news-only start still waits once the tester holds no task, want it run")
	}
	news := r.delivered(tester)
	wantNewsPrompt(t, promptsAfter(conn, 2), news, "r2")
	if !news.NewsOnly || news.ID == owed.ID {
		t.Fatalf("the tester's third prompt is delivery %s (news-only %t), want a news task distinct from the retried phase task %s",
			news.ID, news.NewsOnly, owed.ID)
	}
	wantHolderSpecNews(t, news, pathRoot, 4, 5)
	r.wantTold("after the news task was sent, before its turn", pathRoot, record.AudienceHolder, 4, true)
}
