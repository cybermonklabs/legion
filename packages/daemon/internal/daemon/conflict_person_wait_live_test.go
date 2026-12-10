//go:build e2e

// The live proof's driver for the rule that a tree waiting on a person is sent no push: while the
// tree's root holds an open question on the person's turn, or an approval request of its standing
// gate's document on the person's turn, the daemon asks the roles that push to the tree's pull
// requests for nothing. A push reruns the repository's CI, and nothing the person will decide is
// changed by it (workflow's PushHold). The issue stands in implementing with its implementer
// working, on a base that requires ci. In the question's arm a question of the tree is opened on
// Dispatch and stays with the person; in the approval's arm the spec step stands closed and its
// approval request is opened on Dispatch and stays with the person. A push onto the base leaves the
// head conflicting; the daemon's two reads a minute apart confirm the conflict, and a red
// settlement of the head follows. The implementer is sent nothing: no merge-forward ask, no
// conflict notice and no CI message, on its role topic or its connection, and the record holds its
// ask told to no launch. The architect is still told the red settlement. The daemon logs each send
// it held, naming what the tree waits on. When the person answers the question, or approves the
// spec, the daemon asks the implementer once to merge the base forward - the ask the record held,
// sent to its live launch - and tells it the red settlement it held, once. The control runs the
// same sequence with no question and no request, and asks at the second read. A question's wait
// that ends without the person's answer, by a reply that hands the question's turn to the agent,
// and a wait on two questions answered one by one, are proven by unit tests alone
// (internal/workflow's TestThePersonsWaitEndsOnlyWhenNothingIsWithThePerson).
// scripts/e2e/conflict-person-wait.sh builds this driver with `-tags e2e`, owns the nats-server it
// runs against, and takes the PostgreSQL from LEGION_TEST_PG_DSN, which it starts none of.
//
// The daemon is the whole daemon, booted as conflict_no_takeover_live_test.go boots it
// (conflictLive's bootLogged), and facts enter only as production's do: Dispatch's ask and
// approval events and GitHub's push and settlement as envelopes on the ENVOY_NOTIFICATIONS stream,
// and each role's registration, readiness and turns over the daemon's HTTP routes and worker
// stream. GitHub is the harness's REST stand-in (liveGitHub), answering the head conflicting from
// the moment the driver says so. The minute between a conflict's two reads is the daemon's own
// (workflow's conflictConfirmWait), so each run waits it out, three times across the arms.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The lines the daemon logs for the tree's wait on a person: one for each send it holds
// (workflow's PushHold), and one when the wait ends and the tree's pull requests are brought
// current (resumePushes).
const (
	personWaitHeldLine  = "workflow: push held, tree waits on a person"
	personWaitEndedLine = "workflow: the tree no longer waits on a person, so its pull requests are brought current"
	personWaitAskedLine = "workflow: a merge forward the person's wait held is asked at its end"
)

// personWaitHead is the head the proof drives: the issue's seeded head, which the push onto the
// base leaves conflicting. It is a commit's length, since CI's settlement names its snapshot by the
// head's first eight characters (publishSettlementOf).
const personWaitHead = "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"

// personWaitAsk is the question of the tree that waits on the person in the question's arm, and
// personWaitRequest the spec's approval request that waits on the person in the approval's arm.
const (
	personWaitAsk     = "ask-person-wait"
	personWaitRequest = "ask-person-wait-approval"
)

// conflictPersonWaitLive is one run of the proof: the booted daemon, its log and the baseline of
// each role topic (conflictLive), the implementer as its agent reaches the daemon, and what the
// arm's tree waits on as the daemon's held line names it.
type conflictPersonWaitLive struct {
	conflictLive
	imp *liveClaimant
	// dispatchSeq numbers the Dispatch events the driver publishes for the issue.
	dispatchSeq int64
	// waitsOn is each attribute the daemon's held line names what the tree waits on by, with the
	// value it must carry (workflow's waitAttributes): the question, or the document and version
	// of the approval request.
	waitsOn map[string]string
}

