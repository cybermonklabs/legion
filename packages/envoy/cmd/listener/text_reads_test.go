package main

//ci:reads packages/envoy/listenerwire/*.go TestEveryListenerAnswerThatCarriesSessionTextIsScoped parses the non-test wire declarations through listenerwireTypes

// text_reads_test.go holds the listener's reads that answer a session's text - its title, its
// directory and the names of its tmux place, and a Legion agent's title - to the caller's scope
// (textScope, R8), on the private rig (private_rig_test.go): a caller that is not scoped to a
// closing, private or unknown project is answered only identifiers of that project's sessions, and
// a caller scoped to it, its broker token or its own daemon's principal, reads them as on main. Its
// last test inventories listenerwire types and non-test listener field reads, including reads that
// feed formatted capability refusals. Each row names its textScope boundary and behavior tests,
// or explains why no answer exposes the text to another caller.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	textReadsPriv  = "PRIV"
	textReadsPub   = "PUB"
	textReadsOther = "OTHER"
	// textReadsPerson is the person PRIV's value names; textReadsOutsider one it does not name.
	textReadsPerson   = "member@example.com"
	textReadsOutsider = "outsider@example.com"
	// textReadsOwnDaemon is the Legion daemon whose ENVOY_LEGION_DAEMON_PRINCIPALS entry lists PRIV,
	// and textReadsOtherDaemon another project's daemon, whose entry lists OTHER.
	textReadsOwnDaemon   = "system:serviceaccount:legion:priv-daemon"
	textReadsOtherDaemon = "system:serviceaccount:legion:other-daemon"
)

// The subtests of TestTheListenerAnswersAnUnscopedCallerOnlyIdentifiersOfAPrivateProject and
// TestAScopedCallerSeesItsPrivateProjectsText, and the routes of
// TestCapabilityRefusalsKeepPrivateSessionTitlesScoped, which the inventory's rows name.
const (
	textReadsRoleRead          = "roleRead"
	textReadsSessionList       = "sessionList"
	textReadsFullRegistration  = "fullRegistration"
	textReadsStopped           = "stoppedRegistration"
	textReadsTitleFilter       = "titleFilter"
	textReadsDirFilter         = "dirFilter"
	textReadsRegistrationView  = "registrationViewKeepsIdentifiers"
	textReadsBeforeFirstAnswer = "unknownViewBeforeFirstAnswer"
	textReadsAfterLosingHub    = "unknownViewAfterLosingTheHub"
	textReadsInterestRead      = "interestRead"
	textReadsLegionAgents      = "legionAgents"
	textReadsOlderRecord       = "olderRecord"
	textReadsBrokerToken       = "brokerToken"
	textReadsOwnDaemonSubtest  = "ownDaemonPrincipal"
	textReadsPublicProject     = "publicProject"
	textReadsLiveSend          = "liveSend"
	textReadsStoppedSend       = "stoppedSend"
	textReadsRolePublish       = "rolePublish"
)

// textReadsSubtests is every subtest above, which an inventory row may name.
var textReadsSubtests = []string{
	textReadsRoleRead, textReadsSessionList, textReadsFullRegistration, textReadsStopped, textReadsTitleFilter,
	textReadsDirFilter, textReadsRegistrationView, textReadsBeforeFirstAnswer, textReadsAfterLosingHub,
	textReadsInterestRead, textReadsLegionAgents, textReadsOlderRecord, textReadsBrokerToken,
	textReadsOwnDaemonSubtest, textReadsPublicProject, textReadsLiveSend, textReadsStoppedSend, textReadsRolePublish,
}

// textSession is a session the rig registers with text of its own: a title, a directory and the
// names of a tmux place, each a sentinel no other session's text and no identifier contains.
type textSession struct {
	id, project, title, dir, tmuxSession, tmuxWindow string
}

// newTextSession is session id of project, its sentinels tagged with tag, a tag no other session's
// tag begins with.
func newTextSession(id, project, tag string) textSession {
	return textSession{
		id: id, project: project,
		title:       "title-sentinel-of-" + tag,
		dir:         "/work/dir-sentinel-of-" + tag,
		tmuxSession: "tmux-session-sentinel-of-" + tag,
		tmuxWindow:  "tmux-window-sentinel-of-" + tag,
	}
}

// sentinels is every piece of the session's text.
func (s textSession) sentinels() []string {
	return []string{s.title, s.dir, s.tmuxSession, s.tmuxWindow}
}

// issue is the issue the session's Legion agent works, of its project.
func (s textSession) issue() string { return s.project + "-1" }

// role is the Legion role of the session's issue that the session holds.
func (s textSession) role() string {
	project := strings.ToLower(s.project)
	return "legion-" + project + "-" + project + "-1-reviewer"
}

// registration is the body of the session's registration: its text, a client instance, and
// consumer delivery, as a plugin sends it.
func (s textSession) registration(t *testing.T) string {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: s.id,
		Dir:       s.dir,
		Title:     s.title,
		Topics:    []string{},
		TmuxPlace: &listenerwire.TmuxPlace{
			Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: s.tmuxSession,
			WindowID: "@7", WindowIndex: 3, WindowName: s.tmuxWindow, PaneID: "%12", PaneIndex: 1,
		},
		Capabilities:     []string{"aside"},
		SelfSubscribed:   true,
		ClientInstanceID: "instance-of-" + s.id,
		Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", s.id, err)
	}
	return string(body)
}

// textReadsRig is the private rig with a session of PRIV and one of PUB, each registered with its
// text, holding its issue's Legion role and recorded as that issue's Legion agent, and a stopped
// session of each, whose known-session record outlives its registration; PRIV's value names
// textReadsPerson, and ENVOY_LEGION_DAEMON_PRINCIPALS names a daemon for PRIV and one for OTHER.
type textReadsRig struct {
	*privateRig
	priv, privStopped, pub, pubStopped textSession
	// readerToken lists PRIV for textReadsPerson, outsiderToken lists PRIV for textReadsOutsider,
	// and serviceToken lists PRIV and names no person.
	readerToken, outsiderToken, serviceToken string
	// ownDaemon and otherDaemon are the two daemons' platform identity tokens.
	ownDaemon, otherDaemon string
}

