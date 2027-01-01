//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type backgroundRequest struct {
	answered chan httpAnswer
	failed   chan error
}

func (p *dispatchProcess) requestInBackground(method, path, body string, header http.Header) backgroundRequest {
	pending := backgroundRequest{answered: make(chan httpAnswer, 1), failed: make(chan error, 1)}
	go func() {
		answer, err := p.trySend(method, path, body, header)
		if err != nil {
			pending.failed <- err
			return
		}
		pending.answered <- answer
	}()
	return pending
}

func (pending backgroundRequest) await(t *testing.T, what string, process *dispatchProcess) httpAnswer {
	t.Helper()
	select {
	case answer := <-pending.answered:
		return answer
	case err := <-pending.failed:
		t.Fatalf("%s: %v", what, err)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for an answer to %s:\n%s", what, process.Output.String())
	}
	return httpAnswer{}
}

const (
	agentRowSpec     = "Intro.\n\nThe pear is ripe.\n\nOutro."
	agentRowWithoutP = "Intro.\n\nOutro.\n"
)

type lostEditAnswer struct {
	Code         string        `json:"code"`
	Participants []model.Actor `json:"participants"`
	LostOps      *[]int        `json:"lost_ops"`
}

func decodeLostEdit(t *testing.T, answer httpAnswer) lostEditAnswer {
	t.Helper()
	var decoded lostEditAnswer
	if err := json.Unmarshal(answer.body, &decoded); err != nil {
		t.Fatalf("decode the edit's answer: %v: %v", err, answer)
	}
	return decoded
}

