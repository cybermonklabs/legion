package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAnAnswerWhoseReadOfTheRolesHolderFailedNamesTheRoleAlone(t *testing.T) {
	t.Parallel()
	const holder, caller, role = "ses_unread_holder", "ses_unread_holder_caller", "unread-holder"
	body := func(fields map[string]any) string {
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	marked := func(fields map[string]any) *http.Request {
		request := postJSON("/v1/messages/send", body(fields))
		return request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
	}
	for _, row := range []struct {
		name     string
		request  func() *http.Request
		read     sessionRead
		answered int32
	}{
		{"GET /v1/roles/<role>", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil)
		}, directGet, 0},
		{"a soft POST /v1/roles/set", func() *http.Request {
			return postJSON("/v1/roles/set", body(map[string]any{"session_id": caller, "role": role, "soft": true}))
		}, leaderRead, 0},
		{"a soft POST /v1/roles/set naming the session it replaces", func() *http.Request {
			return postJSON("/v1/roles/set", body(map[string]any{"session_id": caller, "role": role, "soft": true, "previous_session_id": holder}))
		}, leaderRead, 0},
		{"a publish to the role", func() *http.Request {
			return postJSON("/v1/messages/publish", body(map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": caller, "message": "to the role"}))
		}, directGet, 0},
		{"a marked send to a session the role's claim does not name", func() *http.Request {
			return marked(map[string]any{"target_session": caller, "role": role, "source": "dispatch", "message": "to the role"})
		}, leaderRead, 0},
		{"a marked send to keep for the stopped session the role's claim names", func() *http.Request {
			return marked(map[string]any{"target_session": holder, "role": role, "source": "dispatch", "message": "to the role", "keep_for": "3h"})
		}, leaderRead, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			rig.register(t, caller, nil)
			claimRoles(t, rig.harness.registry, holder, role)
			var reads atomic.Int32
			began := stallSessionReadsWhen(t, rig.deps.consumers, rig.harness.sessions, func(read stalledRead) bool {
				return read.key == holder && reads.Add(1) > row.answered
			})
			fake := clocktest.New(time.Now())
			rig.deps.clock = fake
			logged := len(rig.harness.logs.String())

			recorder := pastStalledRead(t, fake, began, holder, row.read, serveOnItsOwn(rig.mux, row.request()), row.name)

			requireRoleNamedAlone(t, recorder, http.StatusServiceUnavailable, busUnansweredPrefix+": read the holder session of role "+role, holder)
			requireUnnamedSessionLogged(t, rig.harness.logs.String()[logged:], role, "holder_session_id", holder, context.DeadlineExceeded)
		})
	}
}