func newTextReadsRig(t *testing.T) *textReadsRig {
	t.Helper()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, knownSessions: true, bearers: true})
	daemons, err := resolveListenerLegionDaemonPrincipals(func(key string) string {
		if key == "ENVOY_LEGION_DAEMON_PRINCIPALS" {
			return textReadsOwnDaemon + "=" + textReadsPriv + " " + textReadsOtherDaemon + "=" + textReadsOther
		}
		return ""
	}, rig.cluster.issuer.URL(), nil, nil)
	if err != nil {
		t.Fatalf("read ENVOY_LEGION_DAEMON_PRINCIPALS: %v", err)
	}
	rig.deps.legionDaemons = daemons
	revision := rig.putValue(t, rig.projectValue(textReadsPriv, nil, []string{textReadsPerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)

	x := &textReadsRig{
		privateRig:  rig,
		priv:        newTextSession("ses_text_priv_live", textReadsPriv, "priv-live"),
		privStopped: newTextSession("ses_text_priv_stopped", textReadsPriv, "priv-stopped"),
		pub:         newTextSession("ses_text_pub_live", textReadsPub, "pub-live"),
		pubStopped:  newTextSession("ses_text_pub_stopped", textReadsPub, "pub-stopped"),
		readerToken: rig.token("ses_text_reader", textReadsPerson, textReadsPriv),
		// outsiderToken lists PRIV for a person PRIV's value does not name.
		outsiderToken: rig.token("ses_text_outsider", textReadsOutsider, textReadsPriv),
		serviceToken:  rig.token("ses_text_service", "", textReadsPriv),
		ownDaemon:     rig.cluster.token(t, textReadsOwnDaemon),
		otherDaemon:   rig.cluster.token(t, textReadsOtherDaemon),
	}
	for _, s := range []textSession{x.priv, x.pub} {
		token := rig.token(s.id, textReadsPerson, s.project)
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", s.registration(t)), http.StatusOK, "the registration of "+s.id)
		rig.claim(t, token, s.id, s.role(), "")
	}
	for _, s := range []textSession{x.privStopped, x.pubStopped} {
		token := rig.token(s.id, textReadsPerson, s.project)
		requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", s.registration(t)), http.StatusOK, "the registration of "+s.id)
		requireStatus(t, rig.call(t, http.MethodDelete, token, "/v1/sessions/"+s.id, ""), http.StatusOK, "the deregistration of "+s.id)
		testwait.Eventually(t, "the known-session store to hold "+s.id+" with no registration standing", func() bool {
			_, known := rig.deps.known.Get(s.id)
			_, err := rig.deps.sessions.Get(s.id)
			return known && err != nil
		})
	}
	rig.withLegionAgent(t, x.agent(x.priv))
	putLegionAgent(t, rig.deps.legionAgents.store(), x.agent(x.pub))
	// The routes are built over the listener's dependencies once they are whole, as main builds
	// them (openV1Routes): the daemons' principals and the Legion agent registry among them.
	routes := http.NewServeMux()
	registerV1Routes(routes, rig.deps, privateRigMachine, rig.harness.config.logger)
	rig.mux = routes
	rig.v1Gate.open(routes)
	return x
}

// agent is s's Legion agent entry, whose title is s's own.
func (x *textReadsRig) agent(s textSession) legionagents.Entry {
	return legionagents.Entry{
		SessionID: s.id, LegionProject: strings.ToLower(s.project), Issue: s.issue(), Role: "reviewer",
		RoleToken: s.role(), Title: s.title, Harness: "omp", StartedAt: "2026-12-01T00:00:00Z",
	}
}

// handlerOverView is the rig's /v1 as a listener whose view of the bucket is view answers it: the
// same stores and routes (registerV1Routes over a copy of the rig's dependencies whose delivery
// holds view), behind apiAuth asking view, and behind a gate that waits for nothing, so a read
// reaches its route while view has had no answer, which main's gate never lets one do.
func (x *textReadsRig) handlerOverView(t *testing.T, view *privateProjects) http.Handler {
	t.Helper()
	deps := *x.deps
	delivery := *x.deps.delivery
	delivery.privateProjects = view
	deps.delivery = &delivery
	logger := x.harness.config.logger
	routes := http.NewServeMux()
	registerV1Routes(routes, &deps, privateRigMachine, logger)
	gate := newStartingGate("v1", logger)
	gate.open(routes)
	return v1API(listenerAPIAuth{
		token: privateRigSharedToken, verifier: x.cluster.verifier, brokers: listenerBrokerTokens(t, x.broker),
		privateProjects: view, logger: logger, route: gate.route,
	}, gate)
}

// textCaller is one credential the reads are made on, through one listener's /v1.
type textCaller struct {
	name string
	get  func(t *testing.T, path string) *httptest.ResponseRecorder
}

// textBearer is a caller presenting bearer, the shared token or a platform identity token, to handler.
func textBearer(name string, handler http.Handler, bearer string) textCaller {
	return textCaller{name: name, get: func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Authorization", "Bearer "+bearer)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}}
}

// textBroker is a caller presenting the broker token token to handler.
func (x *textReadsRig) textBroker(name string, handler http.Handler, token string) textCaller {
	return textCaller{name: name, get: func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, brokerTokenRequest(t, x.caller, http.MethodGet, path, token, ""))
		return recorder
	}}
}

// unscoped is the callers scoped to no project of PRIV's sessions, through handler: the shared
// token, another project's daemon, and, where the view can tell PRIV, a broker token listing PRIV
// for a person PRIV's value does not name.
func (x *textReadsRig) unscoped(handler http.Handler, viewTells bool) []textCaller {
	callers := []textCaller{
		textBearer("the shared token", handler, privateRigSharedToken),
		textBearer("another project's daemon principal", handler, x.otherDaemon),
	}
	if viewTells {
		callers = append(callers, x.textBroker("a broker token listing PRIV for a person PRIV's value does not name", handler, x.outsiderToken))
	}
	return callers
}

// textIdentity is what names a session in an answer whatever the caller's scope: an object whose
// key is the session's id, and, where stateKey is set, whose stateKey is state.
type textIdentity struct {
	key, id, stateKey, state string
}

// textRead is one read that answers a session's text: path, the identity every caller's answer
// names, and the sentinels a caller scoped to the session reads in it. A filter names the session
// to a scoped caller alone.
type textRead struct {
	path     string
	identity textIdentity
	text     []string
	filter   bool
}

// reads is the reads of subtest about s, live and holding its role, and stopped, a stopped session
// of the same project.
func (x *textReadsRig) reads(subtest string, s, stopped textSession) []textRead {
	live := func(key string) textIdentity {
		return textIdentity{key: key, id: s.id, stateKey: "state", state: string(session.Live)}
	}
	switch subtest {
	case textReadsRoleRead:
		return []textRead{{path: "/v1/roles/" + s.role(), identity: textIdentity{key: "holder", id: s.id, stateKey: "holder_state", state: string(session.Live)}, text: []string{s.title, s.dir}}}
	case textReadsSessionList:
		return []textRead{
			{path: "/v1/sessions", identity: live("session_id"), text: s.sentinels()},
			{path: "/v1/sessions?include=unresponsive", identity: live("session_id"), text: s.sentinels()},
		}
	case textReadsFullRegistration:
		return []textRead{{path: "/v1/registry/" + s.id, identity: live("session_id"), text: s.sentinels()}}
	case textReadsStopped:
		return []textRead{{path: "/v1/registry/" + stopped.id + "?include=unresponsive,stopped", identity: textIdentity{key: "session_id", id: stopped.id, stateKey: "state", state: sessionStateStopped}, text: []string{stopped.title}}}
	case textReadsTitleFilter:
		return []textRead{{path: "/v1/sessions?title=" + url.QueryEscape(s.title), identity: live("session_id"), text: s.sentinels(), filter: true}}
	case textReadsDirFilter:
		return []textRead{{path: "/v1/sessions?dir=" + url.QueryEscape(s.dir), identity: live("session_id"), text: s.sentinels(), filter: true}}
	case textReadsInterestRead:
		return []textRead{
			{path: "/v1/interests/", identity: textIdentity{key: "session_id", id: s.id}, text: []string{s.dir}},
			{path: "/v1/interests/" + s.id, identity: textIdentity{key: "session_id", id: s.id}, text: []string{s.dir}},
		}
	case textReadsLegionAgents:
		agent := textIdentity{key: "session_id", id: s.id}
		return []textRead{
			{path: "/v1/legion/agents?issue=" + s.issue(), identity: agent, text: []string{s.title}},
			{path: "/v1/legion/agents/sessions/" + s.id, identity: agent, text: []string{s.title}},
			{path: "/v1/legion/agents/roles/" + s.role(), identity: agent, text: []string{s.title}},
		}
	}
	panic("no reads of " + subtest)
}

