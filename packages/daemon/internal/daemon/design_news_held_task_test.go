package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The cases here hold a task carrying news of the approved design on its claim while the record
// moves under it — the gate closes and opens again, the member leaves the phase the claim holds,
// or the turn the task waits behind ends in a provider error — and read, as the newsPathRig cases
// do, the whole way from the fact to the confirmation.

// pendingNewsOf decodes the news machine's pending task carries.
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

// The architect's condition of one delivery of the opening per holder (workflow's
// openingDelivery), when the opening becomes owed after the task that carries the holder's news
// was published.
//
// The reviewer took version 3 of the spec and is owed version 4, and owes no opening: an earlier
// task told it the opening while the change list of 3 to 4 was not yet recorded, so that task
// carried the opening alone. Its phase task's turn is over when the reconcile records the change
// list and queues its news-only start, which publishes a task that carries the change list and no
// opening. A person then requests changes to version 4, which closes the gate, and the reviewer is
// told it closed. The person approves version 4 again before the reviewer takes the task: the
// reviewer is owed news, so it is sent no opened message, and its row records the opening as owed;
// the reconcile queues no news-only start beside the task it has not taken. The take raises the
// version that task told and leaves the opening owed. Once the reviewer holds no task, the sweep's
// reconcile queues the one delivery of the opening, which leads with the opened sentence once, and
// its take clears it. A later version that Dispatch carries approved, which changes ask blocks
// alone, then sends nothing: the reconcile raises what the reviewer took.
func TestAnOpeningOwedAfterAHoldersTaskWasPublishedIsToldOnceByTheNextTask(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		changes := dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}
		if pair.To == 4 {
			changes = dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
				Sections: []dispatch.SectionChange{{Heading: "Design", Change: dispatch.ChangeChanged}}}
		}
		return changes, nil
	}
	token := mustClaimToken(t, pathRoot, claim.RoleReviewer)

	// The reviewer's phase start runs before the reconcile has read the change list of 3 to 4, so
	// its task carries none of it. The reviewer works that task, and its turn ends.
	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleReviewer, false))
	reviewer, _ := r.connect(pathRoot, claim.RoleReviewer)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	r.wantTold("after the reviewer's phase task", pathRoot, record.AudienceHolder, 3, false)

	// Between turns, the reviewer is published the news task.
	before := len(r.sent(reviewer))
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || news.Items[0].To != 4 || len(news.Openings) != 0 {
		t.Fatalf("the reviewer's news task carries %+v, want the item of version 4 and no opening", news)
	}
	news := r.delivered(reviewer)
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 1 || prompted[0].DeliveryID != news.ID {
		t.Fatalf("the reviewer's publishes of its news task = %+v, want the news task, once", prompted)
	}

	// A changes request closes the gate, and the reviewer is told so.
	r.dispatchEvent(intake.DispatchArtifactChangesRequested, 4)
	r.run(ofKind(record.OutboxKindRoleMessage))
	closed := r.publishedTo(token)
	if len(closed) != 1 || !strings.HasPrefix(closed[0], "The design gate of LEGION-800 closed") {
		t.Fatalf("the reviewer's role messages after the changes request = %q, want the one closed message", closed)
	}

	// The person approves version 4 again before the reviewer takes the task.
	mark, before := r.lastRowID(), len(r.sent(reviewer))
	r.dispatchEvent(intake.DispatchArtifactApproved, 4)
	r.wantTold("at the opening", pathRoot, record.AudienceHolder, 3, true)
	r.run(ofKind(record.OutboxKindDesignChanges))
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathRoot, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer since the approval = %+v, want none beside the task it has not taken", addressed)
	}
	if published := r.publishedTo(token); len(published) != 1 {
		t.Fatalf("the reviewer's role topic carried %q, want the closed message alone", published)
	}
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 0 {
		t.Fatalf("the reviewer's publishes after the opening = %+v, want none: the task it holds is published already", prompted)
	}

	// The reviewer takes the task, which told version 4 and no opening.
	r.startTurn(reviewer)
	r.wantTold("after the news task's take", pathRoot, record.AudienceHolder, 4, true)
	endTurn(r.ctx, t, reviewer, token)

	// The sweep's reconcile queues the one delivery of the opening.
	before = len(r.sent(reviewer))
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the opening", len(got))
	}
	told := r.delivered(reviewer)
	prompted := r.sentAfter(reviewer, before)
	if len(prompted) != 1 || prompted[0].DeliveryID != told.ID {
		t.Fatalf("the reviewer's publishes after the sweep = %+v, want the task of the opening, once", prompted)
	}
	const opened = "The design gate of LEGION-800 opened: a person approved version 4 of its spec document (artifact-800)"
	if strings.Count(prompted[0].Message, opened) != 1 {
		t.Fatalf("the reviewer's task of the opening = %q, want it to lead with the opening once, %q", prompted[0].Message, opened)
	}
	r.startTurn(reviewer)
	r.wantTold("after the take of the task of the opening", pathRoot, record.AudienceHolder, 4, false)
	endTurn(r.ctx, t, reviewer, token)

	// A version that changes ask blocks alone, which Dispatch carries approved, sends nothing.
	mark, before = r.lastRowID(), len(r.sent(reviewer))
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after version 5 = %d, want the one its approval queued", len(got))
	}
	r.run(ofKind(record.OutboxKindRoleMessage))
	if addressed := r.seenSince(mark, addressedTo(pathRoot, claim.RoleReviewer, token)); len(addressed) != 0 {
		t.Fatalf("outbox rows addressed to the reviewer after a carried ask-only version = %+v, want none", addressed)
	}
	if prompted := r.sentAfter(reviewer, before); len(prompted) != 0 {
		t.Fatalf("the reviewer's publishes after a carried ask-only version = %+v, want none", prompted)
	}
	r.wantTold("after the carried ask-only version", pathRoot, record.AudienceHolder, 5, false)
}

