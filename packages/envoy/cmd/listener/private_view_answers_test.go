package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// The projects, people, sessions and roles of the view's table. PRIV is the project whose key a
// row puts; PUB is one no key names. Every session's token lists both, for viewMember, whom PRIV's
// value names; viewLimited is the person a row's limited-members value names, and viewOutsider a
// person no value names.
const (
	viewPriv     = "PRIV"
	viewPub      = "PUB"
	viewMember   = "member@example.com"
	viewLimited  = "limited@example.com"
	viewOutsider = "outsider@example.com"

	viewPrivChannel = "C0VIEWPRIV"
	viewPubChannel  = "C0VIEWPUB"

	viewSender          = "ses_view_sender"
	viewNamed           = "ses_view_named"
	viewTarget          = "ses_view_target"
	viewHolder          = "ses_view_holder"
	viewLateHolder      = "ses_view_late_holder"
	viewLimitedSession  = "ses_view_limited"
	viewOutsiderSession = "ses_view_outsider"
	viewWakeNamed       = "ses_view_wake_named"
	viewWakeOutsider    = "ses_view_wake_outsider"

	viewPrivRole = "legion-priv-priv-61-reviewer"
	viewPubRole  = "legion-pub-pub-61-reviewer"
	viewPrivKept = "legion-priv-priv-62-architect"
	viewPubKept  = "legion-pub-pub-62-architect"
	viewPrivLane = "legion-priv-priv-63-architect"
	viewLateRole = "legion-pub-pub-64-reviewer"

	// viewWakeIssue is the issue of PRIV whose comment the followers of limited_member_and_outsider
	// follow.
	viewWakeIssue = "PRIV-65"
)

// viewPrivValue is PRIV's value in every row that puts it on rig: a private project that names
// viewMember and a Slack channel of its own.
func viewPrivValue(rig *privateRig) privatebucket.Project {
	return rig.projectValue(viewPriv, []string{viewPrivChannel}, []string{viewMember})
}

// viewRow is one sequence of the table: its rig, the events that bring the view to the state the
// row asserts (reach), the view's answers then, and what follows them (after).
type viewRow struct {
	name    string
	options privateRigOptions
	reach   func(t *testing.T, rig *privateRig)
	// priv and pub are the view's answers for PRIV and PUB once reach returns, and limit its answer
	// for viewMember's limitation.
	priv, pub projectState
	limit     limitState
	// gated is a row whose view has had no answer yet, so /v1 and the Slack route answer their
	// starting gate's 503 and no route asks the view.
	gated bool
	// copies says the hub grants the listener the private form, so the copies the view's answer
	// decides and no route refuses - the role lane's kept copy and a late frame's takeover copy -
	// are stored and read.
	copies bool
	after  func(t *testing.T, rig *privateRig)
}