func TestAnAnswerWhoseCheckOfTheRolesHolderFailedNamesTheRoleAlone(t *testing.T) {
	t.Parallel()
	const holder, caller, role = "ses_unchecked_holder", "ses_unchecked_holder_caller", "unchecked-holder"
	rig := newPrivateRig(t)
	token := rig.namedToken(caller, "INFRA")
	requireStatus(t, rig.subscribe(t, token, caller), http.StatusOK, "the caller's registration")
	claimRoles(t, rig.deps.registry, holder, role)
	rig.makePrivate(t, "PRIV")
	rig.deps.known = nil
	holderEndsOnceTheClaimIsDecided := func(t *testing.T) {
		if err := rig.deps.sessions.Put(holder, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
			t.Fatalf("register the holder: %v", err)
		}
		var reads atomic.Int32
		swapRegistryRoleHandle(t, rig.deps.registry, func(current bus.KeyValue) bus.KeyValue {
			return leaderReadsFail(current, func(key string) bool {
				if key == role && reads.Add(1) == 2 {
					if ended := rig.callShared(t, http.MethodDelete, "/v1/sessions/"+holder, ""); ended.Code != http.StatusOK {
						t.Errorf("end the holder's session: %d %s", ended.Code, ended.Body.String())
					}
				}
				return false
			})
		})
	}
	for _, row := range []struct {
		name, method, path, body string
		before                   func(*testing.T)
	}{
		{"GET /v1/roles/<role>", http.MethodGet, "/v1/roles/" + role, "", nil},
		{"POST /v1/roles/set at a revision the claim has left", http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":0}`, caller, role), nil},
		{"POST /v1/roles/set-if-holder", http.MethodPost, "/v1/roles/set-if-holder", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q}`, caller, role, caller), nil},
		{"a soft POST /v1/roles/set whose holder's session ends once the claim was decided", http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, caller, role), holderEndsOnceTheClaimIsDecided},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.before != nil {
				row.before(t)
			}
			logged := len(rig.harness.logs.String())
			recorder := rig.call(t, row.method, token, row.path, row.body)
			requireRoleNamedAlone(t, recorder, http.StatusServiceUnavailable, busUnansweredPrefix+": check whether the caller may see the holder of role "+role, holder)
			requireUnnamedSessionLogged(t, rig.harness.logs.String()[logged:], role, "holder_session_id", holder, session.ErrKnownSessionsUnavailable)
		})
	}
}

type failingUpdates struct {
	jetstream.KeyValue
	err error
}

func (kv failingUpdates) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, kv.err
}

func failInterestUpdates(t *testing.T, registry *store.Registry, err error) {
	t.Helper()
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(current.Legacy(), failingUpdates{KeyValue: current.WatchHandle(), err: err}, current.Streams())
	})
}

func failRoleUpdates(t *testing.T, registry *store.Registry, err error) {
	t.Helper()
	swapRegistryRoleHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(current.Legacy(), failingUpdates{KeyValue: current.WatchHandle(), err: err}, current.Streams())
	})
}

func TestAnAnswerOfAClaimThatDidNotFinishNamesTheRoleAlone(t *testing.T) {
	t.Parallel()
	const former, claimant, role = "ses_unfinished_former", "ses_unfinished_claimant", "unfinished-claim"
	const landed = "the claim of role " + role + " stands, but the claimant's "
	const unfinished = "write role " + role + "'s claim"
	refusedAndNotTakenBack := func(refusal error) func(*testing.T, *privateRig, func(bus.KeyValue) bus.KeyValue) {
		return func(t *testing.T, rig *privateRig, _ func(bus.KeyValue) bus.KeyValue) {
			raceInterestWrites(t, rig.deps.registry, 1)
			failRoleUpdates(t, rig.deps.registry, refusal)
		}
	}
	for _, row := range []struct {
		name   string
		fail   func(t *testing.T, rig *privateRig, unreadOnceClaimed func(bus.KeyValue) bus.KeyValue)
		status int
		text   string
		code   string
		cause  error
	}{
		{"the claimant's credential", func(t *testing.T, rig *privateRig, unreadOnceClaimed func(bus.KeyValue) bus.KeyValue) {
			swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, unreadOnceClaimed)
		}, http.StatusServiceUnavailable, busUnansweredPrefix + ": " + landed + "credential was not recorded", listenerwire.CodeBusUnanswered, natsgo.ErrTimeout},
		{"the claimant's scope", func(t *testing.T, rig *privateRig, unreadOnceClaimed func(bus.KeyValue) bus.KeyValue) {
			swapWatcherHandle(t, rig.deps.known, unreadOnceClaimed)
		}, http.StatusServiceUnavailable, busUnansweredPrefix + ": " + landed + "scope was not recorded on its known-session record", listenerwire.CodeBusUnanswered, natsgo.ErrTimeout},
		{"the role's topic, lost to other writes", func(t *testing.T, rig *privateRig, _ func(bus.KeyValue) bus.KeyValue) {
			raceInterestWrites(t, rig.deps.registry, 0)
		}, http.StatusServiceUnavailable, busUnansweredPrefix + ": " + unfinished, listenerwire.CodeStoreConflict, store.ErrInterestTopicsNotMerged},
		{"the role's topic, too large to store", func(t *testing.T, rig *privateRig, _ func(bus.KeyValue) bus.KeyValue) {
			failInterestUpdates(t, rig.deps.registry, natsgo.ErrMaxPayload)
		}, http.StatusRequestEntityTooLarge, unfinished + ": a stored value would be too large", "", bus.ErrTooLarge},
		{"the role's topic, denied by the server", func(t *testing.T, rig *privateRig, _ func(bus.KeyValue) bus.KeyValue) {
			failInterestUpdates(t, rig.deps.registry, fmt.Errorf("%w to %q", bus.ErrPublishDenied, "$KV."+bus.InterestBucket+"."+claimant))
		}, http.StatusForbidden, listenerwire.PublishDeniedPrefix + ": " + unfinished, "", bus.ErrPublishDenied},
		{"the role's topic, not taken back after another claim won", func(t *testing.T, rig *privateRig, _ func(bus.KeyValue) bus.KeyValue) {
			raceInterestWrites(t, rig.deps.registry, 1)
			setRegistryRoleKV(t, rig.deps.registry, racedRoleKV{KeyValue: registryRoleKV(t, rig.deps.registry)})
		}, http.StatusServiceUnavailable, busUnansweredPrefix + ": " + unfinished, listenerwire.CodeRoleClaimNotWritten, store.ErrInterestTopicsNotRemoved},
		{"the role's topic, not taken back after the claim was too large", refusedAndNotTakenBack(bus.ErrTooLarge),
			http.StatusRequestEntityTooLarge, unfinished + ": a stored value would be too large", "", store.ErrInterestTopicsNotRemoved},
		{"the role's topic, not taken back after the claim was refused", refusedAndNotTakenBack(bus.ErrRefused),
			http.StatusBadRequest, unfinished, "", store.ErrInterestTopicsNotRemoved},
		{"the role's topic, not taken back after the server denied the claim", refusedAndNotTakenBack(bus.ErrPublishDenied),
			http.StatusForbidden, listenerwire.PublishDeniedPrefix + ": " + unfinished, "", store.ErrInterestTopicsNotRemoved},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			token := rig.namedToken(claimant, "INFRA")
			requireStatus(t, rig.subscribe(t, token, claimant, infraEvent), http.StatusOK, "the claimant's registration")
			claimRoles(t, rig.deps.registry, former, role)
			held, err := rig.deps.registry.RoleClaimFromLeader(t.Context(), role)
			if err != nil {
				t.Fatal(err)
			}
			row.fail(t, rig, func(current bus.KeyValue) bus.KeyValue {
				return leaderReadsFail(current, func(key string) bool {
					claim, err := rig.deps.registry.RoleClaimFromLeader(t.Context(), role)
					return key == claimant && err == nil && claim.HolderSessionID == claimant
				})
			})
			logged := len(rig.harness.logs.String())
			recorder := rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":%d}`, claimant, role, held.Revision))
			if refusal := requireRoleNamedAlone(t, recorder, row.status, row.text, former, claimant, "ses_racer"); refusal.Code != row.code {
				t.Errorf("the answer's code is %q, want %q", refusal.Code, row.code)
			}
			requireUnnamedSessionLogged(t, rig.harness.logs.String()[logged:], role, "session_id", claimant, row.cause)
		})
	}
}

