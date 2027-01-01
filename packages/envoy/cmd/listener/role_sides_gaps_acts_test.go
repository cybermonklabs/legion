//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *sidesRig) holdersListed(t *testing.T, token, role string) (holders []string, answer *httptest.ResponseRecorder) {
	t.Helper()
	answer = r.call(t, http.MethodGet, token, "/v1/sessions", "")
	if answer.Code != http.StatusOK {
		return nil, answer
	}
	for id, row := range listed(t, answer) {
		if slices.Contains(row.Roles, role) {
			holders = append(holders, id)
		}
	}
	slices.Sort(holders)
	return holders, answer
}

func TestAListNeverNamesTwoHoldersOrNoneOfARoleWhoseGroupChangesItsSide(t *testing.T) {
	t.Parallel()
	small := onService(sidesSmall)
	for _, row := range []struct {
		name          string
		before, after roles.Group
		first, then   string
	}{
		{"back to the listener", movingFrom(roles.GroupService), onListener(), sidesHolder, sidesOther},
		{"on to the service", movingFrom(roles.GroupListener), onService(), sidesOther, sidesHolder},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, small, onListener())
			holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, other, sidesOther, sidesRole)
			rig.serveAtOnce(t, small, onService())
			rig.takes(t, holder, sidesHolder, sidesRole)
			if claim := rig.claimAtListener(t, sidesRole); claim.HolderSessionID != sidesOther {
				t.Fatalf("UNKNOWN: the listener's claim is %+v, want an old one of %s beside the lease of %s", claim, sidesOther, sidesHolder)
			}
			lists := func(when string, want ...string) {
				t.Helper()
				if got, answer := rig.holdersListed(t, holder, sidesRole); !slices.Equal(got, want) {
					t.Errorf("%s the list names %v as holders (%d %s), want %v\n%s", when, got, answer.Code, answer.Body, want, rig.serviceLogs)
				}
			}
			rig.serveAtOnce(t, small, row.before)
			lists("while the group moves", row.first)

			rig.serve(t, small, row.after)
			rig.stop()
			rig.startService(t)
			if got, answer := rig.holdersListed(t, holder, sidesRole); len(got) != 1 {
				t.Errorf("right after the change the list names %v as holders (%d %s), want one", got, answer.Code, answer.Body)
			}
			rig.deps.lists.mu.Lock()
			if kept := rig.deps.lists.kept; kept != nil {
				kept.asked = kept.asked.Add(-roleListServes)
			}
			rig.deps.lists.mu.Unlock()
			lists("ten seconds after the change", row.then)

			rig.serveAtOnce(t, small, row.before)
			inner, listing, moved := *rig.readKeys.Load(), atomic.Bool{}, atomic.Bool{}
			changing := readKey(func(ctx context.Context, key string) (rolestore.GroupRead, error) {
				if listing.Load() && moved.CompareAndSwap(false, true) {
					rolestoretest.Serve(t, rig.admin, small, row.after)
				}
				return inner(ctx, key)
			})
			rig.readKeys.Store(&changing)
			listing.Store(true)
			got, answer := rig.holdersListed(t, holder, sidesRole)
			listing.Store(false)
			if !moved.Load() {
				t.Fatal("UNKNOWN: the list read no record again, so nothing changed between its halves")
			}
			switch {
			case answer.Code != http.StatusOK:
				requireTryAgain(t, answer, "a list whose group changes its record between the two halves", listenerwire.CodeBusUnanswered, "the role service", "changed their side")
			case len(got) != 1:
				t.Errorf("where the group changes its record between the two halves the list names %v as holders, want one of them or \"try again\"", got)
			}
		})
	}
}

