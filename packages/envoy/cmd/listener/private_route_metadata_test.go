package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type privateMetadataRig struct {
	*privateRig
	sessionID string
	role      string
	heartbeat int64
	recordAt  int64
	rowAt     int64
}

func newPrivateMetadataRig(t *testing.T) *privateMetadataRig {
	t.Helper()
	rig := newPrivateRig(t)
	const sessionID = "ses_private_metadata"
	const role = "private-metadata-reviewer"
	owner := rig.namedToken(sessionID, "PRIV")
	requireStatus(t, rig.subscribe(t, owner, sessionID), http.StatusOK, "the PRIV registration")
	requireStatus(t, rig.claimAs(t, owner, sessionID, role), http.StatusOK, "the claim of a role naming no project")
	entry, err := rig.deps.sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the PRIV registration: %v", err)
	}
	r := &privateMetadataRig{privateRig: rig, sessionID: sessionID, role: role,
		heartbeat: entry.UpdatedAt, recordAt: entry.UpdatedAt - 2_000, rowAt: entry.UpdatedAt - 1_000}
	interest, err := rig.deps.registry.Get(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read the PRIV registration's interest row: %v", err)
	}
	rawPut(t, rig, bus.InterestBucket, sessionID, map[string]any{
		"session_id": sessionID, "machine_id": interest.MachineID, "dir": interest.Dir,
		"topics": interest.Topics, "updated_at": r.rowAt,
	})
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(sessionID); err != nil {
		t.Fatalf("stop the PRIV registration: %v", err)
	}
	testwait.Eventually(t, "the private heartbeat retained without its registration", func() bool {
		_, err := rig.deps.sessions.Get(sessionID)
		return err != nil && rig.deps.sessions.LastSeen(sessionID) == r.heartbeat
	})
	rawPut(t, rig, bus.KnownSessionBucket, sessionID, map[string]any{
		"session_id": sessionID, "title": "public record", "capabilities": []string{},
		"topics": []string{contracts.LegacyAgentSubject(sessionID)}, "last_seen": r.recordAt,
		"principal": "person:outside@example.com", "principal_recorded": true,
		"scope": map[string]any{"projects": []string{"PUBLIC"}, "principal": "person:outside@example.com", "recorded_at": r.recordAt},
	})
	testwait.Eventually(t, "the public known record and distinct interest row time", func() bool {
		record, recorded := rig.deps.known.Get(sessionID)
		items, err := rig.deps.registry.ListMatching("")
		return recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), []string{"PUBLIC"}) &&
			record.LastSeen == r.recordAt && err == nil && slices.ContainsFunc(items, func(item store.Interest) bool {
			return item.SessionID == sessionID && item.UpdatedAt == r.rowAt
		})
	})
	rig.makePrivate(t, "PRIV")
	return r
}

func TestInterestRoutesWithholdTimesOfAForgottenPrivateRegistration(t *testing.T) {
	t.Parallel()
	rig := newPrivateMetadataRig(t)
	for index, row := range []struct {
		name      string
		projects  []string
		public    bool
		wantTimes bool
	}{
		{name: "a token without PRIV", projects: []string{"PUBLIC"}},
		{name: "a token naming PRIV", projects: []string{"PUBLIC", "PRIV"}, wantTimes: true},
		{name: "PRIV is public", projects: []string{"PUBLIC"}, public: true, wantTimes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.public {
				rig.makePublic(t, "PRIV")
			}
			token := rig.personToken(fmt.Sprintf("ses_interest_metadata_reader_%d", index), row.projects...)
			for _, path := range []string{"/v1/interests/", "/v1/interests/?subject=" + contracts.LegacyAgentSubject(rig.sessionID), "/v1/interests/" + rig.sessionID} {
				answer := rig.call(t, http.MethodGet, token, path, "")
				requireStatus(t, answer, http.StatusOK, path)
				var got listenerwire.InterestRow
				if strings.HasPrefix(path, "/v1/interests/"+rig.sessionID) {
					if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
						t.Fatalf("decode %s: %v", answer.Body.String(), err)
					}
				} else {
					var found bool
					got, found = readInterestRows(t, answer, path)[rig.sessionID]
					if !found {
						t.Fatalf("%s omitted the session whose known record is public", path)
					}
				}
				wantSeen, wantUpdated := int64(0), int64(0)
				if row.wantTimes {
					wantSeen, wantUpdated = rig.heartbeat, rig.rowAt
				}
				if got.SessionID != rig.sessionID || got.LastSeen != wantSeen || got.UpdatedAt != wantUpdated {
					t.Errorf("GET %s = %+v, want session %s with last_seen %d and updated_at %d (public record time %d)",
						path, got, rig.sessionID, wantSeen, wantUpdated, rig.recordAt)
				}
			}
		})
	}
	answer := rig.call(t, http.MethodGet, rig.personToken("ses_interest_metadata_unknown", "PUBLIC"), "/v1/interests/ses_never_registered_metadata", "")
	requireStatus(t, answer, http.StatusNotFound, "the interest read of an unknown session")
}