// architectWithAMembersNews is the rig of the two cases below. A child the root architect owns is
// owed version 5 when its reviewer's completion moves it into accepting, and the reconcile queues
// the root architect's news-only start, whose task carries the child's holder item. holds, where
// given, holds the architect's tasks for its pod (Deps.DeliveryWaits) while it is set. The machines'
// timers wait on a held clock, so the bound for a take never runs out while a case is between the
// publish and the take.
func architectWithAMembersNews(t *testing.T, holds *atomic.Bool) (*newsPathRig, *supervise.Machine, claim.Token) {
	t.Helper()
	r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Implementing}, pathMember{key: pathChild, parent: pathRoot, at: phase.Reviewing})
	r.sup.deps.Clock = &heldClock{}
	r.told(pathRoot, record.AudienceHolder, 5)
	r.told(pathChild, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 5)
	architectToken := mustClaimToken(t, pathRoot, claim.RoleArchitect)
	if holds != nil {
		r.sup.deps.DeliveryWaits = func(c supervise.Claim, _ bool, _ string) error {
			if c.Token == architectToken && holds.Load() {
				return errors.New("the architect's pod is being replaced")
			}
			return nil
		}
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot,
		Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	r.run(startOf(pathRoot, claim.RoleArchitect, false))
	architect, _ := r.connect(pathRoot, claim.RoleArchitect)

	// The child's review ends; it stands in accepting, and the architect is queued its news task.
	r.complete(pathChild)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move into accepting = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleArchitect, true)); len(got) != 1 {
		t.Fatalf("the root architect's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	architect.Wait()
	if news := pendingNewsOf(t, architect); len(news.Items) != 1 || news.Items[0].Issue != pathChild || news.Items[0].Audience != record.AudienceHolder {
		t.Fatalf("the architect's news task carries %+v, want the holder item of %s", news, pathChild)
	}
	return r, architect, architectToken
}

// signOffAndMerge is the root architect signing the child off and the child's retro completing,
// which leaves the child standing in merging, out of the accepting step its architect held. The
// sign-off names the root's architect, the child's generation and its run of accepting, as the
// route reads them (api's signOff).
func (r *newsPathRig) signOffAndMerge(architectToken claim.Token) {
	r.t.Helper()
	var entry record.StepEntry
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := record.NewStore().Issue(r.ctx, tx, pathChild)
		if err != nil || recorded == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", pathChild, err, recorded != nil)
		}
		entry, err = record.NewStore().OpenStep(r.ctx, tx, pathChild, recorded.Generation, "")
		return err
	}); err != nil {
		r.t.Fatalf("read %s's run of accepting: %v", pathChild, err)
	}
	signOff := intake.SignOff{Issue: pathChild, By: architectToken, Generation: readIssue(r.t, r.pool, pathChild).Generation, Entry: entry}
	applyFact(r.t, r.pool, "api", "sign-off-"+pathChild, signOff, r.engine, r.admission)
	r.complete(pathChild)
	if issue := readIssue(r.t, r.pool, pathChild); issue.Phase != phase.Merging {
		r.t.Fatalf("%s stands in %s after its retro's completion, want merging", pathChild, issue.Phase)
	}
}