// everyRead is every read of every subtest about s and stopped.
func (x *textReadsRig) everyRead(s, stopped textSession) []textRead {
	var reads []textRead
	for _, subtest := range []string{textReadsRoleRead, textReadsSessionList, textReadsFullRegistration, textReadsStopped,
		textReadsTitleFilter, textReadsDirFilter, textReadsInterestRead, textReadsLegionAgents} {
		reads = append(reads, x.reads(subtest, s, stopped)...)
	}
	return reads
}

// answerObject is the first object of answer, a JSON body, whose key is id, or nil.
func answerObject(t *testing.T, answer []byte, key, id string) map[string]any {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(answer, &decoded); err != nil {
		t.Fatalf("decode the answer %s: %v", answer, err)
	}
	var found map[string]any
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			if found == nil && value[key] == id {
				found = value
			}
			for _, inner := range value {
				walk(inner)
			}
		case []any:
			for _, inner := range value {
				walk(inner)
			}
		}
	}
	walk(decoded)
	return found
}

// requireIdentity fails the test unless answer, to asked, names read's session as read.identity says.
func requireIdentity(t *testing.T, asked string, read textRead, answer []byte) map[string]any {
	t.Helper()
	object := answerObject(t, answer, read.identity.key, read.identity.id)
	if object == nil {
		t.Fatalf("%s answered %s, naming no %s %s", asked, answer, read.identity.key, read.identity.id)
	}
	if read.identity.stateKey != "" && object[read.identity.stateKey] != read.identity.state {
		t.Fatalf("%s answered %s, %s %v; want %s", asked, answer, read.identity.stateKey, object[read.identity.stateKey], read.identity.state)
	}
	return object
}

// requireIdentifiersAlone fails the test unless caller's read is answered 200 with the read's
// session named by its identifiers alone: no sentinel of hidden, and, for a filter, no row of the
// session at all.
func requireIdentifiersAlone(t *testing.T, caller textCaller, read textRead, hidden []string) {
	t.Helper()
	asked := fmt.Sprintf("GET %s through %s", read.path, caller.name)
	answer := caller.get(t, read.path)
	requireStatus(t, answer, http.StatusOK, asked)
	body := answer.Body.Bytes()
	for _, sentinel := range hidden {
		if strings.Contains(string(body), sentinel) {
			t.Errorf("%s answered %s, which carries %q, text of a session the caller is not scoped to", asked, body, sentinel)
		}
	}
	if read.filter {
		if object := answerObject(t, body, read.identity.key, read.identity.id); object != nil {
			t.Errorf("%s listed %s, whose hidden text decided the match: %s", asked, read.identity.id, body)
		}
		return
	}
	object := requireIdentity(t, asked, read, body)
	for _, field := range []string{"title", "dir"} {
		if value, present := object[field]; present && value != "" {
			t.Errorf("%s answered %s with %s %v; want empty text", asked, body, field, value)
		}
	}
	if place, ok := object["tmux_place"].(map[string]any); ok {
		for _, field := range []string{"session_name", "window_name"} {
			if place[field] != "" {
				t.Errorf("%s answered tmux %s %v; want the name empty", asked, field, place[field])
			}
		}
	}
}

// requireText fails the test unless caller's read is answered 200 naming the read's session with
// every sentinel of its text, as main answers it.
func requireText(t *testing.T, caller textCaller, read textRead) {
	t.Helper()
	asked := fmt.Sprintf("GET %s through %s", read.path, caller.name)
	answer := caller.get(t, read.path)
	requireStatus(t, answer, http.StatusOK, asked)
	body := answer.Body.Bytes()
	requireIdentity(t, asked, read, body)
	for _, sentinel := range read.text {
		if !strings.Contains(string(body), sentinel) {
			t.Errorf("%s answered %s, without %q, text the caller is scoped to read", asked, body, sentinel)
		}
	}
}

// requireRegistrationView fails the test unless the registration view of s through caller names
// s's id, live state, times and client instance, and is the answer want, the one a scoped caller
// gets, field for field.
func requireRegistrationView(t *testing.T, caller textCaller, s textSession, want listenerwire.SessionRegistration) {
	t.Helper()
	asked := fmt.Sprintf("GET /v1/registry/%s?view=registration through %s", s.id, caller.name)
	answer := caller.get(t, "/v1/registry/"+s.id+"?view=registration")
	requireStatus(t, answer, http.StatusOK, asked)
	object := answerObject(t, answer.Body.Bytes(), "session_id", s.id)
	for _, field := range []string{"title", "dir", "tmux_place"} {
		if _, present := object[field]; present {
			t.Errorf("%s answered text field %s; the registration view carries identifiers only", asked, field)
		}
	}
	var got listenerwire.SessionRegistration
	if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
		t.Fatalf("%s answered %s: %v", asked, answer.Body.String(), err)
	}
	if got.SessionID != s.id || got.State != listenerwire.SessionState(session.Live) || got.LastSeen <= 0 || got.UpdatedAt != got.LastSeen || got.ClientInstanceID != "instance-of-"+s.id {
		t.Errorf("%s answered %+v; want %s live, its registration's times and instance-of-%s", asked, got, s.id, s.id)
	}
	if got != want {
		t.Errorf("%s answered %+v; want the scoped caller's %+v", asked, got, want)
	}
}

// requireIdentifiersOfEveryRead holds every read of PRIV's sessions through unscoped to their
// identifiers, and the same reads through scoped to their text.
func (x *textReadsRig) requireIdentifiersOfEveryRead(t *testing.T, unscoped []textCaller, scoped textCaller) {
	t.Helper()
	hidden := slices.Concat(x.priv.sentinels(), x.privStopped.sentinels())
	want := x.registrationView(t, scoped)
	for _, caller := range unscoped {
		for _, read := range x.everyRead(x.priv, x.privStopped) {
			requireIdentifiersAlone(t, caller, read, hidden)
		}
		requireRegistrationView(t, caller, x.priv, want)
	}
	for _, read := range x.everyRead(x.priv, x.privStopped) {
		requireText(t, scoped, read)
	}
}