func TestRoleRoutesWithholdTheHeartbeatOfAForgottenPrivateRegistration(t *testing.T) {
	t.Parallel()
	rig := newPrivateMetadataRig(t)
	for index, row := range []struct {
		name      string
		projects  []string
		public    bool
		wantTimes bool
	}{
		{name: "a token without PRIV", projects: []string{"PUBLIC"}},
		{name: "a token naming PRIV", projects: []string{"PUBLIC", "PRIV"}, wantTimes: true},
		{name: "PRIV is public", projects: []string{"PUBLIC"}, public: true, wantTimes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.public {
				rig.makePublic(t, "PRIV")
			}
			token := rig.personToken(fmt.Sprintf("ses_role_metadata_reader_%d", index), row.projects...)
			for _, request := range []struct {
				method string
				path   string
				body   string
			}{
				{method: http.MethodGet, path: "/v1/roles/" + rig.role},
				{method: http.MethodPost, path: "/v1/messages/publish", body: noSessionPublish(rig.role, "a message with no source session")},
			} {
				answer := rig.call(t, request.method, token, request.path, request.body)
				requireStatus(t, answer, http.StatusNotFound, request.method+" "+request.path)
				var got listenerwire.RoleRefusal
				if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode %s: %v", answer.Body.String(), err)
				}
				if got.Holder != rig.sessionID || got.Reason != roles.Lapsed {
					t.Fatalf("%s %s = %s, want the lapsed holder %s whose known record is public", request.method, request.path, answer.Body.String(), rig.sessionID)
				}
				if row.wantTimes {
					if got.LastSeen == nil || *got.LastSeen != rig.heartbeat {
						t.Errorf("%s %s = %s, want last_seen %d", request.method, request.path, answer.Body.String(), rig.heartbeat)
					}
				} else if got.LastSeen != nil || strings.Contains(got.Error, fmt.Sprint(rig.heartbeat)) {
					t.Errorf("%s %s exposed the private registration's heartbeat: %s", request.method, request.path, answer.Body.String())
				}
			}
		})
	}
	answer := rig.call(t, http.MethodGet, rig.personToken("ses_role_metadata_unknown", "PUBLIC"), "/v1/roles/no-such-metadata-role", "")
	requireStatus(t, answer, http.StatusNotFound, "the lookup of an unclaimed role")
}

func TestInterestRoutesKeepARetainedPublicRegistrationsTimes(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const target = "ses_public_metadata_control"
	token := rig.namedToken(target, "PUBLIC")
	requireStatus(t, rig.subscribe(t, token, target), http.StatusOK, "the PUBLIC registration")
	entry, err := rig.deps.sessions.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	row, err := rig.deps.registry.Get(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the PUBLIC registration's known record", func() bool {
		record, recorded := rig.deps.known.Get(target)
		return recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), []string{"PUBLIC"})
	})
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(target); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the retained PUBLIC registration", func() bool {
		_, err := rig.deps.sessions.Get(target)
		return err != nil && rig.deps.sessions.LastSeen(target) == entry.UpdatedAt
	})
	rig.makePrivate(t, "PRIV")
	reader := rig.namedToken("ses_public_metadata_reader", "PUBLIC")
	for _, path := range []string{"/v1/interests/", "/v1/interests/" + target} {
		answer := rig.call(t, http.MethodGet, reader, path, "")
		requireStatus(t, answer, http.StatusOK, path)
		var got listenerwire.InterestRow
		if path == "/v1/interests/" {
			got = readInterestRows(t, answer, path)[target]
		} else if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.SessionID != target || got.LastSeen != entry.UpdatedAt || got.UpdatedAt != row.UpdatedAt {
			t.Errorf("GET %s = %+v, want PUBLIC session %s with heartbeat %d and row time %d despite unrelated PRIV", path, got, target, entry.UpdatedAt, row.UpdatedAt)
		}
	}
}
