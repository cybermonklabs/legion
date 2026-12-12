package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

// The projects, people and sessions of the restart rows. rewindProject is public until a row puts
// its key, naming rewindMember alone; rewindDecoyProject's key names neither person, and only the
// decoy's token and the lister's first token list it. rewindSeenProject and rewindOtherProject are
// projects of the wildcard row alone.
const (
	rewindProject      = "RWND"
	rewindDecoyProject = "DCOY"
	rewindSeenProject  = "SEEN"
	rewindOtherProject = "OTHR"
	rewindMember       = "rewind-member@example.com"
	rewindOutsider     = "rewind-outsider@example.com"

	rewindFollower   = "ses_rewind_follower"
	rewindUnseeing   = "ses_rewind_unseeing"
	rewindRegistrant = "ses_rewind_registrant"
	rewindDecoy      = "ses_rewind_decoy"
	rewindUnadmitted = "ses_rewind_unadmitted"
	rewindLister     = "ses_rewind_lister"
	rewindSilent     = "ses_rewind_silent"
	rewindStopped    = "ses_rewind_stopped"

	// rewindIssue is the issue topic the followers follow, in the old form a session registers it
	// in, and rewindEvent the subject of an event of that issue, in the new form Dispatch names it
	// in.
	rewindIssue = "notifications.dispatch.issue.RWND-1.>"
	rewindEvent = "notifications.dispatch.issue.RWND.RWND-1.comment.created"
	// rewindTeam is a team topic the followers follow: a message on it has each session's consumer
	// look for its next message, and so pass over every message stored before it that its filter
	// does not take. rewindDecoyTeam is the decoy's one topic.
	rewindTeam      = "notifications.team.rewind"
	rewindDecoyTeam = "notifications.team.rewind-decoy"

	// rewindRestartLine is what the listener logs when a write of a session consumer's filter
	// restarts it at a project's key time (sessionDelivery.rewind).
	rewindRestartLine = "session consumer restarted at or before a project's key time"
)

// A project turns closing while a session that sees it follows one of its issues: Dispatch puts the
// project's key and from then on stores the project's events only in the private form. This
// listener's view applies the key, and the refilter gives the session the project's private filters
// one session at a time (refilterLoop). Before the refilter reaches the session, Dispatch stores
// three of the project's events in the private form and a team message follows them, so the
// session's consumer, whose filter has no private form yet, looks and passes the three over; the
// refilter is held there by the session's lock, which the row holds. Each row, on one listener
// whose user holds the private form's grant:
//
//   - follower_gets_each_event: the session whose person the key names gets each of the three
//     events once the refilter has given it the private filters, named by its public subject: the
//     refilter restarted its consumer at the key's time, less keyTimeMargin, and logged that once
//     for the session and the project;
//   - unseeing_session_not_restarted: the session whose token lists the project but whose person
//     the key does not name gains no private filter, and the refilter of it restarts nothing: its
//     consumer is the one created before, at the same start, with its position not moved back, and
//     no restart is logged for it.
func TestARefilterThatGivesAProjectsPrivateFiltersRestartsTheConsumerAtTheKeyTime(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	follower := rig.startSession(t, rig.token(rewindFollower, rewindMember, rewindProject), rewindFollower, rewindIssue, rewindTeam)
	unseeing := rig.startSession(t, rig.token(rewindUnseeing, rewindOutsider, rewindProject), rewindUnseeing, rewindIssue, rewindTeam)
	for _, session := range []string{rewindFollower, rewindUnseeing} {
		requireNoPrivateFilter(t, rig, session)
	}
	// Both relays are pulling: a team message reaches both sessions.
	first := newEnvelope("agent", rewindTeam, "a team message before the project turns closing")
	storeAsDispatch(t, rig, rewindTeam, first)
	follower.awaitFrame(t, first.EventID)
	unseeing.awaitFrame(t, first.EventID)

	// The refilter of each session waits for the session's lock, which a write of its filter takes
	// (storedFilterWrite), until both consumers have passed the events over. The hold is far inside
	// that write's budget (sessionConsumerCallTimeout).
	unlockFollower := rig.deps.consumers.locks.lock(rewindFollower)
	unlockUnseeing := rig.deps.consumers.locks.lock(rewindUnseeing)
	rig.awaitApplied(t, rig.putValue(t, rig.projectValue(rewindProject, nil, []string{rewindMember})))
	var events []string
	var lastEvent uint64
	for n := range 3 {
		item := newEnvelope("agent", rewindEvent, fmt.Sprintf("event %d of the closing project, stored before the refilter", n))
		lastEvent = storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
		events = append(events, item.EventID)
	}
	passer := newEnvelope("agent", rewindTeam, "a team message after the closing project's events")
	passerSeq := storeAsDispatch(t, rig, rewindTeam, passer)
	follower.awaitFrame(t, passer.EventID)
	unseeing.awaitFrame(t, passer.EventID)
	requireNoPrivateFilter(t, rig, rewindFollower)
	info, err := rig.consumers.Info(context.Background(), rewindFollower)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindFollower, err)
	}
	if info.Delivered.Stream < lastEvent {
		t.Fatalf("UNKNOWN: the consumer of %s has examined the stream up to %d, before the last event at %d: it has not passed the events over, so the row tests nothing", rewindFollower, info.Delivered.Stream, lastEvent)
	}
	testwait.Eventually(t, "the consumer of "+rewindUnseeing+" to take the ack of the team message", func() bool {
		info, err := rig.consumers.Info(context.Background(), rewindUnseeing)
		return err == nil && info.AckFloor.Stream >= passerSeq
	})
	before, err := rig.consumers.Info(context.Background(), rewindUnseeing)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindUnseeing, err)
	}
	logged := rig.harness.logs.Len()
	unlockFollower()
	unlockUnseeing()

	t.Run("follower_gets_each_event", func(t *testing.T) {
		for n, event := range events {
			if subject := envoySubject(follower.awaitFrame(t, event)); subject != rewindEvent {
				t.Fatalf("the frame of event %d names %q in Envoy-Subject, want the public %s", n, subject, rewindEvent)
			}
		}
		requirePrivateFilterOf(t, rig, rewindFollower)
		// The refilter logs the restart once its call has answered, which the relay can beat to
		// the session with the first frame of the consumer it created.
		restarts := testwait.Until(t, "the refilter's line for the restart of "+rewindFollower, func() (int, bool) {
			restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindFollower)
			return restarts, restarts > 0
		})
		if restarts != 1 {
			t.Fatalf("the refilter logged %d restarts of the consumer of %s for %s, want one", restarts, rewindFollower, rewindProject)
		}
	})

	t.Run("unseeing_session_not_restarted", func(t *testing.T) {
		// A write of the refilter of this session is made here, whenever the refilter's own made
		// its: both find no private filter to give.
		if err := rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rewindUnseeing, filterAfterPrivateProjects); err != nil {
			t.Fatalf("the refilter's write of the filter of %s: %v", rewindUnseeing, err)
		}
		requireNoPrivateFilter(t, rig, rewindUnseeing)
		after, err := rig.consumers.Info(context.Background(), rewindUnseeing)
		if err != nil {
			t.Fatalf("read the consumer of %s after the refilter: %v", rewindUnseeing, err)
		}
		if !after.Created.Equal(before.Created) || after.Config.OptStartSeq != before.Config.OptStartSeq {
			t.Fatalf("the consumer of %s after the refilter was created at %s starting at %d, want the one created at %s starting at %d", rewindUnseeing, after.Created, after.Config.OptStartSeq, before.Created, before.Config.OptStartSeq)
		}
		if after.Delivered.Stream < before.Delivered.Stream || after.AckFloor.Stream < before.AckFloor.Stream {
			t.Fatalf("the consumer of %s after the refilter has examined up to %d with its floor at %d, moved back from %d and %d", rewindUnseeing, after.Delivered.Stream, after.AckFloor.Stream, before.Delivered.Stream, before.AckFloor.Stream)
		}
		if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindUnseeing); restarts != 0 {
			t.Fatalf("the refilter logged %d restarts of the consumer of %s, want none", restarts, rewindUnseeing)
		}
		for _, event := range events {
			unseeing.requireNoFrame(t, event, 0)
		}
	})
}

