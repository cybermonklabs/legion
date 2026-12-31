package daemon

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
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

// rounds runs every waiting look, start and message the number of times given, and says how many rows it saw begin.
func (o *j2Orders) rounds(times int) (made int64) {
	o.t.Helper()
	first := o.lastRowID()
	for range times {
		for _, row := range o.queued() {
			if _, _, held := rowUnder(o.t, o.pool, row.id); held {
				o.note("runs %s", o.named(row))
				o.runID(row.id)
			}
		}
	}
	return o.lastRowID() - first
}

func (o *j2Orders) approvesNext() {
	o.t.Helper()
	o.propose()
	o.approveLatest()
}

func (o *j2Orders) runKind(kinds ...record.OutboxKind) {
	o.t.Helper()
	for _, kind := range kinds {
		for _, row := range o.queued() {
			if row.kind == kind {
				o.note("runs %s", o.named(row))
				o.runID(row.id)
			}
		}
	}
}

func (o *j2Orders) sentTo(a *j2Agent, words string) (keys map[string]int) {
	keys = map[string]int{}
	for _, h := range o.heard {
		if h.agent == a && strings.Contains(h.text, words) {
			keys[h.key]++
		}
	}
	return keys
}

// TestJudge2AStoppedWorkerWhosePhaseMoves: a person stopped the tester, news waits for it, and its phase is over.
func TestJudge2AStoppedWorkerWhosePhaseMoves(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("the design is approved before the move=%t", before), func(t *testing.T) {
			t.Parallel()
			o := j2New(t, 1, false)
			o.sets()
			tester := o.agents[1]
			o.personStops(tester)
			if before {
				o.approvesNext()
				o.rounds(2)
			}
			o.note("the tester's phase is over")
			o.complete(pathRoot)
			if at := readIssue(t, o.pool, pathRoot).Phase; at != phase.Reviewing {
				t.Fatalf("UNKNOWN: the root stands in %s, want reviewing", at)
			}
			if !before {
				o.approvesNext()
			}
			made := o.rounds(12)
			if made > 12 {
				o.bad("12 rounds made %d rows for a stopped tester whose phase is over", made)
			}
			if heard := o.sentTo(tester, "version 5"); len(heard) != 0 {
				o.bad("the stopped tester heard of version 5: %v", heard)
			}
			reviewer := mustClaimToken(t, pathRoot, claim.RoleReviewer)
			machine, found := o.sup.Machine(reviewer)
			if !found {
				t.Fatalf("UNKNOWN: no claim of the reviewer; the order:\n%s\n%s", strings.Join(o.order, "\n"), o.logs.String())
			}
			next := &j2Agent{name: "reviewer", role: claim.RoleReviewer, token: reviewer, told: []j2Told{{pathRoot, record.AudienceHolder}}, entry: 1}
			o.agents = append(o.agents, next)
			o.answers(next)
			o.rounds(6)
			o.rounds(4)
			for _, kind := range []string{"version", "opening"} {
				said := 0
				for _, h := range o.heard {
					if h.agent == next && h.news.of(kind, next.told[0]) > 0 {
						said++
					}
				}
				if said != 1 {
					o.bad("the reviewer, which is %s, heard the %s of version 5 %d times, want once", machine.Claim().State, kind, said)
				}
			}
			if took, _ := o.toldOf(pathRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != 5 {
				o.bad("the holder of the root counts as told of version %d, want 5", took)
			}
			if left := o.queued(); len(left) != 0 {
				o.bad("%d rows are left: %v", len(left), left)
			}
			o.report()
		})
	}
}

// TestJudge2AFailedWorkerWhosePhaseMoves: a message with news waits for a tester whose launches ran out, and its phase
// ends. The reviewer hears the news, the message starts nobody and queues nothing, and it ends when the issue leaves.
func TestJudge2AFailedWorkerWhosePhaseMoves(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"done", "icebox"} {
		t.Run("the issue is then "+status, func(t *testing.T) {
			t.Parallel()
			judge2FailedWorkerWhosePhaseMoves(t, status)
		})
	}
}

