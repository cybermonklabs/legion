package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects, people, sessions and roles of the view's table. PRIV is the project whose key a
// row puts; PUB is one no key names. Every session's token lists both, for viewMember, whom PRIV's
// value names.
const (
	viewPriv    = "PRIV"
	viewPub     = "PUB"
	viewMember  = "member@example.com"
	viewLimited = "limited@example.com"

	viewPrivChannel = "C0VIEWPRIV"
	viewPubChannel  = "C0VIEWPUB"

	viewSender     = "ses_view_sender"
	viewNamed      = "ses_view_named"
	viewTarget     = "ses_view_target"
	viewHolder     = "ses_view_holder"
	viewLateHolder = "ses_view_late_holder"

	viewPrivRole = "legion-priv-priv-61-reviewer"
	viewPubRole  = "legion-pub-pub-61-reviewer"
	viewPrivKept = "legion-priv-priv-62-architect"
	viewPubKept  = "legion-pub-pub-62-architect"
	viewPrivLane = "legion-priv-priv-63-architect"
	viewLateRole = "legion-pub-pub-64-reviewer"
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
//   - refused_before_any_key: a grant that refuses the bucket on a view that never held a key
//     answers every project public;
//   - refused_after_a_key_settles_lost: a refusal after PRIV's key was held settles the view lost:
//     PRIV and PUB unknown and every caller refused 503; with the grant back and PRIV's key deleted
//     meanwhile, PRIV stays unknown for the carry and answers public at its end;
//   - missing_bucket: a hub with no bucket, on a view that never held a key, answers every project
//     public;
//   - recreated_empty_carries_the_key: the bucket deleted and created again empty: PRIV unknown for
//     the carry, and never public while the view still carries it, PUB public; public at its end;
//   - recreated_with_the_key: the bucket deleted and created again with PRIV's key: PRIV private;
//   - forged_after_a_valid_value: a value that is no record on PRIV's key and on limited-members, on
//     a view that saw a valid value of each: each keeps its last valid value;
//   - forged_with_no_valid_value: the same values on a view that never saw a valid one: PRIV
//     unknown, and every person's limitation unknown, so every /v1 call of a token that names a
//     person is 503, of PUB too;
//   - silent_watch: no confirmation for longer than privatebucket.FailClosedAfter: PRIV and PUB
//     unknown, and every caller of a project refused 503; with no limited-members key, no person
//     is limited;
//   - reconnect_keeps_the_key: the hub restarted under the same grant: PRIV private again.
//
// The rule-removal runs of each fail-closed rule of the view fail at least one row each.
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
			priv:  projectPublic, pub: projectPublic, limit: limitNone,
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
			priv:  projectPublic, pub: projectPublic, limit: limitNone,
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
			priv: projectUnknown, pub: projectPublic, limit: limitNone,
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
				reconnects := rig.harness.client.Conn.Stats().Reconnects
				rig.restartHub(t, listenerPrivateGrant)
				testwait.Eventually(t, "the view to read the bucket again after the reconnect", func() bool {
					rig.view.mu.Lock()
					watcher := rig.view.watcher
					rig.view.mu.Unlock()
					return rig.harness.client.Conn.Stats().Reconnects > reconnects && watcher != nil && watcher.Following() &&
						rig.viewCurrent() && rig.view.project(viewPriv).state == projectPrivate
				})
			},
			priv: projectPrivate, pub: projectPublic, limit: limitNone,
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

// viewRecreate deletes the bucket and creates it again empty, as the hub's own user, within one
// probe period of the view.
func viewRecreate(t *testing.T, rig *privateRig) {
	t.Helper()
	if err := rig.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	rig.createBucket(t)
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
	} {
		requireServiceStarting(t, rig.post(t, call.token, call.path, call.body), call.what)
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
	if !send.answeredLateForward(ctx, time.Now().Add(-2*time.Hour), frame, bus.StoredAck{Sequence: ack.Sequence}) {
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
	if _, withdrawn, answered := standingSend.standing(ctx, ack.Sequence); answered || !withdrawn {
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

// requireForm waits for the stream to hold, past before, a message match takes, and fails the test
// unless each such message is stored in project's private form when private, else in the public
// form.
func requireForm(t *testing.T, rig *privateRig, before uint64, what string, match func(privateRigStored) bool, project string, private bool) {
	t.Helper()
	for _, message := range storedMatches(t, rig, before, what, match) {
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
