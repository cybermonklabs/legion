package probe

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/rolelease"
)

const nativeRoleName = "probe-state-native-role"

// roleSide is the role service on stores in memory, and what a listener answers about the probe's role beside it.
type roleSide struct {
	t      *testing.T
	rig    *nativeRig
	world  *storetest.World
	engine *roleservice.Engine

	role           string
	listenerServes bool
	atListener     string
	silent         bool
	texts          []string
}

type roleNotices struct {
	roleservice.Notices
	s *roleSide
}

func (n roleNotices) Push(ctx context.Context, subject string, body []byte) error {
	hub := n.s.rig.hub
	hub.mu.Lock()
	open := hub.open
	hub.mu.Unlock()
	if open != nil {
		open.events.Push(body)
	}
	return n.Notices.Push(ctx, subject, body)
}

func (s *roleSide) isAsked(subject string) bool {
	return strings.HasPrefix(subject, native.RoleServicePrefix)
}

func (s *roleSide) answers(subject string, header nats.Header, body []byte, id string) []byte {
	parts := strings.Split(subject, ".")
	replies, err := native.SessionReplyPrefix(nativeID, parts[len(parts)-1])
	if err != nil {
		s.t.Error(err)
	}
	return server.AnswerCall(s.engine, nil, slog.New(slog.DiscardHandler), subject, replies+"."+native.RoleReplyToken+"."+id, header, body)
}

func (s *roleSide) caller(session string) rolelease.Caller {
	return rolelease.Caller{Kind: rolelease.CallerSession, Session: session, Principal: "person of " + session, Context: strings.Repeat("c", 64), Projects: []string{"ACME"}}
}

func (s *roleSide) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == roleRoute+s.role:
		s.saysHolder(w)
	case r.URL.Path == publishRoute:
		var body listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Topic != "notifications.role."+nativeRoleName || body.SourceSession != nativeID {
			http.Error(w, "not the third session's role send", http.StatusBadRequest)
			return
		}
		s.takes(w, body)
	default:
		s.rig.listener.server.Config.Handler.ServeHTTP(w, r)
	}
}

func (s *roleSide) saysHolder(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	holder := listenerwire.RoleHolder{Role: s.role, HolderState: "live"}
	switch {
	case s.silent:
		http.Error(w, `{"error":"try again"}`, http.StatusServiceUnavailable)
		return
	case s.listenerServes:
		holder.Holder, holder.ClientInstanceID, holder.ClaimRevision = s.atListener, nativeProcess, 7
	default:
		read, err := s.engine.ReadHolder(s.t.Context(), s.caller(nativeID), native.RoleLeaseReadRequest{Role: nativeRoleOf(s.role).Name, Project: nativeRoleOf(s.role).Project})
		if err != nil || read.Result == native.LeaseResultUnavailable {
			s.t.Errorf("the role service says %+v of the holder: %v", read, err)
		}
		if read.Holder != nil && read.Holder.HolderState == native.HolderLive {
			holder.Holder, holder.ClientInstanceID, holder.HolderEpoch = read.Holder.Session, read.Holder.ClientInstanceID, read.HolderEpoch
		}
	}
	if holder.Holder == "" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "role " + s.role + " has no holder", Reason: "unclaimed"})
		return
	}
	_ = json.NewEncoder(w).Encode(holder)
}

// takes answers a send as a listener does: it keeps or drops a message to a role that it serves itself, and says
// in both cases that it took it.
func (s *roleSide) takes(w http.ResponseWriter, body listenerwire.PublishRequest) {
	s.texts = append(s.texts, body.Message)
	if s.listenerServes {
		_, _ = w.Write([]byte("{}"))
		return
	}
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: "e-" + body.IdempotencyKey, Source: "agent", SourceEventID: "s-" + body.IdempotencyKey, SourceSession: body.SourceSession,
		Topic: body.Topic, DedupeKey: body.IdempotencyKey, IssuedAt: 1, PayloadSummary: body.Message, TraceID: "t-" + body.IdempotencyKey,
	})
	if err != nil {
		s.t.Error(err)
	}
	answer, err := s.engine.Send(s.t.Context(), s.caller(body.SourceSession), roleservice.SendRequest{
		Role: nativeRoleName, Project: contracts.NoProject, ID: body.IdempotencyKey, Origin: "envoy.roles.v1.send.session." + nativeID + ".c", Mode: rolelease.ModeOrdinary, Envelope: envelope,
	})
	if err != nil || answer.Result != rolelease.SendDelivered {
		s.t.Errorf("the role service answers the send of %q with %+v: %v", body.Message, answer, err)
	}
	_, _ = w.Write([]byte("{}"))
}

