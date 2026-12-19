package api

// route_callers_db_test.go is the part of TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit that
// reads each route's caller rule (route_callers.go), which the base's routes do not declare: the
// rows of the base's table a decision changes (callerDecided), and passes (b), (c) and (d). Pass
// (b) holds every 401 and 403 the base gives a caller, and its 409 LOGIN_CHANGED: each is either a
// refusal the router makes before the handler (a credential that does not resolve, the
// limited-token gate, the login and sign-in checks of a write, the route's caller rule, the
// project check and the sight gate, holdToSight), which keeps the caller from the handler and
// answers as the base did; or a check of one value of the request that callerValueChecks names,
// which keeps the caller from the handler where a layer of the router makes it, and which admits
// the same caller once that value changes, or refuses it in the rule's late part with the handler
// not run; or a check the handler makes of the server's own state that callerHandlerChecks names,
// which admits the caller once that state does; or the test fails. Pass (b) reads whether the rule
// admits a caller, and where it refuses it, off the test's own table of rules (callerRuleTable),
// never the head's rule. Pass (c) holds each refusal the router makes before any layer reads the
// request to that refusal whatever the request's query, body and path ids. Pass (d) holds the
// head's rule to that table on every send whose credential resolves.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() {
	callerRuleChecks = &callerRuleCheck{decided: callerDecided, judge: callerJudge, passes: []string{passGate, passMalformed, passRuleTable}}
}

const (
	passGate      = "pass (b): each refusal is the router's, before the handler, or a listed check of a request value"
	passMalformed = "pass (c): a caller the router refuses before reading its request is refused whatever its query, body and path ids"
	passRuleTable = "pass (d): each route's rule admits and refuses each caller as callerRuleTable states"
)

// The decided differences that change a row of the base's table, each named by the comment that
// decided it: the caller gate answers a caller its rule refuses before the sight gate
// (holdToSight); a Legion daemon's rule refuses a credential that holds person before the project
// check; and three /api/v1 writes answer a request with no credential the rule's 401 whether or
// not it carries an Idempotency-Key. The base's handlers already refuse a request with no
// credential on every test hook, so the decided 401 there changes no row.
const (
	decisionBeforeSight = "decided difference at point 4 of dispatch://INFRA-7328/comment/1ab99368-fa98-42ea-a453-4dfe23f33cbc: " +
		"the caller gate answers a member before the sight gate"
	decisionDaemonPerson = "decided difference at dispatch://INFRA-7328/comment/34617589-2345-432c-9cc5-f5ea40a93c36: " +
		"a Legion daemon's rule refuses a credential that holds person before the project check"
	decisionUnkeyed = "decided difference at dispatch://INFRA-7328/comment/9c6bc8d8-141c-4c4c-98ac-8d83f33fb022: " +
		"a request with no credential gets the rule's 401 whether or not it carries an Idempotency-Key"
)

// callerDecided is the decided difference that changes the base's answer want for kind on mount,
// and the answer the head gives under it, read off the base's answers alone:
//
//   - The restricted member and the full member who does not see the row, where the base answered
//     the sight gate's 404 or 403 RESTRICTED_MEMBER, on a mount whose rule refuses a person at a
//     browser with its own code before the sight gate: the base's answer there to alice's own
//     browser, which sees every row, and which the base refused with the rule's own code.
//   - A personal token that holds person, where the base answered 404, on a Legion daemon's mount,
//     whose rule refuses a credential that holds person with its own code before the project
//     check: again the base's answer to alice's browser.
//   - A request with no credential and no Idempotency-Key, where the base answered otherwise than
//     the same request with one, which it answered 401: that 401.
//
// The decided answer is always the rule's own refusal as the base gave it, never the head's answer.
func callerDecided(mount callerMount, kind capturedCaller, want callerAnswer, base func(string) (callerAnswer, bool)) (string, callerReply, bool) {
	rule := mount.rule()
	switch kind.id {
	case "restricted", "outsider":
		sight := want.Status == http.StatusNotFound ||
			want.Status == http.StatusForbidden && want.Code == mount.codeName(apicode.RestrictedMember)
		if browser, refused := mount.refusesAlicesBrowser(base); sight && refused {
			return decisionBeforeSight, browser, true
		}
	case "personal-person", "personal-person-approve":
		daemon := rule.Kind == callerLegionDaemon || rule.Kind == callerRoleHolderDaemon
		if browser, refused := mount.refusesAlicesBrowser(base); daemon && want.Status == http.StatusNotFound && refused {
			return decisionDaemonPerson, browser, true
		}
	case "none-unkeyed":
		if keyed, ok := base("none"); ok && keyed.Status == http.StatusUnauthorized && keyed.reply() != want.reply() {
			return decisionUnkeyed, keyed.reply(), true
		}
	}
	return "", callerReply{}, false
}

// refusesAlicesBrowser is the base's answer to alice's sign-in cookie on the mount, where it is the
// rule's own refusal, given to a credential that holds person before any layer reads the request
// (callerRule.refusalIsLate), and false otherwise.
func (mount callerMount) refusesAlicesBrowser(base func(string) (callerAnswer, bool)) (callerReply, bool) {
	rule := mount.rule()
	code := rule.refusalCode()
	browser, ok := base("cookie")
	if !ok || code.IsZero() || rule.refusalIsLate(true) || browser.Status != http.StatusForbidden || browser.Code != mount.codeName(code) {
		return callerReply{}, false
	}
	return browser.reply(), true
}

// rule is the mount's caller rule: its row's, or its socket's declaration's (socketMounts).
func (mount callerMount) rule() callerRule {
	if mount.socket {
		return declaredSocket(mount.pattern).Caller
	}
	return mount.route.Caller
}

// codeName is code as the mount's version names it.
func (mount callerMount) codeName(code apicode.Code) string {
	name, _, _ := codePair(cmp.Or(mount.route.Version, apiV1), code)
	return name
}

// callerCredential is what the router reads of a caller's credential: whether it resolves and
// whether it holds the person scope; whether the mount's rule admits it and, where it does not,
// refuses it in its late part, as the test's own table of rules states (callerRuleTable); and the
// same two as the head's rule answers them (callerRuleAdmits), which pass (d) holds to the table,
// or why the head's rule could not be asked (unasked).
type callerCredential struct {
	resolves, person, admits, late bool
	ruleAdmits, ruleLate           bool
	unasked                        error
}