// If this test fails because it is brittle, delete it.
func TestAnAgentWriteSeesEditsInFlightOnTheOtherProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, map[string]string{
		"DISPATCH_TEST_ROOM_QUERY_DEADLINE":  clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		"DISPATCH_TEST_STORE_DELIVERY_LIMIT": testwait.UntilGiveUp(t).String(),
	})
	project := uniqueProjectKey(t, "AGNT")
	pair.b.createProject(t, project, "Agent writes across processes")

	open := func(t *testing.T, title string) (artifactID string, bob, bobsOtherTab *docstest.Peer) {
		t.Helper()
		_, artifactID = pair.b.createIssueIn(t, project, title, agentRowSpec)
		waitForSettlementOwed(t, pair.database, artifactID, false)
		want := pair.b.documentText(t, artifactID)
		bob = pair.openSyncedEditor(t, pair.b, "bob", artifactID, want)
		bobsOtherTab = pair.openSyncedEditor(t, pair.b, "bob", artifactID, want)
		if pair.a.holdsRoom(t, artifactID) {
			t.Fatalf("A holds a room of the document before the agent writes, so its write would not be the cold fork this case is about")
		}
		return artifactID, bob, bobsOtherTab
	}
	deleteP := func(t *testing.T, artifactID string, bob, bobsOtherTab *docstest.Peer) {
		t.Helper()
		deleteParagraph(t, bob, "pear")
		barrier := map[string]any{"barrier": "bob's delete of P"}
		if err := bob.SetAwareness(bobAwarenessClient, barrier); err != nil {
			t.Fatalf("announce bob's barrier after his delete of P: %v", err)
		}
		if err := bobsOtherTab.AwaitAwareness(t, holdsState(bobAwarenessClient, barrier)); err != nil {
			t.Fatalf("B's room never relayed bob's barrier after his delete of P to his other tab: %v; %s", err, pair.roomCloses(t, artifactID))
		}
	}
	deleteShown := func(t *testing.T, artifactID string, bobsOtherTab *docstest.Peer, want string) {
		t.Helper()
		if err := bobsOtherTab.AwaitText(t, markdown, want); err != nil {
			t.Fatalf("B's room never showed bob's delete of P to his other tab: %v; %s", err, pair.roomCloses(t, artifactID))
		}
	}

	t.Run("before the fork: an edit into a paragraph deleted on the other process is refused", func(t *testing.T) {
		artifactID, bob, bobsOtherTab := open(t, "Deleted before the agent forks")
		pair.b.holdPersistenceUntilRelease(t, artifactID)
		t.Cleanup(func() { pair.b.releasePersistenceHold(t, artifactID) })
		deleteP(t, artifactID, bob, bobsOtherTab)
		answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, "pear", "plum", "", true), asAgent())
		if answer.status != http.StatusConflict || answer.code() != "EDIT_LOST_TO_CONCURRENT_CHANGE" {
			t.Fatalf("the agent's edit of a paragraph bob deleted on B answered %v, want 409 EDIT_LOST_TO_CONCURRENT_CHANGE", answer)
		}
		pair.b.releasePersistenceHold(t, artifactID)
		deleteShown(t, artifactID, bobsOtherTab, agentRowWithoutP)
	})

	t.Run("while the write is open: a delete on the other process refuses it with its participants", func(t *testing.T) {
		artifactID, bob, bobsOtherTab := open(t, "Deleted while the agent writes")
		head := storedHead(t, pair, artifactID)
		pair.a.armLiveWritePause(t, artifactID, docs.PauseAfterFirstAppend)
		released := false
		t.Cleanup(func() {
			if !released {
				_, _ = pair.a.tryCall(http.MethodDelete, liveWritePausePath(artifactID, docs.PauseAfterFirstAppend), "", http.StatusOK)
			}
		})
		write := pair.a.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "pear", "pear tart", "", true), asAgent())
		pair.a.awaitLiveWriteParked(t, artifactID, docs.PauseAfterFirstAppend)
		deleteP(t, artifactID, bob, bobsOtherTab)
		if shown := markdown(bobsOtherTab); !strings.Contains(shown, "The pear is ripe.") {
			t.Fatalf("bob's other tab renders %q while the agent's write holds the store of his delete of P, want P still there: B sent it the unstored delete", shown)
		}
		if moved := storedHead(t, pair, artifactID); moved != head {
			t.Fatalf("the document moved from update %d to %d while the agent's write held its lock, so bob's delete is not the update in flight this case is about", head, moved)
		}
		released = true
		if !pair.a.releaseLiveWritePause(t, artifactID, docs.PauseAfterFirstAppend) {
			t.Fatalf("the release found no write parked")
		}
		answer := write.await(t, "the agent's edit through A, after its release", pair.a)
		decoded := decodeLostEdit(t, answer)
		if answer.status != http.StatusConflict || decoded.Code != "EDIT_LOST_TO_CONCURRENT_CHANGE" {
			t.Fatalf("the agent's write into P through A, which bob deleted on B while the write was open, answered %v; want 409 EDIT_LOST_TO_CONCURRENT_CHANGE naming bob: the write's check judged a fork that never saw B's room, so the paragraph it wrote into reads as alive", answer)
		}
		if !slices.ContainsFunc(decoded.Participants, func(actor model.Actor) bool { return actor.Kind == "user" && actor.ID == "bob" }) {
			t.Errorf("the lost-edit refusal names participants %+v; want bob, connected on B, among them", decoded.Participants)
		}
		reading := testwait.ReadingContext(t)
		testwait.Until(t, "bob's delete to be stored once the refused write rolled back", func() (string, bool) {
			text, err := pair.a.tryDocumentText(reading, artifactID)
			if err != nil {
				failOnAnswer(t, err)
				return err.Error(), false
			}
			return fmt.Sprintf("the document reads %q", text), !strings.Contains(text, "pear")
		})
		deleteShown(t, artifactID, bobsOtherTab, agentRowWithoutP)
	})

	t.Run("after the commit: the write answers while the other process holds an unstored delete", func(t *testing.T) {
		artifactID, bob, bobsOtherTab := open(t, "Deleted before the agent publishes")
		const (
			earlier = "Intro, first.\n\nThe pear is ripe.\n\nOutro.\n"
			deleted = "Intro, first.\n\nOutro.\n"
		)
		if answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, "Intro.", "Intro, first.", "", true), asAgent()); answer.status != http.StatusOK {
			t.Fatalf("the agent's earlier write through A: %v", answer)
		}
		if err := bobsOtherTab.AwaitText(t, markdown, earlier); err != nil {
			if !peerEnded(bobsOtherTab) {
				t.Fatalf("the agent's earlier write through A reached neither bob's tab on B nor closed it: %v", err)
			}
			t.Logf("the earlier write closed B's room (bob's tab: close code %d); bob's tabs reconnect", bobsOtherTab.CloseCode())
			bob = pair.reconnectSynced(t, pair.b, "bob", artifactID)
			bobsOtherTab = pair.reconnectSynced(t, pair.b, "bob", artifactID)
			reading := testwait.ReadingContext(t)
			testwait.Until(t, "A to drop the room the earlier write's publish loaded, so the judged write forks cold", func() (string, bool) {
				rooms, err := pair.a.tryResidentRooms(reading)
				if err != nil {
					failOnAnswer(t, err)
					return err.Error(), false
				}
				return fmt.Sprintf("A holds the rooms %q", rooms), !slices.Contains(rooms, artifactID)
			})
		}
		pair.a.armLiveWritePause(t, artifactID, docs.PauseAfterCommit)
		released := false
		t.Cleanup(func() {
			if !released {
				_, _ = pair.a.tryCall(http.MethodDelete, liveWritePausePath(artifactID, docs.PauseAfterCommit), "", http.StatusOK)
			}
		})
		write := pair.a.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "pear", "pear tart", "", true), asAgent())
		pair.a.awaitLiveWriteParked(t, artifactID, docs.PauseAfterCommit)
		pair.b.holdPersistenceUntilRelease(t, artifactID)
		t.Cleanup(func() { pair.b.releasePersistenceHold(t, artifactID) })
		deleteP(t, artifactID, bob, bobsOtherTab)
		released = true
		if !pair.a.releaseLiveWritePause(t, artifactID, docs.PauseAfterCommit) {
			t.Fatalf("the release found no write parked")
		}
		answer := write.await(t, "the agent's edit through A, while B holds bob's unstored delete", pair.a)
		if answer.status != http.StatusOK {
			t.Fatalf("the agent's committed write answered %v, want 200 with lost_ops", answer)
		}
		if lost := decodeLostEdit(t, answer).LostOps; lost == nil || len(*lost) != 0 && !slices.Equal(*lost, []int{0}) {
			t.Fatalf("the agent's committed write into P, which bob deleted on B before A published it, answered %v; want lost_ops [], or [0] where A heard of the delete", answer)
		}
		held, err := tryStoredUpdates(testwait.Context(t), pair, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		if text, err := renderUpdates(held); err != nil || !strings.Contains(text, "pear tart") {
			t.Fatalf("the store reads %q (%v) once A answered, want the agent's edit of P: B's hold did not keep bob's delete unstored until the answer", text, err)
		}

		tabOnA := pair.a.reconnectEditor(t, dispatchTestLogin, artifactID)
		pair.b.releasePersistenceHold(t, artifactID)
		deleteShown(t, artifactID, bobsOtherTab, deleted)
		if err := tabOnA.AwaitText(t, markdown, deleted); err != nil {
			t.Fatalf("A's room never showed bob's delete of P on B: %v; %s", err, pair.roomCloses(t, artifactID))
		}
		waitForSettlementOwed(t, pair.database, artifactID, false)
		stored, err := tryStoredUpdates(testwait.Context(t), pair, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		if text, err := renderUpdates(stored); err != nil || text != deleted {
			t.Errorf("the store reads %q (%v), want what both rooms show, %q", text, err, deleted)
		}
		for edit, carriedBy := range map[string]func(update []byte) bool{
			"the agent's earlier edit": func(update []byte) bool { return bytes.Contains(update, []byte("first")) },
			"the agent's edit of P":    func(update []byte) bool { return bytes.Contains(update, []byte("tart")) },
			"bob's delete of P": func(update []byte) bool {
				text, err := renderUpdates(append(slices.Clip(held), update))
				return err == nil && text == deleted
			},
		} {
			times := 0
			for _, update := range stored {
				if carriedBy(update) {
					times++
				}
			}
			if times != 1 {
				t.Errorf("%d of the document's %d stored updates carry %s, want 1", times, len(stored), edit)
			}
		}
	})
}