// A message of a project whose key the view has held is never stored in the public form, by any
// caller of the view, in any state: the view answers each project public, private or unknown, and
// every caller stores the public form only for public. Each row is a fresh listener (privateRig)
// and one sequence of view states and events; it asserts the view's answers for PRIV (a project
// that held a key) and PUB (one that never did) and the answer for a person's limitation, then
// drives each caller: a publish of a PRIV topic, a send that names PRIV, a send from a token held to
// PRIV (naming no project, and naming PUB, which is refused 403 send_project_not_held), a claim of
// a PRIV role, a Slack event of PRIV's channel, a role message of PRIV nobody holds (its kept copy
// and its wake), a role lane message of PRIV nobody holds (its kept copy, which no route refuses),
// and a late frame of PRIV to a role of PUB whose forward is withdrawn (its mark and takeover copy),
// and the same callers of PUB. In every row, nothing of PRIV is stored in the public form while the
// view does not answer PRIV public (requireNothingOfPrivPublic, read from what the stream stored),
// and in the rows of an all-public view (PUB, and every project of a view that never held a key)
// every caller answers as on main:
//
//   - start_no_answer_yet: the view has had no answer; /v1 and Slack answer their gate's 503, and
//     both copies are stored in PRIV's private form;
//   - key_put: PRIV private, PUB public;
//   - key_delete: once PRIV's key is deleted, PRIV answers public again and is stored public;
//   - refused_before_any_key: a token grant refusal answers every project unknown;
//   - refused_after_a_key_settles_lost: a refusal after PRIV's key was held settles the view lost:
//     PRIV and PUB unknown and every caller refused 503; with the grant back and PRIV's key deleted
//     meanwhile, PRIV stays unknown until the carry ends and a current-generation marker and
//     key list allow it;
//   - missing_bucket: absent projects and limitations are unknown;
//   - recreated_empty_carries_the_key: ending the carry cannot make an incomplete generation public;
//   - recreated_with_the_key: the bucket deleted and created again with PRIV's key: PRIV private;
//   - forged_after_a_valid_value: a value that is no record on PRIV's key and on limited-members, on
//     a view that saw a valid value of each: each keeps its last valid value;
//   - forged_with_no_valid_value: the same values on a view that never saw a valid one, on keys the
//     key list names: PRIV unknown, and every person's limitation unknown, so every /v1 call of a
//     token that names a person is 503, of PUB too;
//   - silent_watch: no confirmation for longer than privatebucket.FailClosedAfter: PRIV and PUB
//     unknown, and every caller of a project refused 503; with no limited-members key, no person
//     is limited;
//   - reconnect_keeps_the_key: the hub restarted under the same grant: PRIV private again;
//   - silent_watch_before_any_key: the same silence on a view that never held a key: PRIV and PUB
//     unknown, Slack's route 503 too, and no person limited;
//   - carry_ended_before_its_drop: the view's copy driven by hand, with no loop, as its watch
//     drives it: a read of the key list, PRIV's key and limited-members, then a read of a bucket
//     created again empty, which carries both, and the view's clock past the carry's end, confirmed
//     again before the loop's next tick would drop the carried keys (endCarry): both keys in the
//     held set alone, so PRIV unknown and every person's limitation unknown, PUB public;
//   - limited_member_and_outsider: limited-members holds viewLimited to PRIV and PUB, and PRIV's
//     value does not name it: the view holds it to PUB alone, current and once it has failed
//     closed, so its claim of a PRIV role is 403 role_not_in_project; the same claim by a token of
//     viewOutsider, which no value names, is 403 too; and once the view has failed closed, of two
//     stopped followers of a message stored in PRIV's private form whose records list PRIV, the one
//     whose person PRIV's last valid value names is owed its followed-topic wake, the other none;
//   - kept_lane_handed_over: key_put, then a claim of PRIV's kept role, whose handover writes the
//     kept lane's cursor in PRIV's private form.
//
// Each fail-closed rule of the view, by the function that holds it, and a row that fails with the
// rule removed:
//   - currentLocked, a watched or missing view current only for privatebucket.FailClosedAfter
//     after its last confirmation: silent_watch;
//   - currentLocked, a lost view not current: refused_after_a_key_settles_lost;
//   - settle, a refusal or a missing bucket met while the view holds a key settling it lost:
//     refused_after_a_key_settles_lost;
//   - projectLocked, a view that is not current answering unknown: silent_watch;
//   - projectLocked, a key with no valid value answering unknown: forged_with_no_valid_value;
//   - projectLocked, a key of the held set the copy does not hold answering unknown:
//     recreated_empty_carries_the_key;
//   - privateProjectsCopy.BeginRead, a recreated read carrying each key the view holds:
//     recreated_empty_carries_the_key;
//   - removed, a carried key kept in the held set: recreated_empty_carries_the_key;
//   - answersLocked, the answer of no key (note("")), unknown where every project is:
//     silent_watch_before_any_key;
//   - answersLocked, the answer of each key of the held set: forged_with_no_valid_value;
//   - limitationLocked, a view that has had no answer: start_no_answer_yet;
//   - limitationLocked, a lost view: refused_after_a_key_settles_lost;
//   - limitationLocked, limited-members in the held set alone: carry_ended_before_its_drop;
//   - limitationLocked, a value of limited-members that is no record: forged_with_no_valid_value;
//   - limitationLocked, a current view holding a member only to a project that answers public or
//     that its session sees: limited_member_and_outsider;
//   - lastSeenLocked, in limitationLocked and in owesFollowedWake, each use on its own:
//     limited_member_and_outsider;
//   - projectAnswer.seenBy, a private project seen only by a person its value names, and an
//     unknown project seen by no session, each on its own: limited_member_and_outsider;
//   - projectAnswer.form, an unknown project's private form: silent_watch;
//   - roleForm and the inForm it reads (delivery.go), the form of the kept lane's cursor and of a
//     role's takeover and handover records: kept_lane_handed_over.
func TestNoMessageOfAProjectThatHeldAKeyIsStoredInThePublicForm(t *testing.T) {
	t.Parallel()
	withKey := privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true}
	rows := []viewRow{
		{
			name: "start_no_answer_yet", options: withKey, gated: true, copies: true,
			reach: func(t *testing.T, rig *privateRig) { rig.putValue(t, viewPrivValue(rig)) },
			priv:  projectUnknown, pub: projectUnknown, limit: limitUnknown,
		},
		{
			name: "key_put", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) { viewStart(t, rig, viewPrivValue(rig)) },
			priv:  projectPrivate, pub: projectPublic, limit: limitNone,
		},
		{
			name: "key_delete", options: withKey,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig))
				rig.awaitApplied(t, rig.deleteKey(t, viewPriv))
			},
			priv: projectPublic, pub: projectPublic, limit: limitNone,
		},
		{
			name: "refused_before_any_key", options: privateRigOptions{grant: listenerStaticGrant, roleLane: true},
			reach: func(t *testing.T, rig *privateRig) { viewStart(t, rig) },
			priv:  projectUnknown, pub: projectUnknown, limit: limitUnknown,
		},
		{
			name: "refused_after_a_key_settles_lost", options: withKey,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig))
				rig.restartHub(t, listenerStaticGrant)
				testwait.Eventually(t, "the view to meet the refusal of the bucket under the new grant", func() bool {
					return rig.viewState() != privateProjectsWatched
				})
				if state := rig.viewState(); state != privateProjectsLost {
					t.Fatalf("a view that held PRIV's key and met a refusal of the bucket is %s, want %s", state, privateProjectsLost)
				}
			},
			priv: projectUnknown, pub: projectUnknown, limit: limitUnknown,
			after: func(t *testing.T, rig *privateRig) {
				// PRIV's owner makes it public while the listener is refused; the grant comes back.
				rig.deleteKey(t, viewPriv)
				rig.restartHub(t, listenerPrivateGrant)
				testwait.Eventually(t, "the view to watch the bucket again under the grant", func() bool {
					return rig.viewState() == privateProjectsWatched && rig.viewCurrent()
				})
				requireAnswer(t, rig, viewPriv, projectUnknown, "once the view reads the bucket again, during the carry of the key it held")
				requireAnswer(t, rig, viewPub, projectPublic, "once the view reads the bucket again")
				rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
				testwait.Eventually(t, "PRIV to answer public once the carry has ended", func() bool { return rig.view.project(viewPriv).public() })
			},
		},
		{
			name: "missing_bucket", options: privateRigOptions{grant: listenerBucketGrant, roleLane: true},
			reach: func(t *testing.T, rig *privateRig) { viewStart(t, rig) },
			priv:  projectUnknown, pub: projectUnknown, limit: limitUnknown,
		},
		{
			name: "recreated_empty_carries_the_key", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig))
				viewRecreate(t, rig)
				testwait.Eventually(t, "the view to read the recreated, empty bucket", func() bool {
					return rig.viewState() == privateProjectsWatched && rig.viewCurrent() && rig.view.project(viewPriv).state != projectPrivate
				})
			},
			priv: projectUnknown, pub: projectUnknown, limit: limitUnknown,
			after: func(t *testing.T, rig *privateRig) {
				rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
				// Until the loop drops the carried keys, the view still holds PRIV's: it never
				// answers public meanwhile.
				rig.view.mu.Lock()
				answer, carried := rig.view.projectLocked(viewPriv), len(rig.view.carried) > 0
				rig.view.mu.Unlock()
				if carried && answer.public() {
					t.Fatal("the view answers PRIV public while it still carries PRIV's key, once the carry's time has passed")
				}
				requireAnswer(t, rig, viewPub, projectUnknown, "before the new generation's complete marker")
				rig.markComplete(t)
				testwait.Eventually(t, "PRIV to answer public once the carry has ended", func() bool { return rig.view.project(viewPriv).public() })
			},
		},
		{
			name: "recreated_with_the_key", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig))
				watcher, epoch := viewWatcher(t, rig)
				viewRecreate(t, rig)
				rig.putValue(t, viewPrivValue(rig))
				rig.markComplete(t)
				testwait.Eventually(t, "the view to read the recreated bucket holding PRIV's key", func() bool {
					rig.view.mu.Lock()
					now := rig.view.watcher
					rig.view.mu.Unlock()
					return now != nil && (now != watcher || now.Epoch() != epoch) && now.Following() &&
						rig.viewState() == privateProjectsWatched && rig.view.project(viewPriv).state == projectPrivate
				})
			},
			priv: projectPrivate, pub: projectPublic, limit: limitNone,
		},
		{
			name: "forged_after_a_valid_value", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig), privatebucket.NewLimitedMembers(map[string][]string{viewLimited: {viewPub}}))
				rig.forgeValue(t, viewPriv, []byte(forgedValue))
				rig.awaitApplied(t, rig.forgeValue(t, privatebucket.LimitedMembersKey, []byte(forgedValue)))
				if limit := rig.view.limitation(viewLimited, []string{viewPub}); limit.state != limitLimited {
					t.Fatalf("the view answers %s's limitation %d once a forged value follows a valid one, want limited", viewLimited, limit.state)
				}
			},
			priv: projectPrivate, pub: projectPublic, limit: limitNone,
		},
		{
			name: "forged_with_no_valid_value", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig)
				rig.listKeys(t, viewPriv, privatebucket.LimitedMembersKey)
				rig.forgeValue(t, viewPriv, []byte(forgedValue))
				rig.awaitApplied(t, rig.forgeValue(t, privatebucket.LimitedMembersKey, []byte(forgedValue)))
			},
			priv: projectUnknown, pub: projectPublic, limit: limitUnknown,
		},
		{
			name: "silent_watch", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig))
				rig.failClosed(t)
			},
			priv: projectUnknown, pub: projectUnknown, limit: limitNone,
		},
		{
			name: "reconnect_keeps_the_key", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig))
				reconnects, laneReconnects := rig.harness.client.Conn.Stats().Reconnects, rig.roleLane.Conn.Stats().Reconnects
				rig.restartHub(t, listenerPrivateGrant)
				testwait.Eventually(t, "the view to read the bucket again after the reconnect", func() bool {
					rig.view.mu.Lock()
					watcher := rig.view.watcher
					rig.view.mu.Unlock()
					return rig.harness.client.Conn.Stats().Reconnects > reconnects && watcher != nil && watcher.Following() &&
						rig.viewCurrent() && rig.view.project(viewPriv).state == projectPrivate
				})
				// viewCopies sends a role lane message by core publish, which the hub drops while
				// the role lane's own connection has not subscribed again.
				rig.awaitRoleLaneSubscribed(t, laneReconnects)
			},
			priv: projectPrivate, pub: projectPublic, limit: limitNone,
		},
		{
			name: "silent_watch_before_any_key", options: withKey, copies: true,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig)
				rig.failClosed(t)
			},
			priv: projectUnknown, pub: projectUnknown, limit: limitNone,
		},
		{
			name: "carry_ended_before_its_drop", options: withKey, copies: true,
			reach: viewCarryEnded,
			priv:  projectUnknown, pub: projectPublic, limit: limitUnknown,
		},
		{
			name: "limited_member_and_outsider", options: withKey,
			reach: func(t *testing.T, rig *privateRig) {
				viewStart(t, rig, viewPrivValue(rig), privatebucket.NewLimitedMembers(map[string][]string{viewLimited: {viewPriv, viewPub}}))
			},
			priv: projectPrivate, pub: projectPublic, limit: limitNone,
			after: viewSeenBy,
		},
		{
			name: "kept_lane_handed_over", options: withKey,
			reach: func(t *testing.T, rig *privateRig) { viewStart(t, rig, viewPrivValue(rig)) },
			priv:  projectPrivate, pub: projectPublic, limit: limitNone,
			after: viewKeptHandover,
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRig(t, row.options)
			row.reach(t, rig)
			requireAnswer(t, rig, viewPriv, row.priv, "once the row's events are applied")
			requireAnswer(t, rig, viewPub, row.pub, "once the row's events are applied")
			if limit := rig.view.limitation(viewMember, []string{viewPriv, viewPub}); limit.state != row.limit {
				t.Fatalf("the view answers %s's limitation %d, want %d", viewMember, limit.state, row.limit)
			}
			before := rig.lastSeq(t)
			privEvents := map[string]bool{}
			if row.gated {
				viewGatedCallers(t, rig)
			} else {
				viewCallers(t, rig, row, privEvents)
			}
			if row.copies {
				viewCopies(t, rig, row.priv, privEvents)
			}
			if !row.priv.public() {
				requireNothingOfPrivPublic(t, rig, before, privEvents)
			}
			if row.after != nil {
				row.after(t, rig)
			}
		})
	}
}

