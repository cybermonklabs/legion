package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// A bucket that is lost and created again before the view's own probe finds it gone is a lost
// bucket all the same, since its absence between the two says nothing of which projects are
// private:
// Dispatch's reconcile and an access write create it, then put its key list and each key, and the
// watch of the view finds the new stream by itself (kvwatch reads a recreated bucket whole). A view
// that held PRIV's key keeps it for one reconcile period after it finds the new bucket, so a message
// of PRIV sent before Dispatch puts PRIV's key again is refused or stored in PRIV's form, never in
// the public one; and past that period only once the new bucket's key list leaves PRIV out.
func TestABucketRecreatedUnderTheWatchKeepsTheKeysItHeld(t *testing.T) {
	t.Parallel()
	const notice = "notifications.legion.priv.PRIV-40"
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	revision := rig.putValue(t, rig.projectValue(gatePrivate, nil, []string{gateMember}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	rig.view.mu.Lock()
	watcher := rig.view.watcher
	rig.view.mu.Unlock()
	if watcher == nil {
		t.Fatal("the view watches no bucket after its first answer")
	}
	epoch := watcher.Epoch()

	// The hub loses the bucket, and Dispatch creates it again, with its key list, which no longer
	// names PRIV, before any put of PRIV's key: both within one probe period of the view.
	if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	rig.createBucket(t)
	rig.listKeys(t)
	testwait.Eventually(t, "the view's watch to read the recreated bucket whole", func() bool {
		return watcher.Epoch() != epoch && watcher.Following()
	})
	if answer := rig.view.project(gatePrivate); answer.public() {
		t.Errorf("the view answers PRIV public once its watch has read the recreated, still empty bucket (state %s); want PRIV's key kept for one reconcile period", rig.viewState())
	}

	sender := rig.token(gateSender, gateMember, gatePrivate)
	before := rig.lastSeq(t)
	answer := rig.post(t, sender, "/v1/messages/publish", publishFields(gateSender, notice, "a publish of PRIV before Dispatch puts PRIV's key in the recreated bucket"))
	switch answer.Code {
	case http.StatusServiceUnavailable:
	case http.StatusOK:
		requireTopicStoredOnce(t, rig, before, "a publish of PRIV before Dispatch puts PRIV's key in the recreated bucket", eventOf(t, answer),
			contracts.PrivateSubject(gatePrivate, notice), notice)
	default:
		requireStatus(t, answer, http.StatusOK, "a publish of PRIV before Dispatch puts PRIV's key in the recreated bucket")
	}

	// One reconcile period after the view found the new bucket, the bucket as Dispatch has made it
	// stands: PRIV, which Dispatch never put again and whose key list leaves it out, reads public.
	rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
	testwait.Eventually(t, "the view to read PRIV as public one reconcile period after it found the new bucket", func() bool { return rig.view.project(gatePrivate).public() })
}

// A carry that has ended is still the view's until its loop drops it at the next tick (endCarry),
// up to privatebucket.ProbeEvery later, and a carry that begins in that gap takes each of its keys
// over, so the end of the new carry takes out of the held set each one the new bucket never held
// and its key list leaves out. The view is driven by hand, with no loop and so no tick: it watches
// a bucket that holds PRIV's key and a key list naming it; a recreated read finds the bucket empty
// and carries PRIV for one reconcile period; the clock passes the carry's end; and a second
// recreated read, of a bucket that holds the empty key list alone, begins and completes. Once the
// second carry has ended too and the loop drops it, PRIV, which neither new bucket held, reads
// public. Each read names its own stream, as a bucket created again has.
func TestACarryBegunBeforeTheLoopDropsAnEndedOneTakesItsKeysOver(t *testing.T) {
	t.Parallel()
	clock := &edgeClock{}
	view := newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	view.now = clock.now
	view.mu.Lock()
	view.state = privateProjectsWatched
	view.mu.Unlock()
	cache := privateProjectsCopy{v: view}
	data, err := privatebucket.Encode(privatebucket.NewProject(gatePrivate, nil, []string{gateMember}, clock.now()), 1<<20)
	if err != nil {
		t.Fatalf("encode the value of %s: %v", gatePrivate, err)
	}
	first := kvwatch.Read{Epoch: 1, Stream: time.Unix(1, 0)}
	cache.BeginRead(first)
	cache.Apply(kvwatch.Entry{Key: gatePrivate, Revision: 1, Value: data, Op: kvwatch.OpPut, Created: clock.now()}, first)
	list := func(revision uint64, keys ...string) kvwatch.Entry {
		t.Helper()
		data, err := privatebucket.Encode(privatebucket.NewKeyList(keys), 1<<20)
		if err != nil {
			t.Fatalf("encode the key list %v: %v", keys, err)
		}
		return kvwatch.Entry{Key: privatebucket.KeyListKey, Revision: revision, Value: data, Op: kvwatch.OpPut, Created: clock.now()}
	}
	cache.Apply(list(2, gatePrivate), first)
	cache.CompleteRead(first)
	requireViewAnswer(t, view, gatePrivate, projectPrivate, "once the view has read the bucket that holds its key")

	recreated := func(epoch uint64, entries ...kvwatch.Entry) {
		read := kvwatch.Read{Epoch: epoch, Recreated: true, Stream: time.Unix(int64(epoch), 0)}
		cache.BeginRead(read)
		for _, entry := range entries {
			cache.Apply(entry, read)
		}
		cache.CompleteRead(read)
	}
	recreated(2)
	requireViewAnswer(t, view, gatePrivate, projectUnknown, "while the first carry lasts")
	clock.advance(privatebucket.ReconcileEvery + time.Second)
	recreated(3, list(1))
	requireViewAnswer(t, view, gatePrivate, projectUnknown, "while the second carry lasts")

	clock.advance(privatebucket.ReconcileEvery + time.Second)
	view.endCarry()
	requireViewAnswer(t, view, gatePrivate, projectPublic, "once the second carry has ended and the loop has dropped it")
}

// A callback of a watcher the view has retired changes nothing in the view: the view retires its
// watcher as it settles or ends, and a callback that waited on the view's lock meanwhile lands
// after that. The view is driven by hand, with no loop: it reads an empty bucket whole through
// the copy of one watcher, and settles missing, as a probe that finds the bucket's stream gone
// settles it. That watcher's Apply of PRIV's key lands next. The view of a missing bucket answers
// every project public, so its copy and its held set must hold no key of PRIV then, and they do
// not. Then the clock passes privatebucket.FailClosedAfter, so the view of the missing bucket is
// no longer current, and the retired watcher's CompleteRead lands: it confirms nothing, and the
// view stays not current until its own probe answers.
func TestACallbackOfAWatcherTheViewRetiredChangesNothing(t *testing.T) {
	t.Parallel()
	clock := &edgeClock{}
	view := newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	view.now = clock.now
	view.mu.Lock()
	view.state = privateProjectsWatched
	retired := privateProjectsCopy{v: view, generation: view.generation}
	view.mu.Unlock()
	read := kvwatch.Read{Epoch: 1}
	retired.BeginRead(read)
	retired.CompleteRead(read)
	view.settle(privateProjectsMissing, errors.New("the stream of the bucket is gone"))
	view.mu.Lock()
	state, current := view.state, view.currentLocked()
	view.mu.Unlock()
	if state != privateProjectsMissing || !current {
		t.Fatalf("the view that read an empty bucket and met its stream gone is %s, current %t; want %s and current", state, current, privateProjectsMissing)
	}

	data, err := privatebucket.Encode(privatebucket.NewProject(gatePrivate, nil, []string{gateMember}, clock.now()), 1<<20)
	if err != nil {
		t.Fatalf("encode the value of %s: %v", gatePrivate, err)
	}
	retired.Apply(kvwatch.Entry{Key: gatePrivate, Revision: 1, Value: data, Op: kvwatch.OpPut, Created: clock.now()}, read)
	requireViewAnswer(t, view, gatePrivate, projectPublic, "once the view settled missing and the watcher it retired applied the key")
	view.mu.Lock()
	_, copied := view.values.Get(gatePrivate)
	_, held := view.held[gatePrivate]
	view.mu.Unlock()
	if copied || held {
		t.Fatalf("the view answers %s public while its copy holds the key (%t) or its held set does (%t), once the watcher it retired applied the key; want neither", gatePrivate, copied, held)
	}

	clock.advance(privatebucket.FailClosedAfter + time.Second)
	retired.CompleteRead(read)
	view.mu.Lock()
	current = view.currentLocked()
	view.mu.Unlock()
	if current {
		t.Fatal("a read the watcher the view retired completed confirms the view of the missing bucket; want it not current until the view's own probe answers")
	}
}

// requireViewAnswer fails the test unless view answers project want.
func requireViewAnswer(t *testing.T, view *privateProjects, project string, want projectState, when string) {
	t.Helper()
	if got := view.project(project).state; got != want {
		t.Fatalf("the view answers %s %s %s, want %s", project, got, when, want)
	}
}

// The people, sessions and projects of TestAPurgedPrivateProjectsBucketAnswersUnknownNeverPublic.
// PRIV is private and seen by purgeMember and its owner purgeOwner; PUB is public, and its access
// list names purgeLimited, the one limited member, whom Dispatch's limited-members value holds to
// PUB. purgePrivSession is a session whose token lists PRIV alone, which the limited member's
// session list never shows; purgePubSession's lists PUB alone, which it shows.
const (
	purgeOwner   = "olga@example.com"
	purgeMember  = "carol@example.com"
	purgeLimited = "lena@example.com"

	purgeSender         = "ses_purge_sender"
	purgeTarget         = "ses_purge_target"
	purgePrivSession    = "ses_purge_priv"
	purgePubSession     = "ses_purge_pub"
	purgeLimitedSession = "ses_purge_limited"

	// purgeNew is a project a key list names before any key of it is in the bucket.
	purgeNew = "NEW"
)

// purgePrivateSeed is Dispatch's tables of the rows that hold PRIV and the limited member: PRIV
// private, listing purgeMember; PUB public, listing purgeLimited; purgeOwner owns both.
const purgePrivateSeed = `
	insert into people (email, member_kind) values
		('olga@example.com', 'full'), ('carol@example.com', 'full'), ('lena@example.com', 'restricted');
	insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'olga@example.com', 'public'),
		('PRIV', 'Private', 'olga@example.com', 'private');
	insert into project_access (project_key, principal_kind, principal, added_by) values
		('PRIV', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}'),
		('PUB', 'person', 'lena@example.com', '{"kind":"user","id":"olga@example.com"}');`

// purgePublicSeed is Dispatch's tables of a deployment with every project public and no limited
// member: PUB, and every person a full member.
const purgePublicSeed = `
	insert into people (email, member_kind) values
		('olga@example.com', 'full'), ('carol@example.com', 'full'), ('lena@example.com', 'full');
	insert into projects (key, name, default_assignee, visibility) values ('PUB', 'Public', 'olga@example.com', 'public');`

// errPurgeRolledBack is what a row's paused switch answers to roll its transaction back.
var errPurgeRolledBack = errors.New("the row rolls the switch back")

// A purge of the bucket's stream (KV_envoy_private_projects) removes keys and leaves no delete or
// purge marker, and never makes the listener answer a private project public or a limited member
// unlimited: a key a complete read does not find, with no marker, is lost and answers unknown, and
// a stream that has stored a message and holds no key list (privatebucket.KeyList) answers every
// project unknown and no person unlimited, until Dispatch writes the keys and the list again. Each
// row is a listener (purgeRig) over a hub whose bucket Dispatch's own writer (access.Bucket) writes
// from a Dispatch test store, and purges the stream as the hub's own user:
//
//   - running_listener: the listener holds PRIV private and the limited member held to PUB, as a
//     send naming PRIV stored on PRIV's private form and the member's session list without
//     purgePrivSession show; the whole stream is purged and the view reads the bucket whole again
//     (a rewatch): PRIV and PUB answer unknown and every person's limitation unknown, never public
//     or unlimited, so the send and the member's list each answer writeUnconfirmed's 503 byte for
//     byte and store and publish nothing; once Dispatch's reconcile writes the bucket again each
//     answers as before the purge;
//   - new_listener: a view applied PRIV private and the member's limitation before the purge; a
//     listener whose view starts on the purged stream answers as the running one does, from its
//     first answer, and as before the purge once the reconcile has run;
//   - key_made_public_while_lost: PRIV's key alone is purged and the running view reads the bucket
//     whole: PRIV unknown, its send refused 503 by the route, PUB public. Dispatch's switch of PRIV
//     to public then waits before its commit: the running view and a view that starts meanwhile
//     answer PRIV unknown, since the key list still names PRIV. Rolled back, PRIV stays unknown
//     on both until the reconcile writes its key. With the key purged again and the switch
//     committed, its settle deletes the key and writes a list without PRIV, and only then does PRIV
//     answer public, on both, and a send naming PRIV is stored public;
//   - key_list: a key list that is no record (a PubAck's JSON) keeps the last valid list on the
//     running view, and a view that starts on it answers as on no list until the reconcile writes
//     the list again; a list naming NEW, which the bucket holds no key of, answers NEW unknown, its
//     send refused, PUB public, until a list leaves NEW out;
//   - all_public: on a bucket whose stream has stored nothing, every project answers public, as on
//     main; Dispatch with every project public and no limited member writes the empty key list
//     into the bucket, and every answer is the same. That previously written stream purged, the
//     running view, once it has read it whole, and a view that starts on it each answer PUB unknown
//     and every person's limitation unknown, the send and the person's list answering the same
//     writeUnconfirmed bytes as running_listener's; once the reconcile writes the empty list again,
//     PUB answers public on both. The comparison is with the same build's answers before the
//     purge, not with main's, which has no bucket.
//
// Dispatch's side of each row, the list it writes and when, is
// TestDispatchWritesTheKeyListAtEveryWriteAndReconcile's (internal/dispatch/access). The negative
// control is today's view, which takes a key out of its held set at a complete read that does not
// find it and reads no key list: running_listener and new_listener answer PRIV public after the
// purge, and a view that ignores the list fails new_listener.
func TestAPurgedPrivateProjectsBucketAnswersUnknownNeverPublic(t *testing.T) {
	t.Parallel()
	var privateRefusal *httptest.ResponseRecorder

	t.Run("running_listener", func(t *testing.T) {
		rig := newPurgeRig(t, purgePrivateSeed)
		rig.reconcile(t)
		rig.startView(t)
		rig.awaitBucket(t, rig.view)
		rig.registerSessions(t)
		rig.requirePrivateAnswers(t, rig.view, "before the purge")
		rig.requireRoutesPrivate(t, "before the purge")

		rig.purge(t)
		rig.view.open()
		rig.requireFailsClosed(t, rig.view, "once the running view has read the purged stream whole")
		privateRefusal = rig.requireRefusedSend(t, "a send naming PRIV once the running view has read the purged stream", gatePrivate)
		rig.requireRefusedList(t, "the limited member's session list once the running view has read the purged stream")

		rig.reconcile(t)
		rig.awaitPrivateAnswers(t, rig.view, "once Dispatch's reconcile wrote the bucket again")
		rig.requireRoutesPrivate(t, "once Dispatch's reconcile wrote the bucket again")
	})

	t.Run("new_listener", func(t *testing.T) {
		rig := newPurgeRig(t, purgePrivateSeed)
		rig.reconcile(t)
		applied := rig.startedView(t)
		rig.awaitBucket(t, applied)
		rig.requirePrivateAnswers(t, applied, "on a view of the bucket before the purge")

		rig.purge(t)
		rig.startView(t)
		rig.requireFailsClosed(t, rig.view, "as the view that started on the purged stream answers first")
		rig.requireRefusedSend(t, "a send naming PRIV on the listener that started on the purged stream", gatePrivate)
		rig.requireRefusedList(t, "the limited member's session list on the listener that started on the purged stream")

		rig.reconcile(t)
		rig.awaitPrivateAnswers(t, rig.view, "once Dispatch's reconcile wrote the bucket again")
		rig.registerSessions(t)
		rig.requireRoutesPrivate(t, "once Dispatch's reconcile wrote the bucket again")
	})

	t.Run("key_made_public_while_lost", func(t *testing.T) {
		rig := newPurgeRig(t, purgePrivateSeed)
		rig.reconcile(t)
		rig.startView(t)
		rig.awaitBucket(t, rig.view)
		rig.registerSessions(t)
		rig.requirePrivateAnswers(t, rig.view, "before the purge")
		rig.requireRoutesPrivate(t, "before the purge")

		rig.purge(t, gatePrivate)
		rig.view.open()
		awaitPurgeAnswer(t, rig.view, gatePrivate, projectUnknown, "once the running view has read the bucket whole with PRIV's key purged")
		requireViewAnswer(t, rig.view, gatePublic, projectPublic, "while the key list stands and PRIV's key is lost")
		requirePurgeLimit(t, rig.view, purgeLimited, limitLimited, "while limited-members stands and PRIV's key is lost")
		rig.requireRefusedSend(t, "a send naming PRIV while its key is lost", gatePrivate)

		end := rig.pausedSwitch(t)
		started := rig.startedView(t)
		views := []*privateProjects{rig.view, started}
		for _, view := range views {
			requireViewAnswer(t, view, gatePrivate, projectUnknown, "while the switch of PRIV to public waits for its commit")
		}
		if err := end(errPurgeRolledBack); !errors.Is(err, errPurgeRolledBack) {
			t.Fatalf("the rolled-back switch = %v, want the row's rollback", err)
		}
		for _, view := range views {
			requireViewAnswer(t, view, gatePrivate, projectUnknown, "after the switch rolled back, before a reconcile")
		}
		rig.reconcile(t)
		for _, view := range views {
			awaitPurgeAnswer(t, view, gatePrivate, projectPrivate, "once the reconcile after the rollback wrote PRIV's key")
		}

		rig.purge(t, gatePrivate)
		for _, view := range views {
			view.open()
			awaitPurgeAnswer(t, view, gatePrivate, projectUnknown, "once each view has read the bucket whole with PRIV's key purged again")
		}
		end = rig.pausedSwitch(t)
		for _, view := range views {
			requireViewAnswer(t, view, gatePrivate, projectUnknown, "while the switch of PRIV to public waits for its commit")
		}
		if err := end(nil); err != nil {
			t.Fatalf("the switch of PRIV to public: %v", err)
		}
		for _, view := range views {
			awaitPurgeAnswer(t, view, gatePrivate, projectPublic, "once the switch committed and its settle wrote a key list without PRIV")
		}
		before := rig.lastSeq(t)
		rig.requireSent(t, "a send naming PRIV once PRIV is public", rig.send(t, gatePrivate, "a send naming PRIV once PRIV is public"), before,
			contracts.LegacyAgentSubject(purgeTarget))
	})

	t.Run("key_list", func(t *testing.T) {
		rig := newPurgeRig(t, purgePrivateSeed)
		rig.reconcile(t)
		rig.startView(t)
		rig.awaitBucket(t, rig.view)
		rig.registerSessions(t)
		rig.requirePrivateAnswers(t, rig.view, "before the forged key list")

		rig.awaitApplied(t, rig.forgeValue(t, privatebucket.KeyListKey, []byte(`{"stream":"KV_envoy_private_projects","seq":4}`)))
		rig.requirePrivateAnswers(t, rig.view, "once a key list that is no record follows a valid one")
		// A view that starts on it has seen no valid list since its copy lacked one: every project
		// answers unknown, a person limited-members does not name is not taken as unlimited, and
		// the member it names is held to no project, since none answers public or private.
		started := rig.startedView(t)
		const forged = "on a view that started on a key list that is no record"
		awaitPurgeAnswer(t, started, gatePrivate, projectUnknown, forged)
		requireViewAnswer(t, started, gatePublic, projectUnknown, forged)
		requirePurgeLimit(t, started, purgeMember, limitUnknown, forged)
		if limit := started.limitation(purgeLimited, []string{gatePrivate, gatePublic}); limit.state != limitLimited || len(limit.projects) != 0 {
			t.Fatalf("the view holds %s to %v (limitation %d) %s, want limited to no project", purgeLimited, limit.projects, limit.state, forged)
		}
		rig.reconcile(t)
		rig.awaitPrivateAnswers(t, started, "once Dispatch's reconcile wrote the key list again")

		rig.awaitApplied(t, rig.putValue(t, privatebucket.NewKeyList([]string{purgeNew, gatePrivate, privatebucket.LimitedMembersKey})))
		requireViewAnswer(t, rig.view, purgeNew, projectUnknown, "while the key list names NEW and the bucket holds no key of it")
		requireViewAnswer(t, rig.view, gatePrivate, projectPrivate, "while the key list names NEW")
		requireViewAnswer(t, rig.view, gatePublic, projectPublic, "while the key list names NEW")
		rig.requireRefusedSend(t, "a send naming NEW while the key list names it and the bucket holds no key of it", purgeNew)
		before := rig.lastSeq(t)
		rig.requireSent(t, "a send naming PUB while the key list names NEW", rig.send(t, gatePublic, "a send naming PUB while the key list names NEW"), before,
			contracts.LegacyAgentSubject(purgeTarget))
		rig.reconcile(t)
		awaitPurgeAnswer(t, rig.view, purgeNew, projectPublic, "once Dispatch's reconcile wrote a key list that leaves NEW out")
	})

	t.Run("all_public", func(t *testing.T) {
		rig := newPurgeRig(t, purgePublicSeed)
		rig.startView(t)
		rig.registerSessions(t)
		rig.requirePublicAnswers(t, rig.view, "on a bucket whose stream has stored nothing")
		rig.requireRoutesPublic(t, "on a bucket whose stream has stored nothing")

		rig.reconcile(t)
		rig.awaitBucket(t, rig.view)
		rig.view.mu.Lock()
		list, listed := rig.view.listLocked()
		rig.view.mu.Unlock()
		if !listed || len(list.Keys()) != 0 {
			t.Fatalf("the view's copy holds key list %v (%t) once Dispatch with every project public wrote the bucket, want the empty list", list.Keys(), listed)
		}
		rig.requirePublicAnswers(t, rig.view, "with the empty key list")
		rig.requireRoutesPublic(t, "with the empty key list")

		rig.purge(t)
		// Rewatch keeps the watcher, but its BeginRead advances the span before open returns.
		rig.view.mu.Lock()
		watcher, span := rig.view.watcher, rig.view.span
		rig.view.mu.Unlock()
		rig.view.open()
		rig.view.mu.Lock()
		began := watcher != nil && rig.view.watcher == watcher && rig.view.span > span
		rig.view.mu.Unlock()
		if !began {
			t.Fatal("the running view did not begin a new read on the same watcher after the purge")
		}
		if err := watcher.WaitFollowing(testwait.Context(t)); err != nil {
			t.Fatalf("complete the running view's read of the purged stream: %v", err)
		}
		awaitPurgeAnswer(t, rig.view, gatePublic, projectUnknown, "once the running view has read the purged stream whole")
		awaitPurgeLimit(t, rig.view, purgeLimited, limitUnknown, "once the running view has read the purged stream whole")
		publicRefusal := rig.requireRefusedSend(t, "a send naming PUB once the running view has read the purged stream", gatePublic)
		rig.requireRefusedList(t, "a person's session list once the running view has read the purged stream")
		started := rig.startedView(t)
		requireViewAnswer(t, started, gatePublic, projectUnknown, "on a view that started on the purged stream")
		requirePurgeLimit(t, started, purgeLimited, limitUnknown, "on a view that started on the purged stream")
		if privateRefusal != nil && (privateRefusal.Code != publicRefusal.Code || !bytes.Equal(privateRefusal.Body.Bytes(), publicRefusal.Body.Bytes()) ||
			privateRefusal.Header().Get("Retry-After") != publicRefusal.Header().Get("Retry-After")) {
			t.Fatalf("the purged all-public stream's refusal is %d %q %s, the purged private one's %d %q %s; want the same bytes",
				publicRefusal.Code, publicRefusal.Header().Get("Retry-After"), publicRefusal.Body.Bytes(),
				privateRefusal.Code, privateRefusal.Header().Get("Retry-After"), privateRefusal.Body.Bytes())
		}

		rig.reconcile(t)
		for _, view := range []*privateProjects{rig.view, started} {
			awaitPurgeAnswer(t, view, gatePublic, projectPublic, "once Dispatch's reconcile wrote the empty key list again")
			awaitPurgeLimit(t, view, purgeLimited, limitNone, "once Dispatch's reconcile wrote the empty key list again")
		}
		rig.requireRoutesPublic(t, "once Dispatch's reconcile wrote the empty key list again")
	})
}

// purgeRig is a listener (privateRig) over a hub whose bucket Dispatch's own writer (access.Bucket)
// writes, through a client of the hub's own user, from the tables of a Dispatch test store of the
// row's own (migratedDispatchDatabase).
type purgeRig struct {
	*privateRig
	database *dispatchstore.Store
	writer   *access.Bucket
}

// newPurgeRig is a purgeRig whose Dispatch tables seed fills, its bucket created empty and its
// view not yet started.
func newPurgeRig(t *testing.T, seed string) *purgeRig {
	t.Helper()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	database := migratedDispatchDatabase(t)
	if _, err := database.Pool.Exec(context.Background(), seed); err != nil {
		t.Fatalf("seed Dispatch's tables: %v", err)
	}
	client, err := bus.Connect([]string{rig.adminURL}, bus.WithName("dispatch-private-bucket-writer"), bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatalf("connect Dispatch's bucket writer: %v", err)
	}
	t.Cleanup(client.Close)
	bucket := access.NewBucket(func(context.Context) (access.BusClient, error) { return privatebucket.NewClient(client), nil }, 1, database.Pool)
	return &purgeRig{privateRig: rig, database: database, writer: bucket}
}

// reconcile is a run of Dispatch's reconcile of the bucket with its tables.
func (r *purgeRig) reconcile(t *testing.T) {
	t.Helper()
	if err := access.ReconcilePrivateBucket(context.Background(), r.writer); err != nil {
		t.Fatalf("Dispatch's reconcile of the bucket: %v", err)
	}
}

// purge purges the bucket's stream as the hub's own user, as an operator's purge does: of every
// key, or of keys alone. It leaves no delete or purge marker, and the stream keeps its creation
// time and its last sequence.
func (r *purgeRig) purge(t *testing.T, keys ...string) {
	t.Helper()
	stream := "KV_" + privatebucket.Bucket
	if len(keys) == 0 {
		if err := r.adminJS.PurgeStream(stream); err != nil {
			t.Fatalf("purge the bucket's stream: %v", err)
		}
		return
	}
	for _, key := range keys {
		if err := r.adminJS.PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(privatebucket.Bucket, key)}); err != nil {
			t.Fatalf("purge key %s of the bucket's stream: %v", key, err)
		}
	}
}