func (p *dispatchPair) reconnectSynced(t *testing.T, process *dispatchProcess, login, artifactID string) *docstest.Peer {
	t.Helper()
	before := storedHead(t, p, artifactID)
	editor := process.reconnectEditor(t, login, artifactID)
	if head := storedHead(t, p, artifactID); head != before {
		t.Fatalf("the document moved from update %d to %d while %s's tab reconnected on %s: a sync that changes nothing stores nothing, so something else wrote the document",
			before, head, login, p.name(process))
	}
	return editor
}

func TestAReadOnTheOtherProcessIsNeverOlderThanTheStore(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "READ")
	pair.a.createProject(t, project, "Reads across processes")

	t.Run("a read on B right after each write on A shows it and its token passes the next conditional write", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Written on A, read on B", "v0")
		bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "v0\n")
		_, token := pair.a.textAndToken(t, artifactID)
		reconnects := 0
		for write := 1; write <= 50; write++ {
			before, after := fmt.Sprintf("v%d", write-1), fmt.Sprintf("v%d", write)
			if peerEnded(bob) {
				reconnects++
				bob = pair.reconnectSynced(t, pair.b, "bob", artifactID)
			}
			answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, before, after, token, false), asUser("alice"))
			if answer.status != http.StatusOK {
				t.Fatalf("write %d through A, conditional on the token of the read B served after write %d, answered %v: that read's token was not the stored document's",
					write, write-1, answer)
			}
			read, readToken := pair.b.textAndToken(t, artifactID)
			if read != after+"\n" {
				t.Fatalf("read %d on B, sent the moment write %d through A answered 200, answered %q: older than the store, which holds %q. Bob's tab on B, which keeps B's room resident, reconnected %d times by then, as a browser whose room was closed does; %s",
					write, write, read, after+"\n", reconnects, pair.roomCloses(t, artifactID))
			}
			token = readToken
		}
	})

	t.Run("a mark placed by an editor on A is verified by a comment anchored through B", func(t *testing.T) {
		issueKey, artifactID := pair.b.createIssueIn(t, project, "Marked on A, anchored through B", "The quick brown fox")
		bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "The quick brown fox\n")
		pair.b.armLiveWritePause(t, artifactID, docs.PauseAfterCommit)
		write := pair.b.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "brown", "red", "", false), asUser("carol"))
		pair.b.awaitLiveWriteParked(t, artifactID, docs.PauseAfterCommit)
		alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "The quick red fox\n")
		markID := "mark-" + uniqueProjectKey(t, "M")
		head := storedHead(t, pair, artifactID)
		placeMark(t, alice, "alice", "quick", markID)
		pair.waitStoredPast(t, artifactID, head, 5*time.Second, "alice's mark")
		if !pair.b.releaseLiveWritePause(t, artifactID, docs.PauseAfterCommit) {
			t.Fatalf("the release found no write parked")
		}
		if answer := write.await(t, "carol's write through B, after its release", pair.b); answer.status != http.StatusOK {
			t.Fatalf("carol's write through B: %v", answer)
		}
		pair.requireConnected(t, artifactID, "bob on B", bob, "before the comment")
		body := fmt.Sprintf(`{"body":"why","anchor":{"artifact":%q,"mark_id":%q}}`, artifactID, markID)
		answer := pair.b.send(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body, asUser("bob"))
		if answer.status != http.StatusCreated {
			t.Fatalf("bob's comment through B, anchored on the mark alice placed on A and the store holds, answered %v; want 201: B verified the mark against a room older than the store", answer)
		}
		var comment struct {
			Anchor struct {
				Quote string `json:"quote"`
			} `json:"anchor"`
		}
		if err := json.Unmarshal(answer.body, &comment); err != nil || comment.Anchor.Quote != "quick" {
			t.Fatalf("the comment's anchor quotes %q (%v), want %q: %v", comment.Anchor.Quote, err, "quick", answer)
		}
	})
}