// A project turns closing while a session that sees it follows one of its issues, and the
// session's own heartbeat registration gives its consumer the project's private filters before the
// refilter does: this listener's view has applied the key, so the registration builds the private
// filters from it (consumerFor). The refilter is held by a decoy whose token lists another project
// only: that project's key put first has the refilter wait for the decoy's lock, which the row
// holds, so the closing project's change finds the refilter busy and the session waits behind it.
// Meanwhile Dispatch stores three of the closing project's events in the private form, and a team
// message after them has the session's consumer, whose filter has no private form yet, pass the
// three over. The registration then gains the private filters, and the session gets each of the
// three, named by its public subject, while the refilter is still held: the registration's write
// restarted its consumer at the key's time, less keyTimeMargin, and that restart is logged once
// for the session and the project. The refilter, once the decoy's lock is free, gains nothing more
// and restarts nothing again.
func TestARegistrationThatGivesAProjectsPrivateFiltersRestartsTheConsumerAtTheKeyTime(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	token := rig.token(rewindRegistrant, rewindMember, rewindProject)
	registrant := rig.startSession(t, token, rewindRegistrant, rewindIssue, rewindTeam)
	rig.startSession(t, rig.token(rewindDecoy, rewindOutsider, rewindDecoyProject), rewindDecoy, rewindDecoyTeam)
	requireNoPrivateFilter(t, rig, rewindRegistrant)
	first := newEnvelope("agent", rewindTeam, "a team message before the project turns closing")
	storeAsDispatch(t, rig, rewindTeam, first)
	registrant.awaitFrame(t, first.EventID)

	unlockDecoy := sync.OnceFunc(rig.deps.consumers.locks.lock(rewindDecoy))
	t.Cleanup(unlockDecoy)
	rig.awaitApplied(t, rig.putValue(t, rig.projectValue(rewindDecoyProject, nil, []string{"rewind-nobody@example.com"})))
	testwait.Eventually(t, "the refilter to wait for the lock of "+rewindDecoy, func() bool { return lockAwaited(rig, rewindDecoy) })
	rig.awaitApplied(t, rig.putValue(t, rig.projectValue(rewindProject, nil, []string{rewindMember})))
	var events []string
	var lastEvent uint64
	for n := range 3 {
		item := newEnvelope("agent", rewindEvent, fmt.Sprintf("event %d of the closing project, stored before the registration", n))
		lastEvent = storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
		events = append(events, item.EventID)
	}
	passer := newEnvelope("agent", rewindTeam, "a team message after the closing project's events")
	storeAsDispatch(t, rig, rewindTeam, passer)
	registrant.awaitFrame(t, passer.EventID)
	requireNoPrivateFilter(t, rig, rewindRegistrant)
	info, err := rig.consumers.Info(context.Background(), rewindRegistrant)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindRegistrant, err)
	}
	if info.Delivered.Stream < lastEvent {
		t.Fatalf("UNKNOWN: the consumer of %s has examined the stream up to %d, before the last event at %d: it has not passed the events over, so the row tests nothing", rewindRegistrant, info.Delivered.Stream, lastEvent)
	}
	logged := rig.harness.logs.Len()

	rig.register(t, token, rewindRegistrant, rewindIssue, rewindTeam)
	if !lockAwaited(rig, rewindDecoy) {
		t.Fatalf("UNKNOWN: the refilter no longer waits for the lock of %s, so it may have reached %s before the registration did", rewindDecoy, rewindRegistrant)
	}
	requirePrivateFilterOf(t, rig, rewindRegistrant)
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindRegistrant); restarts != 1 {
		t.Fatalf("the registration logged %d restarts of the consumer of %s for %s, want one", restarts, rewindRegistrant, rewindProject)
	}
	for n, event := range events {
		if subject := envoySubject(registrant.awaitFrame(t, event)); subject != rewindEvent {
			t.Fatalf("the frame of event %d names %q in Envoy-Subject, want the public %s", n, subject, rewindEvent)
		}
	}

	unlockDecoy()
	if err := rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rewindRegistrant, filterAfterPrivateProjects); err != nil {
		t.Fatalf("the refilter's write of the filter of %s: %v", rewindRegistrant, err)
	}
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindRegistrant); restarts != 1 {
		t.Fatalf("after the refilter %d restarts of the consumer of %s for %s are logged, want the registration's one", restarts, rewindRegistrant, rewindProject)
	}
}

