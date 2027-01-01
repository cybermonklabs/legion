//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type mailAuthorizationRecord struct {
	Revision uint64
	Value    string
	Missing  bool
}

func mailAuthorizationState(t *testing.T, rig *privateRig, id string) map[string]mailAuthorizationRecord {
	t.Helper()
	state := make(map[string]mailAuthorizationRecord)
	for _, bucket := range []string{bus.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		kv, err := rig.harness.client.JS().KeyValue(bucket)
		if errors.Is(err, nats.ErrBucketNotFound) {
			state[bucket] = mailAuthorizationRecord{Missing: true}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		row, err := kv.Get(id)
		if errors.Is(err, nats.ErrKeyNotFound) {
			state[bucket] = mailAuthorizationRecord{Missing: true}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		state[bucket] = mailAuthorizationRecord{Revision: row.Revision(), Value: string(row.Value())}
	}
	return state
}

func mailAuthorizationFilters(t *testing.T, rig *privateRig, id string) []string {
	t.Helper()
	info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), id)
	if err != nil {
		t.Fatal(err)
	}
	return append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)
}

func mailAuthorizationClaimant(t *testing.T, rig *privateRig, projects ...string) (string, listenerwire.SubscribeResponse) {
	t.Helper()
	token := rig.personToken(privOwner, projects...)
	body := fmt.Sprintf(`{"session_id":%q,"title":"private claimant title","dir":"/private/claimant","topics":[%q,"notifications.team.authorization"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, privOwner, privTopic)
	registration := rig.call(t, http.MethodPost, token, subscribeRoute, body)
	requireStatus(t, registration, http.StatusOK, "register the claimant")
	var answer listenerwire.SubscribeResponse
	if err := json.Unmarshal(registration.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.claimAs(t, token, privOwner, privRole), http.StatusOK, "claim the private role")
	return token, answer
}

func TestAPublicRoleClaimCannotRefreshAHiddenClaimant(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		for _, unknown := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/unknown=%t", path, unknown), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				mailAuthorizationClaimant(t, rig, "PRIV")
				rig.makePrivate(t, "PRIV")
				if unknown {
					rig.private.view.Store(nil)
				}
				body := fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner)
				for name, call := range rig.services(t) {
					before := mailAuthorizationState(t, rig, privOwner)
					filters := mailAuthorizationFilters(t, rig, privOwner)
					answer := call(http.MethodPost, path, body)
					if unknown {
						requirePrivateProjectsUnknown(t, answer, name+" claiming with an unknown private list")
					} else {
						requireStatus(t, answer, http.StatusNotFound, name+" claiming for a hidden session")
					}
					if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
						t.Errorf("%s changed the hidden claimant's entry, interests or known record: before %+v, after %+v", name, before, after)
					}
					if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
						t.Errorf("%s changed the hidden claimant's consumer: %v -> %v", name, filters, after)
					}
					if holder := rig.holder(t, "authorization-lead"); holder != "" {
						t.Errorf("%s gave the public role to %s", name, holder)
					}
				}
			})
		}
	}
}

func TestAPublicRoleClaimFiltersItsMergedInterestsAndRefreshesItsOwnScope(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		for _, mixed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mixed=%t", path, mixed), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				projects := []string{"PRIV"}
				if mixed {
					projects = append(projects, "PUB")
				}
				mailAuthorizationClaimant(t, rig, projects...)
				rig.makePrivate(t, "PRIV")
				body := fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner)
				if mixed {
					answer := rig.callShared(t, http.MethodPost, path, body)
					requireStatus(t, answer, http.StatusOK, "a visible mixed-scope claimant")
					if strings.Contains(answer.Body.String(), "PRIV") || strings.Contains(answer.Body.String(), privRole) {
						t.Errorf("the public role answer exposes private interests: %s", answer.Body.String())
					}
				}
				reduced := "authorization-reduced-scope"
				claims := sessionAnswer(privOwner, "outside@example.com", rig.caller.JKT())
				claims.Projects, claims.IssuedProjects = []string{}, projects
				checked := claims.ProjectsCheckedAt
				rig.broker.Says(reduced, claims)
				answer := rig.call(t, http.MethodPost, reduced, path, body)
				requireStatus(t, answer, http.StatusOK, "the claimant's own public claim after losing every project")
				var result roleSetResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(answer.Body.String(), "PRIV") || strings.Contains(answer.Body.String(), privRole) || !slices.Contains(result.Topics, "notifications.team.authorization") {
					t.Errorf("the role answer did not filter the merged interests: %s", answer.Body.String())
				}
				entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
				if err != nil || !found || !entry.BrokerToken || !slices.Equal(entry.Projects, projects) || !slices.Equal(entry.RefusedProjects, projects) || entry.ProjectsCheckedAt != checked {
					t.Errorf("the landed own claim did not record the token's projects %v as refused with their original check: %+v, %t, %v", projects, entry, found, err)
				}
				if _, shown := listed(t, rig.callShared(t, http.MethodGet, "/v1/sessions", ""))[privOwner]; shown != mixed {
					t.Errorf("the shared key reads the claimant of %v in the list of sessions %t, want %t", projects, shown, mixed)
				}
				if holder := rig.holder(t, "authorization-lead"); holder != privOwner {
					t.Errorf("the own public claim holds %q, want %s", holder, privOwner)
				}
				dispatch := rig.callDispatch(t, http.MethodPost, path, body)
				requireStatus(t, dispatch, http.StatusOK, "Dispatch's public claim")
				if !strings.Contains(dispatch.Body.String(), privRole) {
					t.Errorf("Dispatch lost the private interest in its answer: %s", dispatch.Body.String())
				}
			})
		}
	}
}

func TestARefusedPrivateRegistrationChecksContinuityBeforeCleanup(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"", "interest", "known", "damaged-known", "private-list"} {
		t.Run("missing="+missing, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			if missing == "private-list" {
				rig.private.view.Store(nil)
			} else if missing != "" {
				bucket := bus.InterestBucket
				if missing != "interest" {
					bucket = bus.KnownSessionBucket
				}
				kv, err := rig.harness.client.JS().KeyValue(bucket)
				if err != nil {
					t.Fatal(err)
				}
				if missing == "damaged-known" {
					if _, err := kv.Put(privOwner, []byte(`{"key_thumbprint":`)); err != nil {
						t.Fatal(err)
					}
				} else if err := kv.Delete(privOwner); err != nil {
					t.Fatal(err)
				}
			}
			body := consumerRegistration(privOwner, "epoch-1", privTopic)
			calls := rig.services(t)
			stranger := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(privOwner, "another@example.com", stranger.JKT())
			claims.Projects = []string{}
			rig.broker.Says("authorization-other-key", claims)
			if missing == "" || missing == "interest" || missing == "private-list" {
				calls["another key and person naming the same session"] = func(method, path, body string) *httptest.ResponseRecorder {
					answer := httptest.NewRecorder()
					rig.handler.ServeHTTP(answer, brokerTokenRequest(t, stranger, method, path, "authorization-other-key", body))
					return answer
				}
			}
			counted, refused := countsRefusals(rig.deps), int64(0)
			for name, call := range calls {
				before := mailAuthorizationState(t, rig, privOwner)
				filters := mailAuthorizationFilters(t, rig, privOwner)
				answer := call(http.MethodPost, subscribeRoute, body)
				requireStatus(t, answer, http.StatusForbidden, name)
				refused++
				counted(t, refusal.RegistrationNotProven, refused)
				if holder := rig.holder(t, privRole); holder != privOwner {
					t.Errorf("%s released the private role: holder %q", name, holder)
				}
				if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
					t.Errorf("%s changed stored session state: before %+v, after %+v", name, before, after)
				}
				if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
					t.Errorf("%s changed the consumer filter: %v -> %v", name, filters, after)
				}
			}
		})
	}
}

func stopKnownRecord(t *testing.T, rig *privateRig, sessionID string, read func(ctx context.Context, n int) error) {
	t.Helper()
	reads := &knownLeaderReads{}
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
	reads.open(t, rig.url)
	reads.arm(sessionID, read, nil)
	rig.rebuildRoutes()
}

func failedKnownRead(context.Context, int) error { return errors.New("known leader read failed") }

func TestAnAgentKeepsItsEntryAndRoleWhileNeitherTheListNorItsRecordCanBeRead(t *testing.T) {
	t.Parallel()
	const another = "ses_outage_another_agent"
	for _, row := range []struct {
		name string
		lose func(*testing.T, outageHolder) (reads <-chan context.Context, fake *clocktest.Fake)
	}{
		{"its record's read fails", func(t *testing.T, holder outageHolder) (<-chan context.Context, *clocktest.Fake) {
			stopKnownRecord(t, holder.privateRig, privIntruder, failedKnownRead)
			return nil, nil
		}},
		{"nobody answers its record's read", func(t *testing.T, holder outageHolder) (<-chan context.Context, *clocktest.Fake) {
			reads, fake := make(chan context.Context, 8), clocktest.New(time.Unix(0, 0))
			stopKnownRecord(t, holder.privateRig, privIntruder, func(ctx context.Context, _ int) error {
				reads <- ctx
				<-ctx.Done()
				return ctx.Err()
			})
			holder.deps.clock = fake
			return reads, fake
		}},
		{"the bucket of the records is gone", func(t *testing.T, holder outageHolder) (<-chan context.Context, *clocktest.Fake) {
			mailAuthorizationKnownStore(t, holder.privateRig, knownStoreGone)
			return nil, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, blind := newOutageHolder(t, true)
			other := newPrivateRigWith(t, privateRigOptions{url: holder.url, noBucket: true})
			other.read(t)
			requireStatus(t, other.call(t, http.MethodPost, other.namedToken(another, "INFRA"), subscribeRoute, consumerRegistration(another, "epoch-1", releaseKeptTopic)), http.StatusOK, "the other agent's registration")
			holder.lapse(t, holder.own)
			entry, err := holder.deps.sessions.Get(privIntruder)
			if err != nil {
				t.Fatal(err)
			}
			entry.UpdatedAt = time.Now().Add(-2 * session.LiveWindow).UnixMilli()
			putRecord(t, holder.harness.client, privIntruder, entry)
			lapsed := epochLeaderClaim(t, holder.deps.registry, holder.own)
			reads, fake := row.lose(t, holder)
			blind()

			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- holder.register(t, holdingProcess, nil, []string{"notifications.dispatch.issue.PUB.PUB-1"})
			}()
			if fake != nil {
				read := testwait.Receive(t, "the read of the agent's record to start", reads)
				share := holder.deps.registrationBudgetOr() / outageReadShare
				fake.Advance(share)
				if read.Err() == nil {
					t.Errorf("the read of the agent's record still runs after %s, want it ended by then", share)
					fake.Advance(holder.deps.registrationBudgetOr())
				}
			}
			requirePrivateListOutage(t, testwait.Receive(t, "the answer to the heartbeat", answered), "the heartbeat")

			renewed, found, err := holder.deps.sessions.StoredByWriter(testwait.Context(t), privIntruder)
			if err != nil || !found || renewed.UpdatedAt <= entry.UpdatedAt {
				t.Errorf("the agent's entry is %+v (found %t, %v), want it renewed after %d", renewed, found, err, entry.UpdatedAt)
			}
			renewed.UpdatedAt = entry.UpdatedAt
			if !reflect.DeepEqual(renewed, entry) {
				t.Errorf("the heartbeat changed the agent's entry from %+v to %+v, want the renewal alone", entry, renewed)
			}
			if claim := epochLeaderClaim(t, holder.deps.registry, holder.own); claim.RenewedAt <= lapsed.RenewedAt {
				t.Errorf("%s was last renewed at %d, want it renewed after %d", holder.own, claim.RenewedAt, lapsed.RenewedAt)
			}
			answer := other.call(t, http.MethodPost, other.namedToken(another, "INFRA"), "/v1/roles/set", string(mustJSON(t, map[string]any{"session_id": another, "role": holder.own, "client_instance_id": "another-process", "soft": true})))
			requireStatus(t, answer, http.StatusConflict, "another agent's claim of "+holder.own)
			if claim := epochLeaderClaim(t, holder.deps.registry, holder.own); !claim.HeldByClaimant(privIntruder, holdingProcess) {
				t.Errorf("%s's claim is %+v after another agent asked for it, want the first agent's", holder.own, claim)
			}
		})
	}
}

func TestARefusedClaimAfterAnOutageNamesNothingOfAPrivateProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		epochs map[string]uint64
		topics []string
		named  string
	}{
		{name: "a role", epochs: map[string]uint64{privRole: 7}, named: privRole},
		{name: "a topic", topics: []string{privTopic}, named: privTopic},
	} {
		for _, unread := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/unread record %t", row.name, unread), func(t *testing.T) {
				t.Parallel()
				rig, blind, see := newPrivateOutageRig(t)
				holder := outageHolder{privateRig: rig, own: "legion-infra-infra-3-architect"}
				rig.makePrivate(t, "PRIV")
				requireStatus(t, holder.register(t, holdingProcess, nil, nil), http.StatusOK, "the registration before the outage")
				mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, holder.own)
				holder.lapse(t, holder.own)
				holder.rewrite(t, holder.own, func(claim *store.RoleClaim) { claim.ClientInstanceID = "another-process" })
				if unread {
					stopKnownRecord(t, rig, privIntruder, failedKnownRead)
				}
				blind()
				requirePrivateListOutage(t, holder.register(t, holdingProcess, row.epochs, row.topics), "the heartbeat")
				see()

				answer := rig.callShared(t, http.MethodPost, "/v1/roles/set", string(mustJSON(t, map[string]any{"session_id": privIntruder, "role": holder.own, "client_instance_id": "a-third-process", "soft": true})))

				requireStatus(t, answer, http.StatusConflict, "a third process's claim of "+holder.own)
				if body := answer.Body.String(); !strings.Contains(body, grantGuardPrefix) || !strings.Contains(body, errPrivateProjectsUnknown.Error()) || strings.Contains(body, privRole) || strings.Contains(body, "issue.PRIV") {
					t.Errorf("the refusal reads %s, want the guard's with the outage's general cause, and no name of PRIV's", body)
				}
				lines := linesIn(rig.harness.logs.String(), "listener could not read which projects are private, which the registration needs; the registration is refused 503", map[string]any{"level": "WARN"})
				if len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), row.named) {
					t.Errorf("the outage logged %v, want one line that names %s", lines, row.named)
				}
			})
		}
	}
}

type unrenewedRig struct {
	*privateRig
	blind, see func()
}

func (r unrenewedRig) losesKnownRecord(t *testing.T) (mend func()) {
	t.Helper()
	known := r.deps.known
	stopKnownRecord(t, r.privateRig, privIntruder, failedKnownRead)
	return func() {
		r.deps.known = known
		r.rebuildRoutes()
	}
}

func (r unrenewedRig) losesRoleBucket(t *testing.T) (mend func()) {
	t.Helper()
	answering := registryRoleKV(t, r.deps.registry)
	failRoleClaimReads(t, r.deps.registry)
	return func() { setRegistryRoleKV(t, r.deps.registry, answering) }
}

func (r unrenewedRig) limits(t *testing.T, bucket string) (mend func()) {
	t.Helper()
	return limitMessageSize(t, r.relayRig, "KV_"+bucket, 64)
}

func (r unrenewedRig) losesConsumerGrant(*testing.T) (mend func()) {
	set := func(until time.Time) {
		r.deps.consumers.grantMu.Lock()
		defer r.deps.consumers.grantMu.Unlock()
		r.deps.consumers.noGrantUntil = until
	}
	set(r.deps.consumers.now().Add(time.Hour))
	return func() { set(time.Time{}) }
}

// TestARegistrationAnswered503KeepsItsRoleFromASecondProcess: a session's first process runs and holds a
// role, and the last renewal of its claim is older than the live window. Its next registration is refused
// before it renews the claim, and then a second process of the session claims the role. After a 503 the
// second process is refused. After a 403, and after the 503 to a caller that the listener's copy of the
// session's entry does not name, it is given the role.
func TestARegistrationAnswered503KeepsItsRoleFromASecondProcess(t *testing.T) {
	t.Parallel()
	const own, followed = "legion-infra-infra-3-architect", "notifications.team.authorization"
	for _, row := range []struct {
		name             string
		shared, stranger bool
		asks             string
		plant            func(unrenewedRig, *testing.T) (mend func())
		status           int
		cause            refusal.Cause
		given            bool
	}{
		{name: "its known-session record cannot be read", plant: unrenewedRig.losesKnownRecord,
			status: http.StatusServiceUnavailable, cause: refusal.KnownRecordUnreadable},
		{name: "its recorded projects cannot be narrowed", plant: func(r unrenewedRig, t *testing.T) func() { return r.limits(t, bus.SessionBucket) },
			status: http.StatusServiceUnavailable, cause: refusal.RegistrationRepairFailed},
		{name: "without a token, neither the list nor its known-session record can be read", shared: true, asks: "notifications.dispatch.issue.PUB.PUB-1",
			plant: func(r unrenewedRig, t *testing.T) func() {
				mend := r.losesKnownRecord(t)
				r.blind()
				return func() { r.see(); mend() }
			},
			status: http.StatusServiceUnavailable, cause: refusal.PrivateProjectsUnknown},
		{name: "a role that its token does not name cannot be released", plant: unrenewedRig.losesRoleBucket,
			status: http.StatusServiceUnavailable, cause: refusal.EdgeBusUnavailable},
		{name: "a role that its token does not name cannot be released after its topic is refused", asks: privTopic, plant: unrenewedRig.losesRoleBucket,
			status: http.StatusServiceUnavailable, cause: refusal.EdgeBusUnavailable},
		{name: "a stored topic cannot be removed after its topic is refused", asks: privTopic,
			plant:  func(r unrenewedRig, t *testing.T) func() { return r.limits(t, bus.InterestBucket) },
			status: http.StatusServiceUnavailable, cause: refusal.RegistrationRepairFailed},
		{name: "the listener may give it no consumer", plant: unrenewedRig.losesConsumerGrant,
			status: http.StatusServiceUnavailable, cause: refusal.NoGrant},
		{name: "control: its topic is refused", asks: privTopic,
			status: http.StatusForbidden, cause: refusal.TopicNotInProject, given: true},
		{name: "control: another caller registers it while its known-session record cannot be read", stranger: true, plant: unrenewedRig.losesKnownRecord,
			status: http.StatusServiceUnavailable, cause: refusal.KnownRecordUnreadable, given: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			private, blind, see := newPrivateOutageRig(t)
			rig := unrenewedRig{private, blind, see}
			rig.makePrivate(t, "PRIV")
			c := &accessCase{private: private, rig: private.edgeRig}
			as := func(by keyHolder, projects ...string) func(path string, body map[string]any) *httptest.ResponseRecorder {
				return func(path string, body map[string]any) *httptest.ResponseRecorder {
					body["session_id"] = privIntruder
					if row.shared {
						return rig.callShared(t, http.MethodPost, path, string(mustJSON(t, body)))
					}
					return by.call(t, c, by.token(c, privIntruder, projects...), http.MethodPost, path, string(mustJSON(t, body)))
				}
			}
			registration := func(topics ...string) map[string]any {
				return map[string]any{"topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "client_instance_id": holdingProcess}
			}
			owner, roles, topics := ownerOf(c), []string{own, privRole}, []string{followed, privTopic}
			if row.shared {
				roles, topics = roles[:1], topics[:1]
			}
			requireStatus(t, as(owner, "INFRA", "PRIV")(subscribeRoute, registration(topics...)), http.StatusOK, "the first process's registration")
			for _, role := range roles {
				mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, role)
			}
			outageHolder{privateRig: private}.lapse(t, own)
			mend := func() {}
			if row.plant != nil {
				mend = row.plant(rig, t)
			}
			by := owner
			if row.stranger {
				by = strangerTo(t)
			}
			asked := []string{followed}
			if row.asks != "" {
				asked = append(asked, row.asks)
			}

			refused := as(by, "INFRA")(subscribeRoute, registration(asked...))
			mend()
			claimed := as(owner, "INFRA")("/v1/roles/set", map[string]any{"role": own, "client_instance_id": secondProcess, "soft": true})

			requireStatus(t, refused, row.status, "the first process's next registration")
			if !strings.Contains(refused.Body.String(), row.cause.String()) {
				t.Errorf("the registration is refused with %s, want %s", refused.Body.String(), row.cause)
			}
			status, holds := http.StatusConflict, holdingProcess
			if row.given {
				status, holds = http.StatusOK, secondProcess
			}
			if claimed.Code != status || row.given == strings.Contains(claimed.Body.String(), grantGuardPrefix) {
				t.Errorf("the second process's claim of %s is answered %d %s, want %d, by the grant guard %t", own, claimed.Code, claimed.Body.String(), status, !row.given)
			}
			if strings.Contains(claimed.Body.String(), privRole) {
				t.Errorf("the second process's claim of %s is answered %s, which names a role of PRIV", own, claimed.Body.String())
			}
			if claim := epochLeaderClaim(t, rig.deps.registry, own); claim.ClientInstanceID != holds {
				t.Errorf("the claim of %s names the process %q, want %q", own, claim.ClientInstanceID, holds)
			}
		})
	}
}

func TestAnUnreadKnownRecordCannotAuthorizePrivateCleanup(t *testing.T) {
	t.Parallel()
	for _, unopened := range []bool{false, true} {
		for _, asked := range []struct {
			name                         string
			explicit, blind, entryUnread bool
		}{
			{name: "explicit=false"}, {name: "explicit=true", explicit: true},
			{name: "explicit=true/unread-list", explicit: true, blind: true},
			{name: "explicit=true/unread-list/unread-entry", explicit: true, blind: true, entryUnread: true},
		} {
			t.Run(fmt.Sprintf("unopened=%t/%s", unopened, asked.name), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				mailAuthorizationClaimant(t, rig, "PRIV")
				rig.makePrivate(t, "PRIV")
				if unopened {
					mailAuthorizationKnownStore(t, rig, knownStoreGone)
				} else {
					mailAuthorizationKnownStore(t, rig, knownStoreUnanswered)
				}
				if asked.entryUnread {
					entries := &knownLeaderReads{}
					entries.openBucket(t, rig.url, bus.SessionBucket)
					(&accessCase{private: rig, rig: rig.edgeRig}).reopenSessions(t, entries.wrap)
					rig.rebuildRoutes()
					entries.arm(privOwner, func(context.Context, int) error { return errors.New("session leader read failed") }, nil)
				}
				before := mailAuthorizationState(t, rig, privOwner)
				filters := mailAuthorizationFilters(t, rig, privOwner)
				topics := []string{"notifications.team.authorization"}
				if asked.explicit {
					topics = []string{privTopic}
				}
				if asked.blind {
					rig.private.view.Store(nil)
				}
				rig.deps.registry.RecordRenewalFailures(privOwner, errors.New("a renewal that failed before"), []string{privRole}, nil)
				recorded, _ := rig.deps.registry.RenewalFailedWithin(privRole, privOwner, time.Hour)
				counted, cause := countsRefusals(rig.deps), refusal.KnownRecordUnreadable
				answer := rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(privOwner, "epoch-1", topics...))
				want, retry := http.StatusServiceUnavailable, "1"
				if !asked.entryUnread && (unopened || asked.blind) {
					want, retry, cause = http.StatusForbidden, "", refusal.RegistrationNotProven
				}
				requireStatus(t, answer, want, "cleanup with unread registration authority")
				if asked.entryUnread {
					cause = refusal.PrivateProjectsUnknown
					requirePrivateListOutage(t, answer, "cleanup with neither the list nor the entry read")
					lines := linesIn(rig.harness.logs.String(), "listener could read neither which projects are private nor who may register the session", map[string]any{"level": "WARN"})
					if len(lines) != 1 || !unopened && !strings.Contains(fmt.Sprint(lines[0]["authority_error"]), "known leader read failed") || !strings.Contains(fmt.Sprint(lines[0]["authority_error"]), "session leader read failed") {
						t.Errorf("the outage logged %v, want one line that names both failed reads", lines)
					}
				}
				counted(t, cause, 1)
				if after, _ := rig.deps.registry.RenewalFailedWithin(privRole, privOwner, time.Hour); !reflect.DeepEqual(after, recorded) {
					t.Errorf("the unread record permitted a new renewal failure of %s: before %+v, after %+v", privRole, recorded, after)
				}
				if got := answer.Header().Get("Retry-After"); got != retry {
					t.Errorf("the unread authority answer %d has Retry-After %q, want %q", answer.Code, got, retry)
				}
				if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
					t.Errorf("the unread record permitted mutation: before %+v, after %+v", before, after)
				}
				if holder := rig.holder(t, privRole); holder != privOwner {
					t.Errorf("the unread record permitted private role release: %q", holder)
				}
				if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
					t.Errorf("the unread record permitted a consumer change: %v -> %v", filters, after)
				}
			})
		}
	}
}

func TestASessionWithNoTokenIsGrantedNoPrivateTopicWhileTheKnownStoreIsClosed(t *testing.T) {
	t.Parallel()
	const open, followed = "ses_shared_while_the_store_is_closed", "notifications.team.open"
	for _, state := range []string{knownStoreGone, knownStoreNotOpen} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(open, "epoch-1", followed)), http.StatusOK, "register the session with no token of its own")
			rig.makePrivate(t, "PRIV")
			mailAuthorizationKnownStore(t, rig, state)
			before, filters := mailAuthorizationState(t, rig, open), mailAuthorizationFilters(t, rig, open)

			answer := rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(open, "epoch-1", followed, privTopic))

			requireStatus(t, answer, http.StatusServiceUnavailable, "the registration that asks for a private project's topic")
			if retry := answer.Header().Get("Retry-After"); retry != "1" || !strings.Contains(answer.Body.String(), listenerwire.CodeKnownRecordUnreadable) {
				t.Errorf("the registration is answered %s with Retry-After %q, want %s with Retry-After 1", answer.Body.String(), retry, listenerwire.CodeKnownRecordUnreadable)
			}
			if after := mailAuthorizationState(t, rig, open); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused registration changed the stored state: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, open); !slices.Equal(after, filters) {
				t.Errorf("the refused registration changed the consumer: %v -> %v", filters, after)
			}
		})
	}
}

func TestAnAuthorizedPrivateRefusalPreservesPublicFollowsAndCanRegisterAgain(t *testing.T) {
	t.Parallel()
	for _, proof := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement-with-proof=%t", proof), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			_, prior := mailAuthorizationClaimant(t, rig, "PRIV")
			caller := rig.caller
			if proof {
				caller = ciphertokentest.NewCaller(t)
			}
			claims := sessionAnswer(privOwner, "outside@example.com", caller.JKT())
			if proof {
				claims = serviceAnswer(privOwner, "authorization-replacement", caller.JKT())
			}
			claims.Projects = []string{}
			rig.broker.Says("authorization-narrowed-owner", claims)
			rig.makePrivate(t, "PRIV")
			register := func(topics []string) *httptest.ResponseRecorder {
				body := map[string]any{"session_id": privOwner, "topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}
				if proof {
					body["registration_proof"] = prior.RegistrationProof
				}
				data, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, subscribeRoute, "authorization-narrowed-owner", string(data)))
				return answer
			}
			if proof && prior.RegistrationProof == "" {
				t.Fatal("the registration issued no proof")
			}
			requireStatus(t, register([]string{privTopic}), http.StatusForbidden, "the authorized private-topic refusal")
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), privOwner)
			if err != nil || slices.Contains(row.Topics, privTopic) || !slices.Contains(row.Topics, "notifications.team.authorization") {
				t.Errorf("the authorized cleanup did not preserve public interests: %+v, %v", row, err)
			}
			if holder := rig.holder(t, privRole); holder != "" {
				t.Errorf("the narrowed owner retained the private role: %q", holder)
			}
			requireStatus(t, register([]string{"notifications.team.authorization"}), http.StatusOK, "the authorized registration after dropping the refused topic")
		})
	}
}

func TestPublicMailDoesNotReturnAnotherSessionsPrivateSenderMetadata(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"publish", "send", "role", "handoff"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			owner, _ := mailAuthorizationClaimant(t, rig, "PRIV")
			requireStatus(t, rig.callDispatch(t, http.MethodPost, subscribeRoute, consumerRegistration("ses_authorization_recipient", "epoch-1")), http.StatusOK, "register the public recipient")
			const publicRole = "authorization-public-role"
			requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/roles/set", `{"session_id":"ses_authorization_recipient","role":"`+publicRole+`"}`), http.StatusOK, "claim the public destination role")
			if route == "handoff" {
				agent := legionAgentEntry("ses_authorization_handoff", "PUB-31", "implementer")
				agents := withLegionAgent(t, rig.deps, agent)
				stateAnswering(t, agents, agent.LegionProject, true)
				rig.rebuildRoutes()
			}
			rig.makePrivate(t, "PRIV")
			path := publishRoute
			body := map[string]any{"topic": "notifications.team.authorization", "source_session": privOwner, "message": "public words", "idempotency_key": "authorization-" + route}
			switch route {
			case "send", "handoff":
				path = sendRoute
				delete(body, "topic")
				body["target_session"] = "ses_authorization_recipient"
				if route == "handoff" {
					body["target_session"] = "ses_authorization_handoff"
				}
			case "role":
				body["topic"] = contracts.RoleTopicPrefix + publicRole
				body["connected_only"] = false
			}
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			member := rig.call(t, http.MethodPost, owner, path, string(data))
			if member.Code != http.StatusOK && member.Code != http.StatusAccepted {
				t.Fatalf("the member's public mail: %d %s", member.Code, member.Body.String())
			}
			for _, hidden := range []string{privRole, "private claimant title", "/private/claimant"} {
				if strings.Contains(member.Body.String(), hidden) {
					t.Errorf("the member's public mail was stored with %q: %s", hidden, member.Body.String())
				}
			}
			for _, unknown := range []bool{false, true} {
				if unknown && route == "handoff" {
					continue
				}
				if unknown {
					rig.private.view.Store(nil)
				}
				for name, call := range rig.services(t) {
					for _, duplicate := range []bool{false, true} {
						request := strings.ReplaceAll(string(data), "public words", "outsider words")
						if !duplicate {
							request = strings.ReplaceAll(request, "authorization-"+route, fmt.Sprintf("authorization-fresh-%s-%s-%t", route, strings.ReplaceAll(name, " ", "-"), unknown))
						}
						answer := call(http.MethodPost, path, request)
						if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
							t.Fatalf("%s unknown=%t duplicate=%t: %d %s", name, unknown, duplicate, answer.Code, answer.Body.String())
						}
						for _, hidden := range []string{privRole, "private claimant title", "/private/claimant", "public words"} {
							if strings.Contains(answer.Body.String(), hidden) {
								t.Errorf("%s unknown=%t duplicate=%t returned %q: %s", name, unknown, duplicate, hidden, answer.Body.String())
							}
						}
					}
				}
			}
			control := rig.callDispatch(t, http.MethodPost, path, string(data))
			if control.Code != http.StatusOK && control.Code != http.StatusAccepted || !strings.Contains(control.Body.String(), "public words") {
				t.Errorf("Dispatch lost access to the stored public mail: %d %s", control.Code, control.Body.String())
			}
			for _, hidden := range []string{privRole, "private claimant title", "/private/claimant"} {
				if strings.Contains(control.Body.String(), hidden) {
					t.Errorf("the stored public mail holds %q: %s", hidden, control.Body.String())
				}
			}
		})
	}
}

func TestAnUnknownReplyQuoteWaitsForTheOriginalProjectCheck(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	data := dispatchEventFrame(t, "PUB", "comment.created", json.RawMessage(
		`{"id":"c-1","body":"public reply","reply_block":{"node":"comment/11111111-1111-4111-8111-111111111111#quoted","block_id":"quoted","text":"private quote","quote":"private quote"}}`), contracts.LegacyAgentSubject(privOwner), "")
	if strings.Contains(string(data), "reply_block_projects") {
		t.Fatal("the legacy reply unexpectedly names its quote's projects")
	}
	for _, row := range []struct {
		name     string
		checked  int64
		projects []string
		unknown  bool
		want     frameAction
		quote    bool
	}{
		{"missing check", 0, []string{"PUB", "PRIV"}, false, frameGiveBack, false},
		{"expired check", time.Now().Add(-10 * time.Minute).UnixMilli(), []string{"PUB", "PRIV"}, false, frameGiveBack, false},
		{"unknown private list", time.Now().UnixMilli(), []string{"PUB"}, true, frameGiveBack, false},
		{"fresh narrowed scope", time.Now().UnixMilli(), []string{"PUB"}, false, framePass, false},
		{"fresh member", time.Now().UnixMilli(), []string{"PUB", "PRIV"}, false, framePass, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := rig.deps.sessions.Put(privOwner, session.SessionEntry{MachineID: "test-machine", Projects: row.projects, BrokerToken: true, ProjectsCheckedAt: row.checked}); err != nil {
				t.Fatal(err)
			}
			private := listedCopy("PRIV")
			if row.unknown {
				private.view.Store(nil)
			}
			relays := &sessionRelays{sessions: rig.deps.sessions, private: private}
			verdict := relays.privateWithholds(privOwner, bus.SessionMessage{Subject: contracts.LegacyAgentSubject(privOwner), Data: data})
			if verdict.action != row.want {
				t.Fatalf("the public reply has action %d (%q), want %d", verdict.action, verdict.reason, row.want)
			}
			if row.want == framePass {
				shown := string(verdict.data(data))
				if !strings.Contains(shown, "public reply") || strings.Contains(shown, "private quote") != row.quote {
					t.Errorf("the public reply's projection is %s", shown)
				}
			}
		})
	}
}

func TestAnOwnPublicRoleClaimOmitsUnjudgedTopicsAfterItLands(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			rig.private.view.Store(nil)
			claims := sessionAnswer(privOwner, "outside@example.com", rig.caller.JKT())
			claims.Projects = []string{}
			rig.broker.Says("authorization-unknown-list-owner", claims)
			answer := rig.call(t, http.MethodPost, "authorization-unknown-list-owner", path, fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner))
			requireStatus(t, answer, http.StatusOK, "the owner's public role claim with an unknown private list")
			var result roleSetResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(answer.Body.String(), "PRIV") || strings.Contains(answer.Body.String(), privRole) || !slices.Contains(result.Topics, "notifications.team.authorization") {
				t.Errorf("the landed public claim did not omit only unjudged topics: %s", answer.Body.String())
			}
			if holder := rig.holder(t, "authorization-lead"); holder != privOwner {
				t.Errorf("the public claim holds %q, want %s", holder, privOwner)
			}
		})
	}
}

func TestAKnownStoreOutageStillAdmitsAPublicRegistrationThatLosesNoPrivateScope(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const id = "ses_authorization_public"
	body := consumerRegistration(id, "epoch-1", "notifications.team.authorization")
	requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, body), http.StatusOK, "register a public session")
	rig.makePrivate(t, "PRIV")
	if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, body), http.StatusOK, "repeat a public registration while the known store is unavailable")
}

func TestALostProjectsRecordWaitsWhileTheKnownStoreIsClosedAndIsNeverDelivered(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	base := time.Now()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond, now: func() time.Time { return base.Add(time.Duration(offset.Load())) }})
	const sessionID, records = "ses_authorization_closed_store", contracts.DispatchRecordTopicPrefix + ">"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, base.UnixMilli(), "INFRA", "PRIV"), sessionID, records), http.StatusOK, "the registration that names PRIV")
	rig.makePrivate(t, "PRIV")
	record := func(identity string) contracts.Envelope {
		t.Helper()
		return storePrivateRecord(t, rig, "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded", "PRIV", "PRIV-1", "plan.recorded", identity)
	}
	loses := func() *httptest.ResponseRecorder {
		t.Helper()
		return rig.subscribe(t, mailTokenAt(rig, sessionID, rig.private.now().UnixMilli(), "INFRA"), sessionID, records)
	}
	open := rig.deps.known
	mailAuthorizationKnownStore(t, rig, knownStoreNotOpen)
	before := mailAuthorizationState(t, rig, sessionID)
	for _, after := range []time.Duration{time.Minute, mailProjectCheckLifetime} {
		offset.Store(int64(after))
		rig.read(t)
		requireStatus(t, loses(), http.StatusServiceUnavailable, fmt.Sprintf("the registration without PRIV %s after the check", after))
		if stored := mailAuthorizationState(t, rig, sessionID); !reflect.DeepEqual(stored, before) {
			t.Fatalf("the refused registration changed the session: before %+v, after %+v", before, stored)
		}
		if entry := leaderEntry(t, rig, sessionID); entry.ProjectsCheckedAt != base.UnixMilli() {
			t.Fatalf("the refused registration moved the entry's check to %d, want %d", entry.ProjectsCheckedAt, base.UnixMilli())
		}
		if after < mailProjectCheckLifetime {
			delivered := record("while-the-check-counts")
			requireFrames(t, standIn.receive(t, 1), delivered)
		}
	}

	record("after-nine-minutes")
	marker := rig.noneThroughMarker(t, standIn, sessionID)
	awaitConsumer(t, "PRIV's record to wait below the marker", rig, sessionID, func(info *nats.ConsumerInfo) bool {
		return info.NumAckPending == 1 && info.AckFloor.Stream < marker.seq && info.Delivered.Stream >= marker.seq
	})
	if got := rig.withheld(t, withheldPrivateProject); got != -1 {
		t.Fatalf("the waiting record counts as dropped: %d", got)
	}

	rig.deps.known = open
	rig.rebuildRoutes()
	requireStatus(t, loses(), http.StatusOK, "the registration without PRIV once the store is back")
	if entry := leaderEntry(t, rig, sessionID); !slices.Equal(entry.Projects, []string{"INFRA"}) {
		t.Fatalf("the session's entry names %v, want [INFRA]", entry.Projects)
	}
	awaitAcked(t, rig.consumers, sessionID, marker.seq)
	rig.noneThroughMarker(t, standIn, sessionID)
	rig.awaitWithheld(t, withheldPrivateProject, 1, "the record that waited")
}

func TestAKnownStoreGoneForGoodRefusesALosingRegistrationOnlyUntilTheEntryEnds(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_authorization_gone_store"
	for _, row := range []struct {
		name string
		ends func(t *testing.T, rig *privateRig, refused func())
	}{
		{"the server drops it", func(t *testing.T, rig *privateRig, _ func()) {
			stream := "KV_" + bus.SessionBucket
			keep := func(age, duplicates time.Duration) time.Duration {
				t.Helper()
				info, err := rig.harness.client.JS().StreamInfo(stream)
				if err != nil {
					t.Fatal(err)
				}
				config := info.Config
				config.MaxAge, config.Duplicates = age, duplicates
				testnats.UpdateStream(t, rig.harness.client.JS(), config)
				return info.Config.Duplicates
			}
			duplicates := keep(100*time.Millisecond, 100*time.Millisecond)
			testwait.Eventually(t, "the server to drop the session's entry", func() bool {
				_, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), sessionID)
				return err == nil && !found
			})
			keep(session.BucketMaxAge, duplicates)
		}},
		{"a repair wrote it again and its time is two hours old", func(t *testing.T, rig *privateRig, refused func()) {
			registered := leaderEntry(t, rig, sessionID).UpdatedAt
			if _, outcome, err := rig.deps.sessions.RewriteUnchanged(testwait.Context(t), sessionID, nil); outcome != session.RewriteLanded || err != nil {
				t.Fatalf("the repair's write of the entry: outcome %d, %v", outcome, err)
			}
			clock := rig.harness.sessionClock
			clock.StepWall(time.UnixMilli(registered).Add(session.BucketMaxAge - time.Millisecond).Sub(clock.Now()))
			refused()
			clock.StepWall(time.Millisecond)
			requireStatus(t, rig.claimAs(t, rig.namedToken(sessionID, "INFRA"), sessionID, "authorization-lead"), http.StatusServiceUnavailable, "the role claim without PRIV before a registration")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "INFRA", "PRIV"), sessionID, issueWild), http.StatusOK, "the registration that names PRIV")
			rig.makePrivate(t, "PRIV")
			mailAuthorizationKnownStore(t, rig, knownStoreGone)
			loses := func() *httptest.ResponseRecorder {
				t.Helper()
				return rig.subscribe(t, rig.namedToken(sessionID, "INFRA"), sessionID, issueWild)
			}
			refused := func() {
				t.Helper()
				before := mailAuthorizationState(t, rig, sessionID)
				for range 2 {
					answer := loses()
					requireStatus(t, answer, http.StatusServiceUnavailable, "the registration without PRIV while the entry stands")
					if answer.Header().Get("Retry-After") != "1" {
						t.Errorf("the refusal's Retry-After is %q, want 1", answer.Header().Get("Retry-After"))
					}
				}
				if after := mailAuthorizationState(t, rig, sessionID); !reflect.DeepEqual(after, before) {
					t.Fatalf("the refusals wrote the session, so its entry stands longer: before %+v, after %+v", before, after)
				}
			}
			refused()
			public, _ := rig.storeEvent(t, infraEvent)
			requireFrames(t, standIn.receive(t, 1), public)

			row.ends(t, rig, refused)

			answer := loses()
			requireStatus(t, answer, http.StatusOK, "the registration without PRIV once the entry has ended")
			if !strings.Contains(answer.Body.String(), knownBucketNotOpenWarning) {
				t.Errorf("the registration's answer has no warning of the closed store: %s", answer.Body.String())
			}
			if entry := leaderEntry(t, rig, sessionID); !slices.Equal(entry.Projects, []string{"INFRA"}) {
				t.Fatalf("the session's entry names %v, want [INFRA]", entry.Projects)
			}
			rig.storeEvent(t, privEvent)
			marker, _ := rig.storeEvent(t, infraEvent)
			standIn.noneBefore(t, marker)
		})
	}
}

func TestAHiddenSenderHasTheSameBareStampAsAnUnknownSender(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	mailAuthorizationClaimant(t, rig, "PRIV")
	rig.makePrivate(t, "PRIV")
	for _, id := range []string{privOwner, "ses_authorization_unknown"} {
		answer := rig.callShared(t, http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":"notifications.team.authorization","source_session":%q,"message":"public words"}`, id))
		requireStatus(t, answer, http.StatusOK, "publish from "+id)
		var item listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		if want := (&contracts.EnvelopeSender{SessionID: id}); !reflect.DeepEqual(item.Sender, want) {
			t.Errorf("%s has sender %+v, want %+v", id, item.Sender, want)
		}
	}
}

