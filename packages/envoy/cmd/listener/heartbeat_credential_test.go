package main

// heartbeat_credential_test.go holds what a heartbeat on the unchanged path (registerUnchanged)
// keeps of what the private rule reads: the credential of the session's entry, which that path's
// one write records as its own token's, and the scope of the session's known-session record, which
// that path does not write, so a record that does not carry the token's projects as its scope sends
// the heartbeat to the full path, which writes it.

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// credentialCause is a session registered with a broker token naming CREDS, kept by a full
// registration and the unchanged heartbeat after it (causeCase.keep).
func credentialCause(t *testing.T, name string) (*causeCase, *causeSession) {
	t.Helper()
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, name, "notifications.team.credential")
	s.caller = &ciphertoken.Caller{Session: s.id, Person: "credential@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"CREDS"}}
	c.keep(t, s)
	return c, s
}

// A heartbeat on the unchanged path writes the session's entry with its token's credential
// recorded: the token's projects and broker mark, stamped with the write's own registration time
// (SessionEntry.CredentialRecorded), as a full registration's write records them. An entry whose
// credential time is not its registration time reads as one whose credential nothing recorded,
// which the private rule holds as a private project's session the token does not name, so a
// session that heartbeats unchanged would lose its own credential at its first heartbeat. The
// same holds after a second unchanged heartbeat.
func TestAnUnchangedHeartbeatRecordsItsTokensCredential(t *testing.T) {
	t.Parallel()
	c, s := credentialCause(t, "credential")
	entries := openSessionStore(t, c.url)
	requireCredential := func(what string) {
		t.Helper()
		entry, err := session.DecodeEntry(s.id, entries.entry(t, s.id).value)
		if err != nil {
			t.Fatalf("decode the entry of %s: %v", s.id, err)
		}
		if !entry.CredentialRecorded() || !entry.BrokerToken || !slices.Equal(entry.Projects, []string{"CREDS"}) {
			t.Errorf("after %s the entry reads projects %v, broker token %t, credential recorded %t (credential_at %d, updated_at %d); want the token's [CREDS], true, recorded",
				what, entry.Projects, entry.BrokerToken, entry.CredentialRecorded(), entry.CredentialAt, entry.UpdatedAt)
		}
	}
	requireCredential("the unchanged heartbeat")
	c.register(t, s, "a second unchanged heartbeat", wantUnchangedPath)
	requireCredential("a second unchanged heartbeat")
}

// A heartbeat whose known-session record does not carry its token's projects as the record's
// scope takes the full path, which writes the record with that scope, and the heartbeat after it
// the unchanged path again: a record whose scope nothing recorded (an earlier build's write left
// the scope's stamp behind last_seen), and a record whose scope another registration recorded with
// other projects. The unchanged path writes no record, so a heartbeat it took would leave either
// standing, and a stopped session judged by it. Control: the plant keeps the record's principal
// recorded, so the admission's principal half holds (session.Admission.Holds) and only the scope
// differs.
func TestAHeartbeatWhoseKnownRecordLacksItsScopeTakesTheFullPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plant func(scope map[string]any, record map[string]any)
	}{
		{"a scope nothing recorded", func(scope, record map[string]any) {
			last, _ := record["last_seen"].(float64)
			scope["recorded_at"] = last - 1
		}},
		{"a scope recorded with other projects", func(scope, _ map[string]any) {
			scope["projects"] = []string{"OTHER"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, s := credentialCause(t, "scope")
			kv, err := c.a.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("open the known-session bucket: %v", err)
			}
			stored, err := kv.Get(s.id)
			if err != nil {
				t.Fatalf("read the known-session record of %s: %v", s.id, err)
			}
			var record map[string]any
			if err := json.Unmarshal(stored.Value(), &record); err != nil {
				t.Fatalf("decode the known-session record of %s: %v", s.id, err)
			}
			scope, ok := record["scope"].(map[string]any)
			if !ok {
				t.Fatalf("the full registration wrote the known-session record of %s with no scope: %s", s.id, stored.Value())
			}
			row.plant(scope, record)
			planted, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.Update(s.id, planted, stored.Revision()); err != nil {
				t.Fatalf("plant the known-session record of %s: %v", s.id, err)
			}
			read, found, err := c.a.known.Read(testwait.Context(t), s.id)
			if err != nil || !found || !read.PrincipalRecorded || (read.ScopeRecorded() && slices.Equal(read.ScopeProjects(), []string{"CREDS"})) {
				t.Fatalf("the plant did not take: the record of %s reads principal recorded %t, scope recorded %t with %v (found %t, %v); want the principal recorded and the scope not CREDS",
					s.id, read.PrincipalRecorded, read.ScopeRecorded(), read.ScopeProjects(), found, err)
			}
			c.fullThenUnchanged(t, s, "a known-session record whose scope is not the token's projects")
			read, _, err = c.a.known.Read(testwait.Context(t), s.id)
			if err != nil || !read.ScopeRecorded() || !slices.Equal(read.ScopeProjects(), []string{"CREDS"}) {
				t.Errorf("after the full registration the record of %s reads scope recorded %t with %v (%v); want the token's [CREDS] recorded",
					s.id, read.ScopeRecorded(), read.ScopeProjects(), err)
			}
		})
	}
}
