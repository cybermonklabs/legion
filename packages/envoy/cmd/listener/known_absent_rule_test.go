package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// storelessListener is a listener that lost its known-session store, or that has not opened it yet.
type storelessListener struct{ edge, gone bool }

var storelessListeners = []storelessListener{{false, true}, {false, false}, {true, true}, {true, false}}

func (l storelessListener) String() string {
	kind, store := "ordinary", "not opened yet"
	if l.edge {
		kind = "edge"
	}
	if l.gone {
		store = "gone"
	}
	return kind + ", the store " + store
}

// start answers the listener with its store still open. INFRA and OSS are public; PRIV is private
// on an ordinary listener, and an edge listener keeps no list of private projects.
func (l storelessListener) start(t *testing.T) *accessCase {
	t.Helper()
	if l.edge {
		c := &accessCase{rig: newEdgeRigServing(t, []string{"INFRA", "OSS", "PRIV"})}
		onStillClock(c.rig.deps, c.rig.harness.sessionClock)
		keepPresence(t, c.rig.sessionConsumerRig)
		c.openStore(t)
		return c
	}
	listRead := time.Now()
	listNeverTooOld := privateRigOptions{now: func() time.Time { return listRead }}
	private := newPrivateRigWith(t, listNeverTooOld)
	private.makePrivate(t, "PRIV")
	keepPresence(t, private.sessionConsumerRig)
	return &accessCase{private: private, rig: private.edgeRig}
}

func (l storelessListener) lose(t *testing.T, cases ...*accessCase) {
	t.Helper()
	if l.gone {
		if err := cases[0].rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
			t.Fatalf("take the known-session store away: %v", err)
		}
	}
	for _, c := range cases {
		if !l.gone {
			c.rig.deps.known = new(session.KnownSessions)
		}
		c.reroute(t)
	}
}

func (c *accessCase) openStore(t *testing.T) {
	t.Helper()
	c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now)
	c.reroute(t)
}

// reroute builds the routes again: that of /v1/interests/ keeps the stores it was built with.
func (c *accessCase) reroute(t *testing.T) {
	t.Helper()
	if c.private != nil {
		c.private.rebuildRoutes()
		return
	}
	logger := c.rig.harness.config.logger
	c.rig.mux = http.NewServeMux()
	registerV1Routes(c.rig.mux, c.rig.deps, "test-machine", logger)
	c.rig.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, c.rig.broker), edgeProjects: c.rig.projects, logger: logger}, c.rig.mux)
}

func (c *accessCase) knownRecords(t *testing.T) natsgo.KeyValue {
	t.Helper()
	records, err := c.rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the bucket of the known-session records: %v", err)
	}
	return records
}

func (c *accessCase) endEntries() {
	c.rig.harness.sessionClock.StepWall(session.BucketMaxAge + time.Minute)
}

type keyHolder struct {
	person string
	key    *ciphertokentest.Caller
}

func ownerOf(c *accessCase) keyHolder { return keyHolder{"outside@example.com", c.rig.caller} }

func strangerTo(t *testing.T) keyHolder {
	t.Helper()
	return keyHolder{"eve@example.com", ciphertokentest.NewCaller(t)}
}

// token is a plain token: its principal is the person, whatever projects it names.
func (h keyHolder) token(c *accessCase, sessionID string, projects ...string) string {
	return h.says(c, sessionID, ciphertoken.ProjectScopePerson, projects)
}

// projectToken is a project-held token: its principal names the project beside the person.
func (h keyHolder) projectToken(c *accessCase, sessionID, project string) string {
	return h.says(c, sessionID, ciphertoken.ProjectScopeNamed, []string{project})
}

func (h keyHolder) says(c *accessCase, sessionID, scope string, projects []string) string {
	answer := sessionAnswer(sessionID, h.person, h.key.JKT())
	answer.ProjectScope, answer.Projects = scope, slices.Sorted(slices.Values(projects))
	token := strings.Join(append([]string{"storeless-token", sessionID, h.key.JKT(), scope}, answer.Projects...), "-")
	c.rig.broker.Says(token, answer)
	return token
}

func (h keyHolder) call(t *testing.T, c *accessCase, token, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	recorder := httptest.NewRecorder()
	c.rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, h.key, method, path, token, body))
	return recorder
}

type storelessSession struct {
	id       string
	projects []string
}

func (s storelessSession) roles() []string {
	roles := make([]string, len(s.projects))
	for i, project := range s.projects {
		roles[i] = project + ".held-by-" + s.id
	}
	return roles
}