func TestAnOwnedSubagentRepeatKeepsItsStoredCopy(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	owner, _ := mailAuthorizationClaimant(t, rig, "PRIV")
	alias := taskSubagentOf(privOwner)
	requireStatus(t, rig.subscribe(t, owner, privOwner, privTopic, contracts.LegacyAgentSubject(alias)), http.StatusOK, "register the owner's subagent")
	requireStatus(t, rig.callDispatch(t, http.MethodPost, subscribeRoute, consumerRegistration("ses_authorization_recipient", "epoch-1")), http.StatusOK, "register the recipient")
	rig.makePrivate(t, "PRIV")
	rig.makePrivate(t, "OTHER")
	var first contracts.Envelope
	for i, words := range []string{"the original words", "replacement words"} {
		answer := rig.call(t, http.MethodPost, owner, sendRoute, fmt.Sprintf(`{"target_session":"ses_authorization_recipient","source_session":%q,"message":%q,"idempotency_key":"authorization-alias-repeat"}`, alias, words))
		requireStatus(t, answer, http.StatusOK, "send by the owner's subagent")
		var response listenerwire.SendResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = response.Envelope
		} else if !response.Duplicate || response.EventID != first.EventID || response.PayloadSummary != first.PayloadSummary {
			t.Errorf("the owner's repeat did not return its stored copy: %s", answer.Body.String())
		}
	}
}