// awaitBucket waits until view has applied every record the bucket's stream has stored by now.
func (r *purgeRig) awaitBucket(t *testing.T, view *privateProjects) {
	t.Helper()
	info, err := r.adminJS.StreamInfo("KV_" + privatebucket.Bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	last := info.State.LastSeq
	testwait.Eventually(t, fmt.Sprintf("the view to apply the bucket's stream through sequence %d", last), func() bool {
		view.mu.Lock()
		defer view.mu.Unlock()
		return view.applied >= last
	})
}

// startedView is a view of the bucket started now on the listener's client, as a listener that
// starts now starts its own, beside the rig's view and its routes. It returns once the view has
// answered first, from its first complete read of the bucket.
func (r *purgeRig) startedView(t *testing.T) *privateProjects {
	t.Helper()
	view := newPrivateProjects(r.harness.config.logger)
	view.now = r.clock.now
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		view.end(ctx)
	})
	view.start(r.harness.client)
	testwait.Receive(t, "the first answer of a view that starts now", view.answeredCh())
	return view
}

// pausedSwitch begins the owner's switch of PRIV to public as Dispatch's access write makes it
// (access.WriteWithBucket, access.SetVisibility), and holds its transaction open before its
// commit, holding the bucket's lock, until end: an error rolls it back, nil commits it, and end
// answers the write's own answer once its settle ran. The row's end rolls a switch still held back.
func (r *purgeRig) pausedSwitch(t *testing.T) (end func(error) error) {
	t.Helper()
	paused, decide, done := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() {
		ctx := context.Background()
		done <- access.WriteWithBucket(ctx, r.database.Pool.Begin, r.writer, func(tx pgx.Tx, w *access.BucketWrite) error {
			_, _, err := access.SetVisibility(ctx, tx, w, events.NewBroker(), gatePrivate, model.ProjectPublic, model.Actor{Kind: "user", ID: purgeOwner})
			paused <- err
			if err != nil {
				return err
			}
			return <-decide
		})
	}()
	var once sync.Once
	finish := func(answer error) { once.Do(func() { decide <- answer }) }
	t.Cleanup(func() { finish(errPurgeRolledBack) })
	if err := testwait.Receive(t, "the switch of PRIV to public to reach its commit", paused); err != nil {
		t.Fatalf("the switch of PRIV to public: %v", err)
	}
	return func(answer error) error {
		finish(answer)
		return testwait.Receive(t, "the switch of PRIV to public to end", done)
	}
}