// credentialOf is kind's credential on the mount's request as the caller gate resolves it on w
// (optionalActor), the table's admission of it, and the head's rule's own answer, asked of a
// request of its own with the path's values set and, on a route the decoder reads, its query and
// body decoded, as the chain hands the late part a request (decodeV2Request); a socket's rule is
// asked as the rule of a route at its pattern.
func (w *callerWorld) credentialOf(t *testing.T, mount callerMount, kind capturedCaller, built callerBuilt) callerCredential {
	t.Helper()
	call, resolves := w.callOf(t, mount, kind, built.send, built.target)
	if !resolves {
		return callerCredential{}
	}
	credential := callerCredential{resolves: true, person: call.holds(model.ScopePerson)}
	credential.admits, credential.late = call.admission(w, mount)
	asked := kind.present(t, w, built.send.rekeyed(), built.target)
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	route := mount.route
	if mount.socket {
		route = apiRoute{routeRow: routeRow{Method: mount.method, Pattern: mount.pattern, Caller: mount.rule()}}
	}
	if route.decoded() {
		decoded, err := decodeV2Request(asked, route)
		if err != nil {
			credential.unasked = fmt.Errorf("the route's decoder refuses the request: %w", err)
			return credential
		}
		asked = decoded
	}
	credential.ruleAdmits, credential.ruleLate = w.served.callerRuleAdmits(route, asked, call.actor, call.human)
	return credential
}

// callOf is what callerRuleTable reads of kind's request send to target on the mount, and false
// where its credential resolves to nobody (optionalActor).
func (w *callerWorld) callOf(t *testing.T, mount callerMount, kind capturedCaller, send callerSend, target callerTarget) (callerCall, bool) {
	t.Helper()
	presented := kind.present(t, w, send.rekeyed(), target)
	actor, human, err := w.served.optionalActor(presented)
	if err != nil {
		return callerCall{}, false
	}
	call := callerCall{actor: actor, human: human, path: mount.pathValues(send.target)}
	if strings.HasPrefix(presented.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Actor *model.Actor `json:"actor"`
		}
		raw, err := io.ReadAll(presented.Body)
		call.json = err == nil && json.Unmarshal(raw, &body) == nil
		call.supplied = body.Actor
	}
	return call, true
}

// admission is callerRuleTable's answer for the call on the mount, which refuses it early where the
// table states no rule of the mount's kind (pass (d) names that).
func (call callerCall) admission(w *callerWorld, mount callerMount) (admits, late bool) {
	if rule, stated := callerRuleTable[mount.rule().Kind]; stated {
		return rule(w, mount, call)
	}
	return callerRefusesEarly()
}

// callerAdmission is an answer of callerRuleTable in words.
func callerAdmission(admits, late bool) string {
	switch {
	case admits:
		return "admits the caller"
	case late:
		return "refuses it in its late part"
	}
	return "refuses it in its early part"
}

// callerCall is what callerRuleTable reads of one caller's request: the actor its credential
// resolves to and whether it is a person at a browser, the writer its JSON body names (nil for
// none) and whether its body is one JSON object, and the values of the mount's path.
type callerCall struct {
	actor    model.Actor
	human    bool
	supplied *model.Actor
	json     bool
	path     map[string]string
}

// proves is the session the caller's credential proved, "" for a credential that proves none.
func (call callerCall) proves() string {
	if call.actor.Kind != "session" {
		return ""
	}
	return call.actor.ID
}

// credential is the caller's credential, the zero credential where it carries none.
func (call callerCall) credential() model.Credential {
	if call.actor.Credential == nil {
		return model.Credential{}
	}
	return *call.actor.Credential
}

// holds is whether the caller's credential holds scope.
func (call callerCall) holds(scope string) bool { return call.actor.Credential.Holds(scope) }

// project is the one project the caller's broker token names, "" for none.
func (call callerCall) project() string {
	if call.actor.Project == nil {
		return ""
	}
	return *call.actor.Project
}

// writer is the session a write of the caller records as its writer, and false where the body's
// actor is refused: the session a broker token proved, where the body names it or no writer;
// otherwise the session the body names.
func (call callerCall) writer() (string, bool) {
	named := call.supplied != nil && (strings.TrimSpace(call.supplied.ID) != "" || strings.TrimSpace(call.supplied.Kind) != "")
	if proved := call.proves(); proved != "" {
		if named && (call.supplied.Kind != "session" || strings.TrimSpace(call.supplied.ID) != proved) {
			return "", false
		}
		return proved, true
	}
	if call.supplied == nil || call.supplied.Kind != "session" || strings.TrimSpace(call.supplied.ID) == "" {
		return "", false
	}
	return call.supplied.ID, true
}

// callerAdmits and callerRefusesEarly and callerRefusesLate are the three answers of
// callerRuleTable: the rule admits the caller, or refuses it in the early part, before any layer
// reads the request, or in the late part.
func callerAdmits() (bool, bool)       { return true, false }
func callerRefusesEarly() (bool, bool) { return false, false }
func callerRefusesLate() (bool, bool)  { return false, true }

