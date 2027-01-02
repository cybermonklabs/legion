//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASendWhoseRoleChangesItsSideBetweenTwoTriesHearsItAtOnce(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	sender := rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	tries := 0
	rig.deps.delivery.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep) (func() (bus.StoredAck, error), error) {
		tries++
		rig.loseKeys()
		return nil, natsgo.ErrTimeout
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.publish(t, sender, sidesOther, sidesRole, "changes-sides") }()
	answer := testwait.Receive(t, "the send to end before its window does", answered)
	requireStatus(t, answer, http.StatusServiceUnavailable, "a send whose first try got no answer and whose role nobody can judge since")
	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMaybeStored {
		t.Errorf("the send answered %s, want that the first try may have stored it", answer.Body)
	}
	if tries != 1 {
		t.Errorf("the send was tried %d times, want once", tries)
	}
}

func TestAKeepAsksWhoServesTheRoleBeforeEachTry(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	tries, stub := 0, *rig.deps.delivery
	stub.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		tries++
		rig.loseKeys()
		return bus.StoredAck{}, bus.ErrDuplicateInProcess
	}
	_, err := keepRoleMessage(stub.keepsWhereServed(sidesRole), sidesRole, passEnvelope(sidesRole, "agent", sidesOther, "kept-tries", "a text"), bus.Keep{})
	if away, is := awayOf(err); !is || away.why != roleKeyUnread {
		t.Errorf("the keep ended with %v, want that nobody can say who serves the role", err)
	}
	if tries != 1 {
		t.Errorf("the keep was tried %d times, want once", tries)
	}
}

func TestATakeoverThatNobodyCanJudgeStaysDuePastItsTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rest roles.Group
		lost bool
	}{{"moving", movingFrom(roles.GroupListener), false}, {"unread", onListener(), true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.rest)
			ctx, cfg := testwait.Context(t), *rig.deps.delivery
			subject := bus.TakeoverSubject(sidesRole, sidesHolder, "one")
			record := bus.TakeoverRecord{Role: sidesRole, Previous: sidesHolder, ClaimedAt: time.Now().Add(-2 * takeoverRecordLife).UnixMilli()}
			if err := cfg.client.WriteTakeoverRecord(ctx, subject, record); err != nil {
				t.Fatal(err)
			}
			keepOneFor(t, rig, sidesHolder)
			records, err := cfg.client.TakeoverRecords(ctx, sidesRole)
			if err != nil || len(records) != 1 {
				t.Fatalf("UNKNOWN: the take-over records of %s are %+v: %v", sidesRole, records, err)
			}
			if row.lost {
				rig.loseKeys()
			}
			if _, err := runTakeoverPass(ctx, cfg, records[0]); err == nil {
				t.Error("the pass ended without an error, though nobody can say who serves the role")
			}
			after, err := cfg.client.TakeoverRecords(ctx, sidesRole)
			if err != nil || len(after) != 1 || after[0].Record.Finished || after[0].Sequence != records[0].Sequence {
				t.Errorf("after the pass the records are %+v: %v, want the one from before, unfinished", after, err)
			}
		})
	}
}