// registerSessions registers the row's sessions for purgeMember over /v1: the target of every send,
// whose token lists PRIV, PUB and NEW; purgePrivSession, whose token lists PRIV alone; and
// purgePubSession, whose token lists PUB alone.
func (r *purgeRig) registerSessions(t *testing.T) {
	t.Helper()
	r.register(t, r.token(purgeTarget, purgeMember, gatePrivate, gatePublic, purgeNew), purgeTarget)
	r.register(t, r.token(purgePrivSession, purgeMember, gatePrivate), purgePrivSession)
	r.register(t, r.token(purgePubSession, purgeMember, gatePublic), purgePubSession)
}

// send is purgeMember's send of message to the target, naming project.
func (r *purgeRig) send(t *testing.T, project, message string) *httptest.ResponseRecorder {
	t.Helper()
	return r.post(t, r.token(purgeSender, purgeMember, gatePrivate, gatePublic, purgeNew), "/v1/messages/send",
		sendFields(purgeSender, purgeTarget, message, project))
}

// limitedSessions is the limited member's session list (GET /v1/sessions), on a token that lists
// PUB.
func (r *purgeRig) limitedSessions(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return r.call(t, http.MethodGet, r.token(purgeLimitedSession, purgeLimited, gatePublic), "/v1/sessions", "")
}

