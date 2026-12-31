package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

func daemonAnswer(project, person, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "legion-daemon:" + project,
		Person:       person,
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{project},
		Scope:        ciphertoken.ScopeLegionStatus,
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func unmarkedDaemonAnswer(project, person, jkt string) ciphertoken.Introspection {
	answer := daemonAnswer(project, person, jkt)
	answer.Scope = ""
	return answer
}

func notDaemonAnswers(jkt string) map[string]ciphertoken.Introspection {
	personScoped := daemonAnswer("EXAMPLE", "ada@example.com", jkt)
	personScoped.ProjectScope = ciphertoken.ProjectScopePerson
	otherProject := daemonAnswer("EXAMPLE", "ada@example.com", jkt)
	otherProject.Projects = []string{"OTHER"}
	noProject := daemonAnswer("", "ada@example.com", jkt)
	noProject.Projects = nil
	return map[string]ciphertoken.Introspection{
		"access-token-person-scoped-daemon-name":         personScoped,
		"access-token-daemon-name-other-project":         otherProject,
		"access-token-daemon-name-no-project":            noProject,
		"access-token-daemon-name-without-legion-status": unmarkedDaemonAnswer("EXAMPLE", "ada@example.com", jkt),
		"access-token-of-an-agent-session":               sessionAnswer("ses_daemon_bystander", "ada@example.com", jkt),
	}
}

func cleanStopPath(session string) string {
	return "/v1/sessions/" + session + "?if_not_registered_after=" + strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10)
}

func TestADaemonsTokenMakesTheCleanStopOfAnotherSession(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	registered := func(session string) bool {
		t.Helper()
		_, err := rig.deps.sessions.RefreshFromLeader(context.Background(), session)
		return err == nil
	}
	refused := func(t *testing.T, answer *httptest.ResponseRecorder, what, session string) {
		t.Helper()
		if answer.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403; body = %s", what, answer.Code, answer.Body.String())
		}
		if !registered(session) {
			t.Fatalf("%s removed %s's registration, want it kept", what, session)
		}
	}

	t.Run("the daemon's clean stop removes the registration of another session of its project", func(t *testing.T) {
		const role = "ses_daemon_clean_stop"
		rig.register(t, role, "EXAMPLE")
		answer := rig.call(t, rig.handler, http.MethodDelete, daemonToken, cleanStopPath(role), "")
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"deleted":true`) {
			t.Fatalf("the daemon's clean stop of %s: status = %d, body = %s; want 200 and the registration gone", role, answer.Code, answer.Body.String())
		}
		if registered(role) {
			t.Fatalf("the daemon's clean stop of %s answered deleted, and the registration is still there", role)
		}
	})

	t.Run("the daemon's unconditional delete of another session is refused", func(t *testing.T) {
		const role = "ses_daemon_unconditional"
		rig.register(t, role, "EXAMPLE")
		refused(t, rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role, ""), "an unconditional DELETE under the daemon's token", role)
		refused(t, rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role+"?client_instance_id=4f1c2a9e8b7d6c5a", ""),
			"a DELETE naming a client instance alone under the daemon's token", role)
	})

	moment := func(ahead time.Duration) string {
		return strconv.FormatInt(time.Now().Add(ahead).UnixMilli(), 10)
	}
	t.Run("the daemon's stop dated just under five minutes ahead removes the registration", func(t *testing.T) {
		const role = "ses_daemon_near_moment"
		rig.register(t, role, "EXAMPLE")
		answer := rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role+"?if_not_registered_after="+moment(5*time.Minute-5*time.Second), "")
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"deleted":true`) || registered(role) {
			t.Fatalf("a clean stop dated 4m55s ahead under the daemon's token: status = %d, body = %s, still registered %v; want 200 and the registration gone",
				answer.Code, answer.Body.String(), registered(role))
		}
	})
	t.Run("the daemon's stop dated just over five minutes ahead is refused", func(t *testing.T) {
		const role = "ses_daemon_far_moment"
		rig.register(t, role, "EXAMPLE")
		refused(t, rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/sessions/"+role+"?if_not_registered_after="+moment(5*time.Minute+5*time.Second), ""),
			"a clean stop dated 5m05s ahead under the daemon's token", role)
	})

	t.Run("the daemon's token removes no other session's interests", func(t *testing.T) {
		const role = "ses_daemon_interests"
		rig.register(t, role, "EXAMPLE")
		answer := rig.call(t, rig.handler, http.MethodDelete, daemonToken, "/v1/interests/"+role, "")
		if answer.Code != http.StatusForbidden {
			t.Fatalf("DELETE /v1/interests/%s under the daemon's token: status = %d, want 403; body = %s", role, answer.Code, answer.Body.String())
		}
	})

	for token := range controls {
		t.Run("the clean stop under "+token+" is refused", func(t *testing.T) {
			role := "ses_daemon_control_" + id.New()
			rig.register(t, role, "EXAMPLE")
			refused(t, rig.call(t, rig.handler, http.MethodDelete, token, cleanStopPath(role), ""), "the clean stop under "+token, role)
		})
	}
}