// A session whose token lists a closing project but whose person the project's value does not
// name filters on no private form of the project, whether the view can tell it or not: while the
// view cannot, the last valid value it holds does not name the person, so privateFilter answers no
// filter and no restart, and the form is added, with its restart, only once the view names the
// person. The token lists a second project, DCOY, that holds no key: while the view cannot tell it
// the view holds no valid value of it, so no filter carries its private form either. Twice the view
// fails closed and the session's registration writes its filter, which gains no private form, and
// then the view is confirmed again and the next registration writes it again: neither episode
// restarts the session's consumer, which is the one created at the row's start, at the same start,
// and no restart is logged for it.
func TestAProjectGainedWhileTheViewCannotTellItRestartsNothing(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, rig.projectValue(rewindProject, nil, []string{rewindMember}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	token := rig.token(rewindUnseeing, rewindOutsider, rewindProject, rewindDecoyProject)
	unseeing := rig.startSession(t, token, rewindUnseeing, rewindIssue, rewindTeam)
	requireNoPrivateFilter(t, rig, rewindUnseeing)
	// A team message stored after the key's put has the consumer look past the key's time.
	team := newEnvelope("agent", rewindTeam, "a team message after the project turned closing")
	storeAsDispatch(t, rig, rewindTeam, team)
	unseeing.awaitFrame(t, team.EventID)
	before, err := rig.consumers.Info(context.Background(), rewindUnseeing)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindUnseeing, err)
	}
	logged := rig.harness.logs.Len()

	for episode := 1; episode <= 2; episode++ {
		release := rig.failClosed(t)
		rig.register(t, token, rewindUnseeing, rewindIssue, rewindTeam)
		requireNoPrivateFilter(t, rig, rewindUnseeing)
		release()
		rig.awaitCurrent(t)
		rig.register(t, token, rewindUnseeing, rewindIssue, rewindTeam)
		requireNoPrivateFilter(t, rig, rewindUnseeing)
		if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindUnseeing); restarts != 0 {
			t.Fatalf("after episode %d the registrations logged %d restarts of the consumer of %s for %s, want none", episode, restarts, rewindUnseeing, rewindProject)
		}
	}
	after, err := rig.consumers.Info(context.Background(), rewindUnseeing)
	if err != nil {
		t.Fatalf("read the consumer of %s after both episodes: %v", rewindUnseeing, err)
	}
	if !after.Created.Equal(before.Created) || after.Config.OptStartSeq != before.Config.OptStartSeq {
		t.Fatalf("the consumer of %s after both episodes was created at %s starting at %d, want the one created at %s starting at %d", rewindUnseeing, after.Created, after.Config.OptStartSeq, before.Created, before.Config.OptStartSeq)
	}
}

// A session whose person a closing project's key names follows one of the project's issues on a
// token that lists the project, while the refilter is held by a decoy whose token lists another
// project only: that project's key put first has the refilter wait for the decoy's lock, which the
// row holds, so the closing project's change finds the refilter busy and the session waits behind
// it. So the session's consumer, filtering on no private form, passes over three of the project's
// events Dispatch stores after the key. Then the view fails closed, and the session's heartbeat
// registration gives the consumer the project's private form: the last valid value the view holds
// of the key names the session's person, so the view puts the form in the filter and answers a
// restart for it (privateProjects.privateFilter, the one answer the filter and the rewind rule
// read). The write restarts the consumer at or before the key's time, logged once for the session
// and the project, and once the view is confirmed again the relay sends the session each of the
// three, named by its public subject; a registration then, and the refilter once the decoy's lock
// is free, whose filter holds the private form already, restart nothing more.
func TestAProjectGainedWhileTheViewCannotTellItRestartsASessionItsValueNames(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	token := rig.token(rewindLister, rewindMember, rewindProject)
	lister := rig.startSession(t, token, rewindLister, rewindIssue, rewindTeam)
	rig.startSession(t, rig.token(rewindDecoy, rewindOutsider, rewindDecoyProject), rewindDecoy, rewindDecoyTeam)
	requireNoPrivateFilter(t, rig, rewindLister)
	first := newEnvelope("agent", rewindTeam, "a team message before the project turns closing")
	storeAsDispatch(t, rig, rewindTeam, first)
	lister.awaitFrame(t, first.EventID)

	unlockDecoy := sync.OnceFunc(rig.deps.consumers.locks.lock(rewindDecoy))
	t.Cleanup(unlockDecoy)
	rig.awaitApplied(t, rig.putValue(t, rig.projectValue(rewindDecoyProject, nil, []string{"rewind-nobody@example.com"})))
	testwait.Eventually(t, "the refilter to wait for the lock of "+rewindDecoy, func() bool { return lockAwaited(rig, rewindDecoy) })
	beforeKey := rig.lastSeq(t)
	rig.awaitApplied(t, rig.putValue(t, rig.projectValue(rewindProject, nil, []string{rewindMember})))
	var events []string
	var lastEvent uint64
	for n := range 3 {
		item := newEnvelope("agent", rewindEvent, fmt.Sprintf("event %d of the closing project, stored before the view fails closed", n))
		lastEvent = storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
		events = append(events, item.EventID)
	}
	passer := newEnvelope("agent", rewindTeam, "a team message after the closing project's events")
	storeAsDispatch(t, rig, rewindTeam, passer)
	lister.awaitFrame(t, passer.EventID)
	requireNoPrivateFilter(t, rig, rewindLister)
	info, err := rig.consumers.Info(context.Background(), rewindLister)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindLister, err)
	}
	if info.Delivered.Stream < lastEvent {
		t.Fatalf("UNKNOWN: the consumer of %s has examined the stream up to %d, before the last event at %d: it has not passed the events over, so the row tests nothing", rewindLister, info.Delivered.Stream, lastEvent)
	}
	logged := rig.harness.logs.Len()

	release := rig.failClosed(t)
	rig.register(t, token, rewindLister, rewindIssue, rewindTeam)
	if !lockAwaited(rig, rewindDecoy) {
		t.Fatalf("UNKNOWN: the refilter no longer waits for the lock of %s, so it may have reached %s before the registration did", rewindDecoy, rewindLister)
	}
	requirePrivateFilterOf(t, rig, rewindLister)
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindLister); restarts != 1 {
		t.Fatalf("the registration while the view cannot tell %s logged %d restarts of the consumer of %s, want one", rewindProject, restarts, rewindLister)
	}
	restarted, err := rig.consumers.Info(context.Background(), rewindLister)
	if err != nil {
		t.Fatalf("read the consumer of %s after the registration: %v", rewindLister, err)
	}
	if restarted.Config.OptStartSeq > beforeKey+1 {
		t.Fatalf("the consumer of %s after the registration starts at %d, past %d, the first sequence stored after %s's key", rewindLister, restarted.Config.OptStartSeq, beforeKey+1, rewindProject)
	}

	release()
	rig.awaitCurrent(t)
	for n, event := range events {
		if subject := envoySubject(lister.awaitFrame(t, event)); subject != rewindEvent {
			t.Fatalf("the frame of event %d names %q in Envoy-Subject, want the public %s", n, subject, rewindEvent)
		}
	}
	rig.register(t, token, rewindLister, rewindIssue, rewindTeam)
	requirePrivateFilterOf(t, rig, rewindLister)
	unlockDecoy()
	if err := rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rewindLister, filterAfterPrivateProjects); err != nil {
		t.Fatalf("the refilter's write of the filter of %s: %v", rewindLister, err)
	}
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindLister); restarts != 1 {
		t.Fatalf("after the view was confirmed again %d restarts of the consumer of %s for %s are logged, want the registration's one", restarts, rewindLister, rewindProject)
	}
}