// requireSent fails the test unless answer, a send's, is 200 and its message, read by the event id
// the answer names, is stored past before once, on want.
func (r *purgeRig) requireSent(t *testing.T, what string, answer *httptest.ResponseRecorder, before uint64, want string) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, what)
	event := eventOf(t, answer)
	requireStoredOn(t, r.privateRig, before, what, func(message privateRigStored) bool { return message.item.EventID == event }, want)
}

// requireRefusedSend sends a message naming project and fails the test unless the answer is
// writeUnconfirmed's (requireUnconfirmedAnswer), and the send published nothing on the target's
// agent subject, in either form, and stored nothing. It returns the answer.
func (r *purgeRig) requireRefusedSend(t *testing.T, what, project string) *httptest.ResponseRecorder {
	t.Helper()
	agent := contracts.LegacyAgentSubject(purgeTarget)
	watch := r.watchCore(t, agent, contracts.PrivateSubject("*", agent))
	before := r.lastSeq(t)
	answer := r.send(t, project, what)
	requireUnconfirmedAnswer(t, answer, what)
	if heard := watch.heard(gateQuiet); len(heard) != 0 {
		t.Fatalf("%s, refused, was published on %v; want no subject", what, subjectsOfMsgs(heard))
	}
	if stored := r.storedSince(t, before); len(stored) != 0 {
		t.Fatalf("%s, refused, stored %v; want nothing", what, subjectsOf(stored))
	}
	return answer
}