func TestADaemonsCleanStopRemovesOnlyARegistrationOfItsProjectOrOfNone(t *testing.T) {
	t.Parallel()
	const daemon = "access-token-of-the-INFRA-daemon"
	stands := func(t *testing.T, rig *privateRig, target string) bool {
		t.Helper()
		_, found, err := rig.deps.sessions.StoredByWriter(t.Context(), target)
		if err != nil {
			t.Fatalf("read %s's registration at the leader: %v", target, err)
		}
		return found
	}
	refused := func(t *testing.T, rig *privateRig, target, what string) {
		t.Helper()
		answer := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
		requireStatus(t, answer, http.StatusForbidden, what)
		if want := "this access token acts as session legion-daemon:INFRA, so it may not act as " + target; !strings.Contains(answer.Body.String(), want) {
			t.Errorf("%s: body %s, want the binding refusal %q", what, answer.Body.String(), want)
		}
	}
	for _, listed := range []struct {
		name string
		rig  func(t *testing.T) *privateRig
	}{
		{"with PRIV listed private", func(t *testing.T) *privateRig {
			rig := newPrivateRig(t)
			rig.makePrivate(t, "PRIV")
			return rig
		}},
		{"with the private projects unknown", func(t *testing.T) *privateRig {
			rig := newPrivateRigWith(t, privateRigOptions{noBucket: true})
			rig.private.refresh(t.Context())
			if rig.private.unknown() != 1 {
				t.Fatal("control: with no bucket the listener still holds a list it may act on")
			}
			return rig
		}},
	} {
		t.Run(listed.name, func(t *testing.T) {
			rig := listed.rig(t)
			rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
			// register writes target's registration through the listener's own route: on the shared bearer
			// when broker is false, else on a broker token of target that names projects.
			register := func(t *testing.T, target string, broker bool, projects ...string) session.SessionEntry {
				t.Helper()
				if broker {
					token := "access-token-of-" + target + "-for-" + strings.Join(projects, "-")
					answer := sessionAnswer(target, "ada@example.com", rig.caller.JKT())
					answer.Projects = projects
					rig.broker.Says(token, answer)
					requireStatus(t, rig.subscribe(t, token, target), http.StatusOK, "the registration of "+target+" on a broker token")
				} else {
					requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(target, "epoch-1")),
						http.StatusOK, "the registration of "+target+" on the shared bearer")
				}
				entry := leaderEntry(t, rig, target)
				if !entry.CredentialRecorded() || entry.BrokerToken != broker || !slices.Equal(entry.Projects, projects) {
					t.Fatalf("control: %s's registration reads projects %v, broker token %t, recorded %t; want %v, %t, recorded",
						target, entry.Projects, entry.BrokerToken, entry.CredentialRecorded(), projects, broker)
				}
				return entry
			}
			for name, projects := range map[string][]string{
				"a private project's registration":                    {"PRIV"},
				"a public project's registration":                     {"PUB"},
				"a registration of the daemon's project and another":  {"INFRA", "PUB"},
				"a registration of no project made on a broker token": nil,
			} {
				t.Run("the stop of "+name+" is refused and the registration stays", func(t *testing.T) {
					target := "ses_daemon_target_" + id.New()
					register(t, target, true, projects...)
					refused(t, rig, target, "the INFRA daemon's clean stop of "+name)
					if !stands(t, rig, target) {
						t.Fatalf("the INFRA daemon's refused clean stop removed %s %s", name, target)
					}
				})
			}
			t.Run("the stop of a private project's registration narrowed to no project is refused and the registration stays", func(t *testing.T) {
				target := "ses_daemon_narrowed_" + id.New()
				if err := rig.deps.sessions.Put(target, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Title: target,
					Projects: []string{"PRIV"}, BrokerToken: true}); err != nil {
					t.Fatalf("register %s elsewhere: %v", target, err)
				}
				held, err := rig.deps.sessions.ReadCredential(t.Context(), target)
				if err != nil {
					t.Fatalf("read %s's credential: %v", target, err)
				}
				if _, narrowed, err := rig.deps.sessions.NarrowCredentialWithin(t.Context(), target, held, nil); err != nil || !narrowed {
					t.Fatalf("narrow %s's registration to the projects of a token naming none: narrowed %t, %v", target, narrowed, err)
				}
				entry, found, err := rig.deps.sessions.StoredByWriter(t.Context(), target)
				if err != nil || !found || len(entry.Projects) != 0 || !entry.BrokerToken || entry.CredentialRecorded() {
					t.Fatalf("control: %s's registration reads projects %v, broker token %t, recorded %t (found %t, %v); want none, true, unrecorded",
						target, entry.Projects, entry.BrokerToken, entry.CredentialRecorded(), found, err)
				}
				refused(t, rig, target, "the INFRA daemon's clean stop of a private project's registration narrowed to no project")
				if !stands(t, rig, target) {
					t.Fatalf("the INFRA daemon's refused clean stop removed the narrowed registration %s", target)
				}
			})
			t.Run("the stop of a bare record a role claim wrote over no registration is refused and the record stays", func(t *testing.T) {
				target := "ses_daemon_bare_" + id.New()
				if _, _, _, err := rig.deps.sessions.PutClearingGap(t.Context(), target, "shared-listener", true); err != nil {
					t.Fatalf("write %s's bare record: %v", target, err)
				}
				entry, found, err := rig.deps.sessions.StoredByWriter(t.Context(), target)
				if err != nil || !found || len(entry.Projects) != 0 || entry.BrokerToken || entry.CredentialRecorded() {
					t.Fatalf("control: %s's record reads projects %v, broker token %t, recorded %t (found %t, %v); want none, false, unrecorded",
						target, entry.Projects, entry.BrokerToken, entry.CredentialRecorded(), found, err)
				}
				refused(t, rig, target, "the INFRA daemon's clean stop of a bare record a role claim wrote")
				if !stands(t, rig, target) {
					t.Fatalf("the INFRA daemon's refused clean stop removed the bare record %s", target)
				}
			})
			t.Run("the stop of a session with no registration is refused", func(t *testing.T) {
				refused(t, rig, "ses_daemon_unregistered_"+id.New(), "the INFRA daemon's clean stop of a session with no registration")
			})
			for _, row := range []struct {
				name     string
				broker   bool
				projects []string
			}{
				{"a registration of the daemon's project alone made on a broker token", true, []string{"INFRA"}},
				{"a registration of no project made on the shared bearer", false, nil},
			} {
				t.Run("the stop of "+row.name+" removes it", func(t *testing.T) {
					target := "ses_daemon_own_" + id.New()
					register(t, target, row.broker, row.projects...)
					answer := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
					requireStatus(t, answer, http.StatusOK, "the INFRA daemon's clean stop of "+row.name)
					if strings.TrimSpace(answer.Body.String()) != `{"deleted":true}` {
						t.Errorf("the INFRA daemon's clean stop of %s answered %s, want deleted true", row.name, answer.Body.String())
					}
					if stands(t, rig, target) {
						t.Fatalf("the INFRA daemon's clean stop of %s answered deleted, and the registration is still there", target)
					}
				})
			}
		})
	}
}

