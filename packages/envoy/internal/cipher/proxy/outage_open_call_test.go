package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// projectAskedAt is the rig's grant with two names: the worker's, of a project that Dispatch was asked about
// at asked, and beta, of no project.
func projectAskedAt(asked time.Time) requests.AirlockConnection {
	grant := testConnection()
	grant.Names = map[string]requests.AirlockGrantName{
		workerName:      {Slots: map[string]string{requests.SlotValue: workerPlaceholder}, ProjectAsked: asked},
		carriedBetaName: {Slots: map[string]string{requests.SlotValue: carriedBetaPlaceholder}},
	}
	return grant
}

// twoValues is a value for each of the two names of projectAskedAt.
func twoValues() map[string]requests.AirlockSecret {
	return map[string]requests.AirlockSecret{
		workerName:      {Slots: map[string]string{requests.SlotValue: workerValue}},
		carriedBetaName: {Slots: map[string]string{requests.SlotValue: carriedBetaValue}},
	}
}

// tickWatch moves r's clock one watch interval on, and waits for the read that this starts to end.
func tickWatch(t *testing.T, r *rig) {
	t.Helper()
	r.watchTick(t)
	awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
}

// TestAnOpenCallEndsBeforeItsProjectAnswerIsTenMinutesOld: while Dispatch does not answer, each read of the
// grant fails, and an open call goes on until almost ten minutes after the last answer about its secret's
// project. No such answer holds a secret of no project, so its call goes on.
func TestAnOpenCallEndsBeforeItsProjectAnswerIsTenMinutesOld(t *testing.T) {
	r, watched, registry := newCarriedRig(t, twoNameRules(workerName, carriedBetaName))
	fake := r.fake(t)
	watched.setConnection(workerPlaceholder, projectAskedAt(fake.Now()))
	watched.setValues(testGrantID, twoValues())
	holdCalls(r)
	client := r.client(workerPlaceholder)
	ofProject := []*heldCall{startHeld(r, client, heldPath(0), "Authorization", "Bearer "+workerPlaceholder)}
	ofNone := []*heldCall{startHeld(r, client, heldPath(1), "X-Beta", "Token "+carriedBetaPlaceholder)}
	awaitCalls(t, registry, 2)
	unavailable := fmt.Errorf("airlock connection: the project check: %w", requests.ErrProjectAccessUnavailable)

	watched.refuseConnection(workerPlaceholder, unavailable)
	for range 20 {
		tickWatch(t, r)
	}
	last := fake.Now()
	watched.setConnection(workerPlaceholder, projectAskedAt(last))
	watched.liveAgain(workerPlaceholder)
	tickWatch(t, r)
	watched.refuseConnection(workerPlaceholder, unavailable)
	for fake.Now().Add(watchInterval).Sub(last) <= 9*time.Minute {
		tickWatch(t, r)
	}
	stillOpen(t, "nine minutes after the last answer", slices.Concat(ofProject, ofNone))
	awaitCalls(t, registry, 2)

	for fake.Now().Add(watchInterval).Sub(last) < projectaccess.KeptProjectAnswerTTL {
		tickWatch(t, r)
	}
	endedWith(t, "the project's secret, less than ten minutes after the last answer", ofProject, http.StatusServiceUnavailable, codeGrantUnreadable, projectUnread)
	awaitCalls(t, registry, 1)
	for range 5 {
		tickWatch(t, r)
	}
	stillOpen(t, "the secret of no project, more than ten minutes after the last answer", ofNone)
	awaitCalls(t, registry, 1)
}

// TestASecretThatLeftItsProjectLosesNoCall: the newest read that answered says whether a project holds a secret,
// so a call that opened while one did goes on through a later outage.
func TestASecretThatLeftItsProjectLosesNoCall(t *testing.T) {
	r, watched, registry := newCarriedRig(t, twoNameRules(workerName, carriedBetaName))
	opened := r.fake(t).Now()
	watched.setConnection(workerPlaceholder, projectAskedAt(opened))
	watched.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: {Slots: map[string]string{requests.SlotValue: workerValue}}})
	holdCalls(r)
	calls := []*heldCall{startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)}
	awaitCalls(t, registry, 1)
	watched.setConnection(workerPlaceholder, projectAskedAt(time.Time{}))
	for r.fake(t).Now().Sub(opened) < projectaccess.KeptProjectAnswerTTL {
		tickWatch(t, r)
	}
	watched.refuseConnection(workerPlaceholder, fmt.Errorf("airlock connection: %w", databaseDown))
	for range 5 {
		tickWatch(t, r)
	}
	stillCarried(t, r, registry, "with a secret that left its project before the outage", testGrantID, calls)
}

// TestAnOpenCallEndsOnceItsPersonsKindMayNotBeServed: the broker refuses a new call whose person's member kind it
// may not serve from what it kept, and an open call must not outlive that. A check that its own context ended
// says nothing of the person.
func TestAnOpenCallEndsOnceItsPersonsKindMayNotBeServed(t *testing.T) {
	const person = "ada@example.com"
	r, watched, registry := newCarriedRig(t, testRules())
	holdCalls(r)
	calls := []*heldCall{startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)}
	awaitCalls(t, registry, 1)

	watched.refuseConnection(workerPlaceholder, &projectaccess.MemberKindUncheckable{Person: person, Err: &projectaccess.KindNotServed{Err: context.Canceled}})
	for range 5 {
		tickWatch(t, r)
	}
	stillCarried(t, r, registry, "after a check that its context ended", testGrantID, calls)

	watched.refuseConnection(workerPlaceholder, &projectaccess.MemberKindUncheckable{Person: person, Err: &projectaccess.KindNotServed{Err: errors.New("the member kind kept is older than an hour")}})
	r.watchTick(t)
	endedWith(t, "once the kept kind may not be served", calls, http.StatusServiceUnavailable, projectaccess.UncheckableCode, person)
}