func (s storelessSession) askedRole(projects []string) string {
	return projects[0] + ".asked-of-" + s.id
}

func (s storelessSession) registers(t *testing.T, c *accessCase, by keyHolder, token string, projects ...string) *httptest.ResponseRecorder {
	t.Helper()
	return by.call(t, c, token, http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", c.topics(projects...)...))
}

func (s storelessSession) claims(t *testing.T, c *accessCase, by keyHolder, token, role string) *httptest.ResponseRecorder {
	t.Helper()
	return by.call(t, c, token, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, s.id, role))
}

func (s storelessSession) startWith(t *testing.T, c *accessCase, token string) {
	t.Helper()
	owner := ownerOf(c)
	requireStatus(t, s.registers(t, c, owner, token, s.projects...), http.StatusOK, "the session's registration")
	for _, role := range s.roles() {
		requireStatus(t, s.claims(t, c, owner, token, role), http.StatusOK, "the session's claim of "+role)
	}
}

type storelessState struct {
	Found          bool
	Projects       []string
	AdmissionToken string
	UpdatedAt      int64
	Admitted       []string
	Topics         []string
	Holders        map[string]string
	Presence       uint64
}

func (s storelessSession) state(t *testing.T, c *accessCase, asked ...string) storelessState {
	t.Helper()
	ctx := testwait.Context(t)
	entry, found, err := c.rig.harness.sessions.StoredByWriter(ctx, s.id)
	if err != nil {
		t.Fatalf("read the session's entry: %v", err)
	}
	row, _, err := c.rig.deps.registry.FromLeader(ctx, s.id)
	if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the session's topics: %v", err)
	}
	held := storelessState{Found: found, Projects: entry.Projects, AdmissionToken: entry.AdmissionToken, UpdatedAt: entry.UpdatedAt, Topics: row.Topics, Holders: map[string]string{}}
	held.Admitted, _ = c.rig.relays.delivery.admissions.of(s.id)
	for _, role := range slices.Concat(s.roles(), asked) {
		claim, err := c.rig.deps.registry.RoleClaimFromLeader(ctx, role)
		if err != nil {
			t.Fatalf("read the claim of %s: %v", role, err)
		}
		held.Holders[role] = claim.HolderSessionID
	}
	held.Presence = s.presence(t, c)
	return held
}

// presence is the revision of the session's presence record, 0 where it has none.
func (s storelessSession) presence(t *testing.T, c *accessCase) uint64 {
	t.Helper()
	records, err := c.rig.harness.client.JS().KeyValue(native.PresenceBucket)
	if err != nil {
		t.Fatalf("open the bucket of the presence records: %v", err)
	}
	key, err := native.PresenceKey(s.id, "")
	if err != nil {
		t.Fatalf("name the session's presence record: %v", err)
	}
	record, err := records.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the session's presence record: %v", err)
	}
	return record.Revision()
}

func requireStoreMissing(t *testing.T, answer *httptest.ResponseRecorder, asked string) {
	t.Helper()
	if retry := answer.Header().Get("Retry-After"); answer.Code != http.StatusServiceUnavailable || retry != "1" {
		t.Errorf("%s: status %d, Retry-After %q (%s); want status %d, Retry-After \"1\"",
			asked, answer.Code, retry, strings.TrimSpace(answer.Body.String()), http.StatusServiceUnavailable)
	}
}

func requireWarned(t *testing.T, answer *httptest.ResponseRecorder, warning, asked string) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, asked)
	if !strings.Contains(answer.Body.String(), warning) {
		t.Errorf("%s: the answer %s has no warning %q", asked, answer.Body.String(), warning)
	}
}

func requireSameState(t *testing.T, got, want storelessState) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the session is now %+v, want it as before: %+v", got, want)
	}
}

type sessionRequest struct {
	name string
	send func(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, projects []string) *httptest.ResponseRecorder
}