// A holder item an architect's task carries is told only while that architect holds the member's
// phase, which it does while the member stands in accepting (Design 6: the merger reads what
// changed before it merges), and a send renders the task's news against the record as it stands
// then (the daemon's designNews).
//
// The root architect's news task, carrying the child's holder item, waits while the architect's pod
// is replaced (Deps.DeliveryWaits). Meanwhile the architect signs the child off, the child's retro
// completes, and the child stands in merging, where the merger's start attaches the same news. When
// the hold ends, the send finds nothing the architect still holds to tell, and the task is retired
// unpublished. So the child's holder row still says version 4, and the merger's task, published
// when the merger comes up, carries the change list; its take raises the row.
func TestAMemberThatLeftAcceptingBeforeItsArchitectsSendIsToldByItsMerger(t *testing.T) {
	t.Parallel()
	var holds atomic.Bool
	holds.Store(true)
	r, architect, architectToken := architectWithAMembersNews(t, &holds)
	if sent := r.sent(architect); len(sent) != 0 {
		t.Fatalf("the architect was published %+v while its pod is replaced, want nothing", sent)
	}
	r.signOffAndMerge(architectToken)
	if got := r.run(startOf(pathChild, claim.RoleMerger, false)); len(got) != 1 {
		t.Fatalf("the merger's start rows = %d, want the one the move wrote", len(got))
	}

	holds.Store(false)
	r.hello(architect)
	if held := architect.Claim().Pending; held != nil {
		t.Fatalf("the architect holds %+v once its hold ended, want its task retired: it names only a member the architect no longer holds", held)
	}
	if sent := r.sent(architect); len(sent) != 0 {
		t.Fatalf("the architect was published %+v, want nothing: its task named only a member it no longer holds", sent)
	}

	merger, _ := r.connect(pathChild, claim.RoleMerger)
	sent := r.delivered(merger)
	prompted := r.sent(merger)
	if len(prompted) != 1 || prompted[0].DeliveryID != sent.ID {
		t.Fatalf("the merger's publishes = %+v, want its task, once", prompted)
	}
	for _, want := range []string{"version 5, since version 4, which your phase last took", `"Design" changed`, `"r2" changed`} {
		if !strings.Contains(prompted[0].Message, want) {
			t.Fatalf("the merger's task = %q, want it to say %q: the architect's task never told the member's news", prompted[0].Message, want)
		}
	}
	r.wantTold("before the merger's turn took its task", pathChild, record.AudienceHolder, 4, false)
	r.startTurn(merger)
	r.wantTold("after the merger's take of its task", pathChild, record.AudienceHolder, 5, false)
}

// What a late take of an architect's task credits once the member it told has left accepting: the
// news the message it took carried (supervise's Delivery.Carried, confirmCarrying), with no question
// whether the architect still holds the member. The store counts each item of that copy while the
// record holds the item's run (the SQL function design_news_current) and folds it into the told
// rows once the turn ran (settleDesignNews). Only a send renders the news against the record as it
// stands then, and a task already published is not sent again.
//
// The root architect's news task, carrying the child's holder item of version 4 to 5, is published
// at once, while the architect holds the child in accepting. The architect signs the child off and
// the child's retro completes, so the child stands in merging, before the architect takes the task.
// The take credits the child's accepting record, not the merger's separate record. The turn's
// end makes that credit final, and the root's own rows stay at 5.
func TestAnArchitectsLateTakeOfATaskPublishedWhileItHeldTheMemberCreditsWhatItCarried(t *testing.T) {
	t.Parallel()
	r, architect, architectToken := architectWithAMembersNews(t, nil)
	sent := r.delivered(architect)
	if published := r.sent(architect); len(published) != 1 || published[0].DeliveryID != sent.ID {
		t.Fatalf("the architect's publishes = %+v, want its news task, once, while it holds the child", published)
	}
	var copy record.DeliveryNews
	if err := json.Unmarshal(sent.Carried, &copy); err != nil || len(copy.Items) != 1 ||
		copy.Items[0].Issue != pathChild || copy.Items[0].Audience != record.AudienceHolder ||
		copy.Items[0].Agent != "" || copy.Items[0].To != 5 {
		t.Fatalf("the published copy carries %+v (%v), want version 5 for the child's accepting record", copy, err)
	}
	wantAccepting := func(when string, version int) {
		t.Helper()
		var rows []record.DesignTold
		r.inTx(func(tx pgx.Tx) error {
			var err error
			rows, err = r.records.TreeTold(r.ctx, tx, pathRoot)
			return err
		})
		// The owner's accepting step has no named agent and uses the issue's own row.
		row := record.ToldRow(rows, pathChild, record.AudienceHolder, "")
		if got, known := row.Took(record.DesignStepSpec); !known || got != version || row.OpeningOwed {
			t.Fatalf("%s: the child's accepting record holds %+v, want version %d and no opening owed", when, row, version)
		}
	}
	r.signOffAndMerge(architectToken)
	if held := architect.Claim().Pending; held == nil || held.ID != sent.ID || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect holds %+v once the child left accepting, want its news task %s, untaken", held, sent.ID)
	}
	r.wantTold("before the architect's late take", pathChild, record.AudienceHolder, 4, false)
	wantAccepting("before the architect's late take", 4)

	r.startTurn(architect)
	wantRows := func(when string) {
		t.Helper()
		wantAccepting(when, 5)
		r.wantTold(when, pathChild, record.AudienceHolder, 4, false)
		r.wantTold(when, pathRoot, record.AudienceHolder, 5, false)
		r.wantTold(when, pathRoot, record.AudienceArchitect, 5, false)
	}
	wantRows("after the architect's late take")
	endTurn(r.ctx, t, architect, architectToken)
	if held := architect.Claim().Pending; held != nil {
		t.Fatalf("the architect holds %+v after its turn ended, want its task retired", held)
	}
	wantRows("after the architect's turn made the credit final")
}

