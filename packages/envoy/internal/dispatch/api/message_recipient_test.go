package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	recipientInVault   = "session-placed-in-the-vault"
	recipientInOpen    = "session-placed-in-the-open"
	recipientReturning = "session-the-listener-has-lost"
	recipientMissing   = "session-that-never-started"

	recipientInsider = "alice"
	recipientOutside = "bob@d.example"
	recipientLimited = "carol@d.example"
	// recipientElsewhere is a full member who sees one private project, CELLAR, and not VAULT.
	recipientElsewhere = "erin@d.example"

	recipientVaultRole  = "reviewer-of-the-vault"
	recipientVacantRole = "reviewer-of-nothing"

	// recipientNoProject is a Legion project that no daemon ever answered for.
	recipientNoProject = "nobody"

	registeredTitle = "A registered session's title"
)

type messageRecipientOptions struct {
	everythingPublic, relay bool
	broker                  *canonicalUseBroker
	queue                   AgentPublisher
	stream                  agentstream.Source
	// registered are more sessions that the listener knows, each with the credential of its registration.
	registered map[string]envoybus.SessionCredential
	// wholeAnswers takes off the time limits that leave a part out of an answer on a loaded machine.
	wholeAnswers bool
}

type messageRecipientRig struct {
	*liveSocketRig
	issue        string
	vaultIssue   string
	listenerHost string
	sends        *broadcastListener
	published    *recordingOutboxPublisher
	logs         *logBuffer
	accessDown   atomic.Bool
	accessReads  atomic.Int64

	// answering is what the listener says of each Legion project's daemon but recipientNoProject's, publishDown an
	// outage of its publish route.
	answering, publishDown atomic.Bool

	mu        sync.Mutex
	holders   map[string]string
	rolePosts []string
}

var recipientProjects = map[string][]string{recipientInVault: {"VAULT", "OPEN"}, recipientInOpen: {"OPEN"}}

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

func (rig *messageRecipientRig) rolesPublishedTo() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.rolePosts)
}

func (rig *messageRecipientRig) answerRole(w http.ResponseWriter, role string) {
	if holder := rig.holderOf(role); holder != "" {
		WriteJSON(w, http.StatusOK, listenerwire.RoleHolder{
			Role: role, Holder: holder, HolderState: "live", Title: "The holder", Capabilities: []string{"steer", "btw"},
		})
		return
	}
	project, _, _, legion := legionclaim.CutClaimToken(role)
	WriteJSON(w, http.StatusNotFound, listenerwire.RoleRefusal{
		Error: "no holder for role " + role, Reason: "unclaimed",
		Answering: legion && project != recipientNoProject && rig.answering.Load(),
	})
}

