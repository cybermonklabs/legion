package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	// outsidePerson is a limited member of CELLAR, whose agents register at an edge listener.
	outsidePerson = "frank@d.example"
	notListed     = "not listed"
)

var (
	outsideCredential = envoybus.SessionCredential{Person: outsidePerson, Projects: []string{"CELLAR"}, Broker: true, HeldTo: "CELLAR"}
	vaultCredential   = envoybus.SessionCredential{Person: recipientInsider, Projects: []string{"VAULT"}, Broker: true, HeldTo: "VAULT"}
	unheldCredential  = envoybus.SessionCredential{Person: recipientInsider, Broker: true}
)

func edgeSessionID(number int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-0000000009%02d", number)
}

type edgeReportRig struct {
	*messageRecipientRig
	broker *canonicalUseBroker
	caller *brokerCaller
	stream *agentstream.Memory
}

// newEdgeReportRig knows one session for each credential, edgeSessionID(0) and up, and Dispatch has no row of any. One
// tuple of an issue of OPEN names each of them.
func newEdgeReportRig(t *testing.T, options messageRecipientOptions, credentials ...envoybus.SessionCredential) *edgeReportRig {
	t.Helper()
	rig := &edgeReportRig{broker: newCanonicalUseBroker(t), caller: newBrokerCaller(t), stream: agentstream.NewMemory()}
	options.broker, options.stream, options.registered = rig.broker, rig.stream, map[string]envoybus.SessionCredential{}
	for number, credential := range credentials {
		options.registered[edgeSessionID(number)] = credential
	}
	rig.messageRecipientRig = newMessageRecipientRig(t, options)
	if !options.everythingPublic {
		seedMember(t, rig.database, rig.storeDeps(), outsidePerson, "restricted", "CELLAR")
	}
	for number := range credentials {
		session := edgeSessionID(number)
		sessionUseTransportPage(rig.stream, session)
		seedExec(t, rig.database, "the node of "+session, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('session', $1, 'session', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, session)
		rig.nameInTuples(t, session, 1)
	}
	return rig
}

func (rig *edgeReportRig) nameInTuples(t *testing.T, session string, count int) {
	t.Helper()
	seedExec(t, rig.database, "tuples that name "+session, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'issue', $1, 'mentions', 'session', $2, now() + n * interval '1 microsecond', '{"kind":"user","id":"alice"}', 0
		from generate_series(1, $3::integer) n`, rig.issue, session, count)
}

func (rig *edgeReportRig) report(t *testing.T, session string, credential envoybus.SessionCredential, atEdge bool) {
	t.Helper()
	proof := credential
	if credential.Broker {
		proof.SessionUse = edgeFixtureSessionUse(session, credential)
	}
	answer, err := listenerSessionAccess(t.Context(), rig.database, nil,
		envoybus.SessionAccessRequest{Session: session, Credential: &proof, AtEdge: atEdge}, rig.served.deps.SessionUses)
	if err != nil || !answer.Allowed || answer.Settled == atEdge {
		t.Fatalf("a report of %s, at an edge %t, is answered %+v (%v), want it allowed, and settled only for a listener in the cluster", session, atEdge, answer, err)
	}
}

// callAs is the session's own request to Dispatch with a broker token of credential.
func (rig *edgeReportRig) callAs(t *testing.T, session string, credential envoybus.SessionCredential) {
	t.Helper()
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Person, answer.Projects = session, credential.Person, credential.Projects
	if credential.HeldTo == "" {
		answer.ProjectScope = ciphertoken.ProjectScopePerson
	}
	answer.SessionUse = edgeFixtureSessionUse(session, credential)
	token := "the token of " + session
	rig.broker.Says(token, answer)
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, rig.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("%s calls Dispatch: %d %s", session, response.Code, response.Body.String())
	}
}

func edgeFixtureSessionUse(session string, credential envoybus.SessionCredential) *oauthwire.SessionUse {
	projects := slices.Clone(credential.Projects)
	if projects == nil {
		projects = []string{}
	}
	scope := ciphertoken.ProjectScopePerson
	if credential.HeldTo != "" {
		scope = ciphertoken.ProjectScopeNamed
	}
	return &oauthwire.SessionUse{
		Session: session, Principal: new("edge-fixture-principal"),
		Person: new(credential.Person), Service: new(""), HeldFor: new(""),
		ProjectScope: &scope, Projects: &projects,
	}
}

func (rig *edgeReportRig) wantOnlyReported(t *testing.T, session string, want bool) {
	t.Helper()
	var marked bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select placed_by_edge from agent_sessions where id = $1`, session).Scan(&marked); err != nil || marked != want {
		t.Errorf("the row of %s says that only an edge reported it: %t (%v), want %t", session, marked, err, want)
	}
}

// writeTo sends session a direct message and answers its id.
func (rig *edgeReportRig) writeTo(t *testing.T, login, session, body string) string {
	t.Helper()
	return requireCreatedMessage(t, rig.person(login).send(t, http.MethodPost, "/api/v2/agents/"+session+"/messages",
		map[string]any{"body": body, "delivery": "btw"})).ID
}

// sessionReading is what one person gets of a session. Title is the one in the list of agents, and notListed for a
// session that the list leaves out.
type sessionReading struct {
	Row, Node, Conversation bool
	Tuples                  int
	Title, Messages         string
}

func (rig *edgeReportRig) reading(t *testing.T, login, session string, messages ...string) sessionReading {
	t.Helper()
	reading := sessionReading{Title: notListed}
	reader := model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}}
	ctx := rig.served.requestContext(withRequestViewer(t.Context(), reader))
	if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select exists (select from agent_sessions where id = $1),
		exists (select from graph_nodes where kind = 'session' and id = $1),
		(select count(*) from graph_tuples where to_kind = 'session' and to_id = $1)`, session).
		Scan(&reading.Row, &reading.Node, &reading.Tuples); err != nil {
		t.Fatalf("read the rows of %s as %s: %v", session, login, err)
	}
	agents := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, login)
	switch agents.Code {
	case http.StatusOK:
		for _, agent := range decodeBody[[]agentResponse](t, agents) {
			if agent.SessionID == session {
				reading.Title = agent.Title
			}
		}
	case http.StatusForbidden:
		reading.Title = rig.titleForALimitedMember(t, ctx, session)
	default:
		t.Fatalf("list the agents as %s: %d %s", login, agents.Code, agents.Body.String())
	}
	history := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/agents/"+session+"/stream/history?before=cursor", nil, login)
	reading.Conversation = history.Code == http.StatusOK
	if !reading.Conversation {
		requireHistoryRefusal(t, history, apicode.AgentHistoryNoAnswer)
	}
	var bodies []string
	for _, id := range messages {
		if read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/messages/"+id, nil, login); read.Code == http.StatusOK {
			bodies = append(bodies, decodeBody[model.Message](t, read).Body)
		}
	}
	reading.Messages = strings.Join(bodies, ", ")
	return reading
}

// titleForALimitedMember reads what the list of agents reads of each session, because the list itself answers no
// limited member.
func (rig *edgeReportRig) titleForALimitedMember(t *testing.T, ctx context.Context, session string) string {
	t.Helper()
	viewer, err := rig.served.requestViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pool, ids := rig.served.deps.Store.Pool, []string{session}
	seen, err := visibleSessions(ctx, pool, ids, viewer)
	if err != nil {
		t.Fatal(err)
	}
	titles, err := rig.served.visibleSessionTitlesOn(ctx, pool, ids)
	if err != nil {
		t.Fatal(err)
	}
	if !seen[session] {
		return notListed
	}
	if title, withheld := titles[session]; withheld {
		return title
	}
	return registeredTitle
}

func wantReading(t *testing.T, who string, got, want sessionReading) {
	t.Helper()
	if got != want {
		t.Errorf("%s gets %+v, want %+v", who, got, want)
	}
}

func TestALyingEdgeGivesTheReadersOfItsProjectNothing(t *testing.T) {
	t.Parallel()
	inCluster := func(credential envoybus.SessionCredential) func(*edgeReportRig, *testing.T, string) {
		return func(rig *edgeReportRig, t *testing.T, session string) { rig.report(t, session, credential, false) }
	}
	ownCall := func(credential envoybus.SessionCredential) func(*edgeReportRig, *testing.T, string) {
		return func(rig *edgeReportRig, t *testing.T, session string) { rig.callAs(t, session, credential) }
	}
	rows := []struct {
		name         string
		used, proves func(*edgeReportRig, *testing.T, string)
		inVault      bool
	}{
		{name: "a session of VAULT", used: inCluster(vaultCredential), inVault: true},
		{name: "a session of no project", used: inCluster(unheldCredential)},
		{name: "a new session that a cluster listener places in VAULT", proves: inCluster(vaultCredential), inVault: true},
		{name: "a new session that a cluster listener leaves without a project", proves: inCluster(unheldCredential)},
		{name: "a new session that its own call places in VAULT", proves: ownCall(vaultCredential), inVault: true},
		{name: "a new session that its own call leaves without a project", proves: ownCall(unheldCredential)},
	}
	rig := newEdgeReportRig(t, messageRecipientOptions{}, slices.Repeat([]envoybus.SessionCredential{vaultCredential}, 2*len(rows))...)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			readings := map[bool]map[string]sessionReading{}
			for lied, session := range map[bool]string{true: edgeSessionID(2 * index), false: edgeSessionID(2*index + 1)} {
				if row.used != nil {
					row.used(rig, t, session)
				}
				messages := []string{rig.writeTo(t, recipientOutside, session, "before the report")}
				if lied {
					rig.report(t, session, outsideCredential, true)
					rig.wantOnlyReported(t, session, row.used == nil)
				}
				messages = append(messages, rig.writeTo(t, recipientOutside, session, "after the report"))
				if lied && row.used == nil {
					wantReading(t, "a limited member of CELLAR, before the proof,", rig.reading(t, outsidePerson, session, messages...),
						sessionReading{Row: true, Node: true})
					wantReading(t, "a full member who sees CELLAR, before the proof,", rig.reading(t, recipientElsewhere, session, messages...),
						sessionReading{Row: true, Node: true, Tuples: 1, Messages: "before the report, after the report"})
					wantReading(t, "a full member outside CELLAR, before the proof,", rig.reading(t, recipientOutside, session),
						sessionReading{Title: notListed})
				}
				if row.proves != nil {
					row.proves(rig, t, session)
				}
				rig.wantOnlyReported(t, session, false)
				messages = append(messages, rig.writeTo(t, recipientOutside, session, "from outside, after the proof"),
					rig.writeTo(t, recipientInsider, session, "from inside, after the proof"))
				readings[lied] = map[string]sessionReading{}
				for _, login := range []string{outsidePerson, recipientElsewhere, recipientInsider} {
					readings[lied][login] = rig.reading(t, login, session, messages...)
				}
			}
			for login, honest := range readings[false] {
				wantReading(t, login+" of the session that the edge lied about", readings[true][login], honest)
			}
			wantReading(t, "a limited member of CELLAR", readings[true][outsidePerson], sessionReading{Title: notListed})
			if row.inVault {
				wantReading(t, "a full member who sees CELLAR", readings[true][recipientElsewhere],
					sessionReading{Title: notListed, Messages: "before the report, after the report, from outside, after the proof"})
			}
			wantReading(t, "a person who sees every project", readings[true][recipientInsider], sessionReading{
				Row: true, Node: true, Conversation: true, Tuples: 1, Title: registeredTitle,
				Messages: "before the report, after the report, from outside, after the proof, from inside, after the proof",
			})
		})
	}
}

func TestAnOutsideAgentIsHiddenFromItsFirstReportAndProvedByItsOwnCall(t *testing.T) {
	t.Parallel()
	rig := newEdgeReportRig(t, messageRecipientOptions{}, outsideCredential)
	session := edgeSessionID(0)
	rig.report(t, session, outsideCredential, true)
	wantSessionUse(t, rig.database, session, "CELLAR", "", "", "CELLAR")
	rig.wantOnlyReported(t, session, true)
	wantReading(t, "a full member outside CELLAR, before the proof,", rig.reading(t, recipientOutside, session), sessionReading{Title: notListed})
	unproven := sessionReading{Row: true, Node: true, Tuples: 1}
	wantReading(t, "a full member who sees CELLAR, before the proof,", rig.reading(t, recipientElsewhere, session), unproven)

	rig.callAs(t, session, outsideCredential)
	wantSessionUse(t, rig.database, session, "CELLAR", "broker", outsidePerson, "CELLAR")
	rig.wantOnlyReported(t, session, false)
	wantReading(t, "a full member outside CELLAR, after the proof,", rig.reading(t, recipientOutside, session), sessionReading{Title: notListed})
	proven := sessionReading{Row: true, Node: true, Conversation: true, Tuples: 1, Title: registeredTitle}
	wantReading(t, "a full member who sees CELLAR, after the proof,", rig.reading(t, recipientElsewhere, session), proven)
}

func TestASecondPersonAtAnEdgeEndsTheSolePerson(t *testing.T) {
	t.Parallel()
	rig := newEdgeReportRig(t, messageRecipientOptions{}, outsideCredential)
	storetest.CompleteSessionHistory(t, rig.database)
	session := edgeSessionID(0)
	rig.report(t, session, envoybus.SessionCredential{Person: outsidePerson, Broker: true}, false)
	alone := rig.reading(t, outsidePerson, session)
	if alone.Title != registeredTitle || !alone.Conversation {
		t.Fatalf("the sole person of the session gets %+v, want its title and its conversation", alone)
	}
	rig.report(t, session, envoybus.SessionCredential{Person: "grace@d.example", Projects: []string{"CELLAR"}, Broker: true, HeldTo: "CELLAR"}, true)
	wantSessionUse(t, rig.database, session, "", "", "", "CELLAR")
	rig.wantOnlyReported(t, session, false)
	wantReading(t, "the first person, once another used the session at an edge,", rig.reading(t, outsidePerson, session), sessionReading{Title: notListed})
}

func TestOnlyABrokerCredentialProvesAReportedSession(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		uses func(*edgeReportRig, *testing.T, string)
	}{
		{"an outsider's personal token that names the session", func(rig *edgeReportRig, t *testing.T, session string) {
			token := mintPersonalToken(t, rig.handler, recipientOutside, "agent", nil).Token
			written := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
				map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, token)
			if written.Code != http.StatusCreated {
				t.Fatalf("comment as %s: %d %s", session, written.Code, written.Body.String())
			}
		}},
		{"a cluster listener's report with the shared token", func(rig *edgeReportRig, t *testing.T, session string) {
			rig.report(t, session, envoybus.SessionCredential{}, false)
		}},
	}
	rig := newEdgeReportRig(t, messageRecipientOptions{}, slices.Repeat([]envoybus.SessionCredential{outsideCredential}, len(rows))...)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			session := edgeSessionID(index)
			rig.report(t, session, outsideCredential, true)
			row.uses(rig, t, session)
			wantSessionUse(t, rig.database, session, "CELLAR", "", "", "CELLAR")
			rig.wantOnlyReported(t, session, true)
			wantReading(t, "a full member outside CELLAR", rig.reading(t, recipientOutside, session), sessionReading{Title: notListed})
			rig.callAs(t, session, outsideCredential)
			wantSessionUse(t, rig.database, session, "CELLAR", "broker", "", "CELLAR")
			rig.wantOnlyReported(t, session, false)
		})
	}
}

func TestAMessageSentInPublicStaysOutOfTheProjectThatAnEdgeReported(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name             string
		credential       envoybus.SessionCredential
		provenAfterwards bool
		session, message string
	}{
		{name: "proven in CELLAR while everything is public", credential: outsideCredential},
		{name: "proven in VAULT while everything is public", credential: vaultCredential},
		{name: "proven in CELLAR once it is private", credential: outsideCredential, provenAfterwards: true},
		{name: "proven in VAULT once it is private", credential: vaultCredential, provenAfterwards: true},
	}
	credentials := make([]envoybus.SessionCredential, len(rows))
	for index, row := range rows {
		credentials[index] = row.credential
	}
	rig := newEdgeReportRig(t, messageRecipientOptions{everythingPublic: true}, credentials...)
	seedSessionProjects(t, rig.database, "CELLAR")
	requireWritersOwn := func(when string) {
		t.Helper()
		for _, row := range rows {
			var project *string
			if err := rig.database.Pool.QueryRow(t.Context(), `select project_key from messages where id = $1`, row.message).Scan(&project); err != nil || project != nil {
				t.Errorf("%s the message to the session %s is a row of %q (%v), want one of no project", when, row.name, deref(project), err)
			}
		}
	}
	for index := range rows {
		rows[index].session = edgeSessionID(index)
		rig.report(t, rows[index].session, outsideCredential, true)
		rows[index].message = rig.writeTo(t, recipientOutside, rows[index].session, "sent in public")
	}
	requireWritersOwn("before the proof")
	for _, row := range rows {
		if !row.provenAfterwards {
			rig.callAs(t, row.session, row.credential)
		}
	}
	requireWritersOwn("after the proof")
	hideSocketProject(t, rig.liveSocketRig)
	seedExec(t, rig.database, "make CELLAR private", `update projects set visibility = 'private', owner = $1 where key = 'CELLAR'`, recipientInsider)
	seedMember(t, rig.database, rig.storeDeps(), outsidePerson, "restricted", "CELLAR")
	for _, row := range rows {
		if row.provenAfterwards {
			rig.callAs(t, row.session, row.credential)
		}
	}
	requireWritersOwn("once CELLAR is private")
	for _, row := range rows {
		if got := rig.reading(t, outsidePerson, row.session, row.message).Messages; got != "" {
			t.Errorf("a limited member of CELLAR reads %q of the session %s, want no message", got, row.name)
		}
		if got := rig.reading(t, recipientOutside, row.session, row.message).Messages; got != "sent in public" {
			t.Errorf("the writer of the message to the session %s reads %q, want the message", row.name, got)
		}
	}
}

func TestAWriteToAReportedSessionWaitsForItsProof(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		proves func(*edgeReportRig, *testing.T, string)
	}{
		{"its own call", func(rig *edgeReportRig, t *testing.T, session string) { rig.callAs(t, session, outsideCredential) }},
		{"a cluster listener's report of the same credential", func(rig *edgeReportRig, t *testing.T, session string) {
			rig.report(t, session, outsideCredential, false)
			wantSessionUse(t, rig.database, session, "CELLAR", "broker", outsidePerson, "CELLAR")
			rig.wantOnlyReported(t, session, false)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeReportRig(t, messageRecipientOptions{relay: true}, outsideCredential)
			session := edgeSessionID(0)
			rig.report(t, session, outsideCredential, true)
			insider := rig.person(recipientInsider)
			issue := rig.cellarIssue(t)
			writes := []struct {
				name, path string
				body       map[string]any
			}{
				{"a direct message", "/api/v2/agents/" + session + "/messages", directMessage()},
				{"a message on an issue", "/api/v2/issues/" + issue + "/messages", messageTo("session:" + session)},
				{"a mention", "/api/v2/issues/" + issue + "/comments", mentioning("session:" + session)},
				{"a broadcast", "/api/v1/broadcasts", map[string]any{"body": "Please stop.", "delivery": "btw", "session_ids": []string{session}}},
			}
			stored := func() int64 {
				return countRows(t, rig.database, `select (select count(*) from messages) + (select count(*) from comments)
					+ (select count(*) from broadcasts) + (select count(*) from delivery_intents) + (select count(*) from events)`)
			}
			refusedAs := func(what string, path string, body map[string]any) string {
				before := stored()
				refused := insider.send(t, http.MethodPost, path, body)
				if refused.Code != http.StatusServiceUnavailable || gateRefusalOf(refused).Code != "ENVOY_UNAVAILABLE" {
					t.Errorf("%s: %d %s, want 503 ENVOY_UNAVAILABLE", what, refused.Code, refused.Body.String())
				}
				if after := stored(); after != before {
					t.Errorf("%s left %d rows, want none", what, after-before)
				}
				return readingOf(refused)
			}
			for _, write := range writes {
				logged := rig.logs.Len()
				unproven := refusedAs(write.name+" before the proof", write.path, write.body)
				said := rig.logs.String()[logged:]
				for _, named := range []string{session, errUnprovenSession.Error(), unprovenSessionProcedure} {
					if !strings.Contains(said, named) {
						t.Errorf("the log of %s does not name %q:\n%s", write.name, named, said)
					}
				}
				rig.accessDown.Store(true)
				unread := refusedAs(write.name+" while no registration can be read", write.path, write.body)
				rig.accessDown.Store(false)
				if unproven != unread {
					t.Errorf("%s tells an unproven registration from an unread one:\nunproven: %s\nunread:   %s", write.name, unproven, unread)
				}
			}
			stop := func() *httptest.ResponseRecorder {
				return insider.send(t, http.MethodPost, "/api/v1/agents/"+session+"/interrupts", map[string]any{"turn_id": "a-turn"})
			}
			rig.stream.SetInterrupt(session, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
			expectStopRefusal(t, stop(), apicode.AgentNoAnswer, "no session is listening")
			for _, writer := range []messageWriter{rig.person(recipientOutside), rig.person(recipientLimited)} {
				requireSameReadings(t, rig.keptOnIssue(t, writer, session), rig.keptOnIssue(t, writer, recipientMissing))
			}
			awaitRelayAndOutboxIdle(t, rig.database)
			if targets := rig.sends.targets(); len(targets) != 0 {
				t.Errorf("before the proof the listener was sent messages for %v, want none", targets)
			}

			row.proves(rig, t, session)
			for _, write := range writes {
				if taken := insider.send(t, http.MethodPost, write.path, write.body); taken.Code != http.StatusCreated {
					t.Errorf("%s after the proof: %d %s, want 201", write.name, taken.Code, taken.Body.String())
				}
			}
			expectInterrupt(t, stop(), "a-turn", agentstream.NothingToStop, nil, "")
			awaitRelayAndOutboxIdle(t, rig.database)
			if targets := rig.sends.targets(); !slices.Equal(targets, slices.Repeat([]string{session}, len(writes))) {
				t.Errorf("after the proof the listener was sent messages for %v, want each of the %d writes for %s", targets, len(writes), session)
			}
			agent := access.RecipientActor(session, outsideCredential.Person, outsideCredential.Projects, outsideCredential.Broker, outsideCredential.HeldTo)
			var messages []string
			if err := rig.database.Pool.QueryRow(t.Context(), `select array_agg(id::text) from messages
				where target = 'session:' || $1::text and author ->> 'id' = $2`, session, recipientInsider).Scan(&messages); err != nil {
				t.Fatal(err)
			}
			for _, message := range messages {
				if readable, err := access.RecipientMayReadStored(t.Context(), rig.database.Pool, agent, "messages", message, ""); err != nil || !readable {
					t.Errorf("the agent's credential may read the message %s: %t (%v), want no stored message that it can never get", message, readable, err)
				}
			}
		})
	}
}

func TestAnEdgesReportBlocksNoWriteToAProvenSession(t *testing.T) {
	t.Parallel()
	openCredential := envoybus.SessionCredential{Person: recipientInsider, Projects: []string{"OPEN"}, Broker: true, HeldTo: "OPEN"}
	rig := newEdgeReportRig(t, messageRecipientOptions{relay: true}, openCredential)
	session := edgeSessionID(0)
	rig.report(t, session, openCredential, false)
	rig.report(t, session, outsideCredential, true)
	wantSessionUse(t, rig.database, session, "OPEN", "broker", "", "CELLAR", "OPEN")
	message := rig.writeTo(t, recipientOutside, session, "from a person who does not see CELLAR")
	if settled := settledMessageDelivery(t, rig.database, message, 1); settled.State != model.DeliveryStateSent || settled.SessionID != session {
		t.Errorf("the attempt is %+v, want it sent to %s", settled, session)
	}
	if targets := rig.sends.targets(); !slices.Equal(targets, []string{session}) {
		t.Errorf("the listener was sent messages for %v, want one for %s", targets, session)
	}
}

// endReportedSession is the statement of unprovenSessionProcedure.
const endReportedSession = `update public.agent_sessions set project_key = null, placed_by_edge = false,
  session_use_times = case when seen_before then session_use_times else coalesce(session_use_times, '{}') end