// requireRefusedList fails the test unless the limited member's session list answers
// writeUnconfirmed's answer.
func (r *purgeRig) requireRefusedList(t *testing.T, what string) {
	t.Helper()
	requireUnconfirmedAnswer(t, r.limitedSessions(t), what)
}

// requireRoutesPrivate fails the test unless the rig's routes answer as a listener that holds PRIV
// private and the limited member held to PUB: a send naming PRIV is stored once on PRIV's private
// form of the target's agent subject, and the member's session list shows purgePubSession and not
// purgePrivSession.
func (r *purgeRig) requireRoutesPrivate(t *testing.T, when string) {
	t.Helper()
	what := "a send naming PRIV " + when
	before := r.lastSeq(t)
	r.requireSent(t, what, r.send(t, gatePrivate, what), before, agentIn(gatePrivate, purgeTarget))
	answer := r.limitedSessions(t)
	requireStatus(t, answer, http.StatusOK, "the limited member's session list "+when)
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode the limited member's session list %s: %v", answer.Body.String(), err)
	}
	listed := make([]string, 0, len(rows))
	for _, row := range rows {
		listed = append(listed, row.SessionID)
	}
	if slices.Contains(listed, purgePrivSession) || !slices.Contains(listed, purgePubSession) {
		t.Fatalf("the limited member's session list %s shows %v, want %s and never %s, whose token lists PRIV alone", when, listed, purgePubSession, purgePrivSession)
	}
}