var (
	claimRequest = sessionRequest{"a role claim", func(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, projects []string) *httptest.ResponseRecorder {
		t.Helper()
		return s.claims(t, c, by, token, s.askedRole(projects))
	}}
	registrationRequest = sessionRequest{"a registration", func(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, projects []string) *httptest.ResponseRecorder {
		t.Helper()
		return s.registers(t, c, by, token, projects...)
	}}
	deletionRequest = sessionRequest{"a deletion of the session", func(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, _ []string) *httptest.ResponseRecorder {
		t.Helper()
		return by.call(t, c, token, http.MethodDelete, "/v1/sessions/"+s.id, "")
	}}
	interestDeletionRequest = sessionRequest{"a deletion of the session's interests", func(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, _ []string) *httptest.ResponseRecorder {
		t.Helper()
		return by.call(t, c, token, http.MethodDelete, "/v1/interests/"+s.id, "")
	}}
	unsubscribeRequest = sessionRequest{"an unsubscribe", func(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, _ []string) *httptest.ResponseRecorder {
		t.Helper()
		return by.call(t, c, token, http.MethodPost, "/v1/interests/unsubscribe",
			fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, c.topics(s.projects[0])[0]))
	}}
	sessionRequests = []sessionRequest{claimRequest, registrationRequest, deletionRequest, interestDeletionRequest, unsubscribeRequest}
)

func (r sessionRequest) requireRefused(t *testing.T, c *accessCase, by keyHolder, token string, s storelessSession, projects []string) {
	t.Helper()
	role := s.askedRole(projects)
	before := s.state(t, c, role)
	if !before.Found || before.Presence == 0 {
		t.Fatalf("UNKNOWN: %s has an entry %t and the presence revision %d, so a change of one could not show", s.id, before.Found, before.Presence)
	}
	requireStoreMissing(t, r.send(t, c, by, token, s, projects), r.name)
	requireSameState(t, s.state(t, c, role), before)
}

// TestAStrangerChangesNothingOfASessionWithoutTheKnownSessionStore: a token of another person, with
// another key, names the session. Whatever projects it names, each request that would change the
// session is answered 503 with Retry-After: 1. The session's entry, topics, roles and presence record
// and an edge listener's memory of its projects stay as they were.
func TestAStrangerChangesNothingOfASessionWithoutTheKnownSessionStore(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		for _, owned := range []struct {
			name     string
			projects []string
		}{
			{"private and public projects", []string{"OSS", "PRIV"}},
			{"public projects alone", []string{"OSS"}},
		} {
			t.Run(listener.String()+"/"+owned.name, func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				owner, stranger := ownerOf(c), strangerTo(t)
				type row struct {
					name    string
					names   []string
					request sessionRequest
					session storelessSession
				}
				var rows []row
				for _, named := range []struct {
					name     string
					projects []string
				}{
					{"the session's own projects", owned.projects},
					{"other projects", []string{"INFRA"}},
					{"its own and other projects", slices.Concat([]string{"INFRA"}, owned.projects)},
				} {
					for _, request := range sessionRequests {
						s := storelessSession{fmt.Sprintf("ses_storeless_%d", len(rows)), owned.projects}
						s.startWith(t, c, owner.token(c, s.id, s.projects...))
						rows = append(rows, row{request.name + " that names " + named.name, named.projects, request, s})
					}
				}
				listener.lose(t, c)
				for _, row := range rows {
					t.Run(row.name, func(t *testing.T) {
						t.Parallel()
						row.request.requireRefused(t, c, stranger, stranger.token(c, row.session.id, row.names...), row.session, row.names)
					})
				}
			})
		}
	}
}

// TestTheSessionsOwnerChangesItsProjectsWithoutTheKnownSessionStore: the session's own key, and
// another key of the same person, change the session's projects by a role claim and by a
// registration, with the warning about the missing store. On an ordinary listener a change that
// drops a private project is answered 503 and changes nothing.
func TestTheSessionsOwnerChangesItsProjectsWithoutTheKnownSessionStore(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner := ownerOf(c)
			type row struct {
				name     string
				by       keyHolder
				request  sessionRequest
				warning  string
				projects []string
				refused  bool
				session  storelessSession
			}
			var rows []row
			for _, by := range []struct {
				name string
				keyHolder
			}{
				{"the session's own key", owner},
				{"another key of the same person", keyHolder{owner.person, ciphertokentest.NewCaller(t)}},
			} {
				for _, request := range []struct {
					sessionRequest
					warning string
				}{
					{claimRequest, knownBucketNotOpenRefusal},
					{registrationRequest, knownBucketNotOpenWarning},
				} {
					for _, change := range []struct {
						name     string
						projects []string
						refused  bool
					}{
						{"keeps the private project", []string{"OSS", "PRIV"}, false},
						{"drops the private project", []string{"INFRA", "OSS"}, !listener.edge},
					} {
						s := storelessSession{fmt.Sprintf("ses_storeless_%d", len(rows)), []string{"INFRA", "PRIV"}}
						s.startWith(t, c, owner.token(c, s.id, s.projects...))
						rows = append(rows, row{request.name + " with " + by.name + " " + change.name, by.keyHolder, request.sessionRequest, request.warning, change.projects, change.refused, s})
					}
				}
			}
			listener.lose(t, c)
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					token := row.by.token(c, row.session.id, row.projects...)
					if row.refused {
						row.request.requireRefused(t, c, row.by, token, row.session, row.projects)
						return
					}
					requireWarned(t, row.request.send(t, c, row.by, token, row.session, row.projects), row.warning, row.request.name)
					after := row.session.state(t, c)
					if !slices.Equal(after.Projects, row.projects) {
						t.Errorf("the session's entry names %v, want %v", after.Projects, row.projects)
					}
					if listener.edge && !slices.Equal(after.Admitted, row.projects) {
						t.Errorf("the edge listener's memory names %v, want %v", after.Admitted, row.projects)
					}
				})
			}
		})
	}
}