// public reports whether s is projectPublic, for a row's expectations.
func (s projectState) public() bool { return s == projectPublic }

// requireAnswer fails the test unless the view answers project want.
func requireAnswer(t *testing.T, rig *privateRig, project string, want projectState, when string) {
	t.Helper()
	if got := rig.view.project(project).state; got != want {
		t.Fatalf("the view answers %s %s %s, want %s (state %s)", project, got, when, want, rig.viewState())
	}
}

// viewTokens is each session's token of the table: the sender's, the target's and the holder's
// list PRIV and PUB for viewMember; the named sender's is held to PRIV.
func viewTokens(rig *privateRig) (sender, target, holder, named string) {
	return rig.token(viewSender, viewMember, viewPriv, viewPub), rig.token(viewTarget, viewMember, viewPriv, viewPub),
		rig.token(viewHolder, viewMember, viewPriv, viewPub), rig.namedToken(viewNamed, viewMember, viewPriv)
}

// viewStart puts values in the bucket, starts the view, waits for it to apply the last of them,
// and registers the target and the holder, while the view answers as values make it.
func viewStart(t *testing.T, rig *privateRig, values ...privatebucket.Value) {
	t.Helper()
	var revision uint64
	for _, value := range values {
		revision = rig.putValue(t, value)
	}
	rig.startView(t)
	if revision > 0 {
		rig.awaitApplied(t, revision)
	}
	_, target, holder, _ := viewTokens(rig)
	if rig.view.limitation(viewMember, []string{viewPriv, viewPub}).state == limitUnknown {
		// Set up service sessions without acting for an undecidable person. The row's original
		// person tokens still exercise every refusal after setup.
		target = rig.tokenAs("setup-service-"+viewTarget, viewTarget, "", viewPriv, viewPub)
		holder = rig.tokenAs("setup-service-"+viewHolder, viewHolder, "", viewPriv, viewPub)
	}
	rig.register(t, target, viewTarget)
	rig.register(t, holder, viewHolder)
}