// requireRoutesPublic fails the test unless the rig's routes answer as main's all-public listener
// does: a send naming PUB is stored once on the target's public agent subject, and a person's
// session list is served.
func (r *purgeRig) requireRoutesPublic(t *testing.T, when string) {
	t.Helper()
	what := "a send naming PUB " + when
	before := r.lastSeq(t)
	r.requireSent(t, what, r.send(t, gatePublic, what), before, contracts.LegacyAgentSubject(purgeTarget))
	requireStatus(t, r.limitedSessions(t), http.StatusOK, "a person's session list "+when)
}

// requirePrivateAnswers fails the test unless view answers PRIV private and PUB public, and holds
// the limited member to PUB alone.
func (r *purgeRig) requirePrivateAnswers(t *testing.T, view *privateProjects, when string) {
	t.Helper()
	requireViewAnswer(t, view, gatePrivate, projectPrivate, when)
	requireViewAnswer(t, view, gatePublic, projectPublic, when)
	if limit := view.limitation(purgeLimited, []string{gatePublic}); limit.state != limitLimited || !slices.Equal(limit.projects, []string{gatePublic}) {
		t.Fatalf("the view holds %s to %v (limitation %d) %s, want PUB alone", purgeLimited, limit.projects, limit.state, when)
	}
}