// judge2FailedWorkerWhosePhaseMoves ends the claim as the outbox does: an issue that is done is closed (issue_close),
// any other way out ends the session (end_session), which leaves a failed claim as it is until the tree closes.
func judge2FailedWorkerWhosePhaseMoves(t *testing.T, status string) {
	o := j2New(t, 1, false)
	o.sets()
	tester := o.agents[1]
	o.approvesNext()
	o.runKind(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	o.processEnds(tester, true)
	if c, _, _ := o.claimOf(tester); c.State != supervise.StateFailed {
		t.Fatalf("UNKNOWN: the tester is %s, want failed", c.State)
	}
	messages := func() (rows []string) {
		for _, row := range o.queued() {
			if row.kind == record.OutboxKindAgentMessage && o.tokenOf(row) == tester.token {
				rows = append(rows, o.named(row))
			}
		}
		return rows
	}
	if waits := messages(); len(waits) != 1 {
		t.Fatalf("UNKNOWN: these messages wait for the failed tester: %v, want one", waits)
	}
	o.note("the tester's phase is over")
	o.complete(pathRoot)
	o.approvesNext()
	made := o.rounds(12)
	waits := messages()
	t.Logf("OBSERVED: 12 rounds made %d rows; for the failed tester wait %v", made, waits)
	if made > 14 || len(waits) > 1 {
		o.bad("12 rounds made %d rows, and %v wait for the failed tester", made, waits)
	}
	if c, _, _ := o.claimOf(tester); c.State != supervise.StateFailed {
		o.bad("the failed tester is %s, and nobody started it", c.State)
	}
	reviewer := mustClaimToken(t, pathRoot, claim.RoleReviewer)
	next := &j2Agent{name: "reviewer", role: claim.RoleReviewer, token: reviewer, told: []j2Told{{pathRoot, record.AudienceHolder}}, entry: 1}
	o.agents = append(o.agents, next)
	o.answers(next)
	o.rounds(6)
	if took, _ := o.toldOf(pathRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != o.approved {
		o.bad("the holder of the root counts as told of version %d, want %d", took, o.approved)
	}
	if heard := o.sentTo(next, "since version 4"); len(heard) != 1 {
		o.bad("the reviewer heard the changed versions under these keys: %v, want one", heard)
	}
	if _, err := o.pool.Exec(o.ctx, `update issues set status = $2, dispatch_status = $2 where key = $1`, pathRoot, status); err != nil {
		t.Fatal(err)
	}
	_, machine, _ := o.claimOf(tester)
	ends := func(event supervise.Event) {
		o.note("the issue is %s, and the tester's claim gets %T", status, event)
		if err := machine.Handle(o.ctx, event); err != nil {
			t.Fatal(err)
		}
		o.settled()
		o.rounds(4)
		c, _, _ := o.claimOf(tester)
		t.Logf("OBSERVED: the issue is %s; after %T the claim is %s and over=%t, and for it wait %v", status, event, c.State, c.Over, messages())
	}
	if status == "done" {
		ends(supervise.RequestIssueClose{Claim: tester.token})
	} else {
		ends(supervise.RequestEnd{Claim: tester.token, Release: true, Reason: "its issue left the workflow"})
		ends(supervise.RequestTreeClose{Claim: tester.token})
	}
	if waits := messages(); len(waits) != 0 {
		c, _, _ := o.claimOf(tester)
		o.bad("the issue left the workflow and these messages still wait for the failed tester, whose claim is %s and over=%t: %v", c.State, c.Over, waits)
	}
	o.report()
}

// TestJudge2AStoppedArchitectWhoseRootLeftTheWorkflow writes the state by hand: the root is parked and does not linger.
func TestJudge2AStoppedArchitectWhoseRootLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, false)
	o.sets()
	architect := o.agents[0]
	o.personStops(architect)
	o.approvesNext()
	o.rounds(2)
	if _, err := o.pool.Exec(o.ctx, `update issues set status = 'icebox', dispatch_status = 'icebox' where key = $1`, pathRoot); err != nil {
		t.Fatal(err)
	}
	o.note("the root is parked, with no linger")
	made := o.rounds(12)
	t.Logf("OBSERVED: 12 rounds made %d rows; %d are left", made, len(o.queued()))
	// No order of real events was found that leaves the root out of the workflow with no linger and with its architect's
	// claim over (each way out of the workflow lingers, or the operator holds the tree). So this only says what is seen.
	if made > 12 {
		t.Logf("OBSERVED: the look and the message queue each other for this state")
	}
}