// viewWatcher is the view's watcher now and its epoch.
func viewWatcher(t *testing.T, rig *privateRig) (*kvwatch.Watcher, uint64) {
	t.Helper()
	rig.view.mu.Lock()
	watcher := rig.view.watcher
	rig.view.mu.Unlock()
	if watcher == nil {
		t.Fatal("the view watches no bucket")
	}
	return watcher, watcher.Epoch()
}

// viewRecreate deletes the bucket and creates it again, as the hub's own user, within one probe
// period of the view, holding the empty key list alone, as Dispatch's reconcile creates it again
// when the tables hold no key.
func viewRecreate(t *testing.T, rig *privateRig) {
	t.Helper()
	if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	rig.createBucket(t)
	rig.listKeys(t)
}

// viewCarryEnded is carry_ended_before_its_drop's reach. The view's loop is never started, so
// nothing but this drives its copy (privateProjectsCopy), with the reads its watch makes: the view
// is set watching, as its open of the bucket sets it (watch), and the first read, of the key list
// that names both keys, PRIV's key and a limited-members value that does not name viewMember, is
// its first answer, after which the target and the holder register. A read of the bucket created
// again, empty, then carries both keys for privatebucket.ReconcileEvery on the view's clock, which
// then moves past it, and one more read confirms the view again. A running loop would drop the
// carried values at its next tick (endCarry), within privatebucket.ProbeEvery, and keep both keys
// lost; with none, both stay in the held set alone.
func viewCarryEnded(t *testing.T, rig *privateRig) {
	t.Helper()
	put := func(revision uint64, value privatebucket.Value) kvwatch.Entry {
		t.Helper()
		data, err := privatebucket.Encode(value, rig.admin.MaxPayload())
		if err != nil {
			t.Fatalf("encode the value of %s: %v", value.Key(), err)
		}
		return kvwatch.Entry{Key: value.Key(), Value: data, Revision: revision, Created: rig.clock.now(), Op: kvwatch.OpPut}
	}
	rig.view.mu.Lock()
	rig.view.state = privateProjectsWatched
	rig.view.mu.Unlock()
	watch := privateProjectsCopy{v: rig.view}
	first := kvwatch.Read{Epoch: 1, Stream: rig.clock.now()}
	watch.BeginRead(first)
	watch.Apply(put(1, privatebucket.NewKeyList([]string{viewPriv, privatebucket.LimitedMembersKey})), first)
	watch.Apply(put(2, viewPrivValue(rig)), first)
	watch.Apply(put(3, privatebucket.NewLimitedMembers(map[string][]string{viewLimited: {viewPub}})), first)
	watch.Apply(put(4, privatebucket.Reconciled{ReconciledAt: rig.clock.now().UTC(), Generation: first.Stream.UTC()}), first)
	first.LastSeq = 4
	watch.CompleteRead(first)
	testwait.Receive(t, "the view's first answer of the bucket", rig.view.answeredCh())
	_, target, holder, _ := viewTokens(rig)
	rig.register(t, target, viewTarget)
	rig.register(t, holder, viewHolder)

	recreated := kvwatch.Read{Epoch: 2, Recreated: true, Stream: first.Stream.Add(time.Second)}
	watch.BeginRead(recreated)
	watch.Apply(put(1, privatebucket.NewKeyList(nil)), recreated)
	watch.Apply(put(2, privatebucket.Reconciled{ReconciledAt: rig.clock.now().UTC(), Generation: recreated.Stream.UTC()}), recreated)
	watch.CompleteRead(recreated)
	rig.clock.advance(privatebucket.ReconcileEvery + time.Second)
	again := kvwatch.Read{Epoch: 2, Stream: recreated.Stream}
	watch.BeginRead(again)
	watch.Apply(put(1, privatebucket.NewKeyList(nil)), again)
	watch.Apply(put(2, privatebucket.Reconciled{ReconciledAt: rig.clock.now().UTC(), Generation: again.Stream.UTC()}), again)
	watch.CompleteRead(again)
	if !rig.viewCurrent() {
		t.Fatal("the view is not current once a read past the carry's end has confirmed it")
	}
}