// A daemon's clean stop reads the registration first as the stream's leader lists it, as its later
// reads do: a registration the leader lists and cannot read is a failed read, answered 503 with
// Retry-After, not the 403 of a session the daemon may not stop. Controls: the same stop answers 403
// before the target registers, and deletes the registration once its read heals; the fault makes the
// key listed and unreadable to a reader of the bucket.
func TestADaemonsCleanStopTakesNoListedRegistrationItCannotReadForMissing(t *testing.T) {
	t.Parallel()
	const target = "ses_daemon_stop_first_read"
	const daemon = "access-token-of-the-first-read-daemon"
	const token = "access-token-of-the-first-read-session"
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.SessionBucket)
	rig := newPrivateRigWith(t, privateRigOptions{url: unread.URL()})
	rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	admission := sessionAnswer(target, "ada@example.com", rig.caller.JKT())
	admission.Projects = []string{"INFRA"}
	rig.broker.Says(token, admission)
	requireStatus(t, rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), ""), http.StatusForbidden, "control: the clean stop of a session that never registered")
	requireStatus(t, rig.subscribe(t, token, target), http.StatusOK, "register an INFRA session")
	if entry := leaderEntry(t, rig, target); !slices.Equal(entry.Projects, []string{"INFRA"}) {
		t.Fatalf("control: %s registered with projects %v, want INFRA, the daemon's project", target, entry.Projects)
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.SessionBucket, target), -1)
	conn := testnats.Connect(t, unread.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream through the fault: %v", err)
	}
	listed, err := bus.OpenKeyValue(t.Context(), conn, js, bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s through the fault: %v", bus.SessionBucket, err)
	}
	if _, err := listed.GetListedFromLeader(t.Context(), target); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("control: through the fault %s reads %v, want it listed and unreadable", target, err)
	}

	unreadable := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
	unread.Heal()
	if unreadable.Code != http.StatusServiceUnavailable || unreadable.Header().Get("Retry-After") != "1" {
		t.Errorf("the clean stop of a listed registration the leader cannot read answered %d, Retry-After %q (%s); want 503 with Retry-After 1",
			unreadable.Code, unreadable.Header().Get("Retry-After"), strings.TrimSpace(unreadable.Body.String()))
	}
	if entry := leaderEntry(t, rig, target); !slices.Equal(entry.Projects, []string{"INFRA"}) {
		t.Fatalf("after the read healed, %s reads projects %v, want its INFRA registration standing", target, entry.Projects)
	}
	healed := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
	requireStatus(t, healed, http.StatusOK, "control: the clean stop of the same registration once its read heals")
	if strings.TrimSpace(healed.Body.String()) != `{"deleted":true}` {
		t.Errorf("control: the clean stop once the read healed answered %s, want deleted true", healed.Body.String())
	}
}