// awaitPrivateAnswers waits for view to answer as requirePrivateAnswers wants, failing at once
// should it answer PRIV public or take the limited member as unlimited first.
func (r *purgeRig) awaitPrivateAnswers(t *testing.T, view *privateProjects, when string) {
	t.Helper()
	awaitPurgeAnswer(t, view, gatePrivate, projectPrivate, when)
	awaitPurgeLimit(t, view, purgeLimited, limitLimited, when)
	r.requirePrivateAnswers(t, view, when)
}

// requireFailsClosed waits for view to answer PRIV unknown, failing at once should it answer PRIV
// public first, and then fails the test unless PUB answers unknown too and neither the limited
// member nor purgeMember is taken as unlimited: their limitations answer unknown.
func (r *purgeRig) requireFailsClosed(t *testing.T, view *privateProjects, when string) {
	t.Helper()
	awaitPurgeAnswer(t, view, gatePrivate, projectUnknown, when)
	awaitPurgeLimit(t, view, purgeLimited, limitUnknown, when)
	requireViewAnswer(t, view, gatePublic, projectUnknown, when)
	requirePurgeLimit(t, view, purgeMember, limitUnknown, when)
}

// requirePublicAnswers fails the test unless view answers PRIV and PUB public and limits no one.
func (r *purgeRig) requirePublicAnswers(t *testing.T, view *privateProjects, when string) {
	t.Helper()
	requireViewAnswer(t, view, gatePrivate, projectPublic, when)
	requireViewAnswer(t, view, gatePublic, projectPublic, when)
	requirePurgeLimit(t, view, purgeLimited, limitNone, when)
	requirePurgeLimit(t, view, purgeMember, limitNone, when)
}