// TestACallerThatNamesNoSessionGoesOnWithoutTheKnownSessionStore: the clean stop of a Legion daemon
// with a key and a person of its own ends the session, and Dispatch's unsubscribe, which reaches an ordinary listener alone, takes the
// topic it names.
func TestACallerThatNamesNoSessionGoesOnWithoutTheKnownSessionStore(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner := ownerOf(c)
			s := storelessSession{"ses_storeless_stopped", []string{"OSS", "PRIV"}}
			s.startWith(t, c, owner.token(c, s.id, s.projects...))
			const daemon = "storeless-token-of-the-daemon"
			host := strangerTo(t)
			c.rig.broker.Says(daemon, daemonAnswer("PRIV", host.person, host.key.JKT()))
			listener.lose(t, c)

			if !listener.edge {
				topic := c.topics("OSS")[0]
				answer := c.private.callDispatch(t, http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, topic))
				requireStatus(t, answer, http.StatusOK, "Dispatch's unsubscribe")
				if after := s.state(t, c); slices.Contains(after.Topics, topic) {
					t.Errorf("the session follows %v after Dispatch's unsubscribe, want %s left out", after.Topics, topic)
				}
			}
			answer := host.call(t, c, daemon, http.MethodDelete, cleanStopPath(s.id), "")
			requireStatus(t, answer, http.StatusOK, "the daemon's clean stop")
			if after := s.state(t, c); after.Found {
				t.Errorf("the session has the entry %+v after the daemon's clean stop (%s), want none", after, answer.Body.String())
			}
		})
	}
}

// TestTheFirstKeyThatRegistersWithoutTheKnownSessionStoreHoldsTheSession: a session registers for the
// first time while the store is missing, and again with the same key under a token of another
// principal. After that a stranger changes nothing, neither then nor once the store is open again
// without a record that names a key, and the session's own key goes on.
func TestTheFirstKeyThatRegistersWithoutTheKnownSessionStoreHoldsTheSession(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		for _, then := range []struct {
			name           string
			opens, keyless bool
		}{
			{name: "while the store is missing"},
			{name: "once the store is open without its record", opens: true},
			{name: "once the store is open with a record that names no key", opens: true, keyless: true},
		} {
			t.Run(listener.String()+"/"+then.name, func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				listener.lose(t, c)
				owner, stranger := ownerOf(c), strangerTo(t)
				begin := func(id string) storelessSession {
					s := storelessSession{id, []string{"INFRA"}}
					first := s.registers(t, c, owner, owner.projectToken(c, id, "OSS"), "OSS")
					requireWarned(t, first, knownBucketNotOpenWarning, "the session's first registration")
					s.startWith(t, c, owner.projectToken(c, id, "INFRA"))
					if held := s.state(t, c); !slices.Equal(held.Projects, s.projects) {
						t.Fatalf("the session's entry names %v after its second registration, want %v", held.Projects, s.projects)
					}
					return s
				}
				sessions := map[string]storelessSession{}
				for i, request := range sessionRequests {
					sessions[request.name] = begin(fmt.Sprintf("ses_storeless_%d", i))
				}
				own := begin("ses_storeless_own")
				if then.opens {
					c.openStore(t)
				}
				if then.keyless {
					records := c.knownRecords(t)
					for _, s := range append(slices.Collect(maps.Values(sessions)), own) {
						record := session.KnownSession{SessionID: s.id, Capabilities: []string{}, Topics: []string{}, PrincipalRecorded: true, LastSeen: time.Now().UnixMilli()}
						if _, err := records.Put(s.id, mustJSON(t, record)); err != nil {
							t.Fatalf("store the session's earlier record: %v", err)
						}
					}
				}

				for _, request := range sessionRequests {
					t.Run(request.name+" by a stranger", func(t *testing.T) {
						t.Parallel()
						s, projects := sessions[request.name], []string{"PRIV"}
						request.requireRefused(t, c, stranger, stranger.token(c, s.id, projects...), s, projects)
					})
				}
				t.Run("a role claim and a registration with the session's own key", func(t *testing.T) {
					t.Parallel()
					token := owner.projectToken(c, own.id, "INFRA")
					requireStatus(t, claimRequest.send(t, c, owner, token, own, own.projects), http.StatusOK, "the session's own claim")
					requireStatus(t, registrationRequest.send(t, c, owner, token, own, own.projects), http.StatusOK, "the session's own registration")
				})
			})
		}
	}
}