// TestAPersonsWaitHoldsEveryPushLive runs the question's arm, the approval's arm and the control,
// each against a daemon of its own.
func TestAPersonsWaitHoldsEveryPushLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names, as the other
	// conflict proofs are.
	t.Run("with the question open", func(t *testing.T) {
		r := newConflictPersonWaitLive(t, false)
		r.waitsOn = map[string]string{"ask": personWaitAsk}
		r.step("step1-the-tree-waits-on-the-persons-answer", r.openTheQuestion)
		r.step("step2-a-confirmed-conflict-and-a-red-settlement-send-the-implementer-nothing", r.conflictSendsNothing)
		r.step("step3-the-persons-answer-asks-the-implementer-once", r.answerAsksOnce)
	})
	t.Run("with the spec's approval request open", func(t *testing.T) {
		r := newConflictPersonWaitLive(t, true)
		r.waitsOn = map[string]string{"artifact": r.specDocument(), "version": "1"}
		r.step("approval1-the-tree-waits-on-the-persons-approval", r.requestTheApproval)
		r.step("approval2-a-confirmed-conflict-and-a-red-settlement-send-the-implementer-nothing", r.conflictSendsNothing)
		r.step("approval3-the-persons-approval-asks-the-implementer-once", r.approvalAsksOnce)
	})
	t.Run("control: no question open", func(t *testing.T) {
		r := newConflictPersonWaitLive(t, false)
		r.step("control-a-confirmed-conflict-asks-the-implementer-at-once", r.controlAsksAtOnce)
	})
}

// specDocument is the document of the issue's spec step in the approval's arm.
func (r *conflictPersonWaitLive) specDocument() string { return "spec-" + r.key }

// newConflictPersonWaitLive boots the daemon with the issue in implementing on a base that requires
// ci and has no ci run at the head, its implementer relaunched by the boot and ready, and a session
// holding the architect's role topic. With specClosed, the issue, its own tree's root, holds its
// spec step registered at version 1 and not approved, the step the approval's arm asks the person
// about: Dispatch's stand-in shows that document as one nobody has approved at version 1
// (servedBootCall), so the boot's gate seed of the closed step changes nothing.
func newConflictPersonWaitLive(t *testing.T, specClosed bool) *conflictPersonWaitLive {
	t.Helper()
	r := &conflictPersonWaitLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/conflict-person-wait.sh",
		conflictBase, "the issue whose tree waits on a person")}, dispatchSeq: 10}
	// Registered before the boot, so it runs after the daemon's own cleanup has stopped it: the
	// next arm creates ENVOY_NOTIFICATIONS on the same broker, and finds it empty.
	t.Cleanup(r.leaveStreamEmpty)
	r.serveGitHub(&liveGitHub{sha: personWaitHead, also: conflictRulesFor(conflictBase, false)})
	r.seedImplementing(personWaitHead)
	gate := "no design gate row"
	if specClosed {
		r.write("the issue's spec step, registered and not approved", func(tx pgx.Tx) error {
			return r.records.PutGate(context.Background(), tx, record.DesignGate{Issue: r.key, Step: record.DesignStepSpec,
				ArtifactID: r.specDocument(), LatestVersion: 1})
		})
		gate = fmt.Sprintf("its spec step registered on %s at version 1, not approved", r.specDocument())
	}
	r.notices.holds(string(r.token(claim.RoleArchitect)), "ses_architect")
	r.bootLogged()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	r.note("seeded: %s implementing on pull request #%d at %s onto %s, which requires [%s], with no CI run, and %s; its implementer registered and in a turn",
		r.key, r.number, personWaitHead, conflictBase, conflictRequiredCheck, gate)
	return r
}

// publishDispatch publishes Dispatch's event of the issue of eventType, by actor, with payload, as
// Dispatch's event log carries it (intake's decodeDispatch reads it), waits for the daemon to have
// applied it, and notes it as about.
func (r *conflictPersonWaitLive) publishDispatch(eventType string, actor map[string]string, payload map[string]any, about string) {
	r.t.Helper()
	r.dispatchSeq++
	event, err := json.Marshal(map[string]any{
		"id": r.dispatchSeq, "issue_key": r.key, "project": r.cfg.Project, "seq": r.dispatchSeq, "type": eventType,
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload,
	})
	if err != nil {
		r.t.Fatalf("encode the Dispatch %s event: %v", eventType, err)
	}
	id := r.publish("notifications.dispatch.issue."+r.key+"."+eventType, "dispatch", fmt.Sprintf("%s-%s-%d", r.key, eventType, r.dispatchSeq), string(event))
	r.waitProcessedFrom("dispatch", id)
	r.note("drove Dispatch's %s envelope of %s, actor %s %s, sequence %d", eventType, about, actor["kind"], actor["id"], r.dispatchSeq)
}