// registrationView is the registration view of PRIV's session through caller.
func (x *textReadsRig) registrationView(t *testing.T, caller textCaller) listenerwire.SessionRegistration {
	t.Helper()
	answer := caller.get(t, "/v1/registry/"+x.priv.id+"?view=registration")
	requireStatus(t, answer, http.StatusOK, "the registration view of "+x.priv.id+" through "+caller.name)
	var view listenerwire.SessionRegistration
	if err := json.Unmarshal(answer.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode the registration view %s: %v", answer.Body.String(), err)
	}
	return view
}

// With PRIV private, its value naming one person, a session of PRIV registered with a title, a
// directory and a tmux place whose names are sentinels, holding its issue's Legion role and
// recorded as that issue's Legion agent, and a stopped session of PRIV whose known-session record
// stands, each read is made through the shared token, through another project's daemon principal
// and through a broker token listing PRIV for a person PRIV's value does not name:
//
//   - roleRead: GET /v1/roles/<role> names the holder, live, with no title and no directory;
//   - sessionList: GET /v1/sessions lists the session, live, with none of its text;
//   - fullRegistration: GET /v1/registry/<session> answers the session, live, with none of it;
//   - stoppedRegistration: the stopped session's record is answered stopped, with no title;
//   - titleFilter, dirFilter: a filter on either sentinel lists nothing, while the same filter on
//     a public session's text, and one on the text both share, lists the public session;
//   - registrationViewKeepsIdentifiers: ?view=registration answers the session's id, state,
//     times and client instance, as it answers a scoped caller;
//   - unknownViewBeforeFirstAnswer: through a listener whose view has had no answer yet (behind no
//     gate), every read above answers identifiers alone and no filter matches a sentinel, through
//     the shared token and the other daemon; the same reads through a broker token listing PRIV
//     answer the text;
//   - unknownViewAfterLosingTheHub: the same, through the rig's own listener while its view has
//     had no confirmation of the bucket from the hub past privatebucket.FailClosedAfter;
//   - interestRead: GET /v1/interests/ and GET /v1/interests/<session> answer no directory;
//   - legionAgents: the three Legion agent reads answer the agent with no title;
//   - olderRecord: an entry and a known-session record that list no projects, as an earlier build
//     wrote them, are answered with identifiers alone while PRIV is private, and with their text
//     once the bucket holds no key and every project answers public.
//
// The negative control is textScopeOf answering nil whatever the view says: every subtest but
// registrationViewKeepsIdentifiers fails.
func TestTheListenerAnswersAnUnscopedCallerOnlyIdentifiersOfAPrivateProject(t *testing.T) {
	t.Parallel()
	x := newTextReadsRig(t)
	unscoped := x.unscoped(x.handler, true)
	hidden := slices.Concat(x.priv.sentinels(), x.privStopped.sentinels())
	readsOf := func(subtest string) func(t *testing.T) {
		return func(t *testing.T) {
			for _, caller := range unscoped {
				for _, read := range x.reads(subtest, x.priv, x.privStopped) {
					requireIdentifiersAlone(t, caller, read, hidden)
				}
			}
		}
	}
	// filterOf holds the filter of field to the text of PRIV's session alone: a filter on that text
	// lists nothing, one on the public session's text lists the public session, and one on the text
	// both share lists the public session and not PRIV's.
	filterOf := func(subtest, field string, text func(textSession) string) func(t *testing.T) {
		return func(t *testing.T) {
			readsOf(subtest)(t)
			shared := strings.TrimSuffix(text(x.pub), "pub-live")
			for _, caller := range unscoped {
				for _, value := range []string{text(x.pub), shared} {
					path := "/v1/sessions?" + field + "=" + url.QueryEscape(value)
					requireText(t, caller, textRead{path: path, identity: textIdentity{key: "session_id", id: x.pub.id, stateKey: "state", state: string(session.Live)}, text: x.pub.sentinels()})
				}
				requireIdentifiersAlone(t, caller, textRead{path: "/v1/sessions?" + field + "=" + url.QueryEscape(shared), identity: textIdentity{key: "session_id", id: x.priv.id}, filter: true}, hidden)
			}
		}
	}

	t.Run(textReadsRoleRead, readsOf(textReadsRoleRead))
	t.Run(textReadsSessionList, readsOf(textReadsSessionList))
	t.Run(textReadsFullRegistration, readsOf(textReadsFullRegistration))
	t.Run(textReadsStopped, readsOf(textReadsStopped))
	t.Run(textReadsTitleFilter, filterOf(textReadsTitleFilter, "title", func(s textSession) string { return s.title }))
	t.Run(textReadsDirFilter, filterOf(textReadsDirFilter, "dir", func(s textSession) string { return s.dir }))
	t.Run(textReadsRegistrationView, func(t *testing.T) {
		want := x.registrationView(t, x.textBroker("a broker token listing PRIV for one of its people", x.handler, x.readerToken))
		for _, caller := range unscoped {
			requireRegistrationView(t, caller, x.priv, want)
		}
	})
	t.Run(textReadsBeforeFirstAnswer, func(t *testing.T) {
		starting := newPrivateProjects(x.harness.config.logger)
		if anyPrivate, anyUnknown := starting.answers(); anyPrivate || !anyUnknown {
			t.Fatalf("a view before its first answer answers private %t, unknown %t; want every project unknown", anyPrivate, anyUnknown)
		}
		handler := x.handlerOverView(t, starting)
		x.requireIdentifiersOfEveryRead(t, x.unscoped(handler, false), x.textBroker("a broker token listing PRIV that names no person", handler, x.serviceToken))
	})
	t.Run(textReadsAfterLosingHub, func(t *testing.T) {
		release := x.failClosed(t)
		if answer := x.view.project(textReadsPriv); !answer.unknown() {
			t.Fatalf("the view that lost its confirmations answers PRIV %s, want unknown", answer.state)
		}
		x.requireIdentifiersOfEveryRead(t, x.unscoped(x.handler, false), x.textBroker("a broker token listing PRIV that names no person", x.handler, x.serviceToken))
		release()
		testwait.Eventually(t, "the view to answer PRIV private again", func() bool { return x.view.project(textReadsPriv).state == projectPrivate })
	})
	t.Run(textReadsInterestRead, readsOf(textReadsInterestRead))
	t.Run(textReadsLegionAgents, readsOf(textReadsLegionAgents))
	// olderRecord runs last: it ends with the bucket holding no key.
	t.Run(textReadsOlderRecord, func(t *testing.T) {
		older := newTextSession("ses_text_earlier_live", textReadsPriv, "earlier-live")
		olderStopped := newTextSession("ses_text_earlier_stopped", textReadsPriv, "earlier-stopped")
		requireStatus(t, x.callBearer(t, http.MethodPost, privateRigSharedToken, "/v1/interests/subscribe", older.registration(t)), http.StatusOK, "the registration of "+older.id)
		rewriteWithNoProjects(t, x.deps.client.Conn, older.id)
		awaitEarlierBuildRecord(t, x.deps.sessions, older.id)
		if entry, _ := x.deps.sessions.Lookup(older.id); entry.Projects != nil {
			t.Fatalf("%s's entry lists %v; the row needs an entry that records no projects", older.id, entry.Projects)
		}
		if err := x.deps.known.RecordWithin(t.Context(), session.KnownSession{SessionID: olderStopped.id, Title: olderStopped.title}); err != nil {
			t.Fatalf("record %s as a known session with no projects: %v", olderStopped.id, err)
		}
		testwait.Eventually(t, "the known-session store to hold "+olderStopped.id, func() bool {
			_, known := x.deps.known.Get(olderStopped.id)
			return known
		})
		reads := slices.Concat(x.reads(textReadsFullRegistration, older, olderStopped), x.reads(textReadsSessionList, older, olderStopped), x.reads(textReadsStopped, older, olderStopped))
		olderHidden := slices.Concat(older.sentinels(), olderStopped.sentinels())
		for _, caller := range unscoped {
			for _, read := range reads {
				requireIdentifiersAlone(t, caller, read, olderHidden)
			}
		}

		x.deleteKey(t, textReadsPriv)
		testwait.Eventually(t, "the view to answer every project public", func() bool {
			anyPrivate, anyUnknown := x.view.answers()
			return !anyPrivate && !anyUnknown
		})
		for _, caller := range unscoped {
			for _, read := range reads {
				requireText(t, caller, read)
			}
		}
	})
}