// TestAStrangerTakesNoSessionOnceALostKnownSessionStoreIsMadeAgain: a session registered with its key
// while the store was open. The store is lost and made again, and holds no record of the session. The
// session's entry still says whose it is.
func TestAStrangerTakesNoSessionOnceALostKnownSessionStoreIsMadeAgain(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		if !listener.gone {
			continue
		}
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner, stranger := ownerOf(c), strangerTo(t)
			sessions := map[string]storelessSession{}
			for i, request := range sessionRequests {
				s := storelessSession{fmt.Sprintf("ses_storeless_%d", i), []string{"OSS", "PRIV"}}
				s.startWith(t, c, owner.token(c, s.id, s.projects...))
				sessions[request.name] = s
			}
			listener.lose(t, c)
			c.openStore(t)
			for _, request := range sessionRequests {
				t.Run(request.name, func(t *testing.T) {
					t.Parallel()
					s := sessions[request.name]
					request.requireRefused(t, c, stranger, stranger.token(c, s.id, s.projects...), s, s.projects)
					requireStatus(t, s.registers(t, c, owner, owner.token(c, s.id, s.projects...), s.projects...), http.StatusOK, "the session's own registration")
				})
			}
		})
	}
}

// TestAnEntryPastItsLifetimeHoldsNobodyFromRegistering: while the store is missing, an entry past its
// lifetime counts as none for a registration, a stranger's included. A role claim is judged by the
// entry whatever its age. A repair wrote the entry again, so the listener still finds it.
func TestAnEntryPastItsLifetimeHoldsNobodyFromRegistering(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		for _, claims := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/a role claim: %t", listener, claims), func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				owner, stranger := ownerOf(c), strangerTo(t)
				s := storelessSession{"ses_storeless_ended", []string{"OSS", "PRIV"}}
				s.startWith(t, c, owner.token(c, s.id, s.projects...))
				registered := time.UnixMilli(s.state(t, c).UpdatedAt)
				if _, outcome, err := c.rig.deps.sessions.RewriteUnchanged(testwait.Context(t), s.id, nil); outcome != session.RewriteLanded || err != nil {
					t.Fatalf("the repair's write of the entry: outcome %d, %v", outcome, err)
				}
				listener.lose(t, c)
				// keyHolder.call adds the last millisecond. One more, and the listener's copy of the entry ends.
				clock := c.rig.harness.sessionClock
				clock.StepWall(registered.Add(session.BucketMaxAge - time.Millisecond).Sub(clock.Now()))

				if claims {
					claimRequest.requireRefused(t, c, stranger, stranger.token(c, s.id, s.projects...), s, s.projects)
					return
				}
				answer := s.registers(t, c, stranger, stranger.token(c, s.id, "INFRA"), "INFRA")
				requireWarned(t, answer, knownBucketNotOpenWarning, "a registration on an entry past its lifetime")
				if after := s.state(t, c); !slices.Equal(after.Projects, []string{"INFRA"}) {
					t.Errorf("the session's entry names %v, want [INFRA]", after.Projects)
				}
			})
		}
	}
}