// TestJudge2TheWordsOfALaunchThatFails: own words with news wait while the architect launches, and its launches run out.
func TestJudge2TheWordsOfALaunchThatFails(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("a newer version while it is failed=%t", replaced), func(t *testing.T) {
			t.Parallel()
			o := j2New(t, 1, false)
			o.sets()
			architect := o.agents[0]
			o.approvesNext()
			o.architectStarts()
			o.runKind(record.OutboxKindSupervise)
			o.processEnds(architect, true)
			if c, _, _ := o.claimOf(architect); c.State != supervise.StateFailed {
				t.Fatalf("UNKNOWN: the architect is %s, want failed", c.State)
			}
			if replaced {
				o.approvesNext()
			}
			o.rounds(4)
			o.personRetries(architect)
			o.answers(architect)
			o.rounds(6)
			if heard := o.sentTo(architect, "Own words 2."); len(heard) != 1 {
				o.bad("the architect heard its start under %d keys, want one", len(heard))
			}
			if took, _ := o.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec); took != o.approved {
				o.bad("the architect was told of version %d, want %d; %d rows wait", took, o.approved, len(o.queued()))
			}
			o.report()
		})
	}
}

// TestJudge2AStartWithATaskLiftsAStopAndIsHeardOnce is R22's last sentence and R28: news waits for a stopped agent,
// and then a start with a task comes.
func TestJudge2AStartWithATaskLiftsAStopAndIsHeardOnce(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, true)
	o.sets()
	architect := o.agents[0]
	o.personStops(architect)
	o.approvesNext()
	o.rounds(3)
	if c, _, _ := o.claimOf(architect); !c.StopHolds() || c.State != supervise.StateQueued {
		o.bad("news alone left the stopped architect %s with its stop=%t", c.State, c.StopHolds())
	}
	o.architectStarts()
	o.rounds(2)
	if c, _, _ := o.claimOf(architect); c.StopHolds() || c.State == supervise.StateQueued {
		o.bad("a start with a task left the architect %s with its stop=%t", c.State, c.StopHolds())
	}
	o.answers(architect)
	o.rounds(4)
	if task, news := o.sentTo(architect, "Own words 2."), o.sentTo(architect, "version 5"); len(task) != 1 || len(news) != 1 {
		o.bad("the architect heard its task under %d keys and version 5 under %d, want one of each", len(task), len(news))
	}
	o.report()
}