// rewriteWithNoProjects writes sessionID's record again as a listener of a build before
// session.SessionEntry.Projects writes it: the same fields, with neither session_id nor projects.
func rewriteWithNoProjects(t *testing.T, conn *natsgo.Conn, sessionID string) {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	got, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record: %v", sessionID, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(got.Value(), &fields); err != nil {
		t.Fatalf("decode %s's record: %v", sessionID, err)
	}
	delete(fields, "session_id")
	delete(fields, "projects")
	earlier, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode %s's record: %v", sessionID, err)
	}
	if _, err := kv.Put(sessionID, earlier); err != nil {
		t.Fatalf("write %s's record as an earlier build writes it: %v", sessionID, err)
	}
}

// On the same rig, each read of a session's text answers that text as on main to a caller scoped
// to the session's project:
//
//   - brokerToken: a broker token listing PRIV for a person PRIV's value names reads every text of
//     PRIV's session and the stopped session's title, and its filters list the session;
//   - ownDaemonPrincipal: the daemon whose ENVOY_LEGION_DAEMON_PRINCIPALS entry lists PRIV reads the
//     same;
//   - publicProject: the shared token reads every text of PUB's session, a project the view answers
//     public, and the title of PUB's stopped session.
//
// The negative control is textScope's rule for a broker token or a daemon dropped, or a public
// project held to it: brokerToken, ownDaemonPrincipal or publicProject fails.
func TestAScopedCallerSeesItsPrivateProjectsText(t *testing.T) {
	t.Parallel()
	x := newTextReadsRig(t)
	for _, row := range []struct {
		name          string
		caller        textCaller
		live, stopped textSession
	}{
		{textReadsBrokerToken, x.textBroker("a broker token listing PRIV for one of its people", x.handler, x.readerToken), x.priv, x.privStopped},
		{textReadsOwnDaemonSubtest, textBearer("PRIV's own daemon principal", x.handler, x.ownDaemon), x.priv, x.privStopped},
		{textReadsPublicProject, textBearer("the shared token", x.handler, privateRigSharedToken), x.pub, x.pubStopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, read := range x.everyRead(row.live, row.stopped) {
				requireText(t, row.caller, read)
			}
		})
	}
}

// Capability errors must not provide another way to read a hidden title. Each refusal
// deliveryModeVerdictFor formats, for a delivery mode the target does not advertise and for one
// that cannot be read, is made through HTTP on a live send, a stopped send and a role publish, by
// each caller to a private and a public target. Each is a 403 whose error names the target's id,
// whatever its wording, and a role publish's keeps its capability reason and names the holder. An
// unscoped caller's refusal about the private target carries none of that session's text; an
// authorized caller's, and every caller's about the public target, keeps the target's title.
//
// The negative control is textScope.title answering the title whatever the caller's scope: every
// row of an unscoped caller and the private target fails, its refusal carrying PRIV's title.
func TestCapabilityRefusalsKeepPrivateSessionTitlesScoped(t *testing.T) {
	t.Parallel()
	x := newTextReadsRig(t)
	for _, caller := range []struct {
		name, credential string
		broker, scoped   bool
	}{
		{"sharedBearer", privateRigSharedToken, false, false},
		{"otherDaemonPrincipal", x.otherDaemon, false, false},
		{"brokerToken", x.readerToken, true, true},
		{"ownDaemonPrincipal", x.ownDaemon, false, true},
	} {
		t.Run(caller.name, func(t *testing.T) {
			for _, target := range []struct {
				name          string
				live, stopped textSession
			}{
				{"private", x.priv, x.privStopped},
				{"public", x.pub, x.pubStopped},
			} {
				t.Run(target.name, func(t *testing.T) {
					for _, route := range []struct {
						name, path, field, destination string
						session                        textSession
					}{
						{textReadsLiveSend, sendRoute, "target_session", target.live.id, target.live},
						{textReadsStoppedSend, sendRoute, "target_session", target.stopped.id, target.stopped},
						{textReadsRolePublish, publishRoute, "topic", "notifications.role." + target.live.role(), target.live},
					} {
						t.Run(route.name, func(t *testing.T) {
							for _, mode := range []struct {
								name, payload string
							}{
								{"unadvertised", `{"delivery":{"mode":"steer"}}`},
								{"unreadable", `{"delivery":{"mode":123}}`},
							} {
								t.Run(mode.name, func(t *testing.T) {
									body := actsBody(t, map[string]any{
										route.field: route.destination, "message": "a capability check", "payload": mode.payload, "keep": false,
									})
									var answer *httptest.ResponseRecorder
									if caller.broker {
										answer = x.call(t, http.MethodPost, caller.credential, route.path, body)
									} else {
										answer = x.callBearer(t, http.MethodPost, caller.credential, route.path, body)
									}
									requireStatus(t, answer, http.StatusForbidden, "a capability refusal through "+caller.name)
									answered := answer.Body.String()
									var refusal listenerwire.APIError
									if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
										t.Fatalf("decode the refusal %s: %v", answered, err)
									}
									if !strings.Contains(refusal.Error, route.session.id) {
										t.Errorf("the capability refusal %s names no target %s", answered, route.session.id)
									}
									if caller.scoped || target.name == "public" {
										if !strings.Contains(refusal.Error, route.session.title) {
											t.Errorf("the capability refusal %s drops %q, the title of a target the caller is scoped to read", answered, route.session.title)
										}
									} else {
										for _, sentinel := range route.session.sentinels() {
											if strings.Contains(answered, sentinel) {
												t.Errorf("the capability refusal %s carries %q, text of a session the caller is not scoped to", answered, sentinel)
											}
										}
									}
									if route.path == publishRoute {
										var published listenerwire.CapabilityRefusal
										if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil || published.Reason != "capability" || published.Holder != route.session.id {
											t.Errorf("the role publish changed its refusal or holder: %s (%v)", answered, err)
										}
									}
								})
							}
						})
					}
				})
			}
		})
	}
}