// A record that the NATS server wrote under a session's key (a RePublish of another stream) is no
// registration that a writer stored, though its body names the daemon's project, with the key or
// with no key: a daemon's clean stop over it answers 403, as for a session it may not stop, and
// writes nothing to the key. Control: the same daemon's stop of the PRIV registration the record
// replaces answers 403.
func TestADaemonsCleanStopTakesNoRecordTheServerWroteForARegistration(t *testing.T) {
	t.Parallel()
	const daemon = "access-token-of-the-INFRA-daemon"
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprintf("the record names its key: %t", named), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.makePrivate(t, "PRIV")
			rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
			target := "ses_server_written_" + id.New()
			const token = "access-token-of-the-private-session"
			admission := sessionAnswer(target, "ada@example.com", rig.caller.JKT())
			admission.Projects = []string{"PRIV"}
			rig.broker.Says(token, admission)
			requireStatus(t, rig.subscribe(t, token, target), http.StatusOK, "register a PRIV session")
			requireStatus(t, rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), ""), http.StatusForbidden, "control: the INFRA daemon's clean stop of the PRIV registration")
			record := map[string]any{"projects": []string{"INFRA"}, "updated_at": time.Now().UnixMilli()}
			if named {
				record["session_id"] = target
			}
			body, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			stored := testnats.RepublishesKey(t, rig.harness.client.Conn, bus.SessionBucket, target, body)

			answer := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")

			requireStatus(t, answer, http.StatusForbidden, "the INFRA daemon's clean stop over a record the server wrote")
			if after := testnats.LastSequence(t, rig.harness.client.Conn, bus.SessionBucket, target); after != stored {
				t.Errorf("the stop moved the key from sequence %d to %d, want no write", stored, after)
			}
		})
	}
}