// TestJudge2TheTestersEntryBesideWaitingNews: the tester's own task comes by command, so its start says only news.
func TestJudge2TheTestersEntryBesideWaitingNews(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{false, true} {
		t.Run(fmt.Sprintf("news waits before the start=%t", waits), func(t *testing.T) {
			t.Parallel()
			o := j2New(t, 1, false)
			o.sets()
			tester := o.agents[1]
			o.approvesNext()
			if waits {
				o.runKind(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			}
			o.testerEntersAgain()
			o.runKind(record.OutboxKindSupervise)
			o.approvesNext()
			o.rounds(6)
			o.answers(tester)
			o.rounds(4)
			versions := map[int]int{}
			for _, h := range o.heard {
				if version := h.news.of("version", tester.told[0]); h.agent == tester && version > 0 {
					versions[version]++
				}
			}
			if !maps.Equal(versions, map[int]int{6: 1}) {
				o.bad("the tester heard of these versions, each so many times: %v, want version 6 once", versions)
			}
			if left := o.queued(); len(left) != 0 {
				o.bad("%d rows are left: %v", len(left), left)
			}
			o.report()
		})
	}
}

// TestJudge2AMessageAnOlderDaemonStoredIsNoWaitingNews: question 6. An older daemon counted its agent as told when it
// stored the words, so such a message must neither hold back newer news nor be counted as one with news.
func TestJudge2AMessageAnOlderDaemonStoredIsNoWaitingNews(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, false)
	o.sets()
	architect := o.agents[0]
	o.personStops(architect)
	id := enqueueID(t, o.pool, o.records, mustOutboxRow(t, pathRoot, record.AgentMessage{Role: claim.RoleArchitect, Start: true,
		Text: "OLDER version 4"}, time.Now()))
	o.note("message %d is one that an older daemon stored", id)
	o.approvesNext()
	o.rounds(3)
	o.personRetries(architect)
	o.answers(architect)
	o.rounds(4)
	if older, newer := o.sentTo(architect, "OLDER"), o.sentTo(architect, "version 5"); len(older) != 1 || len(newer) != 1 {
		o.bad("the architect heard the older words under %d keys and version 5 under %d, want one of each", len(older), len(newer))
	}
	o.report()
}

// TestJudge2ManyLooksAtOnce: looks that ran and are not ended, beside a send whose answer is lost.
func TestJudge2ManyLooksAtOnce(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, true)
	o.sets()
	architect := o.agents[0]
	o.approvesNext()
	o.runKind(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	o.lose = 1
	o.runKind(record.OutboxKindAgentMessage)
	o.asksForChanges()
	o.approveLatest()
	for _, row := range o.queued() {
		if row.kind == record.OutboxKindDesignChanges {
			o.note("begins %s", o.named(row))
			o.begin(row.id)
		}
	}
	o.runKind(record.OutboxKindAgentMessage)
	for len(o.begun) > 0 {
		o.end(0)
	}
	o.rounds(6)
	o.atRest()
	if keys := o.sentTo(architect, "version 5"); len(keys) > 2 {
		o.bad("the architect heard of version 5 under %d keys, want at most the lost one and its follower", len(keys))
	}
	o.report()
}

// TestJudge2AFailedArchitectOfTypedWordsHearsTheNewestNews is the old way in the order of
// TestJudge2AFailedArchitectsNewsIsNotLost: the news waits as a typed task behind a turn.
func TestJudge2AFailedArchitectOfTypedWordsHearsTheNewestNews(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, false)
	o.sup.deps.TaskByCommand = func(supervise.Claim) bool { return false }
	architect := o.agents[0]
	o.architectStarts()
	o.runKind(record.OutboxKindSupervise)
	machine, _ := o.connect(pathRoot, claim.RoleArchitect)
	o.settled()
	o.startTurn(machine)
	endTurn(o.ctx, t, machine, architect.token)
	ownTurn(o.ctx, t, machine, architect.token)
	o.approvesNext()
	o.runKind(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	if p := machine.Claim().Pending; p == nil || !p.NewsOnly {
		t.Fatalf("UNKNOWN: the typed architect holds %+v, want its news behind the turn", p)
	}
	o.processEnds(architect, true)
	if c := machine.Claim(); c.State != supervise.StateFailed {
		t.Fatalf("UNKNOWN: the typed architect is %s, want failed", c.State)
	}
	o.approvesNext()
	o.rounds(3)
	t.Logf("OBSERVED: while it is failed it holds %+v", machine.Claim().Pending)
	o.personRetries(architect)
	machine, conn := o.connect(pathRoot, claim.RoleArchitect)
	applyFact(t, o.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", architect.token, machine.Claim().Generation),
		intake.ClaimReady{Issue: pathRoot, Role: architect.role, Launch: machine.Claim().Generation}, o.engine, o.admission)
	for range 4 {
		o.settled()
		if p := machine.Claim().Pending; p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() {
			o.startTurn(machine)
			endTurn(o.ctx, t, machine, architect.token)
		}
		o.rounds(2)
	}
	took, _ := o.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec)
	t.Logf("OBSERVED: the typed architect was told of version %d of %d; its prompts: %d", took, o.approved, len(conn.Prompts()))
	if took != o.approved {
		o.bad("the typed architect was told of version %d, want %d; %d rows wait", took, o.approved, len(o.queued()))
	}
	o.report()
}