// textAnswer is a row of the inventory: the routes that answer a listenerwire type carrying a
// session's text, and the subtests above that hold each such read to the caller's scope, or why no
// read answers the type's text to a caller it is not the text of.
type textAnswer struct {
	answeredBy string
	heldBy     []string
	why        string
}

// textFields are the names of the fields that carry a session's text.
var textFields = []string{"Title", "Dir", "Cwd", "TmuxPlace"}

// textTypes are the listenerwire types that are a session's text whatever the field holding one is
// named: a TmuxPlace's session and window names.
var textTypes = []string{"TmuxPlace"}

// senderStampWhy is why no read answers the text of a message envelope's sender stamp to a caller
// it is not the text of.
const senderStampWhy = "the message envelope's sender stamp (contracts.EnvelopeSender, senderStamp): the sending session's own title and directory, " +
	"which an answer gives back to the message's own sender, whose stored copy of a closing, private or unknown project goes whole only to a broker token " +
	"that sees the project (requestSender.mayRead), and which a delivery carries only to sessions that see the project's private subjects"

// listenerTextAnswers is every listenerwire type that carries a session's text, directly or
// through an embedded or named field.
var listenerTextAnswers = map[string]textAnswer{
	"SessionInfo": {answeredBy: "GET /v1/sessions, GET /v1/registry/<session_id>", heldBy: []string{
		textReadsSessionList, textReadsTitleFilter, textReadsDirFilter, textReadsFullRegistration,
		textReadsBeforeFirstAnswer, textReadsAfterLosingHub, textReadsOlderRecord,
	}},
	"StoppedSessionInfo": {answeredBy: "GET /v1/registry/<session_id>?include=stopped", heldBy: []string{textReadsStopped, textReadsOlderRecord}},
	"RoleHolder":         {answeredBy: "GET /v1/roles/<role>", heldBy: []string{textReadsRoleRead}},
	"InterestRow":        {answeredBy: "GET /v1/interests/, GET /v1/interests/<session_id>", heldBy: []string{textReadsInterestRead}},
	"Interest":           {why: "it is answered only inside InterestRow and SubscribeResponse, each of which has a row of its own"},
	"SubscribeResponse": {answeredBy: "POST /v1/interests/subscribe", why: "it answers the registering session the row its own registration wrote, " +
		"whose directory is the request's own: a broker token acts only as its own session, and a request with no broker token that acts as a " +
		"session of a closing or private project is refused (sessionNotBound)"},
	"SubscribeRequest":    {answeredBy: "POST /v1/interests/subscribe", why: "it is a registration's request body, which no answer carries"},
	"LegionAgentEntry":    {answeredBy: "GET /v1/legion/agents?issue=, GET /v1/legion/agents/sessions/<session_id>", heldBy: []string{textReadsLegionAgents}},
	"LegionAgent":         {answeredBy: "GET /v1/legion/agents/roles/<role_token>, GET /v1/legion/agents?issue=", heldBy: []string{textReadsLegionAgents}},
	"LegionAgentAnswer":   {answeredBy: "GET /v1/legion/agents/sessions/<session_id>", heldBy: []string{textReadsLegionAgents}},
	"LegionAgentList":     {answeredBy: "GET /v1/legion/agents?issue=", heldBy: []string{textReadsLegionAgents}},
	"LegionRoleAgentList": {answeredBy: "GET /v1/legion/agents/roles/<role_token>", heldBy: []string{textReadsLegionAgents}},
	"LegionAgentBatch": {answeredBy: "PUT /v1/legion/agents", why: "it is the write's answer: the entries its own request carried, as stored, " +
		"to a writer that is never a session's broker token (registryWriteBySession)"},
	"Envelope":         {answeredBy: "POST /v1/messages/send, POST /v1/messages/publish", why: senderStampWhy},
	"EnvelopeSender":   {answeredBy: "POST /v1/messages/send, POST /v1/messages/publish", why: senderStampWhy},
	"SendResponse":     {answeredBy: "POST /v1/messages/send", why: senderStampWhy},
	"KeptSendResponse": {answeredBy: "POST /v1/messages/send", why: senderStampWhy},
	"PublishResponse":  {answeredBy: "POST /v1/messages/publish", why: senderStampWhy},
	"LegionHandoff":    {answeredBy: "the hand-off a stopped Legion agent's daemon reads", why: senderStampWhy},
}

// textFieldRead is a row of the second walk: one read, in cmd/listener's sources, of a field named
// one of textFields, and either each boundary at which the text it reads is held to the caller's
// scope on its way to an answer, with the subtests that hold those answers (heldBy), or why no
// answer carries it to a caller it is not the text of.
type textFieldRead struct {
	scopedAt []textBoundary
	heldBy   []string
	why      string
}

// textBoundary names the function that scopes a read and the textScope method it uses.
type textBoundary struct {
	in, by string
}

// The reasons the second walk's rows give for the text a registration writes, which no answer
// carries where it is read: an answer takes it back only through a read with a row of its own here
// or a listenerwire type with a row in listenerTextAnswers.
const (
	registryEntryWhy = "it writes the session's registry entry (session.SessionEntry), which no route answers whole: " +
		"an answer takes the entry's text only through a read with a row of its own here"
	knownRecordWhy = "it writes the session's known-session record (session.KnownSession.Title), which no route answers whole: " +
		"an answer takes the record's title only through a read with a row of its own here, the stopped view's (sessionEntryHandler) " +
		"and the stopped send's (sendHandler)"
	interestRecordWhy = "it writes the session's interest record (store.Interest.Dir), which senderStamp reads back with a row of its own " +
		"and which is answered as listenerwire.InterestRow, whose directory interestRowFor holds to textScope.sees (interestRead), and to the " +
		"session acting as itself alone (sessionNotBound): as listenerwire.SubscribeResponse to its registration and as roleSetResponse to its role claim"
)