// A session this replica has not admitted, as after the listener's restart, filters on every
// project's private form ("*"), and a write that gives its consumer "*" in place of the private
// forms an earlier admission gave it restarts the consumer at the earliest key time of the projects
// the session's stored record lists, whose private form the consumer did not filter on, and for
// which the view answers a restart for that record: the consumer passed over no private-form
// message of any other project. The record lists RWND, DCOY and SEEN, for rewindMember. The view
// holds RWND's key, put an hour ago, whose private form the consumer filters on; DCOY's, put two
// hours ago, which names nobody the record names; OTHR's, put three hours ago, which names
// rewindMember but which the record does not list; and SEEN's, put half an hour ago, which names
// rewindMember. The rewind rule answers SEEN's key time less keyTimeMargin.
func TestAWildcardGainRewindsToTheKeysOfTheProjectsTheConsumerDidNotFilterOn(t *testing.T) {
	t.Parallel()
	_, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put(rewindUnadmitted, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true,
		Projects: []string{rewindDecoyProject, rewindProject, rewindSeenProject}, Person: rewindMember}); err != nil {
		t.Fatalf("register %s: %v", rewindUnadmitted, err)
	}
	view := newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	now := time.Now().Truncate(time.Microsecond)
	seenAt := now.Add(-30 * time.Minute)
	for n, put := range []struct {
		key    string
		people []string
		at     time.Time
	}{
		{rewindProject, []string{rewindMember}, now.Add(-time.Hour)},
		{rewindDecoyProject, []string{"rewind-nobody@example.com"}, now.Add(-2 * time.Hour)},
		{rewindOtherProject, []string{rewindMember}, now.Add(-3 * time.Hour)},
		{rewindSeenProject, []string{rewindMember}, seenAt},
	} {
		data, err := privatebucket.Encode(privatebucket.NewProject(put.key, nil, put.people, put.at), 1<<20)
		if err != nil {
			t.Fatalf("encode the value of %s: %v", put.key, err)
		}
		privateProjectsCopy{v: view}.Apply(kvwatch.Entry{Key: put.key, Revision: uint64(n + 1), Value: data, Op: kvwatch.OpPut, Created: put.at}, kvwatch.Read{})
	}
	view.mu.Lock()
	view.state, view.confirmedAt = privateProjectsWatched, view.now()
	view.mu.Unlock()
	delivery := &sessionDelivery{privateProjects: view, sessions: sessions}
	current := []string{rewindTeam, contracts.PrivateSubject(rewindProject, rewindTeam)}
	next := []string{rewindTeam, contracts.PrivateSubject("*", rewindTeam)}
	rewind, ok := delivery.rewind(rewindUnadmitted, current, next)
	if want := seenAt.Add(-keyTimeMargin); !ok || !rewind.Since.Equal(want) {
		t.Fatalf("the rewind rule for a write that gives the consumer of %s %v in place of %v answers (%s, %t), want %s's key time less the margin, %s",
			rewindUnadmitted, next, current, rewind.Since, ok, rewindSeenProject, want)
	}
}

// A project turns closing while the view's copy does not follow the bucket: Dispatch puts the
// project's key, which the copy does not apply yet, and stores three of the project's events in
// the private form, and a team message after them has the consumer of a session that sees the
// project, filtering on no private form, pass the three over. The view then fails closed, and the
// session registers on its token, which lists the project: the view holds no key time of the
// project, so the registration's filter leaves its private form out (privateProjects.privateFilter)
// and restarts nothing. The copy then applies the key: the refilter gives the session the
// project's private form and restarts its consumer at the key's time, less keyTimeMargin, and once
// the view is confirmed again the relay sends the session each of the three, named by its public
// subject.
func TestAKeyPutWhileTheCopyDoesNotFollowReachesASessionThatRegisteredMeanwhile(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	token := rig.token(rewindSilent, rewindMember, rewindProject)
	follower := rig.startSession(t, token, rewindSilent, rewindIssue, rewindTeam)
	requireNoPrivateFilter(t, rig, rewindSilent)

	rig.view.mu.Lock()
	watcher := rig.view.watcher
	rig.view.mu.Unlock()
	applying := holdApplying(t, watcher)
	revision := rig.putValue(t, rig.projectValue(rewindProject, nil, []string{rewindMember}))
	var events []string
	var lastEvent uint64
	for n := range 3 {
		item := newEnvelope("agent", rewindEvent, fmt.Sprintf("event %d of the closing project, stored while the copy does not follow", n))
		lastEvent = storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
		events = append(events, item.EventID)
	}
	passer := newEnvelope("agent", rewindTeam, "a team message after the closing project's events")
	storeAsDispatch(t, rig, rewindTeam, passer)
	follower.awaitFrame(t, passer.EventID)
	info, err := rig.consumers.Info(context.Background(), rewindSilent)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindSilent, err)
	}
	if info.Delivered.Stream < lastEvent {
		t.Fatalf("UNKNOWN: the consumer of %s has examined the stream up to %d, before the last event at %d: it has not passed the events over, so the row tests nothing", rewindSilent, info.Delivered.Stream, lastEvent)
	}
	logged := rig.harness.logs.Len()

	release := rig.failClosed(t)
	rig.register(t, token, rewindSilent, rewindIssue, rewindTeam)
	requireNoPrivateFilter(t, rig, rewindSilent)
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindSilent); restarts != 0 {
		t.Fatalf("the registration while the view holds no key time of %s logged %d restarts of the consumer of %s, want none", rewindProject, restarts, rewindSilent)
	}

	applying()
	rig.awaitApplied(t, revision)
	requirePrivateFilterOf(t, rig, rewindSilent)
	release()
	rig.awaitCurrent(t)
	for n, event := range events {
		if subject := envoySubject(follower.awaitFrame(t, event)); subject != rewindEvent {
			t.Fatalf("the frame of event %d names %q in Envoy-Subject, want the public %s", n, subject, rewindEvent)
		}
	}
}