// callerRuleTable is the test's own statement of each kind's rule: which callers it admits, read
// off the facts each caller's credential and request carry, and where it refuses the others. The
// judge reads it, never the head's rule, so a rule that admits a caller the base refused on its
// credential alone is no excuse for that caller's refusal; pass (d) holds the head's rule to it.
var callerRuleTable = map[callerKind]func(w *callerWorld, mount callerMount, call callerCall) (admits, late bool){
	callerNone:          func(*callerWorld, callerMount, callerCall) (bool, bool) { return callerAdmits() },
	callerSignedIn:      func(*callerWorld, callerMount, callerCall) (bool, bool) { return callerAdmits() },
	callerPerson:        func(*callerWorld, callerMount, callerCall) (bool, bool) { return callerAdmits() },
	callerPersonApprove: func(*callerWorld, callerMount, callerCall) (bool, bool) { return callerAdmits() },
	// A person at a browser is refused a bearer's route, and every other caller a browser's.
	callerBearer: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		return callerExpect(!call.human, false)
	},
	callerBrowser: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		return callerExpect(call.human, false)
	},
	// A broker token that proved a session writes into that session alone, and, on a route the
	// decoder does not read, as that session alone where its JSON body names a writer.
	callerOwnSession: func(_ *callerWorld, mount callerMount, call callerCall) (bool, bool) {
		proved := call.proves()
		switch {
		case proved != "" && call.path["session_id"] != proved:
			return callerRefusesEarly()
		case proved != "" && !mount.route.decoded() && call.json:
			if _, ok := call.writer(); !ok {
				return callerRefusesLate()
			}
		}
		return callerAdmits()
	},
	callerLegionDaemon:     callerDaemonRule,
	callerRoleHolderDaemon: callerDaemonRule,
	// A CI job's results token, which names the run it was minted for.
	callerResultsToken: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		return callerExpect(call.credential().ResultsOnly && call.credential().CI != nil, true)
	},
	// A credential that names an author: a person, an id of a kind that is no session or a session
	// its credential proved, or a service.
	callerAuthor: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		recorded := call.actor.Recorded()
		author := recorded.Owner != nil && *recorded.Owner != "" || recorded.Kind == "user" && recorded.ID != "" ||
			recorded.ID != "" && (recorded.Kind != "session" || recorded.Proven) || recorded.Service != nil && *recorded.Service != ""
		return callerExpect(author, false)
	},
	callerFollower:            callerPathSessionRule,
	callerSubscriptionRemover: callerPathSessionRule,
	// A verified service-account token whose issuer and subject the world's readers list.
	callerProjectRepositoryReader: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		credential := call.credential()
		listed := call.actor.Service != nil && call.actor.Owner == nil && credential.ServiceAccount &&
			slices.Contains(callerProjectRepositoryReaders, ServiceSubject{Issuer: credential.ServiceAccountIssuer, Subject: *call.actor.Service})
		return callerExpect(listed, false)
	},
	// A credential that names a service and no person: a verified service-account token, or an
	// account entry's broker token that names no project.
	callerServiceAlone: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		credential := call.credential()
		service := call.actor.Service != nil && *call.actor.Service != "" && call.actor.Owner == nil && call.actor.Credential != nil &&
			(credential.ServiceAccount || credential.ProjectScope == ciphertoken.ProjectScopeNamed && len(credential.Projects) == 0)
		return callerExpect(service, false)
	},
	// A credential that names no one project.
	callerUnscoped: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		return callerExpect(call.project() == "", false)
	},
	// A credential that holds person, or the broker token of the Legion daemon of the path's project.
	callerProjectController: func(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		key := call.path["key"]
		daemon := call.proves() == legionDaemonSessionPrefix+key && call.actor.Proven && call.project() == key &&
			call.holds(model.ScopeLegionStatus)
		return callerExpect(call.holds(model.ScopePerson) || daemon, true)
	},
	// With the issue-create scope on, a credential that holds person or issue-create; every
	// signed-in caller with it off.
	callerIssueCreator: func(w *callerWorld, _ callerMount, call callerCall) (bool, bool) {
		return callerExpect(!w.server.issueCreateScope || call.holds(model.ScopePerson) || call.holds(model.ScopeIssueCreate), false)
	},
}

// callerExpect is the rule admitting the caller, or refusing it in its late part where late, else
// in its early part.
func callerExpect(admits, late bool) (bool, bool) {
	switch {
	case admits:
		return callerAdmits()
	case late:
		return callerRefusesLate()
	}
	return callerRefusesEarly()
}

// callerDaemonRule is the rule of the Legion daemon's writes of an issue: a credential that holds
// person is refused before anything is read. Every other caller is refused once its body is read
// unless its writer is a Legion daemon's session it may write as: the daemon of the path's issue's
// project, which its broker token proved with legion-status or which a credential acting for no
// person names in its body, or another project's daemon whose own broker token names that project
// and holds legion-status.
func callerDaemonRule(_ *callerWorld, _ callerMount, call callerCall) (bool, bool) {
	if call.holds(model.ScopePerson) {
		return callerRefusesEarly()
	}
	writer, ok := call.writer()
	if !ok {
		return callerRefusesLate()
	}
	project, _, _ := strings.Cut(call.path["key"], "-")
	proved := call.proves()
	switch {
	case writer == legionDaemonSessionPrefix+project && proved != "":
		return callerExpect(writer == proved && call.holds(model.ScopeLegionStatus), true)
	case writer == legionDaemonSessionPrefix+project:
		return callerExpect(call.actor.Owner == nil, true)
	case strings.HasPrefix(writer, legionDaemonSessionPrefix):
		return callerExpect(proved == writer && call.project() == strings.TrimPrefix(writer, legionDaemonSessionPrefix) &&
			call.holds(model.ScopeLegionStatus), true)
	}
	return callerRefusesLate()
}

// callerPathSessionRule is the rule of a session's follow and of a subscriber's removal: a person
// at a browser and a credential that holds person act for any session. Every other caller is
// refused, once its body is read, a session other than the one the path names; an issue's removal
// first answers a caller whose credential lists no project of the path's issue that the issue is
// not found, before the rule judges it. A body whose writer is refused is left to the handler.
func callerPathSessionRule(_ *callerWorld, mount callerMount, call callerCall) (bool, bool) {
	if call.human || call.holds(model.ScopePerson) {
		return callerAdmits()
	}
	if key, issue := call.path["key"]; issue && mount.rule().Kind == callerSubscriptionRemover {
		project, _, _ := strings.Cut(key, "-")
		if !slices.Contains(call.credential().Projects, project) {
			return callerRefusesLate()
		}
	}
	writer, ok := call.writer()
	path := call.path["session_id"]
	if mount.rule().Kind == callerFollower {
		path = strings.TrimSpace(path)
	}
	return callerExpect(!ok || writer == path, true)
}

// limitedTokenRefusals is each code the limited-token gate refuses a credential with before the
// caller gate (refuseLimitedToken).
var limitedTokenRefusals = []apicode.Code{apicode.ReadOnlyToken, apicode.AsOfTokenNotServed, apicode.ResultsOnlyToken, apicode.ApproveOnlyToken}

// routerRefusal is which refusal of the router's reply is, given to a caller of credential before
// the handler runs, and whether the router gives it before any layer reads the request's query,
// body or path ids; "" for a reply that is no refusal of the router's. A 401 to a credential that
// does not resolve is the router's refusal of a caller it cannot name, never the rule's. Of a
// credential that resolves: the limited-token gate's 403s; on a write, the login check's 409
// LOGIN_CHANGED and the sign-in check's 403 SIGN_IN_REQUIRED, which the caller gate runs ahead of
// every layer that reads the request; the route's caller rule's refusal
// (callerMount.refusedByRule), which its late part gives once the body is read or the project
// check has answered where the rule says so (callerCredential.late); and the project check's
// 403 PROJECT_SCOPE and PROJECT_SCOPE_DEPLOYMENT, which stays after the layers that read the
// request (withinProjectScope), so the probe alone tells it from a handler's copy of it.
func (mount callerMount) routerRefusal(reply callerReply, credential callerCredential) (string, bool) {
	switch {
	case !credential.resolves && reply.status == http.StatusUnauthorized:
		return "a credential that does not resolve, 401", true
	case !credential.resolves:
		return "", false
	case reply.status == http.StatusConflict && reply.code == mount.codeName(apicode.LoginChanged):
		return "the login check of a write, 409 " + reply.code, true
	case reply.status == http.StatusForbidden && reply.code == mount.codeName(apicode.SignInRequired):
		return "the sign-in check of a write, 403 " + reply.code, true
	case reply.status == http.StatusForbidden && slices.ContainsFunc(limitedTokenRefusals, func(code apicode.Code) bool { return reply.code == mount.codeName(code) }):
		return "the limited-token gate, 403 " + reply.code, true
	}
	if refusal, own := mount.refusedByRule(reply, credential); refusal != "" {
		return refusal, !own || !credential.late
	}
	switch {
	case reply.status != http.StatusForbidden:
	case reply.code == mount.codeName(apicode.ProjectScope) || reply.code == mount.codeName(apicode.ProjectScopeDeployment):
		return "the project check, 403 " + reply.code, false
	case reply.code == mount.codeName(apicode.RestrictedMember):
		return "the sight gate, 403 " + reply.code, false
	}
	return "", false
}