func keepOneFor(t *testing.T, rig *sidesRig, session string) {
	t.Helper()
	body, err := json.Marshal(passEnvelope(sidesRole, "agent", sidesOther, "for-the-predecessor", "a text"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(session), body); err != nil {
		t.Fatal(err)
	}
}

func TestAMessageThatTheServiceKeepsIsAnsweredWithoutAReasonThatItDidNotGive(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	token := rig.register(t, sidesOther, "epoch-1", "INFRA")
	answer := rig.publish(t, token, sidesOther, sidesRole, "waits")
	requireStatus(t, answer, http.StatusAccepted, "a send to a role of the service that nobody holds")
	var kept map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil {
		t.Fatal(err)
	}
	if kept["kept"] != true {
		t.Errorf("the send answered %s, want that the message is kept", answer.Body)
	}
	for _, field := range []string{"kept_reason", "holder", "holder_state"} {
		if said, is := kept[field]; is {
			t.Errorf("the answer says %s %v, which the service did not say: %s", field, said, answer.Body)
		}
	}
}

func TestALookupOfARoleOfTheServiceGoesByWhatTheServiceSaysOfItsHolder(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		rest               roles.Group
		broken, unanswered bool
		status             int
	}{
		"the listener, and a broken registration":      {onListener(), true, false, http.StatusServiceUnavailable},
		"the service, and a broken registration":       {onService(), true, false, http.StatusOK},
		"the service, and a registration":              {onService(), false, false, http.StatusOK},
		"the service, and registrations that are away": {onService(), true, true, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.rest)
			token, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			epoch := rig.takes(t, token, sidesHolder, sidesRole)
			if row.broken {
				if _, err := rig.harness.client.JS().Publish("$KV."+bus.SessionBucket+"."+sidesHolder, []byte(`{"broken`)); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the listener to see the broken registration", func() bool {
					entry, err := rig.deps.sessions.Get(sidesHolder)
					return err != nil || entry.SessionID == ""
				})
			}
			seen := time.Now().Add(-7 * time.Second).UnixMilli()
			if row.rest.Side == roles.GroupService {
				rig.stopService(t)
				end := rig.answersInPlaceOfTheService(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch, Holder: &native.RoleLeaseHolder{
					Session: sidesHolder, ClientInstanceID: "epoch-1", HolderState: native.HolderLive, LastSeen: &seen,
				}}, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
				defer end()
			}
			if row.unanswered {
				if err := rig.harness.client.JS().DeleteStream("KV_" + bus.SessionBucket); err != nil {
					t.Fatal(err)
				}
			}
			answer := rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
			requireStatus(t, answer, row.status, "the lookup")
			if row.status != http.StatusOK {
				return
			}
			var held listenerwire.RoleHolder
			if err := json.Unmarshal(answer.Body.Bytes(), &held); err != nil {
				t.Fatal(err)
			}
			// The holder and its state go by the service; its time goes by the listener's own one source,
			// the holder's registration, or its known record once the session bucket's leader holds no
			// registration (resolveAtService). A registration that the listener cannot decode is no word
			// that the holder has none, so it gives no time of the holder, and the service's own time stands.
			known := rig.deps.sessions.LastSeenEntry(t.Context(), rig.deps.known, sidesHolder).UpdatedAt
			if known == 0 || known == seen {
				t.Fatalf("UNKNOWN: the listener knows the time %d of the holder, which cannot tell its own from the service's %d", known, seen)
			}
			want := known
			if row.broken {
				want = seen
			}
			if held.Holder != sidesHolder || held.LastSeen == nil || *held.LastSeen != want {
				t.Errorf("the lookup answers %s, want %s, seen at %d", answer.Body, sidesHolder, want)
			}
		})
	}
}