// A session this replica has not admitted, as after the listener's restart, whose stored record
// lists a project, follows one of its issues, and the project turns closing while the view's copy
// does not follow the bucket: Dispatch puts the key, which the copy does not apply yet, and stores
// three of the project's events in the private form, and a team message after them has the
// session's consumer, filtering on no private form, pass the three over. The view then fails
// closed, and a write of the session's filter from its stored row (storedFilterWrite, the write
// the refilter and the relay restart make) finds the project the record lists unknown with no key
// time: it keeps the private forms the consumer carries, none, where it would have given "*", and
// restarts nothing. The copy then applies the key, and the next such write gives the consumer
// "*" and restarts it at the key's time, less keyTimeMargin, logged once for the session and the
// project. Once the view is confirmed again and the session registers here, the relay sends it each
// of the three, named by its public subject.
func TestAWildcardWriteWaitsForTheKeyTimeOfAProjectTheRecordLists(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	token := rig.token(rewindStopped, rewindMember, rewindProject)
	follower := rig.startSession(t, token, rewindStopped, rewindIssue, rewindTeam)
	requireNoPrivateFilter(t, rig, rewindStopped)
	// The listener forgets the session's admission, as a restart forgets every admission: the
	// session's record and its consumer stand.
	rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(sessionID string) bool { return sessionID == rewindStopped })

	rig.view.mu.Lock()
	watcher := rig.view.watcher
	rig.view.mu.Unlock()
	applying := holdApplying(t, watcher)
	revision := rig.putValue(t, rig.projectValue(rewindProject, nil, []string{rewindMember}))
	var events []string
	var lastEvent uint64
	for n := range 3 {
		item := newEnvelope("agent", rewindEvent, fmt.Sprintf("event %d of the closing project, stored while the copy does not follow", n))
		lastEvent = storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
		events = append(events, item.EventID)
	}
	passer := newEnvelope("agent", rewindTeam, "a team message after the closing project's events")
	storeAsDispatch(t, rig, rewindTeam, passer)
	follower.awaitFrame(t, passer.EventID)
	info, err := rig.consumers.Info(context.Background(), rewindStopped)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", rewindStopped, err)
	}
	if info.Delivered.Stream < lastEvent {
		t.Fatalf("UNKNOWN: the consumer of %s has examined the stream up to %d, before the last event at %d: it has not passed the events over, so the row tests nothing", rewindStopped, info.Delivered.Stream, lastEvent)
	}
	logged := rig.harness.logs.Len()
	writeStored := func(after string) {
		t.Helper()
		if err := rig.deps.consumers.storedFilterWrite(context.Background(), rig.deps.registry, rewindStopped, after); err != nil {
			t.Fatalf("write the filter of %s from its stored row (%s): %v", rewindStopped, after, err)
		}
	}

	release := rig.failClosed(t)
	writeStored("the view holds no key time")
	requireNoPrivateFilter(t, rig, rewindStopped)
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindStopped); restarts != 0 {
		t.Fatalf("the write while the view holds no key time of %s logged %d restarts of the consumer of %s, want none", rewindProject, restarts, rewindStopped)
	}

	applying()
	rig.awaitApplied(t, revision)
	writeStored("the view holds the key time")
	if want := contracts.PrivateSubject("*", rewindIssue); !slices.Contains(rig.filters(t, rewindStopped), want) {
		t.Fatalf("the consumer of %s once the view holds the key time of %s filters on %v, want %s among them", rewindStopped, rewindProject, rig.filters(t, rewindStopped), want)
	}
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindStopped); restarts != 1 {
		t.Fatalf("the write once the view holds the key time of %s logged %d restarts of the consumer of %s, want one", rewindProject, restarts, rewindStopped)
	}
	release()
	rig.awaitCurrent(t)
	rig.register(t, token, rewindStopped, rewindIssue, rewindTeam)
	for n, event := range events {
		if subject := envoySubject(follower.awaitFrame(t, event)); subject != rewindEvent {
			t.Fatalf("the frame of event %d names %q in Envoy-Subject, want the public %s", n, subject, rewindEvent)
		}
	}
}

// The sessions of TestASessionThatGainsAPrivateProjectRestartsWhereItWasFirstOwedItsMessages, one
// for each row, each on a rig of its own.
const (
	owedFirst   = "ses_owed_first"
	owedLater   = "ses_owed_later"
	owedAgain   = "ses_owed_again"
	owedStarted = "ses_owed_started"
	owedSilent  = "ses_owed_silent"
	owedLister  = "ses_owed_lister"
	owedService = "ses_owed_service"
	owedForged  = "ses_owed_forged"
)