// refusedByRule is how the mount's caller rule refused reply to a caller of credential, which
// resolves, and whether the code is the rule's own (callerRule.refusalCode); "" for a reply no rule
// refused. A rule refuses a credential that resolves with a 401 only on the document socket, whose
// service answers so a credential the rule does not admit (gateBrowserCaller); with 403
// OAUTH_SCOPE_REQUIRED under the challenge of a scope the rule needs; on a route of the caller's own
// session, with 403 SESSION_SCOPE; and with its own code to a caller it does not admit, as the
// test's table of rules states (callerCredential.admits). Where the rule admits the caller, the
// same code is a handler's check of a value it reads, not the rule's.
func (mount callerMount) refusedByRule(reply callerReply, credential callerCredential) (string, bool) {
	rule := mount.rule()
	switch {
	case reply.status == http.StatusUnauthorized && mount.socket && mount.pattern == documentSocketPath.Pattern() && !credential.admits:
		return "the caller rule, 401", false
	case reply.status != http.StatusForbidden:
		return "", false
	}
	if code := rule.refusalCode(); !code.IsZero() && reply.code == mount.codeName(code) {
		if credential.admits {
			return "", false
		}
		return "the caller rule, its own 403 " + reply.code, true
	}
	switch {
	case reply.code == mount.codeName(apicode.OAuthScopeRequired):
		for _, scope := range rule.scopes() {
			if reply.challenge == insufficientScopeChallenge(scope) {
				return "the caller rule, 403 " + reply.code + " of a scope it needs", false
			}
		}
	case reply.code == mount.codeName(apicode.SessionScope) && rule.Kind == callerOwnSession:
		return "the caller rule, 403 " + reply.code, false
	}
	return "", false
}

// callerValueCheck is a check a layer or a handler makes of one value of a request, which refuses a
// caller its route's rule admits with a 401 or a 403: its code, the check by name, the value it
// reads and why that refusal is no caller rule's. mounts, where it is not nil, is the mounts it
// gives the code on, for a code a caller rule also refuses with. layer, where it is not nil, says
// for which mounts and callers a layer of the router makes the check, not the handler: there the
// refused request sent again through the route's own chain must get the same answer with the
// handler not run. vary sends the same caller the request with that value changed to one the
// check admits, and answers what the world's server answered it, which must be a 2xx; or, where
// ruleAfter and the rule's late part judges the caller (callerRule.refusalIsLate), the rule's own
// refusal, which the varied request sent again through the route's own chain must get with the
// handler not run. Any other answer fails, a 400, a 404 or a 409 the edit itself causes among
// them, so a check that refuses whatever the value, a check of the caller alone, cannot pass as one
// of a value.
type callerValueCheck struct {
	code              apicode.Code
	check, value, why string
	mounts            []string
	layer             func(mount callerMount, credential callerCredential) bool
	ruleAfter         bool
	vary              func(t *testing.T, v callerVary) callerReply
}

// callerALayer is the layer of a check the router makes on every mount it gives its code on.
func callerALayer(callerMount, callerCredential) bool { return true }