// viewSeenBy is limited_member_and_outsider's sequence once its callers have run. limited-members
// holds viewLimited to PRIV and PUB, and PRIV's value names viewMember alone: the view holds the
// member to PUB alone, while it is current and once it has failed closed, so the member's claim of
// a PRIV role is refused 403 role_not_in_project (edgeRoleRefusal), where a hold to PRIV would have
// it answered by PRIV (privateRoleRefusal: 403 while PRIV is private, 503 once it is unknown); a
// token of viewOutsider, whom no value names, is refused that claim 403 too (privateRoleRefusal,
// projectAnswer.seenBy). Two stopped sessions follow an issue of PRIV, their records listing PRIV
// for viewMember and for viewOutsider; once the view has failed closed, a message of that issue
// stored in PRIV's private form raises the followed-topic wake of the first alone, on PRIV's private
// wake lane (owesFollowedWake), as TestAFollowerOfAProjectTheViewCannotTellIsWokenByItsLastValidValue
// drives it. The holder's claim of a PRIV role, made while the view was current (viewCallers),
// stands, but no session sees PRIV while it answers unknown (projectAnswer.seeing, seenBy), so a
// message of that role on the role lane is kept on the role's kept lane, in PRIV's private form,
// and not forwarded to the holder.
func viewSeenBy(t *testing.T, rig *privateRig) {
	t.Helper()
	limited := rig.token(viewLimitedSession, viewLimited, viewPriv, viewPub)
	outsider := rig.token(viewOutsiderSession, viewOutsider, viewPriv, viewPub)
	refusedClaim := func(token, session, what string) {
		t.Helper()
		requireEdgeRefusal(t, rig.post(t, token, "/v1/roles/set", map[string]any{"session_id": session, "role": viewPrivRole}),
			http.StatusForbidden, edgeRoleNotInProject, what)
	}
	heldToPub := func(when string) {
		t.Helper()
		if limit := rig.view.limitation(viewLimited, []string{viewPriv, viewPub}); limit.state != limitLimited || !slices.Equal(limit.projects, []string{viewPub}) {
			t.Fatalf("the view holds %s to %v (limitation %d) %s, want PUB alone", viewLimited, limit.projects, limit.state, when)
		}
		refusedClaim(limited, viewLimitedSession, "a claim of a PRIV role by "+viewLimited+" "+when)
	}
	refusedClaim(outsider, viewOutsiderSession, "a claim of a PRIV role by "+viewOutsider+", whom PRIV's value does not name")
	heldToPub("while the view is current")

	issue := contracts.DispatchIssueTopicPrefix + viewWakeIssue
	storeFollowerRecord(t, rig.adminJS, rig.harness, viewWakeNamed, viewMember, viewPriv)
	storeFollowerRecord(t, rig.adminJS, rig.harness, viewWakeOutsider, viewOutsider, viewPriv)
	for _, follower := range []string{viewWakeNamed, viewWakeOutsider} {
		putWakeFollower(t, rig.harness, follower, issue+".>", true)
	}
	rig.failClosed(t)
	requireAnswer(t, rig, viewPriv, projectUnknown, "once the view has failed closed")
	heldToPub("once the view has failed closed")

	topic := issue + ".comment"
	subject := contracts.PrivateSubject(viewPriv, topic)
	item := newEnvelope("agent", topic, "a comment of PRIV two stopped sessions follow while the view cannot tell PRIV")
	ack, err := rig.adminJS.Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store the message on %s: %v", subject, err)
	}
	stored, err := rig.adminJS.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read the stored message %d: %v", ack.Sequence, err)
	}
	// The handler returns once every report it raised is stored, so the stream holds them now.
	rig.harness.handler(&natsgo.Msg{Subject: stored.Subject, Data: stored.Data})
	var reports []string
	for _, message := range rig.storedSince(t, ack.Sequence) {
		var wake followedWakeOnWire
		if json.Unmarshal([]byte(message.item.Payload), &wake) != nil || wake.Kind != followedKindOnWire {
			continue
		}
		reports = append(reports, message.subject+" names "+wake.Session+" on "+wake.Topic)
	}
	want := []string{contracts.PrivateSubject(viewPriv, bus.LegionWakeTopic) + " names " + viewWakeNamed + " on " + topic}
	if !slices.Equal(reports, want) {
		t.Fatalf("followed_topic reports stored while the view cannot tell PRIV = %q, want only %q", reports, want)
	}

	before := rig.lastSeq(t)
	lane := newEnvelope("agent", contracts.RoleTopicPrefix+viewPrivRole, "a role lane message of a PRIV role while the view cannot tell PRIV")
	if err := rig.admin.Publish(lane.Topic, marshalListenerEnvelope(t, lane)); err != nil {
		t.Fatalf("send %s on the role lane: %v", lane.EventID, err)
	}
	if err := rig.admin.Flush(); err != nil {
		t.Fatalf("flush the role lane's message: %v", err)
	}
	requireForm(t, rig, before, "the role lane's kept copy of a message of "+viewPrivRole, func(message privateRigStored) bool {
		return message.item.EventID == lane.EventID && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
	}, viewPriv, true)
	for _, message := range rig.storedSince(t, before) {
		if message.item.EventID == lane.EventID && strings.HasPrefix(contracts.PublicForm(message.subject), contracts.AgentTopicPrefix) {
			t.Fatalf("the role lane forwarded %s on %s while the view cannot tell PRIV", lane.EventID, message.subject)
		}
	}
}