func requireRoleNamedAlone(t *testing.T, recorder *httptest.ResponseRecorder, status int, text string, sessionIDs ...string) listenerwire.APIError {
	t.Helper()
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	retry := ""
	if status == http.StatusServiceUnavailable {
		retry = "1"
	}
	if recorder.Code != status || recorder.Header().Get("Retry-After") != retry || refusal.Error != text {
		t.Errorf("status %d, Retry-After %q, error %q; want %d, %q and %q", recorder.Code, recorder.Header().Get("Retry-After"), refusal.Error, status, retry, text)
	}
	for _, hidden := range append([]string{"holder_epoch"}, sessionIDs...) {
		if strings.Contains(recorder.Body.String(), hidden) {
			t.Errorf("the answer %s holds %s, want the role alone", recorder.Body.String(), hidden)
		}
	}
	return refusal
}

func requireUnnamedSessionLogged(t *testing.T, logs, role, key, sessionID string, cause error) {
	t.Helper()
	for line := range strings.Lines(logs) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["role"] != role || record[key] != sessionID {
			continue
		}
		if text, _ := record["error"].(string); strings.Contains(text, cause.Error()) {
			return
		}
	}
	t.Errorf("no log line names role %s, the session %s as %s and the failure %q, so nobody can tell which session it was:\n%s", role, sessionID, key, cause, logs)
}