// callerValueChecks is each check of a request value that the base refuses a caller with whose
// credential resolves, past the router's refusals, and how to change that value.
var callerValueChecks = []callerValueCheck{
	{code: apicode.ActorSessionMismatch, check: "bearerSessionActor, which the late parts of the session and daemon rules run as the handler does",
		value: "the writer the body's actor member names", why: "a credential that proved one session writes as that session; the body names another",
		// The late part of a Legion daemon's rule, for a credential that holds no person, and of
		// callerOwnSession on a route the decoder does not read (gateCallerRuleLate); the handler
		// on every other mount.
		layer: func(mount callerMount, credential callerCredential) bool {
			switch rule := mount.rule(); rule.Kind {
			case callerLegionDaemon, callerRoleHolderDaemon:
				return !credential.person
			case callerOwnSession:
				return !mount.route.decoded()
			}
			return false
		},
		// With no actor named, the caller writes as the session its credential proved, which a
		// Legion daemon's late part then judges: a session that is no writer of the row is refused
		// there. A reply answers a delivery attempt only from the session it names
		// (answerCommentDelivery, answerMessageDelivery), so on a reply that is made the caller's.
		ruleAfter: true,
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			if strings.HasSuffix(v.mount.pattern, "/reply") || strings.HasSuffix(v.mount.pattern, "/replies") {
				v.answersAttempt(t, built)
			}
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) { delete(body, "actor") }), built.target)
		}},
	{code: apicode.NotAuthor, check: "the author check of an ask's, a comment's or a message's edit",
		value: "the object the path names", why: "only its author edits it, which the stored row says",
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			table := map[string]string{"asks": "asks", "comments": "comments", "messages": "messages"}[v.mount.segmentBefore("{id}")]
			v.exec(t, `update `+table+` set author = $2::jsonb where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), v.recorded(t, built))
			return v.send(t, built.send, built.target)
		}},
	{code: apicode.RetractionForbidden, check: "the retraction of a check result (results_retract.go)",
		value: "the result the path names", why: "only the session that recorded it, the claimant of its issue or a person retracts it, which the stored row says",
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			var recorder model.Actor
			if err := json.Unmarshal(v.recorded(t, built), &recorder); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			v.exec(t, `update check_results set session = $2 where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), recorder.ID)
			return v.send(t, built.send, built.target)
		}},
	{code: apicode.SearchRecordNotYours, check: "the opened hit of a search record (search_opened_hits.go)",
		value: "the search record the path names", why: "only the caller who searched writes its opened hits, which the stored record says",
		vary: func(t *testing.T, v callerVary) callerReply {
			search, hit := v.ownSearch(t)
			send := v.built.send.rekeyed()
			send.target = strings.Replace(v.mount.pattern, "{id}", search, 1)
			send.body, send.raw = map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1}, nil
			return v.send(t, send, v.built.target)
		}},
	{code: apicode.SettleNotPermitted, check: "settleNode (maySettle)",
		value: "the proposal the path names", why: "a caller who is not a person settles only a proposal whose stored author it proves",
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			kind, id, _ := strings.Cut(v.mount.pathValue(built.send.target, "{id}"), "/")
			v.exec(t, `update graph_nodes set made_by = $3::jsonb where kind = $1 and id = $2`, kind, id, v.recorded(t, built))
			return v.send(t, built.send, built.target)
		}},
	{code: apicode.ReaderWordsForbidden, check: "the read of a reader's recorded words (reader_words.go)",
		value: "the reader the query names", why: "a person reads their own words alone, and the query names another person",
		vary: func(t *testing.T, v callerVary) callerReply {
			var reader model.Actor
			if err := json.Unmarshal(v.recorded(t, v.built), &reader); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			return v.send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Set("reader", reader.ID) }), v.built.target)
		}},
	{code: apicode.IssueCreateScopeRequired, check: "the issue-create scope's project check (refuseIssueCreateWithoutScope)",
		value: "the body's project", why: "the rule admits a credential that holds issue-create, which creates issues in the one project it names alone",
		mounts: callerIssueCreateMounts,
		// The create moved to the credential's own project is sent past the near-copy check
		// (force): earlier creates made there hold the same title.
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			actor, _, err := v.w.served.optionalActor(v.kind.present(t, v.w, built.send.rekeyed(), built.target))
			switch {
			case err != nil:
				v.sent.unsent = fmt.Sprintf("its credential does not resolve: %v", err)
				return callerReply{}
			case actor.Credential == nil || len(actor.Credential.Projects) != 1:
				v.sent.unsent = "its credential names no one project to move the create to"
				return callerReply{}
			}
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				body["project"], body["force"] = actor.Credential.Projects[0], true
			}), built.target)
		}},
	{code: apicode.SessionScope, check: "gateV2Authorities, the sessions a /api/v2 body names (sessionAddressing)",
		value: "the session of each `agent` item of the body", why: "a broker token of one session writes the agent mark of that session alone, whatever scopes it holds",
		mounts: []string{"PATCH /api/v2/me/marks"}, layer: callerALayer,
		vary: func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			var session model.Actor
			if err := json.Unmarshal(v.recorded(t, built), &session); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				items, _ := body["items"].([]any)
				for _, item := range items {
					if mark, _ := item.(map[string]any); mark["kind"] == "agent" {
						mark["id"] = session.ID
					}
				}
			}), built.target)
		}},
	callerAuthority("GET /api/v2/projects", "the query's include=default_assignee, the person each project defaults to, which only a credential holding person reads",
		func(t *testing.T, v callerVary) callerReply {
			return v.send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Del("include") }), v.built.target)
		}),
	callerAuthority("GET /api/v2/agents/{session_id}/artifacts", "the query's slug left out: the list of a conversation's files, where naming one file reads it without person",
		func(t *testing.T, v callerVary) callerReply {
			return v.send(t, callerQueryEdited(v.built.send, func(query url.Values) { query.Set("slug", v.w.drive.values["fileSlug"]) }), v.built.target)
		}),
	callerAuthority("PATCH /api/v2/asks/{id}", "the body's asked_of, which hands the ask to a person (askAskedOfAuthority)",
		// The caller made the ask's author too, as only its author rewords it (rewordAsk).
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			v.exec(t, `update asks set author = $2::jsonb where id = $1::uuid`, v.mount.pathValue(built.send.target, "{id}"), v.recorded(t, built))
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				delete(body, "asked_of")
				body["question"] = "Which way does the tour go now?"
			}), built.target)
		}),
	callerAuthority("PATCH /api/v2/projects/{key}", "the body's default_assignee, or its proven_sessions set to false, which a person decides",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				delete(body, "default_assignee")
				delete(body, "proven_sessions")
			}), built.target)
		}),
	callerAuthority("PUT /api/v2/asks/{id}/state", "the body's state answered or declined, a person's answer (askAnsweredAuthority, askDeclinedAuthority)",
		func(t *testing.T, v callerVary) callerReply {
			built := v.fresh(t)
			return v.send(t, callerBodyEdited(t, built.send, func(body map[string]any) {
				clear(body)
				body["state"], body["reason"] = "resolved", "Settled on the issue."
			}), built.target)
		}),
	callerAuthority("PUT /api/v2/credential-requests/{id}/state", "the body's state: approved or denied, which needs person and approve, or dismissed, which needs person",
		// On the request's own record: a fresh build would answer the broker's one machine-login
		// lookup with a record of its own, which every caller after this one would then be sent.
		func(t *testing.T, v callerVary) callerReply {
			record := v.mount.pathValue(v.built.send.target, "{id}")
			v.w.tour.secrets.answer(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss", http.StatusOK, map[string]any{
				"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z",
			})
			return v.send(t, callerBodyEdited(t, v.built.send, func(body map[string]any) {
				clear(body)
				body["state"] = "dismissed"
			}), v.built.target)
		}),
}

// callerAuthority is the check of an authority rule of mount's route (gateV2Authorities), which
// refuses 403 OAUTH_SCOPE_REQUIRED a credential that lacks the scope value needs: a scope that one
// value of a request needs is a rule of the route's Authorities, not of its caller rule, which
// implies no scope on these routes.
func callerAuthority(mount, value string, vary func(t *testing.T, v callerVary) callerReply) callerValueCheck {
	return callerValueCheck{code: apicode.OAuthScopeRequired, check: "gateV2Authorities, an authority rule of the route", value: value,
		why: "the route's caller rule implies no scope; the scope is one this value of the request needs", mounts: []string{mount},
		layer: callerALayer, vary: vary}
}

// valueCheck is the check of callerValueChecks that gave reply on the mount.
func (mount callerMount) valueCheck(reply callerReply) (callerValueCheck, bool) {
	for _, check := range callerValueChecks {
		if reply.code == mount.codeName(check.code) && (check.mounts == nil || slices.Contains(check.mounts, mount.name())) {
			return check, true
		}
	}
	return callerValueCheck{}, false
}