// A news-only start that reaches a claim whose turn is working its phase task does not take that
// task's place: the task is still the turn's, and a turn whose last answer stops on the provider's
// failure keeps it and publishes it again. The start waits on its backoff, also while the task is
// owed again on the provider error's ladder, and its news goes once the claim holds no task.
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
	tester, _ := r.connect(pathRoot, claim.RoleTester)
	phaseTask := r.delivered(tester)
	r.startTurn(tester)

	// Version 5 is approved while the turn runs, and the tester's news-only start reaches it.
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	newsStarts := r.run(startOf(pathRoot, claim.RoleTester, true))
	if len(newsStarts) != 1 {
		t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(newsStarts))
	}

	// The turn's last answer stops on the provider's failure, and the turn ends.
	if err := tester.Handle(r.ctx, supervise.StreamAnswered{Claim: token, Model: workedProvider + "/" + workedModel,
		StopReason: "error", Generation: tester.Claim().Generation}); err != nil {
		t.Fatalf("report the provider error of the tester's turn: %v", err)
	}
	if err := tester.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the tester's turn: %v", err)
	}
	owed := tester.Claim().Pending
	if owed == nil || owed.Task != phaseTask.Task || !owed.ConfirmedAt.IsZero() || owed.ProviderErrorRetries != 1 {
		t.Fatalf("the tester holds %+v after the provider error, want its phase task kept to be published again", owed)
	}

	// The news-only start runs again while the ladder waits, and still waits.
	r.later(time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); !still {
		t.Fatal("the tester's news-only start finished while the tester owes its phase task, want it waiting")
	}
	if held := tester.Claim().Pending; held == nil || held.ID != owed.ID {
		t.Fatalf("the tester holds %+v after its news-only start ran again, want the phase task %s the ladder sends again", held, owed.ID)
	}

	// The ladder's wait ends, and the phase task is published again.
	if fired := clock.fire(30 * time.Second); fired != 1 {
		t.Fatalf("the ladder's first wait fired %d timers, want the one the provider error armed", fired)
	}
	testwait.Eventually(t, "the phase task published again", func() bool { return len(r.sent(tester)) == 2 })
	again := r.sent(tester)[1]
	if again.DeliveryID != owed.ID || !strings.Contains(again.Message, phaseTask.Task) {
		t.Fatalf("the tester's second publish = %+v, want its phase task again under %s", again, owed.ID)
	}

	// The agent takes the task published again and its turn ends; the news-only start then
	// reaches a claim that holds no task, and its news is published.
	r.delivered(tester)
	r.startTurn(tester)
	endTurn(r.ctx, t, tester, token)
	r.later(2 * time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); still {
		t.Fatal("the tester's news-only start still waits once the tester holds no task, want it run")
	}
	news := r.delivered(tester)
	if prompted := r.sent(tester); len(prompted) != 3 || prompted[2].DeliveryID != news.ID ||
		!strings.Contains(prompted[2].Message, "version 5, since version 4, which your phase last took") {
		t.Fatalf("the tester's publishes = %+v, want the news task third, telling version 5", prompted)
	}
}