func TestALookupOfARoleOfTheServiceGivesTheServicesTimeOnlyToACallerFromWhomNothingCanBeHidden(t *testing.T) {
	t.Parallel()
	type registration struct{ process, project string }
	const service, registered, none, hidden = "the service's", "the last registration's", "none", "hidden"
	underPRIV, publicly := registration{"epoch-1", "PRIV"}, registration{"epoch-1", "INFRA"}
	for name, row := range map[string]struct {
		holder  []registration
		stops   bool
		private []string
		names   []string
		by      string
		silent  bool
		unread  bool
		want    string
	}{
		"no project is private":                                            {holder: []registration{publicly}, names: []string{"INFRA"}, want: registered},
		"a public holder beside a private project":                         {holder: []registration{publicly}, private: []string{"PRIV"}, names: []string{"INFRA"}, want: registered},
		"a holder that stopped under PRIV":                                 {holder: []registration{underPRIV}, stops: true, private: []string{"PRIV"}, names: []string{"INFRA"}, want: hidden},
		"a holder that stopped under PRIV, and a daemon asks":              {holder: []registration{underPRIV}, stops: true, private: []string{"PRIV"}, by: "a daemon", want: hidden},
		"a holder that stopped under PRIV, which the token names":          {holder: []registration{underPRIV}, stops: true, private: []string{"PRIV"}, names: []string{"INFRA", "PRIV"}, want: registered},
		"the token names PRIV, and not the second private project":         {holder: []registration{underPRIV}, stops: true, private: []string{"PRIV", "PRIW"}, names: []string{"INFRA", "PRIV"}, want: registered},
		"a holder that registered under PRIV and then publicly":            {holder: []registration{underPRIV, publicly}, private: []string{"PRIV"}, names: []string{"INFRA"}, want: registered},
		"registered under PRIV and then publicly, by the shared bearer":    {holder: []registration{underPRIV, publicly}, private: []string{"PRIV"}, by: "the shared bearer", want: registered},
		"registered under PRIV and then publicly, by an identity token":    {holder: []registration{underPRIV, publicly}, private: []string{"PRIV"}, by: "an identity token", want: registered},
		"registered under PRIV and then publicly, by open loopback":        {holder: []registration{underPRIV, publicly}, private: []string{"PRIV"}, by: "open loopback", want: registered},
		"another process of the holder's session registered since":         {holder: []registration{underPRIV, {"epoch-2", "INFRA"}}, private: []string{"PRIV"}, names: []string{"INFRA"}, want: none},
		"another process registered since, and the list is unread":         {holder: []registration{underPRIV, {"epoch-2", "INFRA"}}, private: []string{"PRIV"}, names: []string{"INFRA"}, unread: true, want: none},
		"no registration of the holder is known":                           {private: []string{"PRIV"}, names: []string{"INFRA"}, want: hidden},
		"no registration of the holder is known, and it names them all":    {private: []string{"PRIV"}, names: []string{"INFRA", "PRIV"}, want: service},
		"the service gives no time of a public holder":                     {holder: []registration{publicly}, private: []string{"PRIV"}, names: []string{"INFRA", "PRIV"}, silent: true, want: registered},
		"the service gives no time of a holder that stopped":               {holder: []registration{publicly}, stops: true, names: []string{"INFRA"}, silent: true, want: registered},
		"the service gives no time, and another process stopped since":     {holder: []registration{publicly, {"epoch-2", "INFRA"}}, stops: true, names: []string{"INFRA"}, silent: true, want: registered},
		"the service gives no time, and no registration is known":          {private: []string{"PRIV"}, names: []string{"INFRA", "PRIV"}, silent: true, want: none},
		"a registration that names no process, while the holder names one": {holder: []registration{{"", "INFRA"}}, names: []string{"INFRA"}, want: service},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			for _, project := range row.private {
				rig.makePrivate(t, project)
			}
			asks, ofNoProject := sidesDaemonToken, rig.services(t)[row.by]
			switch {
			case row.by == "a daemon":
				rig.broker.Says(sidesDaemonToken, daemonAnswer("INFRA", sidesPerson, rig.caller.JKT()))
			case ofNoProject == nil:
				asks = signSidesSession(t, rig.broker, rig.caller.JKT(), sidesOther, sidesPerson, native.TokenMemberFull, row.names...)
				rig.heartbeat(t, asks, sidesOther, "epoch-1")
			}
			ask := func(method, path, body string) *httptest.ResponseRecorder {
				return rig.call(t, method, asks, path, body)
			}
			if ofNoProject != nil {
				ask = ofNoProject
			}
			times := map[string]int64{service: rig.harness.sessionClock.Now().Add(-7 * time.Second).UnixMilli()}
			for i, as := range row.holder {
				rig.harness.sessionClock.Advance(time.Second)
				token := signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, native.TokenMemberFull, as.project)
				rig.heartbeat(t, token, sidesHolder, as.process)
				entry, err := rig.deps.sessions.Get(sidesHolder)
				if err != nil || entry.ClientInstanceID != as.process || !slices.Equal(entry.Projects, []string{as.project}) {
					t.Fatalf("the holder is registered as %+v (%v), want process %s under %s", entry, err, as.process, as.project)
				}
				if i < len(row.holder)-1 {
					times["an earlier registration's"] = entry.UpdatedAt
					continue
				}
				times[registered] = entry.UpdatedAt
				if row.stops {
					rig.harness.sessionClock.Advance(time.Second)
					requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+sidesHolder, ""), http.StatusOK, "the stop of the holder")
					var stoppedAt int64
					testwait.Eventually(t, "the listener to answer the stop's time from the holder's known record", func() bool {
						record, found := rig.deps.known.Get(sidesHolder)
						seen := rig.deps.sessions.LastSeenEntry(t.Context(), rig.deps.known, sidesHolder)
						stoppedAt = seen.UpdatedAt
						return found && slices.Equal(record.ScopeProjects(), []string{as.project}) && seen.MachineID == "" && seen.UpdatedAt == record.LastSeen
					})
					if stoppedAt == entry.UpdatedAt {
						t.Fatalf("UNKNOWN: the stop left the heartbeat's time %d on the known record, so no answer tells the stop from the heartbeat", entry.UpdatedAt)
					}
					times["the heartbeat before the stop"], times[registered] = entry.UpdatedAt, stoppedAt
				}
			}
			rig.stopService(t)
			if row.unread {
				ageListPastStale(t, rig.privateRig, &rig.listAge)
			}
			for state, status := range map[native.HolderState]int{native.HolderLive: http.StatusOK, native.HolderUnresponsive: http.StatusNotFound, native.HolderGone: http.StatusNotFound} {
				if row.want == hidden {
					status = http.StatusNotFound
				}
				var seen *int64
				if !row.silent {
					seen = new(times[service])
				}
				end := rig.answersInPlaceOfTheService(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{
					Session: sidesHolder, ClientInstanceID: "epoch-1", HolderState: state, LastSeen: seen,
				}}, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
				answer := ask(http.MethodGet, "/v1/roles/"+sidesRole, "")
				end()
				requireStatus(t, answer, status, fmt.Sprintf("the lookup of a role whose holder is %s", state))
				var held struct {
					Holder   string `json:"holder"`
					LastSeen *int64 `json:"last_seen"`
				}
				if err := json.Unmarshal(answer.Body.Bytes(), &held); err != nil {
					t.Fatal(err)
				}
				switch {
				case row.want == hidden:
					if held.Holder != "" || held.LastSeen != nil {
						t.Errorf("the lookup of a role whose holder is %s answers %s, want no holder and no time: the holder's known record names only PRIV", state, answer.Body)
					}
				case held.Holder != sidesHolder:
					t.Fatalf("the lookup answers %s, want the holder %s, so its time is not under test", answer.Body, sidesHolder)
				default:
					want, hasKey := times[row.want], row.want != none || status == http.StatusOK
					if (held.LastSeen != nil) != hasKey || hasKey && *held.LastSeen != want {
						t.Errorf("the lookup of a role whose holder is %s answers %s, want the last time %s of %v", state, answer.Body, row.want, times)
					}
				}
				for whose, at := range times {
					if whose != row.want && strings.Contains(answer.Body.String(), strconv.FormatInt(at, 10)) {
						t.Errorf("the lookup of a role whose holder is %s carries the time that is %s: %s", state, whose, answer.Body)
					}
				}
			}
		})
	}
}