func TestEachActLeavesNothingOnTheSideThatDoesNotServeTheRole(t *testing.T) {
	t.Parallel()
	for _, rest := range []roles.Group{onListener(), onService()} {
		t.Run(string(rest.Side), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), rest)
			holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			calls := rig.watchCalls(t)
			atTheOther := func() string {
				t.Helper()
				now := rig.streams(t)
				if rest.Side == roles.GroupService {
					return fmt.Sprintf("%v in the listener's stream, its claims at %d", rig.storedByTheListener(t), now.claims)
				}
				return fmt.Sprintf("the leases at %d, the ends at %d, %d messages", now.leases, now.outcomes, rig.mailOf(t, sidesRole))
			}
			claims := func(token, session, path string, more map[string]any) func() *httptest.ResponseRecorder {
				fields := map[string]any{"session_id": session, "role": sidesRole}
				maps.Copy(fields, more)
				return func() *httptest.ResponseRecorder { return rig.claimRole(t, token, path, fields) }
			}
			sends := func(key string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder { return rig.publish(t, other, sidesOther, sidesRole, key) }
			}
			releases := func(token, session string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
						"session_id": session, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": "epoch-1",
					})
				}
			}
			looksUp := func() *httptest.ResponseRecorder {
				return rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
			}
			for _, act := range []struct {
				name   string
				do     func() *httptest.ResponseRecorder
				status int
			}{
				{"a lookup of a free role", looksUp, http.StatusNotFound},
				{"a send to a free role", sends("while-free"), http.StatusAccepted},
				{"a soft claim", claims(holder, sidesHolder, "/v1/roles/set", map[string]any{"soft": true}), http.StatusOK},
				{"a soft claim of a held role", claims(other, sidesOther, "/v1/roles/set", map[string]any{"soft": true}), http.StatusConflict},
				{"a conditional claim of a held role", claims(other, sidesOther, "/v1/roles/set-if-holder", nil), http.StatusConflict},
				{"a lookup of a held role", looksUp, http.StatusOK},
				{"a send to a held role", sends("while-held"), http.StatusOK},
				{"the same send again", sends("while-held"), http.StatusOK},
				{"a hard claim", claims(other, sidesOther, "/v1/roles/set", nil), http.StatusOK},
				{"a conditional claim that names the holder", claims(holder, sidesHolder, "/v1/roles/set-if-holder", map[string]any{"previous_session_id": sidesOther}), http.StatusOK},
				{"a heartbeat", func() *httptest.ResponseRecorder {
					return rig.claimRole(t, holder, "/v1/interests/subscribe", map[string]any{
						"session_id": sidesHolder, "client_instance_id": "epoch-1", "self_subscribed": true, "topics": []string{},
						"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
					})
				}, http.StatusOK},
				{"a release by a session that does not hold the role", releases(other, sidesOther), http.StatusOK},
				{"a release", releases(holder, sidesHolder), http.StatusOK},
			} {
				before := atTheOther()
				requireStatus(t, act.do(), act.status, act.name)
				if after := atTheOther(); after != before {
					t.Errorf("%s moved the side that does not serve the role from %q to %q", act.name, before, after)
				}
				if rest.Side == roles.GroupListener {
					rig.heardNothing(t, act.name, calls)
				}
			}
			if t.Failed() {
				t.Logf("the role service: %s", rig.serviceLogs)
			}
		})
	}
}

// storedByTheListener counts the messages of the listener's stream by their subject. Two kinds are left out: the wakes
// that the role service itself stores there, and the record that the listener keeps of each take-over, on either side,
// so that the successor gets the direct mail.
func (r *sidesRig) storedByTheListener(t *testing.T) map[string]uint64 {
	t.Helper()
	info, err := r.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		t.Fatal(err)
	}
	stored := maps.Clone(info.State.Subjects)
	maps.DeleteFunc(stored, func(subject string, _ uint64) bool {
		return subject == bus.LegionWakeTopic || strings.HasPrefix(subject, bus.TakeoverSubjectPrefix)
	})
	return stored
}

func TestAClaimWhosePresenceTheHubRefusesReachesNoService(t *testing.T) {
	t.Parallel()
	seed, limited := testnats.User(t)
	_, anybody := testnats.User(t)
	rig := newSidesRigOn(t, fmt.Sprintf("authorization {\n  users = [ { nkey: %q, permissions: { publish: { deny: [%q] } } }, { nkey: %q } ]\n}\nno_auth_user: %q\n",
		limited, "$KV."+native.PresenceBucket+".>", anybody, anybody), onListener(sidesSmall), onService())
	holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	epoch := rig.takes(t, holder, sidesHolder, sidesRole)
	writes, client := rig.deps.presence, bustest.Client(t, rig.url, bus.WithCredential(testnats.SeedOption(t, seed), nil))
	rig.deps.presence = &presenceWriter{client: client, clock: writes.clock, logger: writes.logger, writes: writes.writes}
	claims := func(path string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.claimRole(t, other, path, fields) }()
		return testwait.Until(t, "the claim to be answered once its presence record had its time", func() (*httptest.ResponseRecorder, bool) {
			select {
			case answer := <-answered:
				return answer, true
			default:
			}
			rig.harness.sessionClock.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				ends := now.Add(requestBoundAtLeast(presenceCallTimeout))
				return ends, slices.ContainsFunc(armed, ends.Equal)
			})
			return nil, false
		})
	}
	calls, before := rig.watchCalls(t), rig.streams(t)
	for _, claim := range []struct {
		path   string
		fields map[string]any
	}{
		{"/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole}},
		{"/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole, "soft": true}},
		{"/v1/roles/set-if-holder", map[string]any{"session_id": sidesOther, "role": sidesRole, "previous_session_id": sidesHolder}},
	} {
		what := fmt.Sprintf("the claim %v", claim)
		answer := claims(claim.path, claim.fields)
		requireStatus(t, answer, http.StatusServiceUnavailable, what)
		var refusal listenerwire.APIError
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeRoleClaimNotWritten || !strings.Contains(refusal.Error, "presence record, which was not written") {
			t.Errorf("%s answered %s (%v), want the code %s and that the presence record was not written", what, answer.Body, err, listenerwire.CodeRoleClaimNotWritten)
		}
		rig.heardNothing(t, what, calls)
	}
	if err := client.Connection().LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Errorf("UNKNOWN: the hub refused no write of a presence record: %v", err)
	}
	if after := rig.streams(t); after.presences != before.presences || after.leases != before.leases {
		t.Errorf("the claims moved the stores from %+v to %+v, want no presence and no lease written", before, after)
	}
	if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.Session != sidesHolder || lease.HolderEpoch != epoch {
		t.Errorf("the lease is %+v (holder %+v), want %s with epoch %d", lease, lease.Holder, sidesHolder, epoch)
	}
}