// awaitPurgeAnswer waits for view to answer project want, and fails the test at once should the
// view answer the project public first where want is not public: a purge never makes public a
// project whose key the view held.
func awaitPurgeAnswer(t *testing.T, view *privateProjects, project string, want projectState, when string) {
	t.Helper()
	got := testwait.Until(t, fmt.Sprintf("the view to answer %s %s %s", project, want, when), func() (projectState, bool) {
		state := view.project(project).state
		return state, state == want || state == projectPublic
	})
	if got != want {
		t.Fatalf("the view answers %s %s %s, want %s and never public", project, got, when, want)
	}
}

// awaitPurgeLimit waits for view to answer person's limitation want, on a token that lists PRIV
// and PUB, and fails the test at once should the view take the person as unlimited first where want
// is not that.
func awaitPurgeLimit(t *testing.T, view *privateProjects, person string, want limitState, when string) {
	t.Helper()
	got := testwait.Until(t, fmt.Sprintf("the view to answer %s's limitation %d %s", person, want, when), func() (limitState, bool) {
		state := view.limitation(person, []string{gatePrivate, gatePublic}).state
		return state, state == want || state == limitNone
	})
	if got != want {
		t.Fatalf("the view answers %s's limitation %d %s, want %d and never unlimited", person, got, when, want)
	}
}

// requirePurgeLimit fails the test unless view answers person's limitation want now, on a token
// that lists PRIV and PUB.
func requirePurgeLimit(t *testing.T, view *privateProjects, person string, want limitState, when string) {
	t.Helper()
	if got := view.limitation(person, []string{gatePrivate, gatePublic}).state; got != want {
		t.Fatalf("the view answers %s's limitation %d %s, want %d", person, got, when, want)
	}
}

// unconfirmedAnswer is writeUnconfirmed's answer: the one every route gives a message of a project
// the view answers unknown, and apiAuth a request of a person whose limitation it cannot tell.
func unconfirmedAnswer() *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	writeUnconfirmed(answer, nil)
	return answer
}

// requireUnconfirmedAnswer fails the test unless answer is writeUnconfirmed's byte for byte: its
// status (503), its Retry-After and Content-Type, and its body, the code
// private_projects_unconfirmed with its error sentence. A starting gate's answer is not it.
func requireUnconfirmedAnswer(t *testing.T, answer *httptest.ResponseRecorder, what string) {
	t.Helper()
	want := unconfirmedAnswer()
	for _, header := range []string{"Retry-After", "Content-Type"} {
		if got := answer.Header().Get(header); got != want.Header().Get(header) {
			t.Fatalf("%s answered %s %q, want writeUnconfirmed's %q", what, header, got, want.Header().Get(header))
		}
	}
	if answer.Code != want.Code || !bytes.Equal(answer.Body.Bytes(), want.Body.Bytes()) {
		t.Fatalf("%s answered %d %s, want writeUnconfirmed's %d %s", what, answer.Code, answer.Body.Bytes(), want.Code, want.Body.Bytes())
	}
}
