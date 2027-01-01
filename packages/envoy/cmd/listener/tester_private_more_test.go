package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func testerTimesIn(answer string, times map[string]int64) string {
	var found []string
	for what, at := range times {
		if strings.Contains(answer, fmt.Sprint(at)) {
			found = append(found, what)
		}
	}
	return strings.Join(found, "+")
}

func TestTesterMoreRoleQuestionOfADaemonAndOfTheHolderItself(t *testing.T) {
	t.Parallel()
	for _, stops := range []bool{true, false} {
		for name, caller := range map[string]native.VerifiedDelegatedCaller{
			"daemon_of_INFRA": passDaemon("INFRA"), "holder_itself_naming_INFRA": passSession(passHolder, "INFRA"), "session_naming_INFRA": passSession(passSender, "INFRA"),
		} {
			t.Run(fmt.Sprintf("%s/stopped_%t", name, stops), func(t *testing.T) {
				t.Parallel()
				rig, _ := questionRig(t)
				rig.makePrivate(t, "PRIV")
				rig.claimed(t, passHolder, passRole, "INFRA")
				rig.harness.sessionClock.Advance(time.Minute)
				var at int64
				if stops {
					at = stopUnderPRIVWith(t, rig.privateRig, rig.personToken(passHolder, "PRIV"), passHolder).UpdatedAt
					putSnapshotRecord(t, rig.privateRig, publicSnapshot(passHolder, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
				} else {
					requireStatus(t, rig.subscribe(t, rig.personToken(passHolder, "PRIV"), passHolder), http.StatusOK, "the registration under PRIV")
					entry, err := rig.deps.sessions.Get(passHolder)
					if err != nil {
						t.Fatal(err)
					}
					at = entry.UpdatedAt
				}
				answer := askRoleQuestion(t, rig.service, native.RolePassRead{Role: passRole, Project: "INFRA", Caller: caller})
				shown := answer.Holder != nil && answer.Holder.LastSeen != nil && *answer.Holder.LastSeen == at
				t.Logf("TESTER question by %s, holder stopped %t: result %s, the time of the registration under PRIV shown: %t", name, stops, answer.Result, shown)
				if name == "session_naming_INFRA" && shown {
					t.Error("TESTER the session without the right got the time")
				}
			})
		}
	}
}

func TestTesterMoreStatesOfAPrivateRegistration(t *testing.T) {
	t.Parallel()
	const target, role, topic = "ses_tester_more", "lead-reviewer", "notifications.team.tester-more"
	for _, state := range []string{"two_private_projects", "list_unread", "ran_out"} {
		for reader, projects := range map[string][]string{
			"names_PUB": {"PUB"}, "names_PUB_and_PRIW": {"PUB", "PRIW"}, "names_PUB_and_PRIV": {"PUB", "PRIV"}, "names_all": {"PUB", "PRIV", "PRIW"},
		} {
			t.Run(state+"/"+reader, func(t *testing.T) {
				t.Parallel()
				rig, blind, _ := newPrivateOutageRig(t)
				token := rig.personToken(privIntruder, projects...)
				requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the reader's registration")
				rig.makePrivate(t, "PRIV")
				if state == "two_private_projects" {
					rig.makePrivate(t, "PRIW")
				}
				step := func() { rig.harness.sessionClock.Advance(20*time.Second + 7*time.Millisecond) }
				priv, times := rig.namedToken(target, "PRIV"), map[string]int64{}
				step()
				requireStatus(t, rig.subscribe(t, priv, target, topic), http.StatusOK, "the registration under PRIV")
				step()
				requireStatus(t, rig.claimAs(t, priv, target, role), http.StatusOK, "the claim of the role")
				step()
				requireStatus(t, rig.subscribe(t, priv, target, topic, topic+"-later"), http.StatusOK, "one more topic under PRIV")
				step()
				if state == "ran_out" {
					requireStatus(t, rig.subscribe(t, priv, target, topic, topic+"-later"), http.StatusOK, "the last heartbeat under PRIV")
					entry, err := rig.deps.sessions.Get(target)
					if err != nil {
						t.Fatal(err)
					}
					times["last_seen"] = entry.UpdatedAt
					rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
					requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the reader's heartbeat")
				} else {
					times["last_seen"] = stopUnderPRIV(t, rig, target).UpdatedAt
				}
				putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().UnixMilli()))
				times["updated_at"] = storedInterestRow(t, rig, target).UpdatedAt
				if times["updated_at"] == 0 || times["updated_at"] == times["last_seen"] {
					t.Fatalf("the times are %v, want two apart", times)
				}
				if state == "list_unread" {
					blind()
				}
				var said []string
				for _, call := range []struct{ method, path, body string }{
					{http.MethodGet, "/v1/interests/", ""},
					{http.MethodGet, "/v1/interests/" + target, ""},
					{http.MethodGet, "/v1/roles/" + role, ""},
					{http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":%q,"message":"m","source":"agent","source_session":%q,"keep":false}`, contracts.RoleTopicPrefix+role, privIntruder)},
					{http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":%q,"message":"m","source":"agent","source_session":%q}`, contracts.RoleTopicPrefix+role, privIntruder)},
				} {
					answer := rig.call(t, call.method, token, call.path, call.body)
					found := testerTimesIn(fmt.Sprint(answer.Header())+answer.Body.String(), times)
					said = append(said, fmt.Sprintf("%d[%s]", answer.Code, found))
					mayNot := strings.Contains(found, "last_seen") && !strings.Contains(reader, "PRIV") && reader != "names_all" ||
						strings.Contains(found, "updated_at") && reader != "names_all" && (reader != "names_PUB_and_PRIV" || state == "two_private_projects")
					if mayNot {
						t.Errorf("TESTER %s %s gives %s to a reader that %s: %s", call.method, call.path, found, reader, strings.TrimSpace(answer.Body.String()))
					}
				}
				t.Logf("TESTER state %s, reader %s: list, row, lookup, publish not kept, publish kept = %s", state, reader, strings.Join(said, " "))
			})
		}
	}
}