func (s *roleSide) serves(side roleservice.Side) {
	s.listenerServes = side == roleservice.SideListener
	s.world.Serve(roleservice.Groups{Small: roleservice.Group{Side: side, Number: 2}, Rest: roleservice.Group{Side: side, Number: 2}})
}

// isTaken has another session take the role.
func (s *roleSide) isTaken(session string) {
	s.t.Helper()
	s.world.Seen(session, "process-9")
	answer := s.engine.Claim(s.t.Context(), s.caller(session), native.RoleClaimRequest{
		Role: nativeRoleName, Project: contracts.NoProject, Mode: native.RoleClaimModeHard, ClientInstanceID: "process-9",
	})
	if answer.Result != native.RoleClaimResultHeld {
		s.t.Fatalf("the role service answers the claim of %s with %+v", session, answer)
	}
}

func withNativeRole(t *testing.T, test func(r *nativeRig, s *roleSide)) {
	t.Helper()
	withRole(t, nativeRoleName, test)
}

func withRole(t *testing.T, role string, test func(r *nativeRig, s *roleSide)) {
	t.Helper()
	listener := newStubListener(t)
	synctest.Test(t, func(t *testing.T) {
		s := &roleSide{t: t, role: role}
		r := newNativeRigOn(t, listener, s, Settings{NativeSessionID: nativeID, NativeRole: role})
		s.rig, r.hub.roles = r, s
		s.world = storetest.NewWorldOn(r.clock.Now)
		stores := s.world.Stores()
		stores.Notices = roleNotices{stores.Notices, s}
		s.engine = s.world.EngineOn(stores)
		s.serves(roleservice.SideService)
		test(r, s)
	})
}

type roleWord struct{ result, code string }

func (r *nativeRig) roleWords(want ...roleWord) {
	r.t.Helper()
	var got []roleWord
	for _, l := range r.lines("role") {
		if l.Session != nativeID || l.Role != nativeRoleName || l.At == nil {
			r.t.Errorf("the probe wrote %+v of its role", l)
		}
		got = append(got, roleWord{l.Result, l.Code})
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("the probe says %+v of its role, want %+v\n%s", got, want, r.out.Lines(`"event":"role"`))
	}
}

func (r *nativeRig) toRole(accepted, received, overdue float64) {
	r.t.Helper()
	r.expect(r.t, map[string]float64{
		SendsMetric + `{path="native_role",result="accepted"}`: accepted,
		on(SendToReceiptMetric+"_count", PathNativeRole):       received,
		on(OverdueTotalMetric, PathNativeRole):                 overdue,
		on(OldestUnreceivedMetric, PathNativeRole):             0,
	})
}

func (r *nativeRig) ticks(n int) {
	r.t.Helper()
	r.after(time.Duration(n) * DefaultInterval)
}

func TestTheThirdSessionReceivesWhatItSendsToItsOwnRole(t *testing.T) {
	t.Parallel()
	withNativeRole(t, func(r *nativeRig, s *roleSide) {
		r.run()
		r.ticks(3)
		r.roleWords(roleWord{RoleHeld, ""})
		r.toRole(3, 3, 0)
		r.expect(t, map[string]float64{on(LastSendMetric, PathNativeRole): seconds(stateStart.Add(3 * DefaultInterval)), on(DuplicatesMetric, PathNativeRole): 0})
		for _, l := range r.lines("receipt") {
			if l.Path == PathNativeRole && (l.MailPath != MailPathNative || l.SourceSession != nativeID) {
				t.Errorf("the receipt is %+v, want a message of the third session over the native path", l)
			}
		}
	})
}

func TestTheProbeStopsItsRoleSendsWhereAListenerServesTheRoleAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, atListener, code string }{
		{"and nobody holds the role there", "", "unclaimed"},
		{"and the session holds the role there", nativeID, RoleAtListener},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNativeRole(t, func(r *nativeRig, s *roleSide) {
				r.run()
				r.ticks(2)
				s.atListener = row.atListener
				s.serves(roleservice.SideListener)
				r.ticks(10)
				r.roleWords(roleWord{RoleHeld, ""}, roleWord{RoleNotHeld, row.code})
				r.toRole(2, 2, 0)
				r.expect(t, map[string]float64{
					on(LastSendMetric, PathNativeRole):                        seconds(stateStart.Add(2 * DefaultInterval)),
					SendsMetric + `{path="native_session",result="accepted"}`: 12,
				})

				s.serves(roleservice.SideService)
				r.ticks(10)
				r.roleWords(roleWord{RoleHeld, ""}, roleWord{RoleNotHeld, row.code}, roleWord{RoleHeld, ""})
				if sent := len(s.texts); sent < 10 {
					t.Errorf("once the role service serves the role again the probe has sent %d messages to it, want it to go on", sent)
				}
				sent := float64(len(s.texts))
				r.toRole(sent, sent, 0)
			})
		})
	}
}