func TestAPassedOnClaimIsOfTheProcessThatItNamesAndElseOfTheRegisteredOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, stated, want string }{
		{"a claim that names no process", "", "epoch-1"},
		{"a claim that names another process than the registration", "epoch-2", "epoch-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := onlyService(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			key, err := native.PresenceKey(sidesHolder, row.want)
			if err != nil {
				t.Fatal(err)
			}
			before := lastIn(t, rig.admin, native.PresenceBucket, key)
			fields := map[string]any{"session_id": sidesHolder, "role": sidesRole}
			if row.stated != "" {
				fields["client_instance_id"] = row.stated
			}
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", string(body)), http.StatusOK, row.name)
			if after := lastIn(t, rig.admin, native.PresenceBucket, key); after <= before {
				t.Errorf("%s wrote no presence record of the process %s", row.name, row.want)
			}
			if lease := rig.lease(t, sidesRole); lease.Holder == nil || lease.Holder.ClientInstanceID != row.want || lease.Holder.HolderState != native.HolderLive {
				t.Errorf("%s left the lease %+v (holder %+v), want it live under the process %s", row.name, lease, lease.Holder, row.want)
			}
		})
	}
}

func TestACallerWithNoSignInAtAllWorksOnTheServiceWithTheRightsOfNobody(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	nobody := rig.services(t)["open loopback"]
	calls := rig.watchCalls(t)
	statesNobody := func(what string) {
		t.Helper()
		heard := rig.heard(t, calls)
		for _, call := range heard {
			stated := call.Header.Get(native.RoleAuthorityHeader) + string(call.Data)
			if !strings.Contains(stated, `"scope":"public"`) || !strings.Contains(stated, `"on_behalf_of":"`+native.RoleUnverified+`"`) {
				t.Errorf("%s states %s with %s, want public projects alone on behalf of %s", what, call.Subject, stated, native.RoleUnverified)
			}
		}
		if len(heard) == 0 {
			t.Errorf("%s did not reach the service", what)
		}
	}
	body := func(format string, values ...any) string { return fmt.Sprintf(format, values...) }
	requireStatus(t, nobody(http.MethodPost, "/v1/interests/subscribe", body(`{"session_id":%q,"client_instance_id":"epoch-1","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, sidesHolder)), http.StatusOK, "the registration")
	claimed := nobody(http.MethodPost, "/v1/roles/set", body(`{"session_id":%q,"role":%q,"client_instance_id":"epoch-1"}`, sidesHolder, sidesRole))
	requireStatus(t, claimed, http.StatusOK, "the claim")
	statesNobody("the claim")
	if claim, lease := rig.claimAtListener(t, sidesRole), rig.lease(t, sidesRole); claim.Revision != 0 || lease.Holder == nil || lease.Holder.Session != sidesHolder {
		t.Errorf("after the claim the listener has %+v and the service %+v, want the role at the service alone", claim, lease.Holder)
	}
	rig.heard(t, calls)

	looked := nobody(http.MethodGet, "/v1/roles/"+sidesRole, "")
	requireStatus(t, looked, http.StatusOK, "the lookup")
	if !strings.Contains(looked.Body.String(), fmt.Sprintf(`"holder":%q`, sidesHolder)) {
		t.Errorf("the lookup answered %s, want %s", looked.Body, sidesHolder)
	}
	rig.heard(t, calls)

	topic := contracts.RoleTopicPrefix + sidesRole
	for sent, message := range []string{
		body(`{"topic":%q,"source_session":%q,"message":"from a session","idempotency_key":"with-a-session"}`, topic, sidesHolder),
		body(`{"topic":%q,"message":"from nobody","idempotency_key":"without-one"}`, topic),
	} {
		for _, what := range []string{"a send", "the same send again"} {
			requireStatus(t, nobody(http.MethodPost, publishRoute, message), http.StatusOK, what)
			statesNobody(what)
			if stored := rig.mailOf(t, sidesRole); stored != sent+1 {
				t.Errorf("after %s of %s the service holds %d messages, want %d", what, message, stored, sent+1)
			}
		}
	}

	released := nobody(http.MethodPost, "/v1/interests/unsubscribe", body(`{"session_id":%q,"topics":[%q],"client_instance_id":"epoch-1"}`, sidesHolder, topic))
	requireStatus(t, released, http.StatusOK, "the release")
	statesNobody("the release")
	if lease := rig.lease(t, sidesRole); lease.Holder != nil {
		t.Errorf("after the release the lease names %+v", lease.Holder)
	}
	if t.Failed() {
		t.Logf("the role service: %s", rig.serviceLogs)
	}
}