// TestJudge2TheNewWayAsksOnlyForItsOwnAgents: R18. The same orders with agents of typed words: no message is stored.
func TestJudge2TheNewWayAsksOnlyForItsOwnAgents(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, false)
	o.sup.deps.TaskByCommand = func(supervise.Claim) bool { return false }
	o.architectStarts()
	o.runKind(record.OutboxKindSupervise)
	machine, conn := o.connect(pathRoot, claim.RoleArchitect)
	o.settled()
	if p := machine.Claim().Pending; p == nil || len(conn.Prompts()) != 1 {
		t.Fatalf("UNKNOWN: the typed architect holds %+v after %d prompts, want its start typed", p, len(conn.Prompts()))
	}
	o.startTurn(machine)
	endTurn(o.ctx, t, machine, o.agents[0].token)
	if err := machine.Handle(o.ctx, supervise.RequestStop{Claim: o.agents[0].token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatal(err)
	}
	o.settled()
	o.approvesNext()
	o.runKind(record.OutboxKindDesignChanges)
	starts, messages := 0, 0
	for _, row := range o.queued() {
		switch payload := row.payload.(type) {
		case record.SuperviseRequest:
			if payload.News && payload.Role == claim.RoleArchitect {
				starts++
			}
		case record.AgentMessage:
			messages++
		}
	}
	if starts != 1 || messages != 0 || len(o.heard) != 0 {
		o.bad("the news of a stopped architect of typed words made %d starts and %d messages, and %d were sent; want one start", starts, messages, len(o.heard))
	}
	o.report()
}

// TestJudge2ANewGenerationWhileNewsWaits: the root runs again while news waits for its stopped architect.
func TestJudge2ANewGenerationWhileNewsWaits(t *testing.T) {
	t.Parallel()
	o := j2New(t, 1, false)
	o.sets()
	architect := o.agents[0]
	o.personStops(architect)
	o.personStops(o.agents[1])
	o.approvesNext()
	o.rounds(3)
	again := *readIssue(t, o.pool, pathRoot)
	again.Generation++
	o.note("the root runs again, as generation %d", again.Generation)
	o.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(o.ctx, `update issues set generation = $2 where key = $1`, pathRoot, again.Generation)
		return err
	})
	made := o.rounds(12)
	t.Logf("OBSERVED: 12 rounds made %d rows; left: %v", made, o.queued())
	if made > 24 {
		o.bad("12 rounds made %d rows", made)
	}
	messages := 0
	for _, row := range o.queued() {
		if row.kind == record.OutboxKindAgentMessage {
			messages++
		}
	}
	if messages > 2 {
		o.bad("%d messages wait for two stopped agents", messages)
	}
	o.personRetries(architect)
	o.answers(architect)
	o.rounds(6)
	if took, _ := o.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec); took != 5 {
		o.bad("the architect was told of version %d, want 5", took)
	}
	if keys := o.sentTo(architect, "version 5"); len(keys) != 1 {
		o.bad("the architect heard of version 5 under %d keys, want one", len(keys))
	}
	o.report()
}