// moved judges moved, what the request whose value check's vary changed was answered: a 2xx; or,
// where check.ruleAfter and the table says the rule refuses the varied request in its late part
// (callerRuleTable), the rule's own refusal, which the varied request sent again through the
// route's own chain must get with the handler not run. It answers that answer in words, or what it
// wants where it is neither.
func (v callerVary) moved(t *testing.T, check callerValueCheck, moved callerReply) (string, bool) {
	t.Helper()
	if moved.succeeded() {
		return "a 2xx", true
	}
	rule := v.mount.rule()
	code := rule.refusalCode()
	call, resolves := v.w.callOf(t, v.mount, v.kind, v.sent.send, v.sent.target)
	if !resolves || !check.ruleAfter || code.IsZero() {
		return "a 2xx", false
	}
	if admits, late := call.admission(v.w, v.mount); admits || !late {
		return "a 2xx", false
	}
	name := v.mount.codeName(code)
	wanted := "a 2xx or the caller rule's own 403 " + name + " from its late part, with the handler not run"
	if moved.status != http.StatusForbidden || moved.code != name {
		return wanted, false
	}
	reply, ran := v.w.probe(t, v.mount, v.kind.present(t, v.w, v.sent.send.rekeyed(), v.sent.target))
	if ran > 0 || reply.status != moved.status || reply.code != name {
		return fmt.Sprintf("%s, and through the route's own chain it was answered %s and ran the handler %d times", wanted, reply, ran), false
	}
	return "the caller rule's own 403 " + name + " from its late part", true
}

// callerHandlerCheck is a check a handler makes of the server's own state, not of a value of the
// request, which refuses a caller its route's rule admits and which the handler alone holds by
// decision: its code, the check by name, the mounts it gives the code on and why no rule holds it.
// admit sends the same caller the same request on a server whose state the check admits, which
// must answer it a 2xx.
type callerHandlerCheck struct {
	code       apicode.Code
	check, why string
	mounts     []string
	admit      func(t *testing.T, v callerVary) callerReply
}

// callerHandlerChecks is each decided check of the server's own state that the base refuses a
// caller with whose credential resolves, past the router's refusals.
var callerHandlerChecks = []callerHandlerCheck{
	{code: apicode.BrowserSignInRequired, check: "the handler's check of the deployment's sign-in (github_account.go)",
		why:    "the browser rule admits any person at a browser, and the handler alone reads whether the deployment's sign-in holds a verified principal for that browser",
		mounts: []string{"GET /api/v1/me/github-account", "DELETE /api/v1/me/github-account", "GET /api/v2/me/github-account", "DELETE /api/v2/me/github-account"},
		admit: func(t *testing.T, v callerVary) callerReply {
			var person model.Actor
			if err := json.Unmarshal(v.recorded(t, v.built), &person); err != nil {
				t.Fatalf("read the caller's recorded actor: %v", err)
			}
			signIn := v.w.served.deps.Identity
			v.w.served.deps.Identity = callerVerified{PrincipalIdentity: signIn.(identity.PrincipalIdentity), login: person.ID}
			defer func() { v.w.served.deps.Identity = signIn }()
			return v.send(t, v.built.send.rekeyed(), v.built.target)
		}},
}

// handlerCheck is the check of callerHandlerChecks that gave reply on the mount.
func (mount callerMount) handlerCheck(reply callerReply) (callerHandlerCheck, bool) {
	for _, check := range callerHandlerChecks {
		if reply.code == mount.codeName(check.code) && slices.Contains(check.mounts, mount.name()) {
			return check, true
		}
	}
	return callerHandlerCheck{}, false
}

// succeeded is whether the reply is a 2xx.
func (reply callerReply) succeeded() bool {
	return reply.status >= http.StatusOK && reply.status < http.StatusMultipleChoices
}

// callerVary is one refused send that a value check's vary or a handler check's admit sends again:
// the world, the mount, the kind of caller and the request it was refused, and the request send
// last sent in its place (callerSent).
type callerVary struct {
	w     *callerWorld
	mount callerMount
	kind  capturedCaller
	built callerBuilt
	sent  *callerSent
}

// callerSent is the request a vary sent, without its credential, or, where it sent none, unsent:
// why the value could not be changed to one the check admits.
type callerSent struct {
	send   callerSend
	target callerTarget
	unsent string
}

// callerVaryBuilds is the valid request of every mount (callerRequests), which a vary builds again
// on a target of its own.
var callerVaryBuilds struct {
	once     sync.Once
	requests map[string]callerRequest
}

// fresh is the mount's request built again on its world: on a target of its own for a write, so
// what the changed request does is seen by no caller after it.
func (v callerVary) fresh(t *testing.T) callerBuilt {
	t.Helper()
	callerVaryBuilds.once.Do(func() { callerVaryBuilds.requests = callerRequests(t, callerMounts(t)) })
	return callerVaryBuilds.requests[v.mount.name()](t, v.w, v.mount)(t)
}

// send sends send to the world's server as the kind of caller, keeps it as the one sent, and
// answers what it answered.
func (v callerVary) send(t *testing.T, send callerSend, target callerTarget) callerReply {
	t.Helper()
	*v.sent = callerSent{send: send, target: target}
	return v.w.send(t, v.mount, v.kind.present(t, v.w, send.rekeyed(), target))
}

// answersAttempt makes the caller's session the one delivery attempt 1 of the comment or the
// message built's path names was sent to, as its reply is answered only from that session.
func (v callerVary) answersAttempt(t *testing.T, built callerBuilt) {
	t.Helper()
	var session model.Actor
	if err := json.Unmarshal(v.recorded(t, built), &session); err != nil {
		t.Fatalf("read the caller's recorded actor: %v", err)
	}
	deliveries := map[string][2]string{"comments": {"comment_deliveries", "comment_id"}, "messages": {"message_deliveries", "message_id"}}[v.mount.segmentBefore("{id}")]
	v.exec(t, `update `+deliveries[0]+` set session_id = $2 where `+deliveries[1]+` = $1::uuid and attempt = 1`, v.mount.pathValue(built.send.target, "{id}"), session.ID)
}

// recorded is the actor a write of the caller records, as JSON: the actor its credential resolves
// to on built's request, with no credential (model.Actor.Recorded).
func (v callerVary) recorded(t *testing.T, built callerBuilt) []byte {
	t.Helper()
	actor, _, err := v.w.served.optionalActor(v.kind.present(t, v.w, built.send.rekeyed(), built.target))
	if err != nil {
		t.Fatalf("resolve %s: %v", v.kind.id, err)
	}
	encoded, err := json.Marshal(actor.Recorded())
	if err != nil {
		t.Fatalf("encode %s's actor: %v", v.kind.id, err)
	}
	return encoded
}

// exec runs statement on the world's database, which must change exactly one row.
func (v callerVary) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	changed, err := v.w.database.Pool.Exec(context.Background(), statement, args...)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("change the value (%s %v): %d rows, %v", statement, args, changed.RowsAffected(), err)
	}
}