type authorizationMutation struct {
	name   string
	method string
	path   func(string) string
	body   func(string) string
	status int
}

func authorizationMutations() []authorizationMutation {
	return []authorizationMutation{
		{"unsubscribe", http.MethodPost, func(string) string { return "/v1/interests/unsubscribe" }, func(id string) string {
			return fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.authorization"]}`, id)
		}, http.StatusOK},
		{"delete interests", http.MethodDelete, func(id string) string { return "/v1/interests/" + id }, func(string) string { return "" }, http.StatusNoContent},
		{"delete session", http.MethodDelete, func(id string) string { return "/v1/sessions/" + id }, func(string) string { return "" }, http.StatusOK},
		{"conditional delete session", http.MethodDelete, func(id string) string { return "/v1/sessions/" + id + "?client_instance_id=authorization" }, func(string) string { return "" }, http.StatusOK},
	}
}

const (
	knownStoreOpen       = "open"
	knownStoreGone       = "gone"
	knownStoreNotOpen    = "not open"
	knownStoreUnanswered = "unanswered"
)

func mailAuthorizationKnownStore(t *testing.T, rig *privateRig, state string) {
	t.Helper()
	switch state {
	case knownStoreGone:
		if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
			t.Fatal(err)
		}
	case knownStoreNotOpen:
		rig.deps.known = &session.KnownSessions{}
	case knownStoreUnanswered:
		reads := &knownLeaderReads{}
		rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
		reads.open(t, rig.url)
		reads.arm(privOwner, func(context.Context, int) error { return errors.New("known leader read failed") }, nil)
	}
	rig.rebuildRoutes()
}