// A write of a session consumer's filter that gives it rewindProject's private form restarts the
// consumer at the latest moment from which the session was owed the project's private messages,
// less keyTimeMargin (sessionDelivery.rewind, privateProjects.owedSinceLocked), as the line the
// restart logs reads. Each row is on a rig of its own, and each restart is made by a real filter
// write: the refilter of a change of the view, or a registration. A row chooses the private_since
// of the values it puts; the time of a later put is when the hub stored it, so a row that needs a
// message stored more than keyTimeMargin before such a put waits the margin out. Where a row holds
// the session's lock, it holds the refilter there while Dispatch stores three of the project's
// events and a team message after them has the session's consumer, filtering on no private form,
// pass the three over (passOverPrivateEvents). Each row, on one listener whose user holds the
// private form's grant:
//
//   - first_value_names_the_person: the key's first value names the session's person, and the
//     refilter restarts the consumer at the value's private_since, so the session gets the three
//     events;
//   - named_later: the first value, private a minute before, names another person, and a value
//     put after it begins to name the session's person: the refilter restarts the consumer at that
//     put's stored time, so the session gets the three events stored after it, and never again the
//     team message it acknowledged more than keyTimeMargin before it, nor ever the event stored while
//     the value did not name the person;
//   - named_again_after_removal: the first value names the session's person, the second no longer
//     does, and a third names them again: the refilter restarts the consumer at the third put's
//     stored time, with the same checks;
//   - listener_started_after_the_second_put: the view's first read of the bucket finds the key at
//     its second put, so it applied neither put as it came, and the refilter restarts the consumer
//     at the value's private_since: the session gets the three events stored since, more than
//     keyTimeMargin before either put, which a restart at a put's time would lose;
//   - named_while_the_view_is_silent: a value that begins to name the session's person is applied
//     while the view is not current, a gap, and the refilter restarts the consumer at the value's
//     private_since;
//   - token_newly_lists_the_project: the session registers on a token that lists the project,
//     which the token its recorded registration was made on did not: the registration gives the
//     consumer the project's private form and restarts nothing, so the three events, stored while
//     the session was owed nothing of the project, never reach it;
//   - token_names_no_person: a service whose token names no person gains the project's private
//     form from the key's first value, which names a person, and the refilter restarts its consumer
//     at the value's private_since;
//   - key_with_no_valid_value: the key's only record is no value of it, so there is no
//     private_since to read: the refilter gives the consumer the project's private form and
//     restarts it at the time the hub stored that record, the earliest moment the view knew the key.
//
// The restart point bounds only how far back a refilter moves the consumer. A consumer whose
// place in the stream is before that point keeps its place, and delivers each event of the
// project stored after it, events stored before the restart point among them.
func TestASessionThatGainsAPrivateProjectRestartsWhereItWasFirstOwedItsMessages(t *testing.T) {
	t.Parallel()
	t.Run("first_value_names_the_person", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		s := startOwedSession(t, rig, rig.token(owedFirst, rewindMember, rewindProject), owedFirst)
		since := time.Now().UTC().Truncate(time.Microsecond)
		unlock := holdRefilter(t, rig, owedFirst)
		if put := putRewindValue(t, rig, since, rewindMember); put.Equal(since) {
			t.Fatalf("UNKNOWN: the put was stored at the value's private_since, %s, so the row cannot tell the two apart", since)
		}
		events, first := passOverPrivateEvents(t, rig, s, "stored once the first value names the session's person")
		logged := rig.harness.logs.Len()
		unlock()
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedFirst), since, 0, first)
		requireOwedEvents(t, s, events)
	})

	t.Run("named_later", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		s := startOwedSession(t, rig, rig.token(owedLater, rewindOutsider, rewindProject), owedLater)
		since := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
		putRewindValue(t, rig, since, rewindMember)
		unowed := storePrivateEvent(t, rig, "stored while the value does not name the session's person")
		acked, ackedSeq := ackedTeamMessage(t, rig, s, "acknowledged before a value names the session's person")
		requireNoPrivateFilter(t, rig, owedLater)
		time.Sleep(keyTimeMargin + time.Second)
		unlock := holdRefilter(t, rig, owedLater)
		named := putRewindValue(t, rig, since, rewindMember, rewindOutsider)
		events, first := passOverPrivateEvents(t, rig, s, "stored once a later value names the session's person")
		logged := rig.harness.logs.Len()
		unlock()
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedLater), named, ackedSeq, first)
		requireOwedEvents(t, s, events)
		requireNothingAgain(t, s, acked, unowed)
	})

	t.Run("named_again_after_removal", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		s := startOwedSession(t, rig, rig.token(owedAgain, rewindOutsider, rewindProject), owedAgain)
		since := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
		putRewindValue(t, rig, since, rewindMember, rewindOutsider)
		requirePrivateFilterOf(t, rig, owedAgain)
		putRewindValue(t, rig, since, rewindMember)
		testwait.Eventually(t, "the consumer of "+owedAgain+" to filter on no private form", func() bool {
			return !hasPrivateFilter(rig.filters(t, owedAgain))
		})
		unowed := storePrivateEvent(t, rig, "stored while the value no longer names the session's person")
		acked, ackedSeq := ackedTeamMessage(t, rig, s, "acknowledged before a value names the session's person again")
		time.Sleep(keyTimeMargin + time.Second)
		unlock := holdRefilter(t, rig, owedAgain)
		namedAgain := putRewindValue(t, rig, since, rewindMember, rewindOutsider)
		events, first := passOverPrivateEvents(t, rig, s, "stored once a value names the session's person again")
		logged := rig.harness.logs.Len()
		unlock()
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedAgain), namedAgain, ackedSeq, first)
		requireOwedEvents(t, s, events)
		requireNothingAgain(t, s, acked, unowed)
	})

	t.Run("listener_started_after_the_second_put", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant})
		rig.startView(t)
		if state, _ := rig.firstAnswer(); state != privateProjectsMissing {
			t.Fatalf("UNKNOWN: the view's first answer is %s, not missing: it may have read the bucket already", state)
		}
		s := startOwedSession(t, rig, rig.token(owedStarted, rewindMember, rewindProject), owedStarted)
		since := time.Now().UTC().Truncate(time.Microsecond)
		events, first := passOverPrivateEvents(t, rig, s, "stored from the value's private_since on, before the view reads the bucket")
		time.Sleep(keyTimeMargin + time.Second)
		logged := rig.harness.logs.Len()
		// The view's lock is held from the bucket's create to the key's second put, so no open of
		// the view, which its loop makes every privatebucket.ProbeEvery while the bucket is missing,
		// watches the bucket before both puts are stored: its watch begins under that lock.
		var second uint64
		func() {
			rig.view.mu.Lock()
			defer rig.view.mu.Unlock()
			rig.createBucket(t)
			storeRewindValue(t, rig, since, rewindMember)
			second, _ = storeRewindValue(t, rig, since, rewindMember, rewindOutsider)
		}()
		rig.awaitApplied(t, second)
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedStarted), since, 0, first)
		requireOwedEvents(t, s, events)
	})

	t.Run("named_while_the_view_is_silent", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		since := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
		putRewindValue(t, rig, since, rewindMember)
		startOwedSession(t, rig, rig.token(owedSilent, rewindOutsider, rewindProject), owedSilent)
		requireNoPrivateFilter(t, rig, owedSilent)
		release := rig.failClosed(t)
		logged := rig.harness.logs.Len()
		putRewindValue(t, rig, since, rewindMember, rewindOutsider)
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedSilent), since, 0, math.MaxUint64)
		requirePrivateFilterOf(t, rig, owedSilent)
		release()
		rig.awaitCurrent(t)
	})

	t.Run("token_newly_lists_the_project", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		putRewindValue(t, rig, time.Now().UTC().Truncate(time.Microsecond), rewindMember)
		s := startOwedSession(t, rig, rig.tokenAs("first-token-of-"+owedLister, owedLister, rewindMember, rewindDecoyProject), owedLister)
		events, _ := passOverPrivateEvents(t, rig, s, "stored while the session's token does not list the project")
		before, err := rig.consumers.Info(context.Background(), owedLister)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", owedLister, err)
		}
		logged := rig.harness.logs.Len()
		listing := rig.tokenAs("listing-token-of-"+owedLister, owedLister, rewindMember, rewindDecoyProject, rewindProject)
		rig.register(t, listing, owedLister, rewindIssue, rewindTeam)
		requirePrivateFilterOf(t, rig, owedLister)
		rig.register(t, listing, owedLister, rewindIssue, rewindTeam)
		if restarts := rewindRestarts(rig.harness.logs.String()[logged:], owedLister); restarts != 0 {
			t.Fatalf("the registrations on a token that newly lists %s logged %d restarts of the consumer of %s, want none", rewindProject, restarts, owedLister)
		}
		after, err := rig.consumers.Info(context.Background(), owedLister)
		if err != nil {
			t.Fatalf("read the consumer of %s after the registrations: %v", owedLister, err)
		}
		if !after.Created.Equal(before.Created) || after.Config.OptStartSeq != before.Config.OptStartSeq {
			t.Fatalf("the consumer of %s after the registrations was created at %s starting at %d, want the one created at %s starting at %d", owedLister, after.Created, after.Config.OptStartSeq, before.Created, before.Config.OptStartSeq)
		}
		later := newEnvelope("agent", rewindTeam, "a team message after the registrations")
		storeAsDispatch(t, rig, rewindTeam, later)
		s.awaitFrame(t, later.EventID)
		for _, event := range events {
			s.requireNoFrame(t, event, 0)
		}
	})

	t.Run("token_names_no_person", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		s := startOwedSession(t, rig, rig.token(owedService, "", rewindProject), owedService)
		since := time.Now().UTC().Truncate(time.Microsecond)
		unlock := holdRefilter(t, rig, owedService)
		putRewindValue(t, rig, since, rewindMember)
		events, first := passOverPrivateEvents(t, rig, s, "stored once the first value names a person")
		logged := rig.harness.logs.Len()
		unlock()
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedService), since, 0, first)
		requireOwedEvents(t, s, events)
	})

	t.Run("key_with_no_valid_value", func(t *testing.T) {
		t.Parallel()
		rig := newOwedRig(t)
		s := startOwedSession(t, rig, rig.token(owedForged, rewindMember, rewindProject), owedForged)
		unlock := holdRefilter(t, rig, owedForged)
		// Dispatch holds the key a forger overwrote, so its key list names it.
		rig.listKeys(t, rewindProject)
		revision := rig.forgeValue(t, rewindProject, []byte(`{"key":"RWND","people":["rewind-member@example.com"]}`))
		entry, err := rig.bucket(t).Get(rewindProject)
		if err != nil || entry.Revision() != revision {
			t.Fatalf("read back the record of %s at revision %d: %v", rewindProject, revision, err)
		}
		rig.awaitApplied(t, revision)
		_, first := passOverPrivateEvents(t, rig, s, "stored once a record that is no value stands on the key")
		logged := rig.harness.logs.Len()
		unlock()
		requireRestartAt(t, awaitOwedRestart(t, rig, logged, owedForged), entry.Created(), 0, first)
		requirePrivateFilterOf(t, rig, owedForged)
	})
}