const (
	judge2RepositoryTests = "^(" +
		"TestTheWordsOfAStartThatNoLongerHoldEndUnsent|" +
		"TestAnOlderLookNeverReachesAWorkerAfterANewerOne|" +
		"TestTheWordsOfAStartWaitWhileACheckOfThemFails|" +
		"TestTheWordsOfAStartReachTheRetrosAgentThatAProjectReleaseStopped|" +
		"TestAPersonsStopKeepsTheWordsOfARetroForItsNextRun|" +
		"TestTheWordsOfARetroNameThePlansTextAndTheWorkingCopyOfTheirSend|" +
		"TestTheWordsOfAStartEndWhenTheirClaimIsOverForGood|" +
		"TestTheNewsOfTheDesignStartsNoArchitectThatAPersonStopped|" +
		"TestAStartOfNewsLiftsNoStop|" +
		"TestTheNewsOfManyApprovalsWaitsInOneMessage|" +
		"TestAStoppedArchitectOfTypedWordsIsStartedByNewsAsBefore|" +
		"TestAnOpeningBetweenASendAndItsEndReachesTheArchitect|" +
		"TestNewsWhoseSendHadNoAnswerIsRepeatedUnderOneKey|" +
		"TestOneOtherWordInNewsIsAnotherMessage|" +
		"TestAnAgentReadsEachPieceOfNewsOnceInItsNewestWords|" +
		"TestAStartBesideWaitingNewsStoresOnlyItsOwnWords|" +
		"TestTheArchitectsOwnRetroBesideWaitingNewsStoresOnlyItsOwnWords|" +
		"TestALookThatIsNotFinishedDoesNotStandForTheNextOne|" +
		"TestNewsOutlivesTheWordsThatEnvoyRefusesForGood|" +
		"TestALaunchingArchitectHasOneMessageOfTheApprovedDesign|" +
		"TestNewsOfWordsThatEndUnsentIsLookedAtAgain|" +
		"TestNewsOfAFailedArchitectReachesItAfterAPersonsRetry|" +
		"TestAnOpeningAfterAFailedFinishReachesTheAgent|" +
		"TestWordsThatChangedAfterAFailedFinishReachTheAgent|" +
		"TestNewsReplacedAfterAFailedFinishIsQueuedAnew|" +
		"TestAnOlderDesignMessageNeverFollowsItsReplacement|" +
		"TestAPersonsAnswerIsForTheArchitectThatWaited|" +
		"TestTheWordsOfAWaitHoldWhileItsAgentLaunches|" +
		"TestTheWordsAnOlderDaemonStoredAreSentAsBefore|" +
		"TestTheWordsOfARetroByCommandCarryItsStepGuidance|" +
		"TestAPersonsAnswerReachesATypedArchitectThatWorksAnotherRolesTask|" +
		"TestAKeptApprovalReachesAnArchitectOnAnImplementersClaimOnce|" +
		"TestWhatOnlyAStartRowSaysReachesAnArchitectByCommand|" +
		"TestAnOpeningOfTheGateAfterItsNewsWasReadStaysOwed|" +
		"TestTheEndsOfAStartAndItsMessageWaitForAPassBeforeTheirFirstRow|" +
		"TestAStartEndsOnlyWhenItsWordsAreStored|" +
		"TestWhatOnlyAStartRowSaysReachesAWorkerByCommand|" +
		"TestAWorkersStepSaysNothingBesideItsTask|" +
		"TestTheWordsOfAStartOutliveADaemonThatDies|" +
		"TestTheWordsOfAStartGoToTheSessionThatRuns|" +
		"TestTheWordsOfAStartEndWithTheirClaim" +
		")$"
	judge2OwnTests = "^(TestJudge2RandomOrders|TestJudge2AStopped.*|TestJudge2AStart.*|TestJudge2TheTesters.*|TestJudge2AMessage.*|TestJudge2Many.*|TestJudge2TheNewWay.*|TestJudge2ANew.*|TestJudge2TheWords.*|TestJudge2AFailed.*|TestJudge2SharedAFailed.*|TestJudge2WhatASecond.*|TestJudge2AnOpening.*|TestJudgeWordsThatChangeBack)$"
)