// TestAnOperatorsResetDeletesTheSessionsEntryToo: a session's key is lost, and the store is open. The
// refusal of a new key names the entry among what the operator deletes. The new key registers once
// the known-session record and the entry are both gone, and not while the entry stands.
func TestAnOperatorsResetDeletesTheSessionsEntryToo(t *testing.T) {
	t.Parallel()
	for _, edge := range []bool{false, true} {
		t.Run(fmt.Sprintf("edge: %t", edge), func(t *testing.T) {
			t.Parallel()
			c := storelessListener{edge: edge}.start(t)
			owner, newcomer := ownerOf(c), strangerTo(t)
			s := storelessSession{"ses_storeless_reset", []string{"OSS"}}
			s.startWith(t, c, owner.token(c, s.id, s.projects...))
			token := newcomer.token(c, s.id, s.projects...)

			refused := s.registers(t, c, newcomer, token, s.projects...)
			requireStatus(t, refused, http.StatusForbidden, "a registration with a new key")
			if !strings.Contains(refused.Body.String(), bus.SessionBucket) {
				t.Errorf("the refusal does not name %s: %s", bus.SessionBucket, refused.Body.String())
			}
			if err := c.knownRecords(t).Delete(s.id); err != nil {
				t.Fatalf("delete the session's known-session record: %v", err)
			}
			registrationRequest.requireRefused(t, c, newcomer, token, s, s.projects)
			entries, err := c.rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the bucket of the entries: %v", err)
			}
			if err := entries.Delete(s.id); err != nil {
				t.Fatalf("delete the session's entry: %v", err)
			}
			requireStatus(t, s.registers(t, c, newcomer, token, s.projects...), http.StatusOK, "a registration with a new key once both records are gone")
		})
	}
}

// TestARegistrationWithoutATokenIsRefusedByTheKeyThatRegistered: on an ordinary listener without the
// store, a registration without a broker token is refused on a session that registered with one, as
// it is with the store.
func TestARegistrationWithoutATokenIsRefusedByTheKeyThatRegistered(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		if listener.edge {
			continue
		}
		for _, row := range []struct {
			by       string
			call     func(p *privateRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder
			projects []string
		}{
			{"the shared bearer", (*privateRig).callShared, []string{"OSS", "PRIV"}},
			{"the shared bearer", (*privateRig).callShared, []string{"OSS"}},
			{"an identity", (*privateRig).callDispatch, []string{"OSS", "PRIV"}},
			{"an identity", (*privateRig).callDispatch, []string{"OSS"}},
		} {
			t.Run(fmt.Sprintf("%s/%s/%v", listener, row.by, row.projects), func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				owner := ownerOf(c)
				s := storelessSession{"ses_storeless_tokenless", row.projects}
				s.startWith(t, c, owner.token(c, s.id, s.projects...))
				before := s.state(t, c)
				tokenless := func() *httptest.ResponseRecorder {
					return row.call(c.private, t, http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", c.topics("OSS")...))
				}
				requireStatus(t, tokenless(), http.StatusForbidden, "control: a registration without a token while the store is open")
				requireSameState(t, s.state(t, c), before)

				listener.lose(t, c)
				if answer := tokenless(); answer.Code != http.StatusForbidden {
					t.Errorf("a registration without a token: status %d (%s), want %d as with the store", answer.Code, strings.TrimSpace(answer.Body.String()), http.StatusForbidden)
				}
				requireSameState(t, s.state(t, c), before)
			})
		}
	}
}

// TestTheFirstKeyOfASessionThatRegisteredWithoutOneIsAccepted: on an ordinary listener without the
// store, a session that registered without a broker token, with the shared bearer or a verified
// identity, claims a role with its first key. A registration after it is accepted, with that key and
// without one: a claim makes no key the registration's. That key's registration names another project
// than its claim.
func TestTheFirstKeyOfASessionThatRegisteredWithoutOneIsAccepted(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		if listener.edge {
			continue
		}
		for _, registered := range []struct {
			by   string
			call func(p *privateRig, t *testing.T, method, path, body string) *httptest.ResponseRecorder
		}{{"the shared bearer", (*privateRig).callShared}, {"an identity", (*privateRig).callDispatch}} {
			for _, keyed := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/the registration after the claim brings the key: %t", listener, registered.by, keyed), func(t *testing.T) {
					t.Parallel()
					c := listener.start(t)
					owner := ownerOf(c)
					s := storelessSession{"ses_storeless_first_key", []string{"OSS"}}
					tokenless := func() *httptest.ResponseRecorder {
						return registered.call(c.private, t, http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", c.topics("OSS")...))
					}
					requireStatus(t, tokenless(), http.StatusOK, "the registration without a token")
					listener.lose(t, c)

					token := owner.token(c, s.id, "OSS")
					requireWarned(t, claimRequest.send(t, c, owner, token, s, s.projects), knownBucketNotOpenRefusal, "the first key's claim")
					if !keyed {
						requireWarned(t, tokenless(), knownBucketNotOpenWarning, "the registration without a token after the claim")
						return
					}
					moved := []string{"INFRA"}
					requireWarned(t, registrationRequest.send(t, c, owner, owner.token(c, s.id, moved...), s, moved), knownBucketNotOpenWarning, "the first key's registration")
					if after := s.state(t, c); !slices.Equal(after.Projects, moved) {
						t.Errorf("the session's entry names %v, want %v", after.Projects, moved)
					}
				})
			}
		}
	}
}