// viewKeptHandover is kept_lane_handed_over's sequence once its callers have run, one of which
// kept a role message of PRIV nobody held on viewPrivKept's kept lane: the holder claims that role,
// and the claim's handover of the kept lane (keepForNextHolder) writes the lane's cursor in the
// form of the role's project (roleForm), PRIV's private form, and nothing of PRIV in the public
// form.
func viewKeptHandover(t *testing.T, rig *privateRig) {
	t.Helper()
	_, _, holder, _ := viewTokens(rig)
	before := rig.lastSeq(t)
	rig.claim(t, holder, viewHolder, viewPrivKept, "")
	cursor := bus.KeptRoleCursorSubject(viewPrivKept)
	requireForm(t, rig, before, "the cursor of "+viewPrivKept+"'s kept lane", func(message privateRigStored) bool {
		return contracts.PublicForm(message.subject) == cursor
	}, viewPriv, true)
	requireNothingOfPrivPublic(t, rig, before, nil)
}

// viewWant is the status a call on one of viewTokens answers, each of which names a person, for
// the view's answer for its project and its limitation of that person: ok for a public or private
// project, and the 503 for an unknown one, or for any project while the view cannot tell the
// person's limitation (apiAuth).
func viewWant(answer projectState, limit limitState, ok int) int {
	if answer == projectUnknown || limit == limitUnknown {
		return http.StatusServiceUnavailable
	}
	return ok
}

// viewGatedCallers drives the /v1 and Slack callers of PRIV before the view's first answer: each is
// the starting gate's 503, and none asks the view.
func viewGatedCallers(t *testing.T, rig *privateRig) {
	t.Helper()
	sender, _, holder, named := viewTokens(rig)
	for _, call := range []struct {
		what  string
		token string
		path  string
		body  map[string]any
	}{
		{"a publish of PRIV", sender, "/v1/messages/publish", publishFields(viewSender, "notifications.legion.priv.PRIV-60", "before the view's answer")},
		{"a send naming PRIV", sender, "/v1/messages/send", sendFields(viewSender, viewTarget, "before the view's answer", viewPriv)},
		{"a send from a token held to PRIV", named, "/v1/messages/send", sendFields(viewNamed, viewTarget, "before the view's answer", "")},
		{"a claim of a PRIV role", holder, "/v1/roles/set", map[string]any{"session_id": viewHolder, "role": viewPrivRole}},
		{"a conditional claim of a PRIV role", holder, "/v1/roles/set-if-holder", map[string]any{"session_id": viewHolder, "role": viewPrivRole, "if_holder_session_id": viewHolder}},
	} {
		answer := rig.post(t, call.token, call.path, call.body)
		switch call.path {
		case "/v1/roles/set", "/v1/roles/set-if-holder":
			var body map[string]string
			err := json.Unmarshal(answer.Body.Bytes(), &body)
			if answer.Code != http.StatusServiceUnavailable || err != nil || len(body) != 2 ||
				body["error"] != "service starting" || body["code"] != listenerwire.CodeRoleClaimNotWritten {
				t.Fatalf("%s: %d %s; want exactly the gate's 503 service starting with code role_claim_not_written",
					call.what, answer.Code, answer.Body.String())
			}
		default:
			requireServiceStarting(t, answer, call.what)
		}
	}
	answer, _ := rig.slackEvent(t, viewPrivChannel, "before the view's answer")
	requireServiceStarting(t, answer, "a Slack event of PRIV's channel")
}

