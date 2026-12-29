package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	recipientInVault = "session-placed-in-the-vault"
	recipientInOpen  = "session-placed-in-the-open"

	recipientInsider = "alice"
	recipientOutside = "bob@d.example"
	recipientLimited = "carol@d.example"
	// recipientElsewhere is a full member who sees one private project, CELLAR, and not VAULT.
	recipientElsewhere = "erin@d.example"

	recipientVaultRole = "reviewer-of-the-vault"
)

type messageRecipientOptions struct {
	everythingPublic, relay bool
	broker                  *ciphertokentest.StubBroker
}

type messageRecipientRig struct {
	*liveSocketRig
	issue     string
	published *recordingOutboxPublisher

	mu      sync.Mutex
	holders map[string]string
}

func (rig *messageRecipientRig) hold(role, sessionID string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.holders[role] = sessionID
}

func (rig *messageRecipientRig) holderOf(role string) string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.holders[role]
}

func (rig *messageRecipientRig) answerRole(w http.ResponseWriter, role string) {
	if holder := rig.holderOf(role); holder != "" {
		WriteJSON(w, http.StatusOK, listenerwire.RoleHolder{
			Role: role, Holder: holder, HolderState: "live", Title: "The holder", Capabilities: []string{"steer", "btw"},
		})
		return
	}
	WriteJSON(w, http.StatusNotFound, listenerwire.RoleRefusal{Error: "no holder for role " + role, Reason: "unclaimed"})
}

// publishToRole hands a post to the role's holder, and keeps it where nobody holds the role, as the listener's publish
// route does.
func (rig *messageRecipientRig) publishToRole(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var request listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.DispatchPost == nil {
		t.Errorf("decode a role publish: %v (%+v)", err, request)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	role := strings.TrimPrefix(request.Topic, contracts.RoleTopicPrefix)
	if holder := rig.holderOf(role); holder != "" {
		WriteJSON(w, http.StatusOK, map[string]string{"event_id": "envelope-for-the-holder", "recipient": holder})
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]string{"event_id": "envelope-kept"})
}

func newMessageRecipientRig(t *testing.T, options messageRecipientOptions) *messageRecipientRig {
	t.Helper()
	rig := &messageRecipientRig{
		published: &recordingOutboxPublisher{}, holders: map[string]string{recipientVaultRole: recipientInVault},
	}
	listener, _ := newBroadcastListener(t, `[
		{"session_id":"`+recipientInVault+`","title":"Vault","capabilities":["steer","btw"]},
		{"session_id":"`+recipientInOpen+`","title":"Open","capabilities":["steer","btw"]}
	]`, func(w http.ResponseWriter, r *http.Request) bool {
		role, namesRole := strings.CutPrefix(r.URL.Path, "/v1/roles/")
		switch {
		case r.URL.Path == "/v1/interests/":
			_, _ = w.Write([]byte(`[]`))
		case namesRole:
			rig.answerRole(w, role)
		case r.URL.Path == "/v1/messages/publish":
			rig.publishToRole(t, w, r)
		default:
			return false
		}
		return true
	})
	serving := testServerOptions{
		envoyURL: listener.URL, relay: options.relay, outboxPublisher: rig.published,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}
	if options.broker != nil {
		serving.brokerTokens = stubBrokerTokens(t, options.broker)
	}
	rig.liveSocketRig = newLiveSocketRig(t, serving, nil)
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
	}
	rig.issue = createPlainIssue(t, rig.handler, "OPEN")
	createPlainIssue(t, rig.handler, "VAULT")
	seedExec(t, rig.database, "the project of each session", `
		insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, 'VAULT', false, array['VAULT']), ($2, 'OPEN', false, array['OPEN'])
	`, recipientInVault, recipientInOpen)
	seedMember(t, rig.database, rig.storeDeps(), recipientOutside, "full", "")
	if !options.everythingPublic {
		hideSocketProject(t, rig.liveSocketRig)
		seedMember(t, rig.database, rig.storeDeps(), recipientLimited, "restricted", "OPEN")
		rig.addCellar(t)
	}
	return rig
}

// addCellar makes the private project CELLAR. The insider owns it, so that the insider still sees every project.
func (rig *messageRecipientRig) addCellar(t *testing.T) {
	t.Helper()
	seedExec(t, rig.database, "a second private project", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('CELLAR', 'Cellar', $1, $1, 'private')
	`, recipientInsider)
	seedMember(t, rig.database, rig.storeDeps(), recipientElsewhere, "full", "CELLAR")
}

func (rig *messageRecipientRig) storeDeps() Deps {
	deps := rig.served.deps
	deps.Store = rig.database
	return deps
}

type messageWriter struct {
	name string
	send func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
}

func (rig *messageRecipientRig) person(login string) messageWriter {
	return messageWriter{login, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if body == nil {
			return dispatchRequest(t, rig.handler, method, path, nil, login)
		}
		return dispatchRequest(t, rig.handler, method, path, body, login)
	}}
}

func (rig *messageRecipientRig) personlessAgent() messageWriter {
	return messageWriter{"an agent without a person", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if body == nil {
			return agentRequest(t, rig.handler, method, path, nil, "agent-token")
		}
		named := maps.Clone(body)
		named["actor"] = map[string]string{"kind": "session", "id": "session-that-writes"}
		return agentRequest(t, rig.handler, method, path, named, "agent-token")
	}}
}

func (rig *messageRecipientRig) everyWriter() []messageWriter {
	return []messageWriter{rig.person(recipientOutside), rig.personlessAgent(), rig.person(recipientLimited), rig.person(recipientElsewhere)}
}

func (rig *messageRecipientRig) newIssue(t *testing.T) string {
	t.Helper()
	return createdIssue(t, "file an issue of OPEN", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "OPEN", "title": "An addressed issue", "force": true}, recipientInsider)).Key
}

func messageTo(target string) map[string]any {
	return map[string]any{"body": "Please check the build.", "target": target, "delivery": "btw"}
}

func readingOf(response *httptest.ResponseRecorder) string {
	return fmt.Sprintf("%d %s", response.Code, response.Body.String())
}