// holderCopyKV answers a read of key from a copy of the session bucket with copyAnswer, and a read
// of it from the bucket's leader with leaderAnswer, or with the leader's own answer where
// leaderAnswer is nil.
type holderCopyKV struct {
	natsgo.KeyValue
	leader                   bus.KeyValue
	key                      string
	copyAnswer, leaderAnswer error
}

func (kv holderCopyKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key {
		return nil, kv.copyAnswer
	}
	return kv.KeyValue.Get(key)
}

func (kv holderCopyKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key && kv.leaderAnswer != nil {
		return nil, kv.leaderAnswer
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// The holder registered a second process, which the session bucket's leader holds, and the service
// names the first. A copy of the bucket that has not got the registration yet, or a read of it
// that this listener refuses, is no word that the holder has none, so neither gives the time of
// the holder's known record, which is the second process's registration's.
func TestALookupOfARoleOfTheServiceTakesNoKnownTimeFromACopyThatMissesTheRegistrationOrARefusedRead(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		copyAnswer, leaderAnswer error
		status                   int
	}{
		"a copy that has not got the registration": {copyAnswer: natsgo.ErrKeyNotFound, status: http.StatusOK},
		"a read that the listener refuses":         {copyAnswer: bus.ErrTooLarge, leaderAnswer: bus.ErrTooLarge, status: http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			ask := rig.services(t)["the shared bearer"]
			for _, process := range []string{"epoch-1", "epoch-2"} {
				rig.harness.sessionClock.Advance(time.Second)
				token := signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA")
				rig.heartbeat(t, token, sidesHolder, process)
			}
			live, _ := rig.deps.sessions.Windows()
			rig.harness.sessionClock.Advance(live + time.Second)
			if _, state := rig.deps.sessions.Lookup(sidesHolder); state == session.Live {
				t.Fatal("UNKNOWN: the holder's registration is live in the listener's copy, so the lookup reads no bucket")
			}
			known := rig.deps.sessions.RecordedLastSeenEntry(rig.deps.known, sidesHolder).UpdatedAt
			if known == 0 {
				t.Fatal("UNKNOWN: the holder's known record gives no time, so no answer tells whether the lookup took it")
			}
			swapWatcherHandle(t, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(holderCopyKV{KeyValue: old.Legacy(), leader: old, key: sidesHolder, copyAnswer: row.copyAnswer, leaderAnswer: row.leaderAnswer}, old.WatchHandle(), old.Streams())
			})
			rig.stopService(t)
			end := rig.answersInPlaceOfTheService(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{
				Session: sidesHolder, ClientInstanceID: "epoch-1", HolderState: native.HolderLive,
			}}, native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: 1000})
			answer := ask(http.MethodGet, "/v1/roles/"+sidesRole, "")
			end()
			requireStatus(t, answer, row.status, "the lookup of the role")
			if strings.Contains(answer.Body.String(), strconv.FormatInt(known, 10)) {
				t.Errorf("the lookup answers %s, which carries the known record's time %d", answer.Body, known)
			}
			if row.status != http.StatusOK {
				return
			}
			var held listenerwire.RoleHolder
			if err := json.Unmarshal(answer.Body.Bytes(), &held); err != nil {
				t.Fatal(err)
			}
			if held.Holder != sidesHolder || held.LastSeen != nil && *held.LastSeen != 0 {
				t.Errorf("the lookup answers %s, want the holder %s with no time", answer.Body, sidesHolder)
			}
		})
	}
}