// TestAnOpenCallOutlivesAShortFailureToReadItsPersonsKind: a kept kind that cannot be read may still be a full
// one, so one such read ends nothing, and reads that fail so for almost ten minutes end the call.
func TestAnOpenCallOutlivesAShortFailureToReadItsPersonsKind(t *testing.T) {
	const person = "ada@example.com"
	r, watched, registry := newCarriedRig(t, testRules())
	fake := r.fake(t)
	opened := fake.Now()
	holdCalls(r)
	calls := []*heldCall{startHeld(r, r.client(workerPlaceholder), heldPath(0), "Authorization", "Bearer "+workerPlaceholder)}
	awaitCalls(t, registry, 1)

	watched.refuseConnection(workerPlaceholder, &projectaccess.MemberKindUncheckable{Person: person, Err: errors.New("the kept member kind could not be read")})
	for fake.Now().Add(watchInterval).Sub(opened) <= 9*time.Minute {
		tickWatch(t, r)
	}
	stillOpen(t, "nine minutes after the last read that answered", calls)
	awaitCalls(t, registry, 1)
	for fake.Now().Sub(opened) < projectaccess.KeptProjectAnswerTTL && !r.proxy.answerEnds(fake.Now(), opened) {
		r.watchTick(t)
	}
	if age := fake.Now().Sub(opened); age >= projectaccess.KeptProjectAnswerTTL {
		t.Fatalf("the read that ends the call begins %s after the last one that answered; want less than %s", age, projectaccess.KeptProjectAnswerTTL)
	}
	endedWith(t, "less than ten minutes after the last read that answered", calls, http.StatusServiceUnavailable, projectaccess.UncheckableCode, person)
}

// TestAJoinPutsBackNoOlderAnswer: a request reads its grant before its call joins the watch, and the watch can
// read the grant in between. Were the request's answer to count as the newer one, a secret that a project took
// in that time would have no limit in an outage that starts then.
func TestAJoinPutsBackNoOlderAnswer(t *testing.T) {
	r, watched, registry := newCarriedRig(t, twoNameRules(workerName, carriedBetaName))
	fake := r.fake(t)
	watched.setConnection(workerPlaceholder, projectAskedAt(time.Time{}))
	holdCalls(r)
	client := r.client(workerPlaceholder)
	calls := []*heldCall{startHeld(r, client, heldPath(0), "Authorization", "Bearer "+workerPlaceholder)}
	awaitCalls(t, registry, 1)

	// A new policy version has the next request read the values again, after its read of the grant.
	gate := watched.shut(t, "values "+testGrantID)
	watched.setPolicyVersion("policy-v2")
	calls = append(calls, startHeld(r, client, heldPath(1), "Authorization", "Bearer "+workerPlaceholder))
	testwait.Receive(t, "the second request's read of the values to begin", gate.arrived)
	asked, reads := fake.Now(), len(watched.readsOf(workerPlaceholder))
	watched.setConnection(workerPlaceholder, projectAskedAt(asked))
	r.watchTick(t)
	testwait.Until(t, "the watch to read the grant", func() (int, bool) {
		now := len(watched.readsOf(workerPlaceholder))
		return now, now > reads
	})
	gate.open()
	awaitCalls(t, registry, 2)
	awaitWatchesArmed(t, r, fake.Now().Add(watchInterval))

	watched.refuseConnection(workerPlaceholder, fmt.Errorf("airlock connection: %w", databaseDown))
	for fake.Now().Sub(asked) < projectaccess.KeptProjectAnswerTTL && !r.proxy.answerEnds(fake.Now(), asked) {
		r.watchTick(t)
	}
	endedWith(t, "a secret that a project took before the second call joined", calls, http.StatusServiceUnavailable, codeGrantUnreadable, projectUnread)
}

// TestAWithheldNameEndsItsCallThoughTheNextReadFails: a request can be the first to read that an operator
// withheld a name. An open call with that name must not go on through an outage that starts then.
func TestAWithheldNameEndsItsCallThoughTheNextReadFails(t *testing.T) {
	r, watched, registry := newCarriedRig(t, twoNameRules(workerName, carriedBetaName))
	grant := projectAskedAt(r.fake(t).Now())
	watched.setConnection(workerPlaceholder, grant)
	watched.setValues(testGrantID, twoValues())
	holdCalls(r)
	client := r.client(workerPlaceholder)
	withheld := []*heldCall{startHeld(r, client, heldPath(0), "Authorization", "Bearer "+workerPlaceholder)}
	awaitCalls(t, registry, 1)

	grant.Names = map[string]requests.AirlockGrantName{carriedBetaName: grant.Names[carriedBetaName]}
	watched.setConnection(workerPlaceholder, grant)
	kept := []*heldCall{startHeld(r, client, heldPath(1), "X-Beta", "Token "+carriedBetaPlaceholder)}
	awaitCalls(t, registry, 2)
	watched.refuseConnection(workerPlaceholder, fmt.Errorf("airlock connection: %w", databaseDown))
	r.watchTick(t)
	endedWith(t, "once a request read that its name is withheld", withheld, http.StatusForbidden, codeNoBoundName, workerName)
	awaitCalls(t, registry, 1)
	for range 5 {
		tickWatch(t, r)
	}
	stillCarried(t, r, registry, "with a name that the grant still has", testGrantID, kept)
}