func requireAuthorizationMutation(t *testing.T, rig *privateRig, mutation authorizationMutation, answer *httptest.ResponseRecorder, asked string) {
	t.Helper()
	requireStatus(t, answer, mutation.status, asked)
	switch mutation.name {
	case "unsubscribe":
		if !strings.Contains(answer.Body.String(), "notifications.team.authorization") {
			t.Errorf("%s names no removed topic: %s", asked, answer.Body.String())
		}
		row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), privOwner)
		if err != nil || slices.Contains(row.Topics, "notifications.team.authorization") || !slices.Contains(row.Topics, privTopic) {
			t.Errorf("%s left the stored interests %+v, %v; want only the named topic removed", asked, row, err)
		}
	case "delete interests":
		if holder := rig.holder(t, privRole); holder != "" {
			t.Errorf("%s did not release the private role: %q", asked, holder)
		}
		row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), privOwner)
		if err != nil || len(row.Topics) != 0 {
			t.Errorf("%s left the stored interests %+v, %v; want no topic", asked, row, err)
		}
	case "delete session", "conditional delete session":
		if _, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner); err != nil || found {
			t.Errorf("%s did not delete the session: found %t, %v", asked, found, err)
		}
	}
}

func TestASessionMutationTreatsAHiddenSessionAsUnknown(t *testing.T) {
	t.Parallel()
	for _, mutation := range authorizationMutations() {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			for _, known := range []struct {
				store  string
				status int
			}{
				{knownStoreOpen, mutation.status},
				{knownStoreGone, mutation.status},
				{knownStoreNotOpen, http.StatusServiceUnavailable},
			} {
				mailAuthorizationKnownStore(t, rig, known.store)
				for name, call := range rig.services(t) {
					name += " with the known-session store " + known.store
					before := mailAuthorizationState(t, rig, privOwner)
					filters := mailAuthorizationFilters(t, rig, privOwner)
					unknown := call(mutation.method, mutation.path("ses_authorization_unknown"), mutation.body("ses_authorization_unknown"))
					hidden := call(mutation.method, mutation.path(privOwner), mutation.body(privOwner))
					requireStatus(t, unknown, known.status, name+" acting on an unknown session")
					if hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() {
						t.Errorf("%s gets hidden %d %s, unknown %d %s", name, hidden.Code, hidden.Body.String(), unknown.Code, unknown.Body.String())
					}
					if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
						t.Errorf("%s changed the hidden session: before %+v, after %+v", name, before, after)
					}
					if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
						t.Errorf("%s changed the hidden consumer: %v -> %v", name, filters, after)
					}
					if holder := rig.holder(t, privRole); holder != privOwner {
						t.Errorf("%s released the hidden session's private role: %q", name, holder)
					}
				}
			}
		})
	}
}