// The holder of a role that the listener serves is registered, and its registration is no longer live
// in the listener's copy. A copy of the session bucket that has not got the registration is no word
// that the holder has none, so the lookup asks the bucket's leader and answers the holder as its
// registration puts it; a read that this listener refuses is no answer at all, so the lookup fails as
// any other failed read does. Neither answers the holder as gone.
func TestALookupOfARoleOfTheListenerTakesNoAbsenceFromACopyThatMissesTheRegistrationOrARefusedRead(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		copyAnswer, leaderAnswer error
		status                   int
	}{
		"a copy that has not got the registration": {copyAnswer: natsgo.ErrKeyNotFound, status: http.StatusNotFound},
		"a read that the listener refuses":         {copyAnswer: bus.ErrTooLarge, leaderAnswer: bus.ErrTooLarge, status: http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			ask := rig.services(t)["the shared bearer"]
			rig.takes(t, rig.register(t, sidesHolder, "epoch-1", "INFRA"), sidesHolder, sidesRole)
			live, _ := rig.deps.sessions.Windows()
			rig.harness.sessionClock.Advance(live + time.Second)
			if _, state := rig.deps.sessions.Lookup(sidesHolder); state != session.Unresponsive {
				t.Fatalf("UNKNOWN: the holder's registration is %s in the listener's copy, not unresponsive, so the lookup's read is not under test", state)
			}
			swapWatcherHandle(t, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(holderCopyKV{KeyValue: old.Legacy(), leader: old, key: sidesHolder, copyAnswer: row.copyAnswer, leaderAnswer: row.leaderAnswer}, old.WatchHandle(), old.Streams())
			})
			answer := ask(http.MethodGet, "/v1/roles/"+sidesRole, "")
			requireStatus(t, answer, row.status, "the lookup of the role")
			if row.status != http.StatusNotFound {
				return
			}
			var refusal listenerwire.RoleRefusal
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
				t.Fatal(err)
			}
			if refusal.Holder != sidesHolder || refusal.HolderState != session.Unresponsive {
				t.Errorf("the lookup answers %s, want the holder %s unresponsive, as the leader's registration puts it", answer.Body, sidesHolder)
			}
		})
	}
}

func TestACallWhoseCallerNoLongerWaitsIsNotSent(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	name, err := contracts.RoleClaimOf(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	calls := rig.watchCalls(t)
	over, end := context.WithCancel(t.Context())
	end()
	caller := roleCaller{Kind: native.RoleCallerSession, Identity: sidesHolder, Session: sidesHolder, Scope: publicScope(native.RoleUnverified)}
	if _, err := rig.deps.sides.service.holder(over, &caller, name); !errors.Is(err, errRoleServiceAbsent) {
		t.Errorf("the late call ended with %v, want that no service took it", err)
	}
	if _, err := rig.deps.sides.service.holder(testwait.Context(t), &caller, name); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the call whose caller waits", calls)
	if len(calls) != 0 {
		t.Errorf("the late call went out: %s", (<-calls).Subject)
	}
}