// viewCallers drives every /v1 and Slack caller of PRIV and of PUB and asserts each answer and the
// form of what it stored, by the row's answers; each event of PRIV goes in privEvents.
func viewCallers(t *testing.T, rig *privateRig, row viewRow, privEvents map[string]bool) {
	t.Helper()
	sender, _, holder, named := viewTokens(rig)
	for _, project := range []struct {
		name, topic, role, kept, channel string
		answer                           projectState
	}{
		{viewPriv, "notifications.legion.priv.PRIV-60", viewPrivRole, viewPrivKept, viewPrivChannel, row.priv},
		{viewPub, "notifications.legion.pub.PUB-60", viewPubRole, viewPubKept, viewPubChannel, row.pub},
	} {
		private := !project.answer.public()
		stored := func(t *testing.T, what string, answer int, call func() string) {
			t.Helper()
			before := rig.lastSeq(t)
			got := call()
			if answer == http.StatusServiceUnavailable {
				if stored := rig.storedSince(t, before); len(stored) != 0 {
					t.Fatalf("%s, refused 503, stored %v; want nothing", what, subjectsOf(stored))
				}
				return
			}
			if project.name == viewPriv {
				privEvents[got] = true
			}
			requireForm(t, rig, before, what, func(message privateRigStored) bool { return message.item.EventID == got }, project.name, private)
		}
		call := func(t *testing.T, what, token, path string, body map[string]any, want int) string {
			t.Helper()
			answer := rig.post(t, token, path, body)
			requireStatus(t, answer, want, what)
			if want == http.StatusServiceUnavailable {
				if code := answerCode(answer); code != privateProjectsUnconfirmedCode {
					t.Fatalf("%s answered code %q, want %q", what, code, privateProjectsUnconfirmedCode)
				}
				return ""
			}
			return eventOf(t, answer)
		}

		what := "a publish of " + project.name
		want := viewWant(project.answer, row.limit, http.StatusOK)
		stored(t, what, want, func() string {
			return call(t, what, sender, "/v1/messages/publish", publishFields(viewSender, project.topic, what), want)
		})

		what = "a send naming " + project.name
		stored(t, what, want, func() string {
			return call(t, what, sender, "/v1/messages/send", sendFields(viewSender, viewTarget, what, project.name), want)
		})

		if project.name == viewPriv {
			what = "a send from a token held to PRIV, naming no project"
			stored(t, what, want, func() string {
				return call(t, what, named, "/v1/messages/send", sendFields(viewNamed, viewTarget, what, ""), want)
			})
			before := rig.lastSeq(t)
			naming := rig.post(t, named, "/v1/messages/send", sendFields(viewNamed, viewTarget, "a send from a token held to PRIV naming PUB", viewPub))
			if row.limit == limitUnknown {
				requireStatus(t, naming, http.StatusServiceUnavailable, "a send from a token held to PRIV naming PUB")
				if code := answerCode(naming); code != privateProjectsUnconfirmedCode {
					t.Fatalf("a send from a token held to PRIV naming PUB answered code %q, want %q", code, privateProjectsUnconfirmedCode)
				}
			} else {
				requireEdgeRefusal(t, naming, http.StatusForbidden, sendProjectNotHeld, "a send from a token held to PRIV naming PUB")
			}
			if stored := rig.storedSince(t, before); len(stored) != 0 {
				t.Fatalf("the refused send from a token held to PRIV naming PUB stored %v; want nothing", subjectsOf(stored))
			}
		}

		what = "a claim of " + project.role
		claimed := rig.post(t, holder, "/v1/roles/set", map[string]any{"session_id": viewHolder, "role": project.role})
		requireStatus(t, claimed, want, what)
		if want == http.StatusServiceUnavailable && answerCode(claimed) != privateProjectsUnconfirmedCode {
			t.Fatalf("%s answered code %q, want %q", what, answerCode(claimed), privateProjectsUnconfirmedCode)
		}

		what = "a Slack event of " + project.name + "'s channel"
		slackWant := http.StatusOK
		if row.priv == projectUnknown || row.pub == projectUnknown {
			slackWant = http.StatusServiceUnavailable
		}
		before := rig.lastSeq(t)
		answer, key := rig.slackEvent(t, project.channel, what)
		requireStatus(t, answer, slackWant, what)
		if slackWant == http.StatusOK {
			requireForm(t, rig, before, what, func(message privateRigStored) bool { return message.item.DedupeKey == key }, project.name,
				project.name == viewPriv && row.priv == projectPrivate)
		} else if stored := rig.storedSince(t, before); len(stored) != 0 {
			t.Fatalf("%s, refused 503, stored %v; want nothing", what, subjectsOf(stored))
		}
		if project.name == viewPriv {
			privEvents[key] = true
		}

		what = "a role message of " + project.name + " nobody holds"
		keepWant := viewWant(project.answer, row.limit, http.StatusAccepted)
		before = rig.lastSeq(t)
		event := call(t, what, sender, "/v1/messages/publish", publishFields(viewSender, contracts.RoleTopicPrefix+project.kept, what), keepWant)
		if keepWant == http.StatusAccepted {
			if project.name == viewPriv {
				privEvents[event] = true
			}
			requireForm(t, rig, before, "the kept copy of "+what, func(message privateRigStored) bool { return message.item.EventID == event }, project.name, private)
			requireForm(t, rig, before, "the wake of "+what, func(message privateRigStored) bool {
				return contracts.PublicForm(message.subject) == bus.LegionWakeTopic && strings.Contains(string(message.data), project.kept)
			}, project.name, private)
		} else if stored := rig.storedSince(t, before); len(stored) != 0 {
			t.Fatalf("%s, refused 503, stored %v; want nothing", what, subjectsOf(stored))
		}
	}
}