// ownSearch is a search of the caller's own, made through the world's server, its record's id and
// its first hit. An issue the search finds is made first in a project of the tour's and in the
// other project, which a restricted member sees alone, the second past the near-copy check of the
// ones before it (force). A search that hit nothing answers a hit no rank holds, which the route
// refuses, so the vary that sent it fails.
func (v callerVary) ownSearch(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	v.w.tour.issue(t)
	created := dispatchRequest(t, v.w.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": callerOtherProject, "title": "A toured issue", "spec": "# Spec\n\nA passage the tour reads.", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue of %s: status=%d body=%s", callerOtherProject, created.Code, cutBody(created.Body.String()))
	}
	awaitSettled(t, v.w.database, decodeBody[tourIssue](t, created).Document)
	response := httptest.NewRecorder()
	v.w.handler.ServeHTTP(response, v.kind.present(t, v.w, callerSend{method: http.MethodGet, target: "/api/v2/search-results?q=toured+issue"}, v.built.target))
	if response.Code != http.StatusOK {
		t.Fatalf("search as %s: status=%d body=%s", v.kind.id, response.Code, cutBody(response.Body.String()))
	}
	answer := decodeBody[searchResultsV2](t, response)
	awaitBackgroundWrites(t, v.w.served)
	if len(answer.Items) == 0 {
		return answer.SearchID, displaymodel.SearchResult{Kind: "issue", ID: "NONE-1"}
	}
	return answer.SearchID, answer.Items[0]
}

// segmentBefore is the literal segment of the mount's pattern just before wildcard.
func (mount callerMount) segmentBefore(wildcard string) string {
	segments := strings.Split(mount.pattern, "/")
	if at := slices.Index(segments, wildcard); at > 0 {
		return segments[at-1]
	}
	return ""
}

// pathValue is the value target holds at wildcard of the mount's pattern, such as {id}, unescaped.
func (mount callerMount) pathValue(target, wildcard string) string {
	return mount.pathValues(target)[strings.Trim(wildcard, "{}")]
}

// pathValues is each wildcard of the mount's pattern by its name with the value target holds
// there, unescaped, as the mux sets them: a {name...} wildcard holds the rest of the path.
func (mount callerMount) pathValues(target string) map[string]string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	named := map[string]string{}
	for at, segment := range strings.Split(mount.pattern, "/") {
		name, wildcard := strings.CutPrefix(segment, "{")
		if !wildcard || at >= len(values) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		value := values[at]
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			name, value = rest, strings.Join(values[at:], "/")
		}
		if unescaped, err := url.PathUnescape(value); err == nil {
			named[name] = unescaped
		}
	}
	return named
}

// callerBodyEdited is send with its JSON body decoded, edited and sent as JSON.
func callerBodyEdited(t *testing.T, send callerSend, edit func(body map[string]any)) callerSend {
	t.Helper()
	encoded := send.raw
	if encoded == nil {
		var err error
		if encoded, err = json.Marshal(send.body); err != nil {
			t.Fatalf("encode the body of %s %s: %v", send.method, send.target, err)
		}
	}
	body := map[string]any{}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("the body of %s %s is no JSON object: %v", send.method, send.target, err)
	}
	edit(body)
	send.body, send.raw, send.contentType = body, nil, ""
	return send
}

// callerQueryEdited is send with its query edited.
func callerQueryEdited(send callerSend, edit func(query url.Values)) callerSend {
	path, raw, _ := strings.Cut(send.target, "?")
	query, _ := url.ParseQuery(raw)
	edit(query)
	send.target = path
	if encoded := query.Encode(); encoded != "" {
		send.target += "?" + encoded
	}
	return send
}

// callerVerified is a world's sign-in with a verified principal for login's browser too, as an
// issuer's sign-in would give that person.
type callerVerified struct {
	identity.PrincipalIdentity
	login string
}

func (i callerVerified) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	if email == i.login {
		return auth.Principal{Issuer: callerPrincipal.Issuer, Subject: "callers-subject-" + email}, true, nil
	}
	return i.PrincipalIdentity.Principal(r, email)
}

// callerJudge holds the base's answer want, or the one a decision gave in its place, to kind on
// the mount. A 401, a 403 or a 409 LOGIN_CHANGED that is a refusal of the router's
// (callerMount.routerRefusal) is sent again through the mount's own chain, its handler replaced by
// a counter (probe): no handler may run, and the chain answers want (pass (b)); where the router
// gives that refusal before any layer reads the request, the request is sent again with each of its
// query, its body and its path ids spoiled (callerSpoils), and each is answered want's status and
// code and runs no handler (pass (c)). Any other 401 or 403 must be a check of a request value that
// callerValueChecks names: where a layer of the router makes it (callerValueCheck.layer), the
// request sent again through the route's own chain gets want with the handler not run; and the
// same caller sent the request with that value changed (callerValueCheck.vary) passes, 2xx, or is
// refused by the rule's late part as callerVary.moved allows. Or it must be a check of the
// server's own state that callerHandlerChecks names, which the same caller passes, 2xx, on a server
// whose state it admits (callerHandlerCheck.admit). For every send whose credential resolves, the
// head's rule must admit and refuse the caller as callerRuleTable states (pass (d)).
func callerJudge(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply) {
	t.Helper()
	rule := mount.rule()
	where := callerAnswer{Method: mount.method, Pattern: mount.pattern, Caller: kind.id,
		Hooks: callerSetting(w.server.hooks), IssueCreateScope: w.server.issueCreateScopeSetting()}.where()
	credential := w.credentialOf(t, mount, kind, built)
	if credential.resolves {
		stated, head := callerAdmission(credential.admits, credential.late), callerAdmission(credential.ruleAdmits, credential.ruleLate)
		switch _, inTable := callerRuleTable[rule.Kind]; {
		case !inTable:
			run.fail(passRuleTable, "%s: callerRuleTable states no rule of the kind %s", where, rule.Kind)
		case credential.unasked != nil:
			run.fail(passRuleTable, "%s: the head's %s rule could not be asked: %v", where, rule.Kind, credential.unasked)
		case stated != head:
			run.fail(passRuleTable, "%s: callerRuleTable says the %s rule %s, and the head's rule %s", where, rule.Kind, stated, head)
		default:
			run.count(passRuleTable, rule.Kind.String()+" "+stated)
		}
	}
	refused := want.status == http.StatusUnauthorized || want.status == http.StatusForbidden ||
		want.status == http.StatusConflict && want.code == mount.codeName(apicode.LoginChanged)
	if !refused {
		run.count(passGate, "no refusal of a caller, not judged")
		return
	}
	refusal, early := mount.routerRefusal(want, credential)
	if refusal == "" {
		vary := callerVary{w: w, mount: mount, kind: kind, built: built, sent: &callerSent{}}
		if check, listed := mount.valueCheck(want); listed {
			maker := "a handler's"
			if check.layer != nil && check.layer(mount, credential) {
				maker = "a router layer's"
				if reply, ran := w.probe(t, mount, kind.present(t, w, built.send.rekeyed(), built.target)); ran > 0 || reply != want {
					run.fail(passGate, "%s: the base answered %s, which %s gives in a layer of the router, and the route's own chain answered %s and ran the handler %d times",
						where, want, check.check, reply, ran)
					return
				}
			}
			moved := check.vary(t, vary)
			if vary.sent.unsent != "" {
				run.fail(passGate, "%s: the base answered %s, which %s gives for %s, and its value cannot be changed to one it admits: %s",
					where, want, check.check, check.value, vary.sent.unsent)
				return
			}
			answer, moves := vary.moved(t, check, moved)
			if !moves {
				run.fail(passGate, "%s: the base answered %s, which %s gives for %s, and sent with that value changed to one it admits it is answered %s, want %s",
					where, want, check.check, check.value, moved, answer)
				return
			}
			run.count(passGate, maker+" check of a request value, answered "+answer+" once its value changes, "+check.check)
			return
		}
		if check, listed := mount.handlerCheck(want); listed {
			if admitted := check.admit(t, vary); !admitted.succeeded() {
				run.fail(passGate, "%s: the base answered %s, which %s gives, and on a server whose state it admits it is answered %s, want a 2xx",
					where, want, check.check, admitted)
				return
			}
			run.count(passGate, "a decided check of the server's own state, answered a 2xx once that state admits the caller, "+check.check)
			return
		}
		whose := "whose credential resolves"
		if !credential.resolves {
			whose = "whose credential does not resolve"
		}
		run.fail(passGate, "%s: the base answered %s to a caller %s, which is neither a refusal of the router's "+
			"(the limited-token gate, the login and sign-in checks of a write, the route's caller rule %s, the project check, the sight gate), "+
			"nor a check that callerValueChecks or callerHandlerChecks names, nor a decided difference", where, want, whose, rule.Kind)
		return
	}
	reply, ran := w.probe(t, mount, kind.present(t, w, built.send.rekeyed(), built.target))
	switch {
	case ran > 0:
		run.fail(passGate, "%s: the base answered %s, %s, and the handler ran %d times through the route's own chain", where, want, refusal, ran)
	case reply != want:
		run.fail(passGate, "%s: the base answered %s, %s, and the route's own chain answered %s", where, want, refusal, reply)
	}
	run.count(passGate, "refused by "+refusal)
	if !early {
		return
	}
	for _, spoil := range callerSpoils {
		spoiled := spoil.spoil(mount, built.send.rekeyed())
		answer, ran := w.probe(t, mount, kind.present(t, w, spoiled, built.target))
		if ran > 0 || answer.status != want.status || answer.code != want.code {
			run.fail(passMalformed, "%s with %s (%s %s): answered %s and ran its handler %d times, want %s, %s",
				where, spoil.name, spoiled.method, spoiled.target, answer, ran, want, refusal)
		}
		run.count(passMalformed, spoil.name+", "+rule.Kind.String())
	}
}

