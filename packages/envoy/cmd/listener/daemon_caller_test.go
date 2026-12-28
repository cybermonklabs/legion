package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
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
			for name, projects := range map[string][]string{
				"a private project's":                     {"PRIV"},
				"a public project's":                      {"PUB"},
				"the daemon's project's beside another's": {"INFRA", "PUB"},
			} {
				t.Run("the stop of "+name+" registration is refused and the registration stays", func(t *testing.T) {
					target := "ses_daemon_target_" + id.New()
					rig.placeElsewhere(t, target, projects...)
					refused(t, rig, target, "the INFRA daemon's clean stop of "+name+" registration")
					if !stands(t, rig, target) {
						t.Fatalf("the INFRA daemon's refused clean stop removed %s registration %s", name, target)
					}
				})
			}
			t.Run("the stop of a private project's registration narrowed to no project is refused and the registration stays", func(t *testing.T) {
				target := "ses_daemon_narrowed_" + id.New()
				if err := rig.deps.sessions.Put(target, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Title: target,
					Projects: []string{"PRIV"}, BrokerToken: true}); err != nil {
					t.Fatalf("register %s elsewhere: %v", target, err)
				}
				if _, narrowed, err := rig.deps.sessions.NarrowCredentialWithin(t.Context(), target, nil); err != nil || !narrowed {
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
			t.Run("the stop of a session with no registration is refused", func(t *testing.T) {
				refused(t, rig, "ses_daemon_unregistered_"+id.New(), "the INFRA daemon's clean stop of a session with no registration")
			})
			t.Run("the stop of a registration whose projects change before the delete is refused and the registration stays", func(t *testing.T) {
				target := "ses_daemon_moved_" + id.New()
				rig.placeElsewhere(t, target, "PRIV")
				restore := rig.deps.sessions.SetStoredByWriterSeamForTest(target,
					session.SessionEntry{SessionID: target, MachineID: "shared-listener", Projects: []string{"INFRA"}}, true, nil)
				refused(t, rig, target, "the INFRA daemon's clean stop of a registration read as INFRA's and deleted as PRIV's")
				restore()
				if !stands(t, rig, target) {
					t.Fatalf("the INFRA daemon's refused clean stop removed PRIV's registration %s", target)
				}
			})
			t.Run("the stop of a registration another project's later one replaces before the delete is refused and the registration stays", func(t *testing.T) {
				target := "ses_daemon_replaced_" + id.New()
				rig.placeElsewhere(t, target, "PRIV")
				restore := rig.deps.sessions.SetStoredByWriterSeamForTest(target,
					session.SessionEntry{SessionID: target, MachineID: "shared-listener", Projects: []string{"INFRA"}}, true, nil)
				answer := rig.call(t, http.MethodDelete, daemon, "/v1/sessions/"+target+"?if_not_registered_after=1", "")
				restore()
				what := "the INFRA daemon's clean stop, dated before PRIV's registration, of a registration read as INFRA's"
				requireStatus(t, answer, http.StatusForbidden, what)
				if want := "this access token acts as session legion-daemon:INFRA, so it may not act as " + target; !strings.Contains(answer.Body.String(), want) {
					t.Errorf("%s: body %s, want the binding refusal %q", what, answer.Body.String(), want)
				}
				if !stands(t, rig, target) {
					t.Fatalf("the INFRA daemon's refused clean stop removed PRIV's registration %s", target)
				}
			})
			for name, projects := range map[string][]string{
				"the daemon's project's alone": {"INFRA"},
				"no project's":                 {},
			} {
				t.Run("the stop of "+name+" registration removes it", func(t *testing.T) {
					target := "ses_daemon_own_" + id.New()
					rig.placeElsewhere(t, target, projects...)
					answer := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
					requireStatus(t, answer, http.StatusOK, "the INFRA daemon's clean stop of "+name+" registration")
					if !strings.Contains(answer.Body.String(), `"deleted":true`) {
						t.Errorf("the INFRA daemon's clean stop of %s registration answered %s, want deleted true", name, answer.Body.String())
					}
					if stands(t, rig, target) {
						t.Fatalf("the INFRA daemon's clean stop of %s answered deleted, and the registration is still there", target)
					}
				})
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