// viewCopies drives the two copies of a message of PRIV that no route refuses and whose form the
// view's answer for PRIV decides, which take PRIV's private form while PRIV answers private or
// unknown: the kept copy of a role message of PRIV that the role lane takes with no holder, and a
// late frame of PRIV to a role of PUB whose forward is withdrawn, whose mark and takeover copy go to
// the role's kept lane in the form of the message's project, never of the role's.
func viewCopies(t *testing.T, rig *privateRig, priv projectState, privEvents map[string]bool) {
	t.Helper()
	private := !priv.public()
	before := rig.lastSeq(t)
	lane := newEnvelope("agent", contracts.RoleTopicPrefix+viewPrivLane, "a role lane message of PRIV nobody holds")
	if err := rig.admin.Publish(lane.Topic, marshalListenerEnvelope(t, lane)); err != nil {
		t.Fatalf("send %s on the role lane: %v", lane.EventID, err)
	}
	if err := rig.admin.Flush(); err != nil {
		t.Fatalf("flush the role lane's message: %v", err)
	}
	privEvents[lane.EventID] = true
	requireForm(t, rig, before, "the role lane's kept copy of a message of PRIV", func(message privateRigStored) bool {
		return message.item.EventID == lane.EventID && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
	}, viewPriv, private)

	// Drive the three late-frame call sites (answeredLateForward, standing, forwardPastLateFrame)
	// for a frame of PRIV addressed to a role of PUB: each must pass privateProjectOf(subject)
	// (PRIV) rather than "", so the withdrawal mark and every takeover copy go to PRIV's private
	// form of the kept lane, never PUB's public kept lane.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg := rig.harness.config
	subject := agentIn(viewPriv, viewLateHolder)

	frame := newEnvelope("agent", contracts.RoleTopicPrefix+viewLateRole, "a message of PRIV to a role of PUB its holder took late")
	frame.DedupeKey = contracts.RoleForwardDedupePrefix + "view-late-" + frame.EventID
	frame.IssuedAt = time.Now().Add(-2 * time.Hour).UnixMilli()
	privEvents[frame.EventID] = true
	ack, err := rig.adminJS.Publish(subject, marshalListenerEnvelope(t, frame))
	if err != nil {
		t.Fatalf("store the late frame: %v", err)
	}

	// 1. roleSend.answeredLateForward (role_forward_retry.go): withdraws the late forward on
	// PRIV's kept lane, answering 504 delivery_failed.
	send := &roleSend{
		w:      httptest.NewRecorder(),
		record: &requestRecord{logger: cfg.logger, line: "listener publish", laneKey: "topic", lane: frame.Topic, item: &frame},
		d:      rig.deps,
		ctx:    ctx,
		item:   frame,
		role:   viewLateRole,
		holder: viewLateHolder,
		form:   projectAnswer{project: viewPriv, state: projectPrivate},
	}
	if !send.answeredLateForward(ctx, time.Now().Add(-2*time.Hour), frame, contracts.StoredAck{Sequence: ack.Sequence}) {
		t.Fatal("answeredLateForward did not withdraw the late frame of PRIV to a role of PUB")
	}

	// 2. roleSend.standing (role_forward_retry.go): reads the frame back (its heldCopy looks up
	// s.forwarded(), which adds RoleForwardDedupePrefix to s.item.DedupeKey) and finds its mark on
	// PRIV's kept lane (withdrawn == true). Passing "" would store a takeover copy on PUB's
	// public kept lane instead of meeting the mark.
	unprefixed := frame
	unprefixed.DedupeKey = strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
	standingSend := &roleSend{
		w:      httptest.NewRecorder(),
		record: &requestRecord{logger: cfg.logger, line: "listener publish", laneKey: "topic", lane: frame.Topic, item: &unprefixed},
		d:      rig.deps,
		ctx:    ctx,
		item:   unprefixed,
		role:   viewLateRole,
		holder: viewLateHolder,
		form:   projectAnswer{project: viewPriv, state: projectPrivate},
	}
	if _, _, withdrawn, answered := standingSend.standing(ctx, ack.Sequence); answered || !withdrawn {
		t.Fatalf("roleSend.standing returned withdrawn=%t answered=%t, want withdrawn=true answered=false", withdrawn, answered)
	}

	// 3. forwardPastLateFrame (role_keep.go): settles a duplicate kept-lane forward against the
	// withdrawn frame on subject, meeting the mark on PRIV's kept lane and forwarding past it on
	// subject. Passing "" would store a takeover copy on PUB's public kept lane instead.
	if err := forwardPastLateFrame(ctx, cfg, viewLateRole, subject, frame, bus.ForwardMsgID(frame.DedupeKey, subject), ack.Sequence); err != nil {
		t.Fatalf("forwardPastLateFrame returned %v, want nil", err)
	}

	public := bus.KeptRoleSubject(viewLateRole)
	for _, message := range rig.storedSince(t, before) {
		if message.subject == public {
			t.Fatalf("a late frame of PRIV to %s left %s (message %d) on the public kept lane %s", viewLateRole, message.item.DedupeKey, message.seq, public)
		}
	}
	if private {
		requireForm(t, rig, before, "the late frame's withdrawal mark", func(message privateRigStored) bool {
			return contracts.PublicForm(message.subject) == public
		}, viewPriv, true)
	}
}

// requireForm waits, for at most Eventually's minute, for the stream to hold, past before, a
// message match takes, and fails the test unless each such message is stored in project's private
// form when private, else in the public form. A message that never comes fails the row there, with
// what it waited for, and not at the test binary's deadline.
func requireForm(t *testing.T, rig *privateRig, before uint64, what string, match func(privateRigStored) bool, project string, private bool) {
	t.Helper()
	var found []privateRigStored
	testwait.Eventually(t, what+" stored", func() bool {
		found = found[:0]
		for _, message := range rig.storedSince(t, before) {
			if match(message) {
				found = append(found, message)
			}
		}
		return len(found) > 0
	})
	for _, message := range found {
		stored, _, isPrivate := contracts.SplitPrivate(message.subject)
		if private && (!isPrivate || stored != project) {
			t.Fatalf("%s is stored on %s, want %s's private form", what, message.subject, project)
		}
		if !private && isPrivate {
			t.Fatalf("%s is stored on %s, want the public form", what, message.subject)
		}
	}
}

// requireNothingOfPrivPublic fails the test when the stream holds, past before, a message of PRIV
// in the public form: one of events (each event of PRIV a row's callers made), or one whose stored
// subject or topic names PRIV, or a wake of a role of PRIV.
func requireNothingOfPrivPublic(t *testing.T, rig *privateRig, before uint64, events map[string]bool) {
	t.Helper()
	for _, message := range rig.storedSince(t, before) {
		if _, _, private := contracts.SplitPrivate(message.subject); private {
			continue
		}
		wake := message.subject == bus.LegionWakeTopic && strings.Contains(string(message.data), "legion-priv-")
		if events[message.item.EventID] || events[message.item.DedupeKey] || topicProject(message.subject) == viewPriv || topicProject(message.item.Topic) == viewPriv || wake {
			t.Fatalf("a message of PRIV is stored on the public subject %s (message %d, event %s, topic %s)", message.subject, message.seq, message.item.EventID, message.item.Topic)
		}
	}
}
