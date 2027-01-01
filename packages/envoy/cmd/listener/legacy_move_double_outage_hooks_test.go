//go:build testhooks

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// Through an outage of both the known-session store and the list that a registration's topics are
// judged by, a registration that states a move renews the session only where the listener reads
// the session's entry and it names the registration's key. Another Sandbox of the same person gets
// the store outage's 503 and leaves the session's entry and presence record as they were, also
// where the session's entry cannot be read. The moved pod under its own key renews both, and so
// does the other Sandbox once its token states no move.
func TestThroughADoubleOutageAMoveRenewsOnlyWithTheEntrysKey(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		t.Run(listener.String(), func(t *testing.T) {
			t.Parallel()
			c := listener.start(t)
			s := storelessSession{"019a0000-1234-7000-8000-0000000000cd", nil}
			projects := []string{"OSS"}
			legacy := keyHolder{key: ciphertokentest.NewCaller(t)}
			source := serviceAnswer(s.id, legacyMoveAccount, legacy.key.JKT())
			if listener.edge {
				source.ProjectScope, source.Projects = ciphertoken.ProjectScopeNamed, projects
			}
			c.rig.broker.Says("storeless-legacy-token", source)
			requireStatus(t, s.registers(t, c, legacy, "storeless-legacy-token", projects...), http.StatusOK, "the source registration")
			pod := keyHolder{key: ciphertokentest.NewCaller(t)}
			moved := legacyMoveToken(t, c, s.id, pod, legacy, "019a0000-1234-7000-8000-000000000009", projects)
			requireStatus(t, s.registers(t, c, pod, moved, projects...), http.StatusOK, "the move")
			record, found, err := c.rig.deps.known.Read(t.Context(), s.id)
			if err != nil || !found || record.Principal != "person:sami@theorem.dev" || record.PendingMove != nil {
				t.Fatalf("control: the move left the record %+v (found %t, err %v); want it to name the moved principal", record, found, err)
			}
			listener.lose(t, c)
			asked := c.blind()
			register := func(by keyHolder, token string) *httptest.ResponseRecorder {
				return by.call(t, c, token, http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", asked))
			}

			before := s.state(t, c)
			other := keyHolder{key: ciphertokentest.NewCaller(t)}
			otherMove := legacyMoveToken(t, c, s.id, other, legacy, "019a0000-1234-7000-8000-00000000000a", projects)
			for _, unread := range []bool{false, true} {
				what, restore := "another Sandbox's move through the outage", func() {}
				if unread {
					what += ", where the session's entry cannot be read"
					restore = c.rig.deps.sessions.SetStoredByWriterSeamForTest(s.id, session.SessionEntry{}, false, errors.New("the entry read does not answer"))
				}
				answer := register(other, otherMove)
				restore()
				requireStoreMissing(t, answer, what)
				if body := answer.Body.String(); !strings.Contains(body, listenerwire.CodeKnownRecordUnreadable) || !strings.Contains(body, session.ErrKnownSessionsUnavailable.Error()) {
					t.Errorf("%s: answered 503 for another reason than the store outage: %s", what, strings.TrimSpace(body))
				}
				requireSameState(t, s.state(t, c), before)
			}
			renews := func(by keyHolder, token, what string) {
				t.Helper()
				since := s.state(t, c)
				answer := register(by, token)
				requireStatus(t, answer, http.StatusServiceUnavailable, what)
				if after := s.state(t, c); after.UpdatedAt <= since.UpdatedAt || after.Presence <= since.Presence {
					t.Errorf("after %s (%s) the session's entry is of %d and its presence record at %d, want both renewed since %d and %d",
						what, strings.TrimSpace(answer.Body.String()), after.UpdatedAt, after.Presence, since.UpdatedAt, since.Presence)
				}
			}
			renews(pod, moved, "the moved pod's registration through the outage")
			plain := sessionAnswer(s.id, "sami@theorem.dev", other.key.JKT())
			plain.Projects, plain.PersonPod, plain.SandboxUID = projects, true, "019a0000-1234-7000-8000-00000000000a"
			c.rig.broker.Says("storeless-plain-token", plain)
			renews(other, "storeless-plain-token", "another Sandbox's registration without a move")
		})
	}
}

func legacyMoveToken(t *testing.T, c *accessCase, sessionID string, pod, legacy keyHolder, sandbox string, projects []string) string {
	t.Helper()
	claims := legacyMoveClaims(t, pod.key, legacy.key)
	claims.Session, claims.Projects, claims.SandboxUID = sessionID, projects, sandbox
	token := "storeless-move-token-" + pod.key.JKT()
	c.rig.broker.Says(token, claims)
	return token
}