// publishToRole asks Dispatch's own answer to the listener's question before it hands a post to the role's holder, and
// keeps the post where that refuses the holder, as the listener's publish route does.
func (rig *messageRecipientRig) publishToRole(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var request listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.DispatchPost == nil {
		t.Errorf("decode a role publish: %v (%+v)", err, request)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	role := strings.TrimPrefix(request.Topic, contracts.RoleTopicPrefix)
	rig.mu.Lock()
	rig.rolePosts = append(rig.rolePosts, role)
	rig.mu.Unlock()
	if rig.publishDown.Load() {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the stream did not answer"})
		return
	}
	if holder := rig.holderOf(role); holder != "" {
		allowed, err := withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(r.Context(), rig.database.Pool,
			access.RecipientActor(holder, recipientInsider, recipientProjects[holder], true, ""),
			contracts.Envelope{Source: "dispatch", SourceEventID: bus.DispatchPostEventID(*request.DispatchPost), Topic: request.Topic})
		if err != nil {
			t.Errorf("ask whether %s may take %+v: %v", holder, *request.DispatchPost, err)
		}
		if allowed {
			WriteJSON(w, http.StatusOK, map[string]string{"event_id": "envelope-for-the-holder", "recipient": holder})
			return
		}
	}
	WriteJSON(w, http.StatusAccepted, map[string]string{"event_id": "envelope-kept"})
}

func newMessageRecipientRig(t *testing.T, options messageRecipientOptions) *messageRecipientRig {
	t.Helper()
	rig := &messageRecipientRig{
		published: &recordingOutboxPublisher{}, holders: map[string]string{recipientVaultRole: recipientInVault},
	}
	registered := ""
	for sessionID := range options.registered {
		registered += `,{"session_id":"` + sessionID + `","title":"` + registeredTitle + `","capabilities":["steer","btw"]}`
	}
	listener, sends := newBroadcastListener(t, `[
		{"session_id":"`+recipientInVault+`","title":"Vault","capabilities":["steer","btw"]},
		{"session_id":"`+recipientInOpen+`","title":"Open","capabilities":["steer","btw"]}`+registered+`
	]`, func(w http.ResponseWriter, r *http.Request) bool {
		sessionID, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		role, namesRole := strings.CutPrefix(r.URL.Path, "/v1/roles/")
		switch {
		case r.URL.Path == "/v1/interests/":
			_, _ = w.Write([]byte(`[]`))
		case namesRole:
			rig.answerRole(w, role)
		case r.URL.Path == "/v1/messages/publish":
			rig.publishToRole(t, w, r)
		case !registry || r.URL.Query().Get("view") != listenerwire.SessionAccessView:
			return false
		case rig.accessDown.Load():
			rig.accessReads.Add(1)
			WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the store behind " + r.Host + " did not answer"})
		default:
			rig.accessReads.Add(1)
			credential, found := options.registered[sessionID]
			if projects, placed := recipientProjects[sessionID]; placed {
				credential, found = envoybus.SessionCredential{Person: recipientInsider, Projects: projects, Broker: true}, true
			}
			if !found {
				w.WriteHeader(http.StatusNotFound)
				return true
			}
			WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
				SessionID: sessionID, Registration: "registration-of-" + sessionID, Credential: &credential,
			})
		}
		return true
	})
	logs, logger := serverLog()
	rig.sends, rig.logs, rig.listenerHost = sends, logs, strings.TrimPrefix(listener.URL, "http://")
	serving := testServerOptions{
		envoyURL: listener.URL, logger: logger, relay: options.relay, outboxPublisher: rig.published, agentPublisher: options.queue,
		agentStream:         options.stream,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}
	if options.broker != nil {
		serving.brokerTokens = stubBrokerTokens(t, options.broker)
	}
	if options.wholeAnswers {
		serving.clock = clocktest.Held()
	}
	rig.liveSocketRig = newLiveSocketRig(t, serving, nil)
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
	}
	if options.wholeAnswers {
		rig.served.adviceQueryHook = func(ctx context.Context, tx pgx.Tx, _ string) error {
			_, err := tx.Exec(ctx, "set local statement_timeout = 0")
			return err
		}
	}
	rig.issue = createPlainIssue(t, rig.handler, "OPEN")
	rig.vaultIssue = createPlainIssue(t, rig.handler, "VAULT")
	seedExec(t, rig.database, "the project of each session", `
		insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, 'VAULT', false, array['VAULT']), ($2, 'OPEN', false, array['OPEN']), ($3, 'OPEN', false, array['OPEN'])
	`, recipientInVault, recipientInOpen, recipientReturning)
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

func directMessage() map[string]any {
	return map[string]any{"body": "Please check the build.", "delivery": "btw"}
}

// requireQueued checks that each attempt of the message waits for session as one to a session that the listener does
// not know, and that an attempt repeats an earlier copy where repeats says so.
func (rig *messageRecipientRig) requireQueued(t *testing.T, messageID, session string, repeats ...bool) {
	t.Helper()
	awaitIntentsSettled(t, rig.database, messageID)
	stored := messageAttempts(t, rig.database, messageID)
	if len(stored) != len(repeats) {
		t.Fatalf("message %s to %s holds %d attempts %+v, want %d", messageID, session, len(stored), stored, len(repeats))
	}
	for index, attempt := range stored {
		if attempt.State != model.DeliveryStateQueued || attempt.SessionID != session || attempt.Error != nil ||
			attempt.Duplicate != repeats[index] || (attempt.EnvelopeID == nil) != repeats[index] {
			t.Fatalf("attempt %d of message %s to %s is %+v, want it queued, a repeat: %t", index+1, messageID, session, attempt, repeats[index])
		}
	}
}