func TestTheProbeTakesItsRoleBackFromAnotherSession(t *testing.T) {
	t.Parallel()
	withNativeRole(t, func(r *nativeRig, s *roleSide) {
		r.run()
		r.ticks(1)
		s.isTaken("ses_other")
		r.ticks(1)
		r.roleWords(roleWord{RoleHeld, ""}, roleWord{RoleNotHeld, RoleHeldByOther})
		r.toRole(1, 1, 0)
		r.ticks(2)
		r.roleWords(roleWord{RoleHeld, ""}, roleWord{RoleNotHeld, RoleHeldByOther}, roleWord{RoleHeld, ""})
		r.toRole(3, 3, 0)
	})
}

func TestTheProbeLogsOnceWhyItCannotHoldItsRole(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]int{nativeRoleName: 0, "OTHER.probe-state-native-role": 1} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			withRole(t, role, func(r *nativeRig, s *roleSide) {
				s.world.Private("OTHER", rolelease.No)
				r.run()
				r.ticks(5)
				logged := r.logs.Lines(`"word":"` + string(nativeclient.WordNotAllowed) + `"`)
				if strings.Count(logged, "\n") != want || strings.Count(logged, "the session's rights do not reach the role's project") != want {
					t.Errorf("five sends on, the probe has logged %q, want %d lines that say why it may not claim its role", logged, want)
				}
				if (len(s.texts) > 0) != (want == 0) {
					t.Errorf("the probe has sent %d messages to the role", len(s.texts))
				}
			})
		})
	}
}

func TestTheProbeSendsToItsRoleOnTheNativePathAlone(t *testing.T) {
	t.Parallel()
	withNativeRole(t, func(r *nativeRig, s *roleSide) {
		r.broker.says(http.StatusOK, legacyPath())
		r.run()
		r.ticks(2)
		r.roleWords(roleWord{RoleNotHeld, RoleOffPath})
		r.toRole(0, 0, 0)
		r.expect(t, map[string]float64{on(LastSendMetric, PathNativeRole): seconds(stateStart)})
		r.goesTo(offeredNative())
		r.ticks(2)
		r.roleWords(roleWord{RoleNotHeld, RoleOffPath}, roleWord{RoleHeld, ""})
		if len(s.texts) == 0 {
			t.Error("on the native path the probe sends nothing to its role")
		}
	})
}

func TestTheProbeSendsNothingToItsRoleWhileNobodySaysWhoHoldsIt(t *testing.T) {
	t.Parallel()
	withNativeRole(t, func(r *nativeRig, s *roleSide) {
		r.run()
		r.ticks(1)
		s.silent = true
		r.ticks(5)
		r.toRole(1, 1, 0)
		s.silent = false
		r.ticks(1)
		r.roleWords(roleWord{RoleHeld, ""}, roleWord{RoleNotHeld, RoleUnanswered}, roleWord{RoleHeld, ""})
		r.toRole(2, 2, 0)
	})
}

func TestAGapAndAnUnreadableMessageOfTheRoleShowAndAreConfirmed(t *testing.T) {
	t.Parallel()
	withNativeRole(t, func(r *nativeRig, _ *roleSide) {
		mail := &nativeMail{n: r.probe.native}
		role := nativeclient.Role{Project: contracts.NoProject, Name: nativeRoleName}
		gapAt := stateStart.Add(-time.Hour)
		for _, item := range []nativeclient.Item{{Role: role, Gap: gapAt}, {Role: role, Unreadable: &nativeclient.UnreadableMessage{MessageID: "m-1"}}} {
			var answers []nativeclient.Answer
			if err := mail.Give(t.Context(), item, func(a nativeclient.Answer) uint64 { answers = append(answers, a); return 0 }); err != nil || !slices.Equal(answers, []nativeclient.Answer{nativeclient.Handled}) {
				t.Errorf("the probe answers %+v with %+v and %v, want it handled", item, answers, err)
			}
		}
		if gaps := r.lines("gap"); len(gaps) != 1 || gaps[0].Role != nativeRoleName || gaps[0].Code != GapRole || gaps[0].Since == nil || !gaps[0].Since.Equal(gapAt) {
			t.Errorf("the probe wrote the gaps %+v, want the role's since %s", gaps, gapAt)
		}
		if unread := r.lines("unreadable"); len(unread) != 1 || unread[0].Role != nativeRoleName || unread[0].ID != "m-1" {
			t.Errorf("the probe wrote %+v, want the message m-1 of the role", unread)
		}
	})
}