func TestASessionMutationChecksAVisibleBoundCallersContinuity(t *testing.T) {
	t.Parallel()
	for _, mutation := range authorizationMutations() {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			owner, _ := mailAuthorizationClaimant(t, rig, "PUB")
			rig.makePrivate(t, "PRIV")
			stranger := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(privOwner, "another@example.com", stranger.JKT())
			claims.Projects = []string{"PUB"}
			rig.broker.Says("authorization-visible-other-key", claims)
			before := mailAuthorizationState(t, rig, privOwner)
			filters := mailAuthorizationFilters(t, rig, privOwner)
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, brokerTokenRequest(t, stranger, mutation.method, mutation.path(privOwner), "authorization-visible-other-key", mutation.body(privOwner)))
			requireStatus(t, answer, http.StatusForbidden, "another key and person naming the visible session")
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("another key changed the visible session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("another key changed the visible consumer: %v -> %v", filters, after)
			}
			open := rig.deps.known
			mailAuthorizationKnownStore(t, rig, knownStoreUnanswered)
			before = mailAuthorizationState(t, rig, privOwner)
			unread := rig.call(t, mutation.method, owner, mutation.path(privOwner), mutation.body(privOwner))
			requireStatus(t, unread, http.StatusServiceUnavailable, "the registered owner's mutation while its known record does not answer")
			if unread.Header().Get("Retry-After") != "1" {
				t.Errorf("the owner's unanswered mutation has Retry-After %q", unread.Header().Get("Retry-After"))
			}
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("the owner's unanswered mutation changed its session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("the owner's unanswered mutation changed its consumer: %v -> %v", filters, after)
			}
			rig.deps.known = open
			rig.rebuildRoutes()
			requireAuthorizationMutation(t, rig, mutation, rig.call(t, mutation.method, owner, mutation.path(privOwner), mutation.body(privOwner)), "the registered owner's mutation")
		})
	}
}