// listenerTextReads is every read of a session's text in the non-test sources of cmd/listener
// (listenerSourceTextReads), by the function it is in and the expression it reads.
var listenerTextReads = map[string]textFieldRead{
	"senderStamp: entry.Title":  {why: senderStampWhy},
	"senderStamp: interest.Dir": {why: senderStampWhy},
	"senderStamp: entry.Dir":    {why: senderStampWhy},
	// deliveryModeVerdictFor formats the title into both its refusals (forwardVerdict.refusal), and
	// only sendHandler's 403 and roleSend.settledBeforeForward's answer that text, each about an
	// entry whose title textScope.title has held. The role lane (roleTopicDelivery) and the kept
	// lane's walk, beforeForward's other callers, read the verdict's kind and mode alone.
	"deliveryModeVerdict: entry.Title": {
		scopedAt: []textBoundary{{in: "sendHandler", by: "title"}, {in: "roleSend.settledBeforeForward", by: "title"}},
		heldBy:   []string{textReadsLiveSend, textReadsRolePublish},
	},
	// The same refusals about a known-session record, whose one caller, sendHandler, has held the
	// record's title.
	"stoppedDeliveryModeVerdict: record.Title": {scopedAt: []textBoundary{{in: "sendHandler", by: "title"}}, heldBy: []string{textReadsStoppedSend}},
	// The titles textScope.title takes before a capability judgement.
	"sendHandler: target.Title":                  {scopedAt: []textBoundary{{in: "sendHandler", by: "title"}}, heldBy: []string{textReadsLiveSend}},
	"sendHandler: known.Title":                   {scopedAt: []textBoundary{{in: "sendHandler", by: "title"}}, heldBy: []string{textReadsStoppedSend}},
	"roleSend.settledBeforeForward: entry.Title": {scopedAt: []textBoundary{{in: "roleSend.settledBeforeForward", by: "title"}}, heldBy: []string{textReadsRolePublish}},
	// sessionInfoWith's row is built by sessionInfoFor, for sessionEntryHandler, and by
	// listedSessionInfo, for sessionsHandler, alone, each from an entry textScope.blank has held.
	"sessionInfoWith: entry.TmuxPlace": {scopedAt: sessionInfoBoundaries, heldBy: sessionInfoHeldBy},
	"sessionInfoWith: entry.Dir":       {scopedAt: sessionInfoBoundaries, heldBy: sessionInfoHeldBy},
	"sessionInfoWith: entry.Title":     {scopedAt: sessionInfoBoundaries, heldBy: sessionInfoHeldBy},
	// The list's filters match the entry textScope.blank has held, so hidden text matches nothing.
	"sessionsHandler: entry.Dir": {
		scopedAt: []textBoundary{{in: "sessionsHandler", by: "blank"}},
		heldBy:   []string{textReadsDirFilter, textReadsBeforeFirstAnswer, textReadsAfterLosingHub},
	},
	"sessionsHandler: entry.Title": {
		scopedAt: []textBoundary{{in: "sessionsHandler", by: "blank"}},
		heldBy:   []string{textReadsTitleFilter, textReadsBeforeFirstAnswer, textReadsAfterLosingHub},
	},
	"sessionEntryHandler: known.Title": {
		scopedAt: []textBoundary{{in: "sessionEntryHandler", by: "sees"}},
		heldBy:   []string{textReadsStopped, textReadsBeforeFirstAnswer, textReadsAfterLosingHub, textReadsOlderRecord},
	},
	"roleGetHandler: result.Entry.Dir": {
		scopedAt: []textBoundary{{in: "roleGetHandler", by: "blank"}},
		heldBy:   []string{textReadsRoleRead, textReadsBeforeFirstAnswer, textReadsAfterLosingHub},
	},
	"roleGetHandler: result.Entry.Title": {
		scopedAt: []textBoundary{{in: "roleGetHandler", by: "blank"}},
		heldBy:   []string{textReadsRoleRead, textReadsBeforeFirstAnswer, textReadsAfterLosingHub},
	},
	// What a registration and an interest change write.
	"listenerDeps.registerPass: body.Dir":       {why: interestRecordWhy},
	"subscribeHandler: body.Dir":                {why: "the listener's own INFO line of the registration (listener subscribe), which no answer carries"},
	"subscribeHandler: body.Title":              {why: knownRecordWhy},
	"recordFollowedTopics: entry.Title":         {why: knownRecordWhy},
	"sessionEntryFromSubscribe: body.Dir":       {why: registryEntryWhy},
	"sessionEntryFromSubscribe: body.Title":     {why: registryEntryWhy},
	"sessionEntryFromSubscribe: body.TmuxPlace": {why: registryEntryWhy},
	"textScope.blank: entry.TmuxPlace": {why: "textScope.blank's own read, which copies a hidden place to blank its session and window names on the copy, " +
		"never in the session cache"},
}

// sessionInfoBoundaries and sessionInfoHeldBy hold the reads of sessionInfoWith: the two routes
// that answer its row, and the subtests that read them.
var (
	sessionInfoBoundaries = []textBoundary{{in: "sessionsHandler", by: "blank"}, {in: "sessionEntryHandler", by: "blank"}}
	sessionInfoHeldBy     = []string{textReadsSessionList, textReadsFullRegistration, textReadsBeforeFirstAnswer, textReadsAfterLosingHub, textReadsOlderRecord}
)

