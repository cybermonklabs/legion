package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects, people and sessions of the restart rows. rewindProject is public until a row puts
// its key, naming rewindMember alone; rewindDecoyProject's key names neither person, and only the
// decoy's token and the lister's first token list it.
const (
	rewindProject      = "RWND"
	rewindDecoyProject = "DCOY"
	rewindMember       = "rewind-member@example.com"
	rewindOutsider     = "rewind-outsider@example.com"

	rewindFollower   = "ses_rewind_follower"
	rewindUnseeing   = "ses_rewind_unseeing"
	rewindRegistrant = "ses_rewind_registrant"
	rewindDecoy      = "ses_rewind_decoy"
	rewindUnadmitted = "ses_rewind_unadmitted"
	rewindLister     = "ses_rewind_lister"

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
//     for the session and the project. Before, the refilter updated the filter in place and the
//     consumer, already past the three, never delivered them;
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
	rig.awaitApplied(t, rig.putValue(t, privatebucket.NewProject(rewindProject, nil, []string{rewindMember})))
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
// and restarts nothing again. Before, the registration updated the filter in place, and the
// refilter, finding the filter already there, did too: the consumer, past the three, never
// delivered them.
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
	rig.awaitApplied(t, rig.putValue(t, privatebucket.NewProject(rewindDecoyProject, nil, []string{"rewind-nobody@example.com"})))
	testwait.Eventually(t, "the refilter to wait for the lock of "+rewindDecoy, func() bool { return lockAwaited(rig, rewindDecoy) })
	rig.awaitApplied(t, rig.putValue(t, privatebucket.NewProject(rewindProject, nil, []string{rewindMember})))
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
// name filters on no private form of the project while the view can tell it, and on its private
// form while the view cannot (privateFilterProjects keeps an unknown project, so its frames reach
// the relay, which holds them). A write that gives the session that private form gains a project
// the session does not see, so it restarts nothing. Twice the view fails closed and the session's
// registration writes its filter, which gains the project's private form, and then the view is
// confirmed again and the next registration takes it away: neither episode restarts the session's
// consumer, which is the one created at the row's start, at the same start, and no restart is
// logged for it. Before, each episode's registration restarted the consumer at the project's key
// time, so each handed the session the same messages again.
func TestAProjectGainedWhileTheViewCannotTellItRestartsNothing(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, privatebucket.NewProject(rewindProject, nil, []string{rewindMember}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	token := rig.token(rewindUnseeing, rewindOutsider, rewindProject)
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
		requirePrivateFilterOf(t, rig, rewindUnseeing)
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
// token that lists another project only: the view applies the key, and the refilter, which builds
// again the filter of each session admitted on a token listing the project, passes the session by.
// So its consumer, filtering on no private form, passes over three of the project's events
// Dispatch stores after the key. Then the view fails closed, and the session registers on a token
// that lists the project: the registration gives the consumer the project's private form, since
// the filter keeps a project the view cannot tell (privateFilterProjects), and the last value the
// view holds of the key names the session's person, so the session may see the project
// (privateProjects.mayBeSeenBy). The write restarts the consumer at or before the key's time,
// logged once for the session and the project, and once the view is confirmed again the relay
// sends the session each of the three, named by its public subject; a registration then, whose
// filter holds the private form already, restarts nothing more. Before, a gain of a project the
// view answered unknown restarted nothing, and once the view could tell again the filter held the
// project's private form already: the consumer, past the three, never delivered them.
func TestAProjectGainedWhileTheViewCannotTellItRestartsASessionItsValueNames(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	lister := rig.startSession(t, rig.token(rewindLister, rewindMember, rewindDecoyProject), rewindLister, rewindIssue, rewindTeam)
	requireNoPrivateFilter(t, rig, rewindLister)
	first := newEnvelope("agent", rewindTeam, "a team message before the project turns closing")
	storeAsDispatch(t, rig, rewindTeam, first)
	lister.awaitFrame(t, first.EventID)

	beforeKey := rig.lastSeq(t)
	rig.awaitApplied(t, rig.putValue(t, privatebucket.NewProject(rewindProject, nil, []string{rewindMember})))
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

	// A token of its own, so the answer the listener holds for the first one does not stand for it.
	listing := "listing-token-of-" + rewindLister
	answer := sessionAnswer(rewindLister, rewindMember, rig.caller.JKT())
	answer.Projects = []string{rewindProject}
	rig.broker.Says(listing, answer)
	release := rig.failClosed(t)
	rig.register(t, listing, rewindLister, rewindIssue, rewindTeam)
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
	rig.register(t, listing, rewindLister, rewindIssue, rewindTeam)
	requirePrivateFilterOf(t, rig, rewindLister)
	if restarts := rewindRestarts(rig.harness.logs.String()[logged:], rewindLister); restarts != 1 {
		t.Fatalf("after the view was confirmed again %d restarts of the consumer of %s for %s are logged, want the registration's one", restarts, rewindLister, rewindProject)
	}
}

// A session this replica has not admitted, as after the listener's restart, filters on every
// project's private form ("*"), and a write that gives its consumer "*" in place of the private
// forms an earlier admission gave it restarts the consumer at the earliest key time of the projects
// whose private form it did not filter on: it passed none of the others' messages over. The view
// holds RWND's key, put an hour ago, and DCOY's, put half an hour later; the consumer filters on
// RWND's private form and gains "*", and the rewind rule answers DCOY's key time less
// keyTimeMargin. Before, it answered RWND's, so the restart handed the session again half an hour
// of messages it was owed none of.
func TestAWildcardGainRewindsToTheKeysOfTheProjectsTheConsumerDidNotFilterOn(t *testing.T) {
	t.Parallel()
	view := newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	rewindAt := time.Now().Add(-time.Hour)
	decoyAt := rewindAt.Add(30 * time.Minute)
	for n, put := range []struct {
		value privatebucket.Value
		at    time.Time
	}{
		{privatebucket.NewProject(rewindProject, nil, []string{rewindMember}), rewindAt},
		{privatebucket.NewProject(rewindDecoyProject, nil, []string{"rewind-nobody@example.com"}), decoyAt},
	} {
		data, err := privatebucket.Encode(put.value, 1<<20)
		if err != nil {
			t.Fatalf("encode the value of %s: %v", put.value.Key(), err)
		}
		privateProjectsCopy{v: view}.Apply(kvwatch.Entry{Key: put.value.Key(), Revision: uint64(n + 1), Value: data, Op: kvwatch.OpPut, Created: put.at}, kvwatch.Read{})
	}
	view.mu.Lock()
	view.state, view.confirmedAt = privateProjectsWatched, view.now()
	view.mu.Unlock()
	delivery := &sessionDelivery{privateProjects: view}
	current := []string{rewindTeam, contracts.PrivateSubject(rewindProject, rewindTeam)}
	next := []string{rewindTeam, contracts.PrivateSubject("*", rewindTeam)}
	rewind, ok := delivery.rewind(rewindUnadmitted, current, next)
	if want := decoyAt.Add(-keyTimeMargin); !ok || !rewind.Since.Equal(want) {
		t.Fatalf("the rewind rule for a write that gives the consumer of %s %v in place of %v answers (%s, %t), want %s's key time less the margin, %s",
			rewindUnadmitted, next, current, rewind.Since, ok, rewindDecoyProject, want)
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
	return countLines(logs, rewindRestartLine, `"session_id":"`+session+`"`, `"project":"`+rewindProject+`"`)
}