var judge2FaultNames = []string{
	"task-ignores-waiting-news",
	"own-words-dropped",
	"a-look-joins-one-that-ran",
	"no-look-after-a-task-with-news",
	"a-stop-is-not-seen-by-the-look",
	"news-of-a-stopped-agent-is-not-marked-as-news-alone",
	"a-task-is-replaced-by-newer-news",
	"told-of-the-news-of-now",
	"a-newer-opening-replaces-nothing",
	"two-names-are-two-agents",
	"other-words-keep-the-key",
	"the-key-forgets-the-key-before",
	"the-look-asks-only-for-the-architect",
	"the-look-never-asks",
	"no-look-after-a-refusal",
	"no-look-at-the-stop-fence",
	"no-look-at-the-machines-stop",
	"no-look-after-a-launch-cut-short",
	"news-of-a-failed-agent-ends",
	"the-tree-is-read-again",
	"an-old-picture-under-new-words",
	"the-picture-forgets-what-changed",
}

// TestJudge2Faults runs this test program again for each planted fault, first against the repository's tests and then
// against the judge's own. It prints what goes red; it fails only when it could not run.
func TestJudge2FaultsOne(t *testing.T)   { judge2Faults(t, judge2FaultNames[:7]) }
func TestJudge2FaultsTwo(t *testing.T)   { judge2Faults(t, judge2FaultNames[7:14]) }
func TestJudge2FaultsThree(t *testing.T) { judge2Faults(t, judge2FaultNames[14:]) }

func judge2Faults(t *testing.T, faults []string) {
	turns := regexp.MustCompile(`^=== (?:RUN|NAME|CONT) +(\S+)`)
	red := func(fault, tests string) map[string]string {
		run := exec.CommandContext(t.Context(), os.Args[0], "-test.run", tests, "-test.count=1", "-test.timeout=10m", "-test.v")
		run.Env = append(os.Environ(), "JUDGE_FAULT="+fault, "JUDGE_SEEDS=25")
		out, err := run.CombinedOutput()
		failed, said, passed, at := map[string]string{}, map[string]string{}, 0, ""
		for line := range strings.SplitSeq(string(out), "\n") {
			trimmed := strings.TrimSpace(line)
			switch {
			case turns.MatchString(line):
				at = turns.FindStringSubmatch(line)[1]
			case strings.HasPrefix(trimmed, "--- PASS: "):
				passed++
			case strings.HasPrefix(trimmed, "--- FAIL: "):
				failed[strings.Fields(trimmed)[2]] = ""
			case strings.HasPrefix(line, "    ") && strings.Contains(line, "_test.go:") && !strings.Contains(line, "OBSERVED") && !strings.Contains(line, " events, "):
				said[at] = fmt.Sprintf("%.420s", trimmed)
			}
		}
		for name := range failed {
			failed[name] = said[name]
		}
		if passed+len(failed) == 0 {
			t.Errorf("UNKNOWN: the run of %q against %s ran nothing: %v\n%.3000s", fault, tests, err, out)
		}
		t.Logf("FAULT %q: %d passed, %d red (%v)", fault, passed, len(failed), err)
		return failed
	}
	base := map[string]map[string]string{}
	for _, tests := range []string{judge2RepositoryTests, judge2OwnTests} {
		base[tests] = red("none", tests)
		for _, name := range slices.Sorted(maps.Keys(base[tests])) {
			t.Logf("  WITHOUT A FAULT red: %s: %s", name, base[tests][name])
		}
	}
	for _, fault := range faults {
		for whose, tests := range map[string]string{"the repository's": judge2RepositoryTests, "the judge's": judge2OwnTests} {
			failed, only := red(fault, tests), 0
			for _, name := range slices.Sorted(maps.Keys(failed)) {
				if _, before := base[tests][name]; before {
					continue
				}
				if only++; only <= 12 {
					t.Logf("  FAULT %s, %s test red: %s: %s", fault, whose, name, failed[name])
				}
			}
			t.Logf("  FAULT %s: %d of %s tests are red only with it", fault, only, whose)
		}
	}
}