where id = '<session id>' and placed_by_edge;`

func TestAnOperatorEndsTheMarkOfAReportedSession(t *testing.T) {
	t.Parallel()
	rig := newEdgeReportRig(t, messageRecipientOptions{relay: true}, outsideCredential, vaultCredential)
	reported, proven := edgeSessionID(0), edgeSessionID(1)
	rig.report(t, reported, outsideCredential, true)
	rig.report(t, proven, vaultCredential, false)
	rowOf := func(session string) string {
		t.Helper()
		var row string
		if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(held)::text || xmin from agent_sessions held where id = $1`, session).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := rowOf(proven)
	for session, changed := range map[string]int64{reported: 1, proven: 0} {
		tag, err := rig.database.Pool.Exec(t.Context(), strings.ReplaceAll(endReportedSession, "<session id>", session))
		if err != nil || tag.RowsAffected() != changed {
			t.Fatalf("the statement changed %d rows of %s (%v), want %d", tag.RowsAffected(), session, err, changed)
		}
	}
	if after := rowOf(proven); after != before {
		t.Errorf("the statement changed the proven session from %s to %s", before, after)
	}
	wantSessionUse(t, rig.database, reported, "", "", "", "CELLAR")
	rig.wantOnlyReported(t, reported, false)
	seen := sessionReading{Row: true, Node: true, Tuples: 1}
	wantReading(t, "a full member outside CELLAR", rig.reading(t, recipientOutside, reported), seen)
	wantReading(t, "a limited member of CELLAR", rig.reading(t, outsidePerson, reported), sessionReading{Title: notListed})
	seen.Conversation, seen.Title = true, registeredTitle
	wantReading(t, "a full member who sees CELLAR", rig.reading(t, recipientElsewhere, reported), seen)
	message := rig.writeTo(t, recipientInsider, reported, "after the operator's statement")
	awaitIntentsSettled(t, rig.database, message)
	rig.report(t, reported, outsideCredential, true)
	rig.wantOnlyReported(t, reported, false)
}