// publishAsk publishes Dispatch's ask event of the issue's question, of eventType, by actor.
// Dispatch's ask.opened names the ask's author in its payload too, which is what the daemon reads
// to know the tree opened it.
func (r *conflictPersonWaitLive) publishAsk(eventType string, actor map[string]string) {
	r.t.Helper()
	r.publishDispatch(eventType, actor, map[string]any{"id": personWaitAsk, "kind": record.AskQuestion, "author": actor},
		fmt.Sprintf("%s's question %s", r.key, personWaitAsk))
}

// rootAsk is the mirror row of the ask id as the daemon's record holds it.
func (r *conflictPersonWaitLive) rootAsk(id string) *record.RootAsk {
	r.t.Helper()
	var ask *record.RootAsk
	r.write("nothing: a read of "+r.key+"'s ask "+id, func(tx pgx.Tx) (err error) {
		ask, err = r.records.RootAsk(context.Background(), tx, r.key, id)
		return err
	})
	return ask
}

// Step 1. The tree's architect opens a question on Dispatch, on the person's turn. The daemon
// mirrors it as a question of the tree with the person.
func (r *conflictPersonWaitLive) openTheQuestion() {
	t := r.t
	r.publishAsk("ask.opened", map[string]string{"kind": "session", "id": "ses_implementer"})
	ask := r.rootAsk(personWaitAsk)
	if ask == nil || !ask.Open || !ask.ByTree || ask.WaitingOn != "human" {
		t.Fatalf("the record holds %s's question as %+v, want it open, the tree's own and with the person", r.key, ask)
	}
	r.note("read back: the record holds %s open, asked by the tree, waiting on %s", ask.Ask, ask.WaitingOn)
}

// Approval step 1. The tree's architect asks the person to approve version 1 of the spec on
// Dispatch, as `dispatch request-approval` does. The daemon mirrors the request as an approval of
// the spec's document with the person, while the spec step stands closed.
func (r *conflictPersonWaitLive) requestTheApproval() {
	t := r.t
	architect := map[string]string{"kind": "session", "id": "ses_architect"}
	r.publishDispatch("ask.opened", architect, map[string]any{"id": personWaitRequest, "kind": record.AskApproval, "author": architect,
		"approval": map[string]any{"artifact_id": r.specDocument(), "version": 1, "requested_version": 1}},
		fmt.Sprintf("%s's approval request %s of version 1 of %s", r.key, personWaitRequest, r.specDocument()))
	ask := r.rootAsk(personWaitRequest)
	if ask == nil || !ask.Open || ask.Kind != record.AskApproval || ask.Artifact != r.specDocument() || ask.WaitingOn != "human" {
		t.Fatalf("the record holds %s's approval request as %+v, want it open, of %s and with the person", r.key, ask, r.specDocument())
	}
	gate := r.specGate()
	if gate == nil || record.GateOpen(*gate) {
		t.Fatalf("the record holds %s's spec step as %+v, want it registered and closed", r.key, gate)
	}
	r.note("read back: the record holds %s open, an approval of %s waiting on %s, and the spec step closed at version %d",
		ask.Ask, ask.Artifact, ask.WaitingOn, gate.LatestVersion)
}

// specGate is the issue's spec step as the daemon's record holds it, nil for none.
func (r *conflictPersonWaitLive) specGate() *record.DesignGate {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	r.write("nothing: a read of "+r.key+"'s design gates", func(tx pgx.Tx) (err error) {
		gates, err = r.records.GatesOf(context.Background(), tx, r.key)
		return err
	})
	gate, ok := gates[record.DesignStepSpec]
	if !ok {
		return nil
	}
	return &gate
}