// The inventory, in two walks.
//
// The first: every struct of packages/envoy/listenerwire that has a field named Title, Dir, Cwd or
// TmuxPlace, or a field of type TmuxPlace (textTypes), directly or through an embedded or named
// field of a type of the package (through a pointer, a slice, an array or a map's value too), has a
// row in listenerTextAnswers naming the route that answers it and either the subtests that hold
// that read to the caller's scope, or why no read answers its text to a caller it is not the text
// of; and every row is such a type, names only subtests of the tests above, and names subtests or
// a reason, never both or neither.
//
// The second: every read of a field named Title, Dir, Cwd or TmuxPlace in the non-test sources of
// cmd/listener, whatever the value it is read from (a registry entry, a known-session record, a
// registration or any other), has a row in listenerTextReads naming each textScope boundary and
// the subtests that hold its answers, or why no answer exposes the text. Rows name real functions
// and textScope methods; the behavior tests, not this inventory, check that they scope the answer.
// This includes the title reads that feed deliveryModeVerdictFor's two formatted refusals.
//
// The negative controls are a new answer type with a Title field, another with a field of type
// TmuxPlace, and a new read of a known-session record's title formatted into a refusal, each with
// no row: the test fails naming each of them.
func TestEveryListenerAnswerThatCarriesSessionTextIsScoped(t *testing.T) {
	t.Parallel()
	t.Run("listenerwireTypes", func(t *testing.T) {
		types := listenerwireTypes(t, filepath.Join("..", "..", "listenerwire"))
		carriers := textCarriers(types)
		if len(carriers) == 0 {
			t.Fatalf("no struct of listenerwire carries a session's text; the inventory reads the wrong package")
		}
		for _, name := range slices.Sorted(slices.Values(carriers)) {
			if _, listed := listenerTextAnswers[name]; !listed {
				t.Errorf("listenerwire.%s carries a session's text (a field named one of %v, a field of type %v, or a field of a type that does) and has no row in listenerTextAnswers: name the read that answers it and the subtest that holds it to the caller's scope, or why no read answers it", name, textFields, textTypes)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(listenerTextAnswers)) {
			row := listenerTextAnswers[name]
			if !slices.Contains(carriers, name) {
				t.Errorf("listenerTextAnswers has a row for %s, which is no listenerwire struct carrying a session's text", name)
			}
			if (len(row.heldBy) > 0) == (row.why != "") {
				t.Errorf("the row of %s names %d subtests and reason %q; want subtests or a reason", name, len(row.heldBy), row.why)
			}
			for _, subtest := range row.heldBy {
				if !slices.Contains(textReadsSubtests, subtest) {
					t.Errorf("the row of %s names %q, no subtest of the text reads' tests", name, subtest)
				}
			}
			if row.answeredBy == "" && row.why == "" {
				t.Errorf("the row of %s names no route", name)
			}
		}
	})
	t.Run("listenerSourceReads", func(t *testing.T) {
		reads, functions := listenerSourceTextReads(t)
		if len(reads) == 0 {
			t.Fatalf("no source of cmd/listener reads a field named one of %v; the inventory reads the wrong package", textFields)
		}
		for _, read := range reads {
			if _, listed := listenerTextReads[read]; !listed {
				t.Errorf("cmd/listener reads a session's text at %s (a field named one of %v) and listenerTextReads has no row for it: name each function that holds what it answers to the caller's scope through textScope and the subtests that hold that answer, or why no answer carries it", read, textFields)
			}
		}
		for _, read := range slices.Sorted(maps.Keys(listenerTextReads)) {
			row := listenerTextReads[read]
			if !slices.Contains(reads, read) {
				t.Errorf("listenerTextReads has a row for %s, which is no read of a session's text in cmd/listener's sources", read)
			}
			if (len(row.scopedAt) > 0) == (row.why != "") {
				t.Errorf("the row of %s names %d boundaries and reason %q; want boundaries or a reason", read, len(row.scopedAt), row.why)
			}
			if (len(row.scopedAt) > 0) != (len(row.heldBy) > 0) {
				t.Errorf("the row of %s names %d boundaries and %d subtests; subtests hold each boundary, and none a reason", read, len(row.scopedAt), len(row.heldBy))
			}
			for _, subtest := range row.heldBy {
				if !slices.Contains(textReadsSubtests, subtest) {
					t.Errorf("the row of %s names %q, no subtest of the text reads' tests", read, subtest)
				}
			}
			for _, boundary := range row.scopedAt {
				if _, declared := functions[boundary.in]; !declared {
					t.Errorf("the row of %s names %s, no function of cmd/listener's sources", read, boundary.in)
				}
				if _, declared := functions["textScope."+boundary.by]; !declared {
					t.Errorf("the row of %s names %q, no method of textScope", read, boundary.by)
				}
			}
		}
	})
}

// listenerwireTypes reads the package's type declarations, including aliases so that a named
// field cannot conceal its text behind one. Test files are not wire declarations.
func listenerwireTypes(t *testing.T, dir string) map[string]ast.Expr {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	files := token.NewFileSet()
	types := map[string]ast.Expr{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.TYPE {
				continue
			}
			for _, spec := range general.Specs {
				typeSpec := spec.(*ast.TypeSpec)
				types[typeSpec.Name.Name] = typeSpec.Type
			}
		}
	}
	return types
}

// textCarriers follows fields, pointers and containers until no additional type carries text.
// Iterating to that point also handles recursive types without a traversal-order-dependent cache.
func textCarriers(types map[string]ast.Expr) []string {
	carries := map[string]bool{}
	var typeCarries func(ast.Expr) bool
	typeCarries = func(expr ast.Expr) bool {
		switch typed := expr.(type) {
		case *ast.Ident:
			return carries[typed.Name] || slices.Contains(textTypes, typed.Name)
		case *ast.StarExpr:
			return typeCarries(typed.X)
		case *ast.ArrayType:
			return typeCarries(typed.Elt)
		case *ast.MapType:
			return typeCarries(typed.Value)
		case *ast.StructType:
			for _, field := range typed.Fields.List {
				for _, name := range field.Names {
					if slices.Contains(textFields, name.Name) {
						return true
					}
				}
				if len(field.Names) == 0 {
					if name := embeddedName(field.Type); name != nil && slices.Contains(textFields, name.Name) {
						return true
					}
				}
				if typeCarries(field.Type) {
					return true
				}
			}
		}
		return false
	}
	for {
		changed := false
		for name, expr := range types {
			if !carries[name] && typeCarries(expr) {
				carries[name], changed = true, true
			}
		}
		if !changed {
			return slices.Collect(maps.Keys(carries))
		}
	}
}

// embeddedName is the name an embedded field of type expr goes by: its type's name, through a
// pointer and a package qualifier.
func embeddedName(expr ast.Expr) *ast.Ident {
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed
	case *ast.StarExpr:
		return embeddedName(typed.X)
	case *ast.SelectorExpr:
		return typed.Sel
	}
	return nil
}

// listenerSourceTextReads is every read of a field named one of textFields in the non-test sources
// of cmd/listener (listenerSources), whatever the value it is read from, and every function of
// those sources. A read is a selector of that name, a method call's or a method value's too, that
// is not the target of a plain assignment, which writes rather than reads. Each read is named
// "<function>: <expression>", the function by declarationName, and the nth read of one expression
// in one function after its first with " #n", so a read beside a listed one of the same
// expression is a read of its own; each function is named by declarationName.
func listenerSourceTextReads(t *testing.T) (reads []string, functions map[string]*ast.FuncDecl) {
	t.Helper()
	sources := listenerSources(t)
	functions = map[string]*ast.FuncDecl{}
	seen := map[string]int{}
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		for _, declaration := range sources[file].Decls {
			name := declarationName(file, declaration)
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				functions[name] = fn
			}
			written := map[*ast.SelectorExpr]bool{}
			ast.Inspect(declaration, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.AssignStmt:
					if node.Tok == token.ASSIGN {
						for _, target := range node.Lhs {
							if selector, ok := target.(*ast.SelectorExpr); ok && slices.Contains(textFields, selector.Sel.Name) {
								written[selector] = true
							}
						}
					}
				case *ast.SelectorExpr:
					if slices.Contains(textFields, node.Sel.Name) && !written[node] {
						read := name + ": " + types.ExprString(node)
						seen[read]++
						if seen[read] > 1 {
							read += fmt.Sprintf(" #%d", seen[read])
						}
						reads = append(reads, read)
					}
				}
				return true
			})
		}
	}
	return reads, functions
}

// declarationName names a declaration of file: a function by its name, a method by its receiver's
// type and its name, an init function by its file too, since a package may have one in each file,
// and any other declaration by its keyword and its file.
func declarationName(file string, declaration ast.Decl) string {
	switch declaration := declaration.(type) {
	case *ast.FuncDecl:
		if declaration.Recv != nil && len(declaration.Recv.List) == 1 {
			receiver := declaration.Recv.List[0].Type
			if name := embeddedName(receiver); name != nil {
				return name.Name + "." + declaration.Name.Name
			}
			return types.ExprString(receiver) + "." + declaration.Name.Name
		}
		if declaration.Name.Name == "init" {
			return "init of " + file
		}
		return declaration.Name.Name
	case *ast.GenDecl:
		return declaration.Tok.String() + " declarations of " + file
	}
	return "declarations of " + file
}