// newOwedRig is the rig of a row of
// TestASessionThatGainsAPrivateProjectRestartsWhereItWasFirstOwedItsMessages: its view watches the
// bucket, empty.
func newOwedRig(t *testing.T) *privateRig {
	t.Helper()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	return rig
}

// startOwedSession starts session under token, following rewindIssue and rewindTeam, and waits for
// it to take a team message: its relay pulls.
func startOwedSession(t *testing.T, rig *privateRig, token, session string) *privateSession {
	t.Helper()
	s := rig.startSession(t, token, session, rewindIssue, rewindTeam)
	pulling := newEnvelope("agent", rewindTeam, "a team message "+session+" takes once its relay pulls")
	storeAsDispatch(t, rig, rewindTeam, pulling)
	s.awaitFrame(t, pulling.EventID)
	return s
}

// holdRefilter holds session's lock, which every write of its filter takes (storedFilterWrite), so
// the refilter of a change of the view waits for it, until the returned unlock; the test's cleanup
// unlocks it too. The hold is far inside that write's budget (sessionConsumerCallTimeout).
func holdRefilter(t *testing.T, rig *privateRig, session string) (unlock func()) {
	t.Helper()
	unlock = sync.OnceFunc(rig.deps.consumers.locks.lock(session))
	t.Cleanup(unlock)
	return unlock
}

// storeRewindValue puts rewindProject's value, naming people, private since since, and returns the
// put's revision and when the hub stored it (kvwatch.Entry.Created).
func storeRewindValue(t *testing.T, rig *privateRig, since time.Time, people ...string) (uint64, time.Time) {
	t.Helper()
	revision := rig.putValue(t, privatebucket.NewProject(rewindProject, nil, people, since))
	entry, err := rig.bucket(t).Get(rewindProject)
	if err != nil || entry.Revision() != revision {
		t.Fatalf("read back the put of %s at revision %d: %v", rewindProject, revision, err)
	}
	return revision, entry.Created()
}

// putRewindValue is storeRewindValue once the view has applied the put, and returns when the hub
// stored it.
func putRewindValue(t *testing.T, rig *privateRig, since time.Time, people ...string) time.Time {
	t.Helper()
	revision, at := storeRewindValue(t, rig, since, people...)
	rig.awaitApplied(t, revision)
	return at
}

// storePrivateEvent stores an event of rewindProject in the private form, as Dispatch does, and
// returns its event id.
func storePrivateEvent(t *testing.T, rig *privateRig, what string) string {
	t.Helper()
	item := newEnvelope("agent", rewindEvent, "an event of the private project, "+what)
	storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
	return item.EventID
}

// passOverPrivateEvents stores three events of rewindProject in the private form and a team message
// after them, and waits for s to take the team message, so s's consumer, filtering on no private
// form, has passed the three over. It returns their event ids and the sequence of the first.
func passOverPrivateEvents(t *testing.T, rig *privateRig, s *privateSession, what string) (events []string, first uint64) {
	t.Helper()
	var last uint64
	for n := range 3 {
		item := newEnvelope("agent", rewindEvent, fmt.Sprintf("event %d of the private project, %s", n, what))
		last = storeAsDispatch(t, rig, contracts.PrivateSubject(rewindProject, rewindEvent), item)
		if n == 0 {
			first = last
		}
		events = append(events, item.EventID)
	}
	passer := newEnvelope("agent", rewindTeam, "a team message after the private project's events, "+what)
	storeAsDispatch(t, rig, rewindTeam, passer)
	s.awaitFrame(t, passer.EventID)
	requireNoPrivateFilter(t, rig, s.id)
	info, err := rig.consumers.Info(context.Background(), s.id)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", s.id, err)
	}
	if info.Delivered.Stream < last {
		t.Fatalf("UNKNOWN: the consumer of %s has examined the stream up to %d, before the last event at %d: it has not passed the events over, so the row tests nothing", s.id, info.Delivered.Stream, last)
	}
	for _, event := range events {
		if took := s.framesOf(event, 0); took != 0 {
			t.Fatalf("UNKNOWN: %s took %d frames of event %s before any restart, so the row tests nothing", s.id, took, event)
		}
	}
	return events, first
}