// TestJudge2AnOpeningBetweenTwoTriesIsSaidAgain: a message is sent and its end is not written. The gate closes and
// opens again at the same version, and the next try has the same text. The agent has the text already, so only the
// first opening counts as told, and the later one comes in a message of its own.
func TestJudge2AnOpeningBetweenTwoTriesIsSaidAgain(t *testing.T) {
	t.Parallel()
	for _, task := range []bool{false, true} {
		for _, times := range []int{0, 1, 2} {
			t.Run(fmt.Sprintf("with a task=%t, the gate opens again %d times", task, times), func(t *testing.T) {
				t.Parallel()
				o := j2New(t, 1, false)
				o.sets()
				architect := o.agents[0]
				o.approvesNext()
				o.runKind(record.OutboxKindDesignChanges)
				if task {
					for _, row := range o.queued() {
						if row.kind == record.OutboxKindSupervise && o.tokenOf(row) == architect.token {
							if _, err := o.pool.Exec(o.ctx, `delete from outbox where id = $1`, row.id); err != nil {
								t.Fatal(err)
							}
						}
					}
					o.architectStarts()
				}
				o.runKind(record.OutboxKindSupervise)
				send := func() {
					for _, row := range o.queued() {
						if row.kind == record.OutboxKindAgentMessage && o.tokenOf(row) == architect.token {
							o.runID(row.id)
						}
					}
				}
				o.runner.failFinish = func(record.OutboxRow) error {
					o.runner.failFinish = nil
					o.note("    the end is not written")
					return errors.New("the daemon ended before the end was written")
				}
				send()
				for range times {
					o.asksForChanges()
					o.approveLatest()
				}
				send()
				o.rounds(6)
				says := o.sentTo(architect, "The design gate of LEGION-800 opened")
				if want := min(times, 1) + 1; len(says) != want {
					o.bad("the architect reads of an opening under the keys %v, want %d", says, want)
				}
				o.atRest()
				o.report()
			})
		}
	}
}

// TestJudge2WhatASecondSendSaysOfTheOtherIssues: the architect's start with a task and news is sent and its answer is
// lost. Then the tester takes the news, a newer version is approved, and the words are sent again. It prints what the
// second text says of each issue.
func TestJudge2WhatASecondSendSaysOfTheOtherIssues(t *testing.T) {
	t.Parallel()
	for _, newer := range []bool{false, true} {
		t.Run(fmt.Sprintf("a newer version=%t", newer), func(t *testing.T) {
			t.Parallel()
			o := j2New(t, 1, true)
			o.sets()
			architect, tester := o.agents[0], o.agents[1]
			o.approvesNext()
			o.architectStarts()
			o.runKind(record.OutboxKindSupervise)
			send := func(loses bool) {
				o.losing = loses
				for _, row := range o.queued() {
					if row.kind == record.OutboxKindAgentMessage && o.tokenOf(row) == architect.token {
						o.runID(row.id)
					}
				}
			}
			send(true)
			o.losing = false
			o.runKind(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			for _, row := range o.queued() {
				if row.kind == record.OutboxKindAgentMessage && o.tokenOf(row) == tester.token {
					o.runID(row.id)
				}
			}
			if took, _ := o.toldOf(pathRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != 5 {
				t.Fatalf("UNKNOWN: the tester was told of version %d, want 5", took)
			}
			if newer {
				o.approvesNext()
			}
			send(false)
			o.rounds(6)
			for _, h := range o.heard {
				if h.agent == architect && len(h.news) > 0 {
					_, tree, _ := strings.Cut(h.text, "Each issue of the tree of ")
					t.Logf("OBSERVED: row %d, key %s, %v, %d attempts, says of the tree: %s", h.row, h.key, h.news, len(o.tried[h.row]), tree)
				}
			}
			o.atRest()
			o.report()
		})
	}
}
