package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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
			// rewrite registers target as first, deletes that registration, and registers it again as then,
			// a second later; it answers both registrations as the leader read them.
			type scope struct {
				broker   bool
				projects []string
			}
			rewrite := func(t *testing.T, target string, first, then scope) (session.SessionEntry, session.SessionEntry) {
				t.Helper()
				read := register(t, target, first.broker, first.projects...)
				if err := rig.deps.sessions.Delete(t.Context(), target); err != nil {
					t.Fatalf("delete %s's first registration: %v", target, err)
				}
				if first.broker != then.broker {
					// The operator's reset of the known-session record: the record keeps the principal that
					// first registered the session, and refuses a registration on another credential.
					known, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
					if err != nil {
						t.Fatalf("open %s: %v", bus.KnownSessionBucket, err)
					}
					if err := known.Delete(target); err != nil {
						t.Fatalf("reset %s's known-session record: %v", target, err)
					}
				}
				rig.harness.sessionClock.Advance(time.Second)
				later := register(t, target, then.broker, then.projects...)
				if later.UpdatedAt <= read.UpdatedAt {
					t.Fatalf("control: the later registration was written at %d, not after the first at %d", later.UpdatedAt, read.UpdatedAt)
				}
				return read, later
			}
			for _, row := range []struct {
				name        string
				first, then scope
			}{
				{"the daemon's project's, then another project's", scope{true, []string{"INFRA"}}, scope{true, []string{"PRIV"}}},
				{"the daemon's project's, then no project's on the shared bearer", scope{true, []string{"INFRA"}}, scope{false, nil}},
				{"no project's on the shared bearer, then the daemon's project's", scope{false, nil}, scope{true, []string{"INFRA"}}},
				{"no project's on the shared bearer, then no project's on a broker token", scope{false, nil}, scope{true, nil}},
			} {
				for _, dated := range []struct {
					name  string
					after bool
				}{{"dated after the later registration", true}, {"dated before the later registration", false}} {
					t.Run("the stop of a registration read as "+row.name+", "+dated.name+", is refused and the later registration stays", func(t *testing.T) {
						target := "ses_daemon_changed_" + id.New()
						first, later := rewrite(t, target, row.first, row.then)
						moment := later.UpdatedAt - 1
						if dated.after {
							moment = later.UpdatedAt + 1
						}
						restore := rig.deps.sessions.SetStoredByWriterSeamForTest(target, first, true, nil)
						answer := rig.call(t, http.MethodDelete, daemon, "/v1/sessions/"+target+"?if_not_registered_after="+strconv.FormatInt(moment, 10), "")
						restore()
						what := "the INFRA daemon's clean stop of a registration read as " + row.name + ", " + dated.name
						requireStatus(t, answer, http.StatusForbidden, what)
						if want := "this access token acts as session legion-daemon:INFRA, so it may not act as " + target; !strings.Contains(answer.Body.String(), want) {
							t.Errorf("%s: body %s, want the binding refusal %q", what, answer.Body.String(), want)
						}
						if after := leaderEntry(t, rig, target); after.UpdatedAt != later.UpdatedAt || after.BrokerToken != later.BrokerToken || !slices.Equal(after.Projects, later.Projects) {
							t.Fatalf("%s: the leader holds projects %v (broker token %t) written at %d, want the later registration's %v (%t) written at %d",
								what, after.Projects, after.BrokerToken, after.UpdatedAt, later.Projects, later.BrokerToken, later.UpdatedAt)
						}
					})
				}
			}
			t.Run("the stop of a registration of the daemon's project written again with the same scope before the delete goes by its moment", func(t *testing.T) {
				own := scope{true, []string{"INFRA"}}
				target := "ses_daemon_rewritten_" + id.New()
				first, later := rewrite(t, target, own, own)
				restore := rig.deps.sessions.SetStoredByWriterSeamForTest(target, first, true, nil)
				answer := rig.call(t, http.MethodDelete, daemon, "/v1/sessions/"+target+"?if_not_registered_after="+strconv.FormatInt(later.UpdatedAt-1, 10), "")
				restore()
				requireStatus(t, answer, http.StatusOK, "the INFRA daemon's clean stop, dated before the later registration of the same scope")
				if body := strings.TrimSpace(answer.Body.String()); body != `{"deleted":false,"reason":"the registration was written after the moment the delete belongs to"}` {
					t.Errorf("the INFRA daemon's clean stop dated before the later registration of the same scope answered %s, want it kept for its time", body)
				}
				if !stands(t, rig, target) {
					t.Fatalf("the INFRA daemon's clean stop dated before the later registration removed %s", target)
				}
				restore = rig.deps.sessions.SetStoredByWriterSeamForTest(target, first, true, nil)
				answer = rig.call(t, http.MethodDelete, daemon, "/v1/sessions/"+target+"?if_not_registered_after="+strconv.FormatInt(later.UpdatedAt+1, 10), "")
				restore()
				requireStatus(t, answer, http.StatusOK, "the INFRA daemon's clean stop, dated after the later registration of the same scope")
				if body := strings.TrimSpace(answer.Body.String()); body != `{"deleted":true}` {
					t.Errorf("the INFRA daemon's clean stop dated after the later registration of the same scope answered %s, want deleted true", body)
				}
				if stands(t, rig, target) {
					t.Fatalf("the INFRA daemon's clean stop of %s answered deleted, and the registration is still there", target)
				}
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