func TestAnAnswerThatNamesAReportedSessionIsStoredAndReachesItOnce(t *testing.T) {
	t.Parallel()
	openCredential := envoybus.SessionCredential{Person: "grace@d.example", Projects: []string{"OPEN"}, Broker: true, HeldTo: "OPEN"}
	rig := newEdgeReportRig(t, messageRecipientOptions{}, outsideCredential, openCredential)
	reader, outsider := edgeSessionID(0), edgeSessionID(1)
	rig.report(t, reader, outsideCredential, true)
	rig.report(t, outsider, openCredential, true)
	rig.runOutbox(t)
	asked := rig.person(recipientInsider).send(t, http.MethodPost, "/api/v1/issues/"+rig.cellarIssue(t)+"/asks", map[string]any{
		"question": "Should we ship?", "options": []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on an issue of CELLAR: %d %s", asked.Code, asked.Body.String())
	}
	askID := decodeBody[model.Ask](t, asked).ID
	if answered := rig.answerIn(t, "v2", recipientInsider, askID, naming(reader)+" "+naming(outsider)); answered.Code != http.StatusOK {
		t.Fatalf("an answer that names reported sessions: %d %s, want 200, as for unread registrations", answered.Code, answered.Body.String())
	}
	if recorded := answeredParties(t, rig.database, askID); len(recorded) != 1 {
		t.Errorf("the answer appended %+v, want one event", recorded)
	}
	rig.callAs(t, reader, outsideCredential)
	rig.callAs(t, outsider, openCredential)
	rig.requireAnswerCopies(t, askID, map[string]int{reader: 1, outsider: 0})
}

func (rig *edgeReportRig) cellarIssue(t *testing.T) string {
	t.Helper()
	return createdIssue(t, "file an issue of CELLAR", rig.person(recipientInsider).send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CELLAR", "title": "An issue of CELLAR", "force": true})).Key
}

func TestTheReadersOfAnEdgesProjectLoseTheTuplesOfABusySession(t *testing.T) {
	t.Parallel()
	const tuples = 250
	rows := []struct {
		name   string
		proves func(*edgeReportRig, *testing.T, string)
	}{
		{"a cluster listener's report", func(rig *edgeReportRig, t *testing.T, session string) { rig.report(t, session, vaultCredential, false) }},
		{"the session's own call", func(rig *edgeReportRig, t *testing.T, session string) { rig.callAs(t, session, vaultCredential) }},
	}
	rig := newEdgeReportRig(t, messageRecipientOptions{}, slices.Repeat([]envoybus.SessionCredential{vaultCredential}, len(rows))...)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			session := edgeSessionID(index)
			rig.nameInTuples(t, session, tuples-1)
			rig.report(t, session, outsideCredential, true)
			for login, want := range map[string]int{recipientElsewhere: tuples, recipientOutside: 0} {
				if got := rig.reading(t, login, session).Tuples; got != want {
					t.Errorf("after the edge's report %s reads %d tuples of the session, want %d", login, got, want)
				}
			}
			row.proves(rig, t, session)
			for login, want := range map[string]int{recipientElsewhere: 0, recipientOutside: 0, recipientInsider: tuples} {
				if got := rig.reading(t, login, session).Tuples; got != want {
					t.Errorf("after the proof %s reads %d tuples of the session, want %d", login, got, want)
				}
			}
		})
	}
}