// Step 2. A push onto the base leaves the head conflicting; the second read a minute on confirms
// the conflict on a base that requires ci, with no ci run on the head, and a red settlement of ci
// follows. The implementer is sent nothing at all, on its role topic or its connection; the
// architect's role topic takes the settlement's message; the record holds the implementer's ask,
// told to no launch, and no conflict notice; and the daemon logs a held send naming what the tree
// waits on.
func (r *conflictPersonWaitLive) conflictSendsNothing() {
	t := r.t
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	r.github.conflicts(true)
	r.publishBasePush()
	r.awaitLogged(conflictFirstReadLine, r.key, testwait.Remaining(t))
	r.note("drove a push onto %s; the daemon logged its first conflicting read of %s", conflictBase, personWaitHead)
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	r.awaitLogged(conflictSecondReadLine, r.key, bound)
	held := r.awaitLogged(personWaitHeldLine, r.key, bound)
	for attribute, want := range r.waitsOn {
		if got := fmt.Sprint(held.Attrs[attribute]); got != want {
			t.Fatalf("the daemon logged %q for %s with %v, want %s %s", held.Message, r.key, held.Attrs, attribute, want)
		}
	}
	r.note("read back: the second read ran, and the daemon logged %q: send %v, waiting on %v", held.Message, held.Attrs["send"], r.waitsOn)

	r.publishSettlementOf(r.number, personWaitHead, 1, nil, []string{conflictRequiredCheck})
	r.note("drove CI's settlement of %s: %s failed", personWaitHead, conflictRequiredCheck)
	r.published(r.key)
	r.imp.silent(liveSettle)
	r.note("read back over %s: the daemon sent the implementer's connection nothing at all", liveSettle)
	heard := r.heardOn(r.key)
	if heard[claim.RoleImplementer] != r.heard[claim.RoleImplementer] {
		t.Fatalf("the implementer's role topic of %s took %d messages while the tree waits on a person, want none",
			r.key, heard[claim.RoleImplementer]-r.heard[claim.RoleImplementer])
	}
	if heard[claim.RoleArchitect] == r.heard[claim.RoleArchitect] {
		t.Fatalf("the architect's role topic of %s took nothing for the red settlement, want its checks message", r.key)
	}
	if sent := r.mergeForwardsLogged(r.key); len(sent) != 0 {
		t.Fatalf("the daemon logged %q for %s naming the %v, want no merge-forward message while the tree waits", sent[0].Message, r.key, sent[0].Attrs["role"])
	}
	if asked := r.loggedFor(conflictAskedLine, r.key); len(asked) != 0 {
		t.Fatalf("the daemon logged %q for %s with %v, want no merge forward asked while the tree waits", asked[0].Message, r.key, asked[0].Attrs)
	}
	if pr := r.pullRequestOf(r.key); pr.MergeForward == nil || pr.MergeForward.Head != personWaitHead ||
		pr.MergeForward.Role != claim.RoleImplementer || pr.MergeForward.SentLaunch != 0 || pr.ConflictNotice != nil {
		t.Fatalf("the record of #%d holds merge forward %+v and conflict notice %+v, want the implementer's ask of %s told to no launch and no notice while the tree waits",
			pr.Number, pr.MergeForward, pr.ConflictNotice, personWaitHead)
	}
	kinds := []string{}
	for _, line := range r.loggedFor(personWaitHeldLine, r.key) {
		kinds = append(kinds, fmt.Sprint(line.Attrs["send"]))
	}
	r.note("read back: the implementer's role topic took nothing, the architect's took %d, the record holds the ask told to no launch and no conflict notice, and the daemon held %v",
		heard[claim.RoleArchitect]-r.heard[claim.RoleArchitect], kinds)
}

// Step 3. The person answers the question. The daemon logs the wait's end, which asks the
// implementer once, on its own role topic, to merge the base forward - the ask the record held,
// sent to the implementer's live launch with no read first - and tells the implementer, whose CI
// message the wait held, the red settlement standing for its head, once. The implementer's role
// topic takes those two and nothing more.
func (r *conflictPersonWaitLive) answerAsksOnce() {
	r.endAsksOnce("the question was answered", false, func() {
		r.publishAsk("ask.answered", map[string]string{"kind": "user", "id": "operator"})
	})
}

// Approval step 3. The person approves version 1 of the spec. The approval opens the spec step,
// which ends the wait: the daemon logs the wait's end, asks the implementer once to merge the base
// forward - the ask the record held, sent to its live launch - and tells it the red settlement it
// held, once. The gate's opening is told to the tree's workers as ever, since it asks no push
// (workflow's tellGateMoved), so the implementer's role topic may take that one message beside the
// two the wait held, and nothing else.
func (r *conflictPersonWaitLive) approvalAsksOnce() {
	r.endAsksOnce("the spec was approved", true, func() {
		r.publishDispatch("artifact.approved", map[string]string{"kind": "user", "id": "operator"},
			map[string]any{"artifact_id": r.specDocument(), "version": 1}, fmt.Sprintf("the person's approval of version 1 of %s", r.specDocument()))
		if gate := r.specGate(); gate == nil || !record.GateOpen(*gate) {
			r.t.Fatalf("the record holds %s's spec step as %+v after the approval, want it open", r.key, gate)
		}
		r.note("read back: the record holds the spec step open at version 1")
	})
}