func TestASessionCanStillMutateItselfWhileTheKnownSessionStoreIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, known := range []string{knownStoreGone, knownStoreNotOpen} {
		for _, mutation := range authorizationMutations() {
			t.Run(known+"/"+mutation.name, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				owner, _ := mailAuthorizationClaimant(t, rig, "PRIV")
				rig.makePrivate(t, "PRIV")
				mailAuthorizationKnownStore(t, rig, known)
				answer := rig.call(t, mutation.method, owner, mutation.path(privOwner), mutation.body(privOwner))
				requireAuthorizationMutation(t, rig, mutation, answer, "the session's own mutation")
			})
		}
	}
}

func TestASharedKeyCanStillAdministerAVisibleSession(t *testing.T) {
	t.Parallel()
	for _, mutation := range authorizationMutations() {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PUB")
			rig.makePrivate(t, "PRIV")
			answer := rig.callShared(t, mutation.method, mutation.path(privOwner), mutation.body(privOwner))
			requireAuthorizationMutation(t, rig, mutation, answer, "the shared administrator's visible-session mutation")
		})
	}
}

func TestAPublicRoleClaimChecksAVisibleBoundCallersContinuity(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PUB")
			stranger := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(privOwner, "another@example.com", stranger.JKT())
			claims.Projects = []string{"PUB"}
			rig.broker.Says("authorization-role-other-key", claims)
			before := mailAuthorizationState(t, rig, privOwner)
			filters := mailAuthorizationFilters(t, rig, privOwner)
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, brokerTokenRequest(t, stranger, http.MethodPost, path, "authorization-role-other-key", fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner)))
			requireStatus(t, answer, http.StatusForbidden, "another key and person claiming as the visible session")
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("the unproved claim changed the visible session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("the unproved claim changed the visible consumer: %v -> %v", filters, after)
			}
			if holder := rig.holder(t, "authorization-lead"); holder != "" {
				t.Errorf("the unproved claim took the public role: %q", holder)
			}
		})
	}
}