func (s storelessSession) nameNobody(t *testing.T, c *accessCase) {
	t.Helper()
	s.admittedAs(t, c, "admission-of-an-older-release")
}

func (s storelessSession) admittedAs(t *testing.T, c *accessCase, admission string) {
	t.Helper()
	ctx := testwait.Context(t)
	entry, found, err := c.rig.deps.sessions.StoredByWriter(ctx, s.id)
	if err != nil || !found {
		t.Fatalf("read the session's entry: found %t, %v", found, err)
	}
	entry.AdmissionToken = admission
	if _, _, err := c.rig.deps.sessions.PutWithin(ctx, s.id, entry, nil); err != nil {
		t.Fatalf("store the session's entry as another build did: %v", err)
	}
}

// TestAnEntryThatNamesAPrincipalAndNoKeyIsHeldForThatPrincipal: an earlier build that registered a
// session with a broker token while the store was missing left the key out of its admission token.
// The principal goes on with any key, and a stranger waits: no key of his is the session's first.
func TestAnEntryThatNamesAPrincipalAndNoKeyIsHeldForThatPrincipal(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner, stranger := ownerOf(c), strangerTo(t)
			sessions := map[string]storelessSession{}
			for i, request := range sessionRequests {
				s := storelessSession{fmt.Sprintf("ses_storeless_%d", i), []string{"OSS", "PRIV"}}
				s.startWith(t, c, owner.token(c, s.id, s.projects...))
				s.admittedAs(t, c, session.NewAdmissionToken("person:"+owner.person, ""))
				sessions[request.name] = s
			}
			listener.lose(t, c)
			for _, request := range sessionRequests {
				t.Run(request.name, func(t *testing.T) {
					t.Parallel()
					s := sessions[request.name]
					request.requireRefused(t, c, stranger, stranger.token(c, s.id, s.projects...), s, s.projects)
					again := keyHolder{owner.person, ciphertokentest.NewCaller(t)}
					token := again.token(c, s.id, s.projects...)
					requireWarned(t, claimRequest.send(t, c, again, token, s, s.projects), knownBucketNotOpenRefusal, "a claim with another key of the principal")
					requireWarned(t, registrationRequest.send(t, c, again, token, s, s.projects), knownBucketNotOpenWarning, "a registration with another key of the principal")
				})
			}
		})
	}
}

// TestAStrangerRenewsNothingThroughAnOutageWithoutTheKnownSessionStore: a registration needs a list
// that cannot be read, so it is answered 503 whoever makes it. The session's own renews its entry and
// its presence record, and a stranger's, whose token names the session's own projects, does not.
func TestAStrangerRenewsNothingThroughAnOutageWithoutTheKnownSessionStore(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner, stranger := ownerOf(c), strangerTo(t)
			s := storelessSession{"ses_storeless_outage", []string{"OSS"}}
			s.startWith(t, c, owner.token(c, s.id, s.projects...))
			listener.lose(t, c)
			asked := c.blind()
			register := func(by keyHolder) *httptest.ResponseRecorder {
				return by.call(t, c, by.token(c, s.id, s.projects...), http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", asked))
			}

			before := s.state(t, c)
			requireStoreMissing(t, register(stranger), "a stranger's registration through the outage")
			requireSameState(t, s.state(t, c), before)
			own := register(owner)
			requireStatus(t, own, http.StatusServiceUnavailable, "the session's own registration through the outage")
			if after := s.state(t, c); after.UpdatedAt <= before.UpdatedAt || after.Presence <= before.Presence {
				t.Errorf("after the session's own registration (%s) its entry is of %d and its presence record at %d, want both renewed since %d and %d",
					strings.TrimSpace(own.Body.String()), after.UpdatedAt, after.Presence, before.UpdatedAt, before.Presence)
			}
		})
	}
}