func (rig *messageRecipientRig) tryAgain(t *testing.T, writer messageWriter, messageID, mode string) *httptest.ResponseRecorder {
	t.Helper()
	response := writer.send(t, http.MethodPost, "/api/v2/messages/"+messageID+"/deliveries", map[string]any{"delivery": mode})
	if response.Code != http.StatusCreated {
		t.Fatalf("try message %s again: %d %s", messageID, response.Code, response.Body.String())
	}
	return response
}

// requireLoggedReason checks that the log says why the post does not reach the hidden session. It can say the same of
// a missing one, whose id a limited member does not see either.
func (rig *messageRecipientRig) requireLoggedReason(t *testing.T, post, session string) {
	t.Helper()
	if session == recipientInVault && rig.loggedReason(post, session) == "" {
		t.Errorf("no log line says why %s does not reach %s:\n%s", post, session, rig.logs.Lines(post))
	}
}

func (rig *messageRecipientRig) loggedReason(messageID, session string) string {
	for line := range strings.Lines(rig.logs.Lines(messageID)) {
		if _, reason, found := strings.Cut(line, "reason="); found && strings.Contains(line, "session:"+session) {
			return strings.TrimSpace(reason)
		}
	}
	return ""
}

// requireNothingReached checks that nothing went to the hidden session: the listener was sent nothing, nothing is on
// the session's own subject, and the copy that Dispatch queues elsewhere carries no text.
func (rig *messageRecipientRig) requireNothingReached(t *testing.T) {
	t.Helper()
	awaitRelayAndOutboxIdle(t, rig.database)
	if targets := rig.sends.targets(); len(targets) != 0 {
		t.Errorf("the listener was sent a message for %v, want none", targets)
	}
	own := contracts.LegacyAgentSubject(recipientInVault)
	for _, queued := range publishedBy(t, rig.served.deps) {
		if queued.Topic == own || queued.Topic == bus.UnseenSessionSubject && queued.PayloadSummary+queued.Payload != "" {
			t.Errorf("Dispatch queued %+v, want nothing on %s and no text on %s", queued, own, bus.UnseenSessionSubject)
		}
	}
	rig.published.mu.Lock()
	defer rig.published.mu.Unlock()
	for _, item := range rig.published.items {
		if item.Topic == own {
			t.Errorf("the outbox published %s to the hidden session's own subject", item.EventID)
		}
	}
}

var generatedEnvelopeID = regexp.MustCompile(`"envelope_id": ?"[0-9a-f]{32}"`)

var issueKeyOfOpen = regexp.MustCompile(`OPEN-[0-9]+`)

// readingWithout is a reading without what differs between two posts that say the same. A session's messages hold
// those of the earlier writers too, each on an issue of its own.
func readingWithout(text, issue, session string) string {
	if issue != "" {
		text = strings.ReplaceAll(text, issue, "<issue>")
	}
	text = issueKeyOfOpen.ReplaceAllString(text, "<another issue>")
	return generatedEnvelopeID.ReplaceAllString(withoutGenerated(text, session), `"envelope_id":"<envelope>"`)
}

func readingOf(response *httptest.ResponseRecorder) string {
	return fmt.Sprintf("%d %s", response.Code, response.Body.String())
}