func TestAPublicRegistrationCannotReplaceABrokerEntryWithoutItsKnownRecord(t *testing.T) {
	t.Parallel()
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged=%t", damaged), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if damaged {
				if _, err := kv.Put(privOwner, []byte(`{"key_thumbprint":`)); err != nil {
					t.Fatal(err)
				}
			} else if err := kv.Delete(privOwner); err != nil {
				t.Fatal(err)
			}
			before := mailAuthorizationState(t, rig, privOwner)
			filters := mailAuthorizationFilters(t, rig, privOwner)
			counted := countsRefusals(rig.deps)
			answer := rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(privOwner, "epoch-1", "notifications.team.authorization"))
			requireStatus(t, answer, http.StatusForbidden, "replace a broker entry whose known record is missing or damaged")
			counted(t, refusal.RegistrationNotProven, 1)
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("the public registration changed the broker session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("the public registration changed the consumer: %v -> %v", filters, after)
			}
			if holder := rig.holder(t, privRole); holder != privOwner {
				t.Errorf("the public registration released the private role: %q", holder)
			}
		})
	}
}

// A registration is refused for what the listener could not read: the session's entry, or the list of
// private projects while the known-session store is away. It counts under that, and its answer holds
// the text of the failed read and names the code of that read's failure, which for the entry is
// bus_unanswered. Control: each of them counted as known_record_unreadable.
func TestARegistrationRefusedForAnUnreadEntryOrListCountsThatCause(t *testing.T) {
	t.Parallel()
	const public = "notifications.team.authorization"
	for _, row := range []struct {
		name      string
		topic     string
		keyless   bool
		storeGone bool
		listGone  bool
	}{
		{name: "the entry, before a private topic is refused", topic: privTopic},
		{name: "the entry, before the registration is admitted", topic: public},
		{name: "the entry, after the registration was admitted", topic: public, keyless: true},
		{name: "the entry, while the known-session store is away", topic: public, storeGone: true},
		{name: "the list, while the known-session store is away", topic: public, storeGone: true, listGone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			if row.keyless {
				requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(privOwner, "epoch-1", row.topic)), http.StatusOK, "register the session without a broker token")
			} else {
				mailAuthorizationClaimant(t, rig, "PRIV")
			}
			rig.makePrivate(t, "PRIV")
			if row.storeGone {
				mailAuthorizationKnownStore(t, rig, knownStoreGone)
			} else {
				kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
				if err != nil {
					t.Fatal(err)
				}
				if err := kv.Delete(privOwner); err != nil {
					t.Fatal(err)
				}
			}
			before := mailAuthorizationState(t, rig, privOwner)
			register := rig.callShared
			unread, cause, code := errors.New("the leader of the session entries does not answer"), refusal.RegistryUnavailable, listenerwire.CodeBusUnanswered
			if row.listGone {
				rig.private.view.Store(nil)
				narrower := sessionAnswer(privOwner, "outside@example.com", rig.caller.JKT())
				narrower.Projects = []string{"PUB"}
				rig.broker.Says("authorization-narrower", narrower)
				register = func(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
					t.Helper()
					return rig.call(t, method, "authorization-narrower", path, body)
				}
				unread, cause, code = errPrivateProjectsUnknown, refusal.PrivateProjectsUnknown, listenerwire.CodePrivateProjectsUnknown
			} else {
				entries := &knownLeaderReads{}
				entries.openBucket(t, rig.url, bus.SessionBucket)
				(&accessCase{private: rig, rig: rig.edgeRig}).reopenSessions(t, entries.wrap)
				rig.rebuildRoutes()
				entries.arm(privOwner, func(context.Context, int) error { return unread }, nil)
			}
			counted := countsRefusals(rig.deps)
			answer := register(t, http.MethodPost, subscribeRoute, consumerRegistration(privOwner, "epoch-1", row.topic))
			requireStatus(t, answer, http.StatusServiceUnavailable, "a registration for which the listener could not read what it needs")
			counted(t, cause, 1)
			var body listenerwire.APIError
			if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil || !strings.Contains(body.Error, unread.Error()) || body.Code != code || answer.Header().Get("Retry-After") != "1" {
				t.Errorf("the answer is %s with Retry-After %q, %v; want one that holds %q, with code %q and 1", answer.Body.String(), answer.Header().Get("Retry-After"), err, unread, code)
			}
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused registration changed the session: before %+v, after %+v", before, after)
			}
		})
	}
}