func TestARegistryWriteOfADaemonOfNoLegionProjectIsRefused(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	for project, want := range map[string]struct {
		refused bool
		project string
	}{
		"INFRA": {project: "infra"},
		"--":    {refused: true},
	} {
		caller := ciphertoken.Caller{Session: ciphertoken.LegionDaemonSessionPrefix + project, Person: "ada@example.com",
			Projects: []string{project}, ProjectScope: ciphertoken.ProjectScopeNamed, LegionStatus: true}
		request := httptest.NewRequest(http.MethodPut, "/v1/legion/projects/infra", nil)
		request = request.WithContext(withBrokerCaller(request.Context(), caller))
		if !daemonCaller(request) {
			t.Fatalf("the caller of project %q is no daemon's own; want daemonCaller to take it, so the rule below decides it", project)
		}
		refusal, writable := registryWriteRule(request, logger)
		if (refusal != "") != want.refused || writable != want.project {
			t.Errorf("the registry write of a daemon of project %q = refusal %q, project %q; want refused %t, project %q",
				project, refusal, writable, want.refused, want.project)
		}
	}
}

func TestTheSenderLimitDoesNotCountTheDaemonsNotices(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const daemonToken = "access-token-of-the-publishing-daemon"
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	controls := notDaemonAnswers(rig.caller.JKT())
	for token, answer := range controls {
		rig.broker.Says(token, answer)
	}
	publish := func(t *testing.T, token, topic string) limitedAnswer {
		t.Helper()
		body := messageJSON(t, map[string]any{"topic": topic, "message": countedMessage}, nil)
		return serveLimited(t, rig.handler, rig.logs.String, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, body))
	}

	t.Run("the daemon's notices past the burst are each published and counted for nobody", func(t *testing.T) {
		rig.deps.senderLimit = newSenderLimit(4, 1, func() time.Time { return senderLimitStart })
		topic := "notifications.team.daemon-notices-" + id.New()
		for i := range 3 {
			notice := publish(t, daemonToken, topic)
			notice.requireStatus(t, "the daemon's notice "+strconv.Itoa(i+1), http.StatusOK)
			notice.requireUnnamed(t, "the daemon's notice "+strconv.Itoa(i+1))
		}
	})

	for token, answer := range controls {
		t.Run("a message under "+token+" is counted", func(t *testing.T) {
			rig.deps.senderLimit = newSenderLimit(4, 1, func() time.Time { return senderLimitStart })
			topic := "notifications.team.daemon-notices-control-" + id.New()
			first := publish(t, token, topic)
			first.requireStatus(t, "the first message under "+token, http.StatusOK)
			first.requireNamed(t, "the first message under "+token, answer.Session)
			publish(t, token, topic).requireRefused(t, "the next message under "+token, answer.Session, 4, 1, 15)
		})
	}
}

// A daemon's clean stop is judged at the stream's leader. This listener's own copies of the session bucket and
// of the known-session records can lag it: a session another listener registered is in neither until their
// watches catch up, and while a project is listed private a check on those copies takes the session for
// hidden. The stop must delete it all the same, and must not answer a deletion it did not make. Controls: the
// leader holds the registration, neither copy does, and the copies hide the session from an INFRA token.
func TestADaemonsCleanStopDeletesASessionThisListenersCopiesHaveNotSeen(t *testing.T) {
	t.Parallel()
	const target = "ses_daemon_stop_unseen"
	const daemon = "access-token-of-the-unseen-stop-daemon"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	rig.deps.sessions.StopWatch()
	now := time.Now().UnixMilli()
	rawPut(t, rig, bus.SessionBucket, target, map[string]any{
		"machine_id": "another-listener", "self_subscribed": true, "title": target, "projects": []string{"INFRA"},
		"broker_token": true, "updated_at": now, "credential_at": now,
	})
	if entry := leaderEntry(t, rig, target); !slices.Equal(entry.Projects, []string{"INFRA"}) {
		t.Fatalf("control: the leader holds %s with projects %v, want INFRA", target, entry.Projects)
	}
	if _, err := rig.deps.sessions.Get(target); err == nil {
		t.Fatalf("control: this listener's copy of the session bucket already holds %s", target)
	}
	if _, held := rig.deps.known.Get(target); held {
		t.Fatalf("control: this listener's copy of the known-session records holds %s", target)
	}
	if hidden, err := (&privateHold{allowed: []string{"INFRA"}, source: rig.deps.privateProjects}).hidesSession(rig.deps.sessions, rig.deps.known, target); !hidden || err != nil {
		t.Fatalf("control: this listener's copies hide %s from an INFRA token: %t (%v), want hidden", target, hidden, err)
	}
	answer := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
	requireStatus(t, answer, http.StatusOK, "the INFRA daemon's clean stop of an INFRA session this listener has not seen")
	if strings.TrimSpace(answer.Body.String()) != `{"deleted":true}` {
		t.Errorf("the INFRA daemon's clean stop of %s answered %s, want deleted true", target, answer.Body.String())
	}
	if _, found, err := rig.deps.sessions.StoredByWriter(t.Context(), target); err != nil || found {
		t.Fatalf("the INFRA daemon's clean stop answered %s, and the leader still holds %s (found %t, %v)",
			strings.TrimSpace(answer.Body.String()), target, found, err)
	}
}