// blind takes away the list that a listener judges a registration's topics by, and answers a topic
// that needs it: that of the private projects, or at an edge that of a project's repositories.
func (c *accessCase) blind() (topic string) {
	if c.private != nil {
		c.private.private.view.Store(nil)
		return contracts.DispatchRecordTopicPrefix + "PRIV.PRIV-9.plan.recorded"
	}
	c.rig.repositories.failWith(http.StatusServiceUnavailable)
	return edgeRowTwo
}

// TestAnOlderReleasesEntryLetsNobodyInWithoutTheKnownSessionStore: an older release's admission token
// names nobody, so without the store no request can be told from a stranger's, the session's own
// claim and registration included.
func TestAnOlderReleasesEntryLetsNobodyInWithoutTheKnownSessionStore(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner, stranger := ownerOf(c), strangerTo(t)
			type row struct {
				name    string
				by      keyHolder
				request sessionRequest
				session storelessSession
			}
			var rows []row
			add := func(name string, by keyHolder, requests ...sessionRequest) {
				for _, request := range requests {
					s := storelessSession{fmt.Sprintf("ses_storeless_%d", len(rows)), []string{"OSS", "PRIV"}}
					s.startWith(t, c, owner.token(c, s.id, s.projects...))
					s.nameNobody(t, c)
					rows = append(rows, row{request.name + " by " + name, by, request, s})
				}
			}
			add("a stranger", stranger, sessionRequests...)
			add("the session's own key", owner, claimRequest, registrationRequest)
			listener.lose(t, c)
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					row.request.requireRefused(t, c, row.by, row.by.token(c, row.session.id, row.session.projects...), row.session, row.session.projects)
				})
			}
		})
	}
}

// TestAnOlderReleasesEntryLetsTheSessionInAgain: the session of an older release's entry registers
// once that entry is past its lifetime, or once the store is open with the session's record, which
// then tells the session's key from a stranger's.
func TestAnOlderReleasesEntryLetsTheSessionInAgain(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		for _, opens := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/opened again with the session's record: %t", listener, opens), func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				owner, stranger := ownerOf(c), strangerTo(t)
				s := storelessSession{"ses_storeless_older", []string{"OSS", "PRIV"}}
				token := owner.token(c, s.id, s.projects...)
				s.startWith(t, c, token)
				record, err := c.knownRecords(t).Get(s.id)
				if err != nil {
					t.Fatalf("read the session's known-session record: %v", err)
				}
				s.nameNobody(t, c)
				listener.lose(t, c)

				if opens {
					c.openStore(t)
					if _, err := c.knownRecords(t).Put(s.id, record.Value()); err != nil {
						t.Fatalf("store the session's known-session record again: %v", err)
					}
					before := s.state(t, c)
					refused := s.registers(t, c, stranger, stranger.token(c, s.id, s.projects...), s.projects...)
					requireStatus(t, refused, http.StatusForbidden, "a stranger's registration")
					requireSameState(t, s.state(t, c), before)
					requireStatus(t, claimRequest.send(t, c, owner, token, s, s.projects), http.StatusOK, "the session's own claim")
				} else {
					c.endEntries()
				}
				requireStatus(t, s.registers(t, c, owner, token, s.projects...), http.StatusOK, "the session's own registration")
			})
		}
	}
}

// TestAnEntryThatARoleClaimAloneWroteTakesItsFirstRegistration: such an entry has no admission token,
// so it has no owner yet.
func TestAnEntryThatARoleClaimAloneWroteTakesItsFirstRegistration(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			owner := ownerOf(c)
			s := storelessSession{"ses_storeless_claimed", []string{"OSS"}}
			if _, _, _, err := c.rig.deps.sessions.PutClearingGap(testwait.Context(t), s.id, "test-machine", true); err != nil {
				t.Fatalf("store the entry of a role claim: %v", err)
			}
			if held := s.state(t, c); !held.Found || held.AdmissionToken != "" {
				t.Fatalf("UNKNOWN: the role claim's entry is %+v, want one with no admission token", held)
			}
			listener.lose(t, c)

			answer := s.registers(t, c, owner, owner.token(c, s.id, s.projects...), s.projects...)
			requireWarned(t, answer, knownBucketNotOpenWarning, "the session's registration")
			if after := s.state(t, c); !slices.Equal(after.Projects, s.projects) {
				t.Errorf("the session's entry names %v, want %v", after.Projects, s.projects)
			}
		})
	}
}