// endAsksOnce runs end, which ends the tree's wait on the person, and holds what follows: the
// daemon logs the wait's end, asks the implementer once to merge the base forward, the ask the
// record held, sent to its live launch, and tells it the red settlement it held, once. The
// implementer's role topic takes those two and, where gateMoves, at most one message of the
// gate's opening, and nothing more. what names the end.
func (r *conflictPersonWaitLive) endAsksOnce(what string, gateMoves bool, end func()) {
	t := r.t
	r.published(r.key)
	r.heard = r.heardOn(r.key)
	end()
	ended := r.awaitLogged(personWaitEndedLine, r.key, testwait.Remaining(t))
	r.note("read back: the daemon logged %q for tree %v", ended.Message, ended.Attrs["tree"])
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	asked := r.awaitLogged(personWaitAskedLine, r.key, bound)
	r.note("read back: the daemon logged %q for %s: head %v, launch %v", asked.Message, r.key, asked.Attrs["head"], asked.Attrs["launch"])
	r.awaitHeard(claim.RoleImplementer, 2, bound)
	time.Sleep(liveSettle)
	r.published(r.key)
	told := r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleImplementer))[r.heard[claim.RoleImplementer]:]
	checks, asks, gates := 0, 0, 0
	for _, message := range told {
		switch {
		case strings.HasPrefix(message.Message, fmt.Sprintf("Pull request %s#%d: CI settled at %s", liveRepo, r.number, personWaitHead)):
			checks++
		case gateMoves && strings.HasPrefix(message.Message, "The design gate of "+r.key+" opened"):
			gates++
		case strings.Contains(message.Message, personWaitHead):
			asks++
		default:
			t.Fatalf("the implementer's role topic of %s took %q once %s, want only the held CI message, the one ask and the gate's opening", r.key, firstLine(message.Message), what)
		}
		r.note("read back: on the implementer's role topic — %s", firstLine(message.Message))
	}
	if checks != 1 || asks != 1 || gates > 1 {
		t.Fatalf("the implementer's role topic of %s took %d CI messages, %d asks naming %s and %d gate messages once %s, want one CI message, one ask and at most one gate message",
			r.key, checks, asks, personWaitHead, gates, what)
	}
	if pr := r.pullRequestOf(r.key); pr.MergeForward == nil || pr.MergeForward.Head != personWaitHead || pr.MergeForward.Role != claim.RoleImplementer ||
		pr.MergeForward.SentLaunch == 0 {
		t.Fatalf("the record of #%d holds merge forward %+v, want the implementer's ask of %s told to a launch", pr.Number, pr.MergeForward, personWaitHead)
	}
	r.note("read back over %s: the implementer's role topic took the held CI message, the one ask and %d gate message(s), and the record holds the ask", liveSettle, gates)
}

// The control: no question is open. The push onto the base leaves the head conflicting, and the
// second read a minute on asks the implementer once, and the daemon holds nothing.
func (r *conflictPersonWaitLive) controlAsksAtOnce() {
	t := r.t
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	r.github.conflicts(true)
	r.publishBasePush()
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	asked := r.awaitLogged(conflictAskedLine, r.key, bound)
	r.note("read back: the daemon logged %q for %s: head %v, why %v", asked.Message, r.key, asked.Attrs["head"], asked.Attrs["why"])
	told := r.awaitHeard(claim.RoleImplementer, 1, bound)
	r.note("read back: one message on the implementer's role topic — %s", firstLine(told[0].Message))
	if held := r.loggedFor(personWaitHeldLine, r.key); len(held) != 0 {
		t.Fatalf("the daemon logged %q for %s with %v, want nothing held with no question open", held[0].Message, r.key, held[0].Attrs)
	}
	want := maps.Clone(r.heard)
	want[claim.RoleImplementer]++
	r.published(r.key)
	heard := r.heardOn(r.key)
	roles := slices.Sorted(maps.Keys(heard))
	for _, role := range roles {
		if role != claim.RoleArchitect && heard[role] != want[role] {
			t.Fatalf("the %s's role topic of %s took %d messages, want %d", role, r.key, heard[role], want[role])
		}
	}
	r.note("read back: the daemon held nothing, and the implementer's role topic took the one ask")
}