// ackedTeamMessage stores a team message, waits for s to take it and for s's consumer to take its
// ack, and returns its event id and sequence.
func ackedTeamMessage(t *testing.T, rig *privateRig, s *privateSession, what string) (string, uint64) {
	t.Helper()
	item := newEnvelope("agent", rewindTeam, "a team message "+what)
	seq := storeAsDispatch(t, rig, rewindTeam, item)
	s.awaitFrame(t, item.EventID)
	testwait.Eventually(t, "the consumer of "+s.id+" to take the ack of the team message", func() bool {
		info, err := rig.consumers.Info(context.Background(), s.id)
		return err == nil && info.AckFloor.Stream >= seq
	})
	return item.EventID, seq
}

// requireOwedEvents waits for s to take each of events, named by its public subject.
func requireOwedEvents(t *testing.T, s *privateSession, events []string) {
	t.Helper()
	for n, event := range events {
		if subject := envoySubject(s.awaitFrame(t, event)); subject != rewindEvent {
			t.Fatalf("the frame of event %d names %q in Envoy-Subject, want the public %s", n, subject, rewindEvent)
		}
	}
}

// requireNothingAgain fails the test when s took acked, a team message stored before the restart's
// time, more than once, or unowed, an event stored before it, at all. Each was stored before the
// events the restart handed s, which s took already, so a frame of either would have come first.
func requireNothingAgain(t *testing.T, s *privateSession, acked, unowed string) {
	t.Helper()
	if took := s.framesOf(acked, 0); took != 1 {
		t.Fatalf("%s took %d frames of the team message it acknowledged before the restart's time, want the one", s.id, took)
	}
	s.requireNoFrame(t, unowed, 0)
}

// owedRestart is a restart of a session's consumer at rewindProject's key time, as the listener
// logged it (sessionDelivery.rewind).
type owedRestart struct {
	Session string    `json:"session_id"`
	Project string    `json:"project"`
	KeyTime time.Time `json:"key_time"`
	Since   time.Time `json:"since"`
	Start   uint64    `json:"consumer_start"`
}

// awaitOwedRestart waits for the listener to log, past the first logged bytes of its log, a
// restart of session's consumer for rewindProject, and returns it: the only one there is. A write
// whose rule's time is past every message the stream holds keeps the consumer where it is and logs
// no restart, so the wait gives up at Eventually's minute.
func awaitOwedRestart(t *testing.T, rig *privateRig, logged int, session string) owedRestart {
	t.Helper()
	var restarts []owedRestart
	testwait.Eventually(t, "the line for the restart of "+session, func() bool {
		restarts = nil
		for line := range strings.SplitSeq(rig.harness.logs.String()[logged:], "\n") {
			var restart owedRestart
			if strings.Contains(line, rewindRestartLine) && json.Unmarshal([]byte(line), &restart) == nil &&
				restart.Session == session && restart.Project == rewindProject {
				restarts = append(restarts, restart)
			}
		}
		return len(restarts) > 0
	})
	if len(restarts) != 1 {
		t.Fatalf("the listener logged %d restarts of the consumer of %s for %s, want one: %+v", len(restarts), session, rewindProject, restarts)
	}
	return restarts[0]
}

// requireRestartAt fails the test unless restart is at key time keyTime, less keyTimeMargin, and
// started the consumer past after, the sequence of a message stored before that time, and at or
// before upTo, the first message the session was owed.
func requireRestartAt(t *testing.T, restart owedRestart, keyTime time.Time, after, upTo uint64) {
	t.Helper()
	if !restart.KeyTime.Equal(keyTime) || !restart.Since.Equal(keyTime.Add(-keyTimeMargin)) {
		t.Fatalf("the consumer of %s was restarted at key time %s, since %s; want key time %s, since %s", restart.Session, restart.KeyTime, restart.Since, keyTime, keyTime.Add(-keyTimeMargin))
	}
	if restart.Start <= after || restart.Start > upTo {
		t.Fatalf("the consumer of %s was restarted at %d, want past %d and at or before %d", restart.Session, restart.Start, after, upTo)
	}
}

// requirePrivateFilterOf waits for session's consumer to filter on rewindProject's private form of
// rewindIssue.
func requirePrivateFilterOf(t *testing.T, rig *privateRig, session string) {
	t.Helper()
	want := contracts.PrivateSubject(rewindProject, rewindIssue)
	testwait.Eventually(t, "the consumer of "+session+" to filter on "+want, func() bool {
		return slices.Contains(rig.filters(t, session), want)
	})
}

// requireNoPrivateFormOf fails the test when session's consumer filters on any private form of
// project.
func requireNoPrivateFormOf(t *testing.T, rig *privateRig, session, project string) {
	t.Helper()
	prefix := contracts.PrivateSubject(project, "")
	if filters := rig.filters(t, session); slices.ContainsFunc(filters, func(filter string) bool { return strings.HasPrefix(filter, prefix) }) {
		t.Fatalf("the consumer of %s filters on a private form of %s: %v", session, project, filters)
	}
}

// lockAwaited reports whether session's lock is held and another caller waits for it
// (sessionLocks): with the row holding the decoy's lock, the waiter is the refilter.
func lockAwaited(rig *privateRig, session string) bool {
	locks := &rig.deps.consumers.locks
	locks.mu.Lock()
	defer locks.mu.Unlock()
	held := locks.locks[session]
	return held != nil && held.users >= 2
}

// rewindRestarts is how many lines of logs say a write of session's consumer filter restarted it at
// rewindProject's key time.
func rewindRestarts(logs, session string) int {
	count := 0
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, rewindRestartLine) && strings.Contains(line, `"session_id":"`+session+`"`) && strings.Contains(line, `"project":"`+rewindProject+`"`) {
			count++
		}
	}
	return count
}