func TestAPublicRoleClaimRechecksAReplacementPrincipalAfterItsRefresh(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		for _, pending := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/record_pending=%t", path, pending), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				owner := rig.personToken(privOwner, "PRIV")
				original := rig.call(t, http.MethodPost, owner, subscribeRoute, consumerRegistration(privOwner, "epoch-1", "notifications.team.authorization"))
				requireStatus(t, original, http.StatusOK, "register the original claimant with public interest")
				var registered listenerwire.SubscribeResponse
				if err := json.Unmarshal(original.Body.Bytes(), &registered); err != nil || registered.RegistrationProof == "" {
					t.Fatalf("the original registration issued no replacement proof: %v, %s", err, original.Body.String())
				}
				rig.makePrivate(t, "PRIV")
				proxy := testnats.StartProxy(t, rig.url)
				sessions, err := session.OpenSessionRegistry(t.Context(), setupPublishTestClientOn(t, proxy.URL()).Conn,
					session.WithSessionReplicas(1),
					session.WithSessionRequestWait(untilGiveUp(t)),
					session.WithSessionClock(rig.harness.sessionClock.Now),
					session.WithSessionTTL(2*session.GoneHorizon))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(sessions.StopWatch)
				testwait.Eventually(t, "the claiming listener to hold the claimant live", func() bool {
					_, state := sessions.Lookup(privOwner)
					return state == session.Live
				})
				claiming := *rig.deps
				claiming.sessions = sessions
				routes := http.NewServeMux()
				registerV1Routes(routes, &claiming, "claim-machine", rig.harness.config.logger)
				front := apiAuth(listenerAPIAuth{brokers: rig.brokers, logger: rig.harness.config.logger}, routes)
				read := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.SessionBucket, privOwner)+`"`)
				t.Cleanup(read.Release)
				body := fmt.Sprintf(`{"session_id":%q,"role":"_.authorization-replaced"}`, privOwner)
				answered := serveOnItsOwn(front, brokerTokenRequest(t, rig.caller, http.MethodPost, path, owner, body))
				testwait.UntilBeforeAnswer(t, "the claim's refresh to read the entry", "the claim", answered, func() (int, bool) {
					return read.Requests(), read.Requests() > 0
				})

				replacement := ciphertokentest.NewCaller(t)
				claims := sessionAnswer(privOwner, "replacement@example.com", replacement.JKT())
				claims.Projects = []string{"OPEN"}
				rig.broker.Says("authorization-replacement-person", claims)
				registration := fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.authorization"],"registration_proof":%q,"delivery":{"consumer":true,"epoch":"epoch-1"}}`, privOwner, registered.RegistrationProof)
				reached, resume := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })
				t.Cleanup(release)
				if pending {
					rig.deps.consumers.beforeAnswer = func() {
						close(reached)
						<-resume
					}
				}
				replaced := serveOnItsOwn(rig.handler, brokerTokenRequest(t, replacement, http.MethodPost, subscribeRoute, "authorization-replacement-person", registration))
				if pending {
					testwait.Receive(t, "the replacement's entry before its known-record write", reached)
				} else {
					requireStatus(t, testwait.Receive(t, "the replacement registration to answer", replaced), http.StatusOK, "replace the registration with its current proof")
				}
				before := mailAuthorizationState(t, rig, privOwner)
				entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
				if err != nil || !found || entry.AdmissionToken == "" || !slices.Equal(entry.Projects, []string{"OPEN"}) {
					t.Fatalf("the replacement entry is %+v, found %t, %v; want OPEN under a new admission", entry, found, err)
				}
				read.Release()

				answer := testwait.Receive(t, "the old caller's claim to answer", answered)
				want := http.StatusForbidden
				if pending {
					want = http.StatusServiceUnavailable
				}
				requireStatus(t, answer, want, "the old caller's claim after a different principal and key replace its entry")
				if pending && answer.Header().Get("Retry-After") != "1" {
					t.Errorf("the unsettled registration's Retry-After is %q; want 1", answer.Header().Get("Retry-After"))
				}
				after := mailAuthorizationState(t, rig, privOwner)
				for _, bucket := range []string{bus.InterestBucket, bus.KnownSessionBucket} {
					if after[bucket] != before[bucket] {
						t.Errorf("the old caller changed %s: before %+v, after %+v", bucket, before[bucket], after[bucket])
					}
				}
				refreshed, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
				if err != nil || !found || refreshed.AdmissionToken != entry.AdmissionToken || !slices.Equal(refreshed.Projects, []string{"OPEN"}) {
					t.Errorf("the old caller changed the replacement credential: %+v, found %t, %v", refreshed, found, err)
				}
				if holder := rig.holder(t, "authorization-replaced"); holder != "" {
					t.Errorf("the old caller claimed the public role: %q", holder)
				}
				if pending {
					release()
					requireStatus(t, testwait.Receive(t, "the replacement registration to finish", replaced), http.StatusOK, "finish the replacement's known-record write")
				}
			})
		}
	}
}

func TestACanonicalOwnRoleClaimWithoutAPredecessorPreservesTheKnownStoreOutcome(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, store, registered, presented, list string
		status                                   int
		warn                                     bool
	}{
		{"open store", knownStoreOpen, "PUB", "PUB", "private", http.StatusOK, false},
		{"not open without a private rule", knownStoreNotOpen, "PUB", "PUB", "none", http.StatusOK, true},
		{"gone without a private rule", knownStoreGone, "PUB", "PUB", "none", http.StatusOK, true},
		{"not open with no private project", knownStoreNotOpen, "PUB", "PUB", "empty", http.StatusOK, true},
		{"gone with no private project", knownStoreGone, "PUB", "PUB", "empty", http.StatusOK, true},
		{"not open with public scope", knownStoreNotOpen, "PUB", "PUB", "private", http.StatusOK, true},
		{"gone with public scope", knownStoreGone, "PUB", "PUB", "private", http.StatusOK, true},
		{"not open with retained private scope", knownStoreNotOpen, "PRIV", "PRIV", "private", http.StatusOK, true},
		{"gone with retained private scope", knownStoreGone, "PRIV", "PRIV", "private", http.StatusOK, true},
		{"not open with private scope loss", knownStoreNotOpen, "PRIV", "PUB", "private", http.StatusServiceUnavailable, false},
		{"gone with private scope loss", knownStoreGone, "PRIV", "PUB", "private", http.StatusServiceUnavailable, false},
		{"not open with unjudgeable scope", knownStoreNotOpen, "PRIV", "PUB", "unknown", http.StatusServiceUnavailable, false},
		{"gone with unjudgeable scope", knownStoreGone, "PRIV", "PUB", "unknown", http.StatusServiceUnavailable, false},
		{"present store does not answer", knownStoreUnanswered, "PUB", "PUB", "private", http.StatusServiceUnavailable, false},
	} {
		for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
			t.Run(row.name+path, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				mailAuthorizationClaimant(t, rig, row.registered)
				rig.makePrivate(t, "PRIV")
				claims := sessionAnswer(privOwner, "outside@example.com", rig.caller.JKT())
				claims.Projects = []string{row.presented}
				rig.broker.Says("authorization-canonical-claim", claims)
				switch row.list {
				case "none":
					rig.deps.privateProjects = nil
				case "empty":
					rig.deps.privateProjects = listedCopy()
				case "unknown":
					rig.private.view.Store(nil)
				}
				mailAuthorizationKnownStore(t, rig, row.store)
				before := mailAuthorizationState(t, rig, privOwner)
				answer := rig.call(t, http.MethodPost, "authorization-canonical-claim", path, fmt.Sprintf(`{"session_id":%q,"role":"_.authorization-outage"}`, privOwner))
				requireStatus(t, answer, row.status, "a canonical own-session claim with no predecessor")
				if row.status != http.StatusOK {
					if answer.Header().Get("Retry-After") != "1" {
						t.Errorf("the refused claim's Retry-After is %q; want 1", answer.Header().Get("Retry-After"))
					}
					if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
						t.Errorf("the refused claim changed stored state: before %+v, after %+v", before, after)
					}
					if holder := rig.holder(t, "authorization-outage"); holder != "" {
						t.Errorf("the refused claim holds the role: %q", holder)
					}
					return
				}
				var result roleSetResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if warned := slices.Contains(result.Warnings, knownBucketNotOpenRefusal); warned != row.warn {
					t.Errorf("the claim's store warning is present %t in %q; want %t", warned, result.Warnings, row.warn)
				}
				if holder := rig.holder(t, "authorization-outage"); holder != privOwner {
					t.Errorf("the accepted claim holds %q; want %s", holder, privOwner)
				}
			})
		}
	}
}