func corruptHistory(t *testing.T, pair *dispatchPair, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the corruption: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
		`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, artifactID); err != nil {
			t.Fatalf("corrupt the document's history: %s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the corruption: %v", err)
	}
}

func rebuildPath(artifactID string) string {
	return "/api/v1/artifacts/" + artifactID + "/rebuild"
}

func (p *dispatchPair) resumedBetween(t *testing.T, artifactID string, from, to time.Time) []string {
	t.Helper()
	var resumed []string
	for _, process := range []*dispatchProcess{p.a, p.b} {
		for _, at := range process.roomCounters(t, artifactID).SettlementResumptions {
			if !at.Before(from) && at.Before(to) {
				resumed = append(resumed, p.name(process)+" at "+at.Format(time.RFC3339Nano))
			}
		}
	}
	return resumed
}

func TestRebuildResumptionQueueAndColdWritesHoldAcrossProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startNamed(t, fastSettlementResumption(), 10*time.Minute, 10*time.Minute)
	project := uniqueProjectKey(t, "MAIN")
	pair.a.createProject(t, project, "Maintenance across processes")

	t.Run("a rebuild through A refuses a document live on B", func(t *testing.T) {
		_, artifactID := pair.b.createIssueIn(t, project, "Live on B, rebuilt through A", "before")
		pair.openSyncedEditor(t, pair.b, "bob", artifactID, "before\n")
		corruptHistory(t, pair, artifactID)
		answer := pair.a.send(t, http.MethodPost, rebuildPath(artifactID), `{}`, asUser("alice"))
		if answer.status != http.StatusConflict || answer.code() != "DOCUMENT_LIVE" {
			t.Fatalf("a rebuild through A while bob's tab holds a room of the document on B answered %v; want 409 DOCUMENT_LIVE: A asked only its own rooms whether the document is live", answer)
		}
	})

	t.Run("two rebuilds at once through A and B: one runs and the other is refused", func(t *testing.T) {
		issueKey, artifactID := pair.a.createIssueIn(t, project, "Rebuilt twice", "before")
		if pair.a.holdsRoom(t, artifactID) || pair.b.holdsRoom(t, artifactID) {
			t.Fatalf("a process holds a room of the document, so a rebuild would be refused as live rather than meet the other rebuild")
		}
		corruptHistory(t, pair, artifactID)
		gate := lockIssue(t, pair.database, issueKey)
		throughA := pair.a.requestInBackground(http.MethodPost, rebuildPath(artifactID), `{}`, asUser("alice"))
		throughB := pair.b.requestInBackground(http.MethodPost, rebuildPath(artifactID), `{}`, asUser("alice"))
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("A's output:\n%s\nB's output:\n%s", pair.a.Output.String(), pair.b.Output.String())
			}
		})
		rebuildA := storetest.WaitForSessionBehind(t, pair.database, gate, pairApplicationA, store.OwnerLockStatement)
		rebuildB := storetest.WaitForSessionBehind(t, pair.database, gate, pairApplicationB, store.OwnerLockStatement)
		storetest.WaitForEachQueuedBehind(t, gate, rebuildA, rebuildB)
		if err := gate.Rollback(context.Background()); err != nil {
			t.Fatalf("release the issue's row: %v", err)
		}
		answers := []httpAnswer{
			throughA.await(t, "the rebuild through A", pair.a),
			throughB.await(t, "the rebuild through B", pair.b),
		}
		succeeded := 0
		for _, answer := range answers {
			if answer.status == http.StatusOK {
				succeeded++
			}
		}
		if succeeded != 1 || (answers[0].status != http.StatusConflict && answers[1].status != http.StatusConflict) {
			t.Fatalf("two rebuilds of one document at once answered %v through A and %v through B; want one 200 and one 409: the second replaced the history the first had just rebuilt, judged on a load from before it", answers[0], answers[1])
		}
	})

	t.Run("an owed settlement is resumed by one process per period", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Owed and resumed", "before")
		pair.a.call(t, http.MethodPost, editPath(artifactID), editBody(t, "before", "after", "", false), http.StatusOK)
		waitForSettlementOwed(t, pair.database, artifactID, true)
		if !agePendingSettlement(t, pair, artifactID) {
			t.Fatal("the document left no pending settlement for the resumer")
		}
		period := multiprocessResumptionPeriod
		start := time.Now().Truncate(period).Add(period)
		end := start.Add(period)
		reading := testwait.ReadingContext(t)
		testwait.Until(t, "a settlement resumption pass of a period after the measured one", func() (string, bool) {
			var passes string
			var later bool
			if err := pair.database.Pool.QueryRow(reading, `
				select coalesce(string_agg(boundary::text, ', '), 'no pass recorded'), coalesce(bool_or(boundary >= $3), false)
				from duty_passes where lease = $1 and period_ns = $2`,
				"settlement-resumption", period.Nanoseconds(), end).Scan(&passes, &later); err != nil {
				t.Fatalf("read the settlement resumption's last pass: %v", err)
			}
			return passes, later
		})
		resumed := pair.resumedBetween(t, artifactID, start, end)
		if len(resumed) != 1 {
			t.Fatalf("the processes' settlement resumptions armed the document's owed settlement %d times in one %v period, want once across both processes:\n%s",
				len(resumed), period, strings.Join(resumed, "\n"))
		}
	})

	t.Run("an agent write through A, which holds no room, leaves none resident there", func(t *testing.T) {
		_, artifactID := pair.b.createIssueIn(t, project, "Written cold", "before")
		if pair.a.holdsRoom(t, artifactID) {
			t.Fatalf("A holds a room of the document before the write, so the write would not be cold")
		}
		if answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, "before", "after", "", true), asAgent()); answer.status != http.StatusOK {
			t.Fatalf("the agent's write through A: %v", answer)
		}
		if pair.a.holdsRoom(t, artifactID) {
			t.Fatalf("an agent's write through A, which held no room of the document, left a room of it resident on A with no reader in it: the write's publish loaded the room from the store (audit finding 11); A's rooms: %q", pair.a.residentRooms(t))
		}
	})
}

func TestEachDocumentSocketNamesItsServingProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Fatalf("read this host's name: %q %v", hostname, err)
	}
	project := uniqueProjectKey(t, "HOST")
	pair.a.createProject(t, project, "Serving processes")
	_, artifactID := pair.a.createIssueIn(t, project, "Served by both", "x")
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		editor := process.openEditorAs(t, "alice", artifactID, "x\n")
		switch served := servingProcess(editor); served {
		case hostname:
		case "":
			t.Errorf("the document socket's upgrade on %s carries no X-Dispatch-Process header; want the serving process's host name, %q. Upgrade header: %v",
				pair.name(process), hostname, editor.UpgradeHeader)
		default:
			t.Errorf("the document socket's upgrade on %s names %q as its serving process, want %q", pair.name(process), served, hostname)
		}
	}
}