// While the listener holds no list of private projects, a daemon's clean stop of another project's
// registration is refused 403, as the stop of any session the daemon may not stop is, and deletes
// nothing: the stop is judged at the stream's leader by the registration's own projects, which need
// no list. Controls: the listener holds no list, and the same daemon's stop of a registration of its
// own project, made while the list is unknown, deletes it.
func TestADaemonsCleanStopOfAnotherProjectWhileThePrivateListIsUnknownDeletesNothing(t *testing.T) {
	t.Parallel()
	const daemon = "access-token-of-the-unknown-list-daemon"
	const other, own = "ses_daemon_stop_unknown_list_other", "ses_daemon_stop_unknown_list_own"
	rig := newPrivateRigWith(t, privateRigOptions{noBucket: true})
	rig.private.refresh(t.Context())
	if rig.private.unknown() != 1 {
		t.Fatal("control: with no bucket the listener still holds a list it may act on")
	}
	rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	for target, project := range map[string]string{other: "PUB", own: "INFRA"} {
		token := "access-token-of-" + target
		admission := sessionAnswer(target, "ada@example.com", rig.caller.JKT())
		admission.Projects = []string{project}
		rig.broker.Says(token, admission)
		requireStatus(t, rig.subscribe(t, token, target), http.StatusOK, "register a "+project+" session")
		if entry := leaderEntry(t, rig, target); !slices.Equal(entry.Projects, []string{project}) {
			t.Fatalf("control: %s registered with projects %v, want %s", target, entry.Projects, project)
		}
	}

	refused := rig.call(t, http.MethodDelete, daemon, cleanStopPath(other), "")
	t.Logf("the INFRA daemon's clean stop of a PUB registration while the list is unknown answered %d %s",
		refused.Code, strings.TrimSpace(refused.Body.String()))
	if entry := leaderEntry(t, rig, other); !slices.Equal(entry.Projects, []string{"PUB"}) {
		t.Errorf("after the INFRA daemon's clean stop, %s reads projects %v, want its PUB registration standing", other, entry.Projects)
	}
	if want := "this access token acts as session legion-daemon:INFRA, so it may not act as " + other; refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), want) {
		t.Errorf("the INFRA daemon's clean stop of a PUB registration while the list is unknown answered %d %s, want 403 and the binding refusal %q",
			refused.Code, strings.TrimSpace(refused.Body.String()), want)
	}
	removed := rig.call(t, http.MethodDelete, daemon, cleanStopPath(own), "")
	t.Logf("control: the INFRA daemon's clean stop of an INFRA registration while the list is unknown answered %d %s",
		removed.Code, strings.TrimSpace(removed.Body.String()))
	if strings.TrimSpace(removed.Body.String()) != `{"deleted":true}` {
		t.Errorf("control: the INFRA daemon's clean stop of an INFRA registration while the list is unknown answered %d %s, want 200 {\"deleted\":true}",
			removed.Code, strings.TrimSpace(removed.Body.String()))
	}
	if _, found, err := rig.deps.sessions.StoredByWriter(t.Context(), own); err != nil || found {
		t.Errorf("control: after the INFRA daemon's clean stop the leader still holds %s (found %t, %v)", own, found, err)
	}
}