// callerSpoils are the three ways pass (c) spoils a request: a query that no route reads, a body
// that is no JSON, and path ids that name nothing. Each is refused 400 or 404 by the first layer
// that reads it, so a caller the router refused is answered that refusal only where no such layer
// ran first.
var callerSpoils = []struct {
	name  string
	spoil func(mount callerMount, send callerSend) callerSend
}{
	{name: "a query that does not decode", spoil: func(_ callerMount, send callerSend) callerSend {
		path, query, _ := strings.Cut(send.target, "?")
		send.target = path + "?" + callerMalformedQuery
		if query != "" {
			send.target += "&" + query
		}
		return send
	}},
	{name: "a body that is no JSON", spoil: func(_ callerMount, send callerSend) callerSend {
		send.body, send.raw, send.contentType = nil, []byte(callerMalformedBody), "application/json"
		return send
	}},
	{name: "path ids that name nothing", spoil: func(mount callerMount, send callerSend) callerSend {
		send.target = mount.spoiledPath(send.target)
		return send
	}},
}

// callerMalformedQuery spoils a request's query twice: an as_of that does not decode, which the
// as_of gate refuses, and a key no route declares, which the decoder refuses.
const callerMalformedQuery = asOfParameter + "=%zz&zz_undeclared=1"

// callerMalformedBody is a JSON body cut short, which every decoder refuses.
const callerMalformedBody = `{"zz`

// callerSpoiledID is the value spoiledPath writes in place of each path id, which names nothing.
const callerSpoiledID = "zz-spoiled-0"

// spoiledPath is target with the value of each wildcard of the mount's pattern replaced by
// callerSpoiledID, but {session_id}: the rule of the caller's own session and the follower rule
// read that one as it was sent, before anything looks it up, so it decides their refusal.
func (mount callerMount) spoiledPath(target string) string {
	path, query, queried := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
		if at >= len(values) || !strings.HasPrefix(segment, "{") || segment == "{session_id}" {
			continue
		}
		if strings.HasSuffix(segment, "...}") {
			values = append(values[:at], callerSpoiledID)
			break
		}
		values[at] = callerSpoiledID
	}
	spoiled := strings.Join(values, "/")
	if queried {
		spoiled += "?" + query
	}
	return spoiled
}

// probe sends request through the mount's own chain on the world's server, as register builds it,
// with the handler, or the socket's upgrade, replaced by a counter that answers 204 and writes
// nothing, as read_only_token_test.go replaces a row's handler, on a mux of its own so the path's
// values reach every layer; it answers what the chain answered and how often the counter ran. Each
// socket's chain is the one register mounts it through (liveSocketHandler, documentSocketHandler),
// answered without an upgrade: no caller its rule refuses reaches the upgrade.
func (w *callerWorld) probe(t *testing.T, mount callerMount, request *http.Request) (callerReply, int) {
	t.Helper()
	ran := 0
	counter := func(rw http.ResponseWriter, _ *http.Request) {
		ran++
		rw.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	switch {
	case !mount.socket:
		route := mount.route
		route.Handler = counter
		mux.HandleFunc(mount.name(), w.served.routeHandler(route))
	case mount.pattern == liveSocketPattern:
		mux.Handle(mount.name(), w.served.liveSocketHandler(counter))
	default:
		mux.Handle(mount.name(), w.served.documentSocketHandler(callerProbedDocuments{documentSocket: w.deps.Docs.(documentSocket), serve: counter}))
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return callerReplyOf(response.Code, response.Header(), response.Body), ran
}

// callerProbedDocuments is the world's document service with its upgrade replaced by serve, and
// its refusals its own.
type callerProbedDocuments struct {
	documentSocket
	serve http.HandlerFunc
}

func (d callerProbedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.serve(w, r) }

func (d callerProbedDocuments) ServeSignedIn(w http.ResponseWriter, r *http.Request, _ string) {
	d.serve(w, r)
}