func eventsOfFamily(t *testing.T, response *httptest.ResponseRecorder, family string) string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue's events: %d %s", response.Code, response.Body.String())
	}
	type recorded struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	events := slices.DeleteFunc(decodeBody[[]recorded](t, response), func(event recorded) bool {
		return !strings.HasPrefix(event.Type, family)
	})
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// graphOf is what the graph holds of the post: each relation that leaves its node.
func (rig *messageRecipientRig) graphOf(t *testing.T, post string) string {
	t.Helper()
	var relations string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(jsonb_agg(jsonb_build_array(from_kind, kind, to_kind, to_id, asserted) order by kind, to_kind, to_id), '[]')::text
		from graph_tuples where from_id = $1
	`, post).Scan(&relations); err != nil {
		t.Fatalf("read the graph of %s: %v", post, err)
	}
	if relations == "[]" {
		t.Fatalf("the graph holds no relation of %s", post)
	}
	return relations
}

func requireSameReadings(t *testing.T, hidden, missing map[string]string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		if hidden[name] != missing[name] {
			t.Errorf("%s tells a hidden session from a missing one:\nhidden:  %s\nmissing: %s", name, hidden[name], missing[name])
		}
	}
}

func (rig *messageRecipientRig) listedFor(t *testing.T, login, session string) []string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list %s's conversations as %s: %d %s", session, login, response.Code, response.Body.String())
	}
	ids := []string{}
	for _, read := range decodeBody[[]agentConversationRead](t, response) {
		ids = append(ids, read.Message.ID)
	}
	return ids
}

func requireNamesRecipient(t *testing.T, response *httptest.ResponseRecorder, session string) {
	t.Helper()
	recipients := decodeBody[struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, response).Recipients
	if !slices.ContainsFunc(recipients.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "session" && item.ID == session
	}) {
		t.Errorf("the write names the recipients %+v, want %s among them", recipients, session)
	}
}

func (rig *messageRecipientRig) keptOnIssue(t *testing.T, writer messageWriter, session string) map[string]string {
	t.Helper()
	issue := rig.newIssue(t)
	answer := writer.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/messages", messageTo("session:"+session))
	message := requireCreatedMessage(t, answer)
	rig.requireQueued(t, message.ID, session, false)
	retry := rig.tryAgain(t, writer, message.ID, "steer")
	rig.requireQueued(t, message.ID, session, false, false)
	repeat := rig.tryAgain(t, writer, message.ID, "steer")
	rig.requireQueued(t, message.ID, session, false, false, true)
	rig.requireLoggedReason(t, message.ID, session)
	readings := map[string]string{
		"the answer":             readingOf(answer),
		"the retry":              readingOf(retry),
		"the repeat":             readingOf(repeat),
		"the message":            readingOf(writer.send(t, http.MethodGet, "/api/v2/messages/"+message.ID, nil)),
		"the issue's messages":   readingOf(writer.send(t, http.MethodGet, "/api/v2/issues/"+issue+"/messages", nil)),
		"the issue's events":     eventsOfFamily(t, writer.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=50", nil), "message."),
		"the session's messages": readingOf(writer.send(t, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil)),
		"the graph":              rig.graphOf(t, message.ID),
	}
	for name, text := range readings {
		readings[name] = readingWithout(text, issue, session)
	}
	return readings
}

func (rig *messageRecipientRig) keptDirect(t *testing.T, client *socketClient, session string) (string, map[string]string) {
	t.Helper()
	writer := rig.person(recipientOutside)
	path := "/api/v2/agents/" + session + "/messages"
	answer := writer.send(t, http.MethodPost, path, directMessage())
	message := requireCreatedMessage(t, answer)
	rig.requireQueued(t, message.ID, session, false)
	rig.requireLoggedReason(t, message.ID, session)
	_, created := eventOfType(t, client, "events", "message.created")
	_, settled := eventOfType(t, client, "events", "message.delivery")
	if !strings.Contains(string(created.Payload), message.ID) || !strings.Contains(string(settled.Payload), message.ID) {
		t.Fatalf("the live events %s and %s are not message %s's", created.Payload, settled.Payload, message.ID)
	}
	readings := map[string]string{
		"the answer":                readingOf(answer),
		"the message":               readingOf(writer.send(t, http.MethodGet, "/api/v2/messages/"+message.ID, nil)),
		"the conversations":         readingOf(writer.send(t, http.MethodGet, path, nil)),
		"the v1 conversations":      readingOf(writer.send(t, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil)),
		"the live creation":         string(created.Payload),
		"the live delivery receipt": string(settled.Payload),
		"the graph":                 rig.graphOf(t, message.ID),
	}
	for name, text := range readings {
		readings[name] = readingWithout(text, "", session)
	}
	return message.ID, readings
}

func TestAnIssueMessageToAHiddenSessionReadsAsOneToAMissingSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true, wholeAnswers: true})
	// The hidden session is a project's controller too, which a send to its id must not tell.
	rig.hold(contracts.ControllerRoleToken("open"), recipientInVault)
	for _, writer := range rig.everyWriter() {
		t.Run(writer.name, func(t *testing.T) {
			requireSameReadings(t, rig.keptOnIssue(t, writer, recipientInVault), rig.keptOnIssue(t, writer, recipientMissing))
		})
	}
	everyone := len(rig.everyWriter())
	for _, row := range []struct {
		login, session string
		want           int
	}{
		{recipientOutside, recipientInVault, everyone},
		{recipientOutside, recipientMissing, everyone},
		{recipientInsider, recipientInVault, 0},
		{recipientInsider, recipientMissing, everyone},
	} {
		if listed := rig.listedFor(t, row.login, row.session); len(listed) != row.want {
			t.Errorf("%s's list of %s holds %v, want %d messages", row.login, row.session, listed, row.want)
		}
	}
	rig.requireNothingReached(t)
}

func TestADirectMessageToAHiddenSessionReadsAsOneToAMissingSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true, wholeAnswers: true})
	client := rig.dialBuild(t, "dev", asUser(recipientOutside))
	subscribeEvents(t, client, "events", nil)
	hiddenID, hidden := rig.keptDirect(t, client, recipientInVault)
	missingID, missing := rig.keptDirect(t, client, recipientMissing)
	requireSameReadings(t, hidden, missing)
	for session, id := range map[string]string{recipientInVault: hiddenID, recipientMissing: missingID} {
		if listed := rig.listedFor(t, recipientOutside, session); !slices.Equal(listed, []string{id}) {
			t.Errorf("the writer's list of %s holds %v, want its message %s", session, listed, id)
		}
	}
	if listed := rig.listedFor(t, recipientInsider, recipientInVault); len(listed) != 0 {
		t.Errorf("the hidden session's list holds %v for a person who sees the session, want no entry", listed)
	}
	rig.requireNothingReached(t)
}

// TestADirectMessageRefusesAHiddenSessionAsAMissingOne: an agent without a person may send none, and a limited
// member's is kept for its writer.
func TestADirectMessageRefusesAHiddenSessionAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	for _, row := range []struct {
		writer messageWriter
		want   int
	}{{rig.personlessAgent(), http.StatusForbidden}, {rig.person(recipientLimited), http.StatusCreated}} {
		t.Run(row.writer.name, func(t *testing.T) {
			answer := func(session string) string {
				response := row.writer.send(t, http.MethodPost, "/api/v2/agents/"+session+"/messages", directMessage())
				if response.Code != row.want {
					t.Errorf("a direct message to %s: %d %s, want %d", session, response.Code, response.Body.String(), row.want)
				}
				return readingWithout(readingOf(response), "", session)
			}
			if hidden, missing := answer(recipientInVault), answer(recipientMissing); hidden != missing {
				t.Errorf("the answer tells a hidden session from a missing one:\nhidden:  %s\nmissing: %s", hidden, missing)
			}
		})
	}
	rig.requireNothingReached(t)
}

func TestAWithheldMessageWaitsForItsWritersRetry(t *testing.T) {
	t.Parallel()
	requireWithheldUntilTheRetry(t, newMessageRecipientRig(t, messageRecipientOptions{relay: true}))
}

func requireWithheldUntilTheRetry(t *testing.T, rig *messageRecipientRig) {
	t.Helper()
	writer := rig.person(recipientOutside)
	path := "/api/v2/agents/" + recipientInVault + "/messages"
	kept := requireCreatedMessage(t, writer.send(t, http.MethodPost, path, directMessage()))
	rig.requireQueued(t, kept.ID, recipientInVault, false)
	requireListed := func(when string, want map[string]string) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/"+recipientInVault+"/messages", nil, recipientInsider)
		states := map[string]string{}
		for _, read := range decodeBody[[]agentConversationRead](t, response) {
			states[read.Message.ID] = slices.MaxFunc(read.Message.Deliveries, func(a, b model.MessageDelivery) int { return a.Attempt - b.Attempt }).State
		}
		if response.Code != http.StatusOK || !maps.Equal(states, want) {
			t.Errorf("%s the session's list for a person who sees the session is %d with %v, want %v", when, response.Code, states, want)
		}
	}
	requireListed("before the grant", map[string]string{})

	seedMember(t, rig.database, rig.storeDeps(), recipientOutside, "full", "VAULT")
	rig.requireNothingReached(t)
	rig.requireQueued(t, kept.ID, recipientInVault, false)
	requireListed("after the grant", map[string]string{})

	rig.tryAgain(t, writer, kept.ID, "btw")
	fresh := requireCreatedMessage(t, writer.send(t, http.MethodPost, path, directMessage()))
	for _, delivered := range []struct {
		id      string
		attempt int
	}{{kept.ID, 2}, {fresh.ID, 1}} {
		if settled := settledMessageDelivery(t, rig.database, delivered.id, delivered.attempt); settled.State != model.DeliveryStateSent || settled.SessionID != recipientInVault {
			t.Errorf("attempt %d of message %s after the grant is %+v, want it sent to %s", delivered.attempt, delivered.id, settled, recipientInVault)
		}
	}
	if targets := rig.sends.targets(); !slices.Equal(targets, []string{recipientInVault, recipientInVault}) {
		t.Errorf("the listener was sent messages for %v, want the retry and the new message", targets)
	}
	reached := map[string]string{kept.ID: model.DeliveryStateSent, fresh.ID: model.DeliveryStateSent}
	requireListed("once both messages reached it", reached)
	seedExec(t, rig.database, "take VAULT from the writer", `delete from project_access where project_key = 'VAULT' and principal = $1`, recipientOutside)
	requireListed("once the writer has lost its access again", reached)
}

// streamHolds is what a consumer gets that starts now to read subject from the stream's first message.
func streamHolds(t *testing.T, client *bus.Client, subject string) []contracts.Envelope {
	t.Helper()
	sub, err := client.JS().PullSubscribe(subject, "", natsgo.BindStream(bus.Stream))
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	info, err := sub.ConsumerInfo()
	if err != nil {
		t.Fatalf("count the messages of %s: %v", subject, err)
	}
	if info.NumPending == 0 {
		return nil
	}
	messages, err := sub.Fetch(int(info.NumPending), natsgo.MaxWait(5*time.Second))
	if err != nil {
		t.Fatalf("fetch the messages of %s: %v", subject, err)
	}
	items := make([]contracts.Envelope, len(messages))
	for index, message := range messages {
		if err := json.Unmarshal(message.Data, &items[index]); err != nil {
			t.Fatalf("decode a message of %s: %v", subject, err)
		}
	}
	return items
}

func TestAMessageToAnUnknownSessionWaitsWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect Dispatch's bus client: %v", err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, client) })
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true, queue: client})
	writer := rig.person(recipientOutside)
	for _, session := range []string{recipientMissing, recipientInVault} {
		message := requireCreatedMessage(t, writer.send(t, http.MethodPost, "/api/v2/agents/"+session+"/messages", directMessage()))
		rig.requireQueued(t, message.ID, session, false)
		rig.tryAgain(t, writer, message.ID, "btw")
		rig.requireQueued(t, message.ID, session, false, true)
	}
	if got := streamHolds(t, client, contracts.LegacyAgentSubject(recipientMissing)); len(got) != 1 || got[0].PayloadSummary != directMessage()["body"] {
		t.Errorf("the session that registers after the message was queued gets %+v, want the message once", got)
	}
	if got := streamHolds(t, client, contracts.LegacyAgentSubject(recipientInVault)); len(got) != 0 {
		t.Errorf("the hidden session's own subject holds %+v, want nothing", got)
	}
	if got := streamHolds(t, client, bus.UnseenSessionSubject); len(got) != 1 || got[0].PayloadSummary+got[0].Payload != "" {
		t.Errorf("%s holds %+v, want one copy without the text", bus.UnseenSessionSubject, got)
	}
}

func TestAMessageFromAReaderOfTheSessionIsDelivered(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	answer := rig.person(recipientInsider).send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", messageTo("session:"+recipientInVault))
	message := requireCreatedMessage(t, answer)
	requireNamesRecipient(t, answer, recipientInVault)
	if settled := settledMessageDelivery(t, rig.database, message.ID, 1); settled.State != model.DeliveryStateSent || settled.SessionID != recipientInVault {
		t.Errorf("the attempt is %+v, want it sent to %s", settled, recipientInVault)
	}
	if targets := rig.sends.targets(); !slices.Equal(targets, []string{recipientInVault}) {
		t.Errorf("the listener was sent messages for %v, want one for %s", targets, recipientInVault)
	}
	if listed := rig.listedFor(t, recipientInsider, recipientInVault); !slices.Equal(listed, []string{message.ID}) {
		t.Errorf("the session's list holds %v, want message %s", listed, message.ID)
	}
}

func TestAMessageToARecordedSessionTheListenerLostKeepsItsRetries(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	answer := rig.person(recipientOutside).send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", messageTo("session:"+recipientReturning))
	message := requireCreatedMessage(t, answer)
	requireNamesRecipient(t, answer, recipientReturning)
	if attempts := messageAttempts(t, rig.database, message.ID); len(attempts) != 1 || attempts[0].State != model.DeliveryStatePending {
		t.Errorf("the attempts are %+v, want one pending", attempts)
	}
	if intents := intentsOf(t, rig.database, message.ID); len(intents) != 1 || intents[0].State != model.IntentPending {
		t.Errorf("the relay's intents are %+v, want one pending", intents)
	}
	if listed := rig.listedFor(t, recipientInsider, recipientReturning); !slices.Equal(listed, []string{message.ID}) {
		t.Errorf("the session's list holds %v, want message %s", listed, message.ID)
	}
}

func TestAnOrdinaryFailedAttemptStillNamesItsSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	unadvertised := messageTo("session:" + recipientInOpen)
	unadvertised["delivery"] = "aside"
	answer := rig.person(recipientOutside).send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", unadvertised)
	message := requireCreatedMessage(t, answer)
	requireNamesRecipient(t, answer, recipientInOpen)
	if settled := settledMessageDelivery(t, rig.database, message.ID, 1); settled.State != model.DeliveryStateFailed {
		t.Fatalf("an attempt in a mode that %s does not take is %+v, want it failed", recipientInOpen, settled)
	}
	if listed := rig.listedFor(t, recipientInsider, recipientInOpen); !slices.Equal(listed, []string{message.ID}) {
		t.Errorf("the session's list holds %v, want message %s", listed, message.ID)
	}
}

func TestAMessageToAnySessionIsSentWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{everythingPublic: true, relay: true})
	seedExec(t, rig.database, "a session that only an edge listener reported",
		`update agent_sessions set placed_by_edge = true, placed_by_broker = null where id = $1`, recipientInOpen)
	sent := map[string]string{}
	for _, session := range []string{recipientInVault, recipientInOpen, recipientMissing} {
		message := requireCreatedMessage(t, rig.person(recipientOutside).send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", messageTo("session:"+session)))
		if intents := intentsOf(t, rig.database, message.ID); len(intents) != 1 {
			t.Fatalf("the message to %s has the intents %+v, want one", session, intents)
		}
		sent[session] = message.ID
	}
	relayOutOfItsRetries(t, rig.database, sent[recipientMissing])
	for _, session := range []string{recipientInVault, recipientInOpen} {
		if settled := settledMessageDelivery(t, rig.database, sent[session], 1); settled.State != model.DeliveryStateSent {
			t.Errorf("the attempt to the registered session %s is %+v, want it sent", session, settled)
		}
	}
	if settled := settledMessageDelivery(t, rig.database, sent[recipientMissing], 1); settled.State != model.DeliveryStateQueued {
		t.Errorf("the attempt to an unknown session is %+v, want it queued by Dispatch", settled)
	}
	if targets, queued := rig.sends.targets(), publishedBy(t, rig.served.deps); !slices.Equal(targets, []string{recipientInOpen, recipientInVault}) || len(queued) != 1 {
		t.Errorf("the listener took messages for %v and Dispatch queued %d, want %s, %s and one", targets, len(queued), recipientInOpen, recipientInVault)
	}
	if reads := rig.accessReads.Load(); reads != 0 {
		t.Errorf("Dispatch read %d receiving registrations while everything is public, want none", reads)
	}
}
