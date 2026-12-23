package api

// route_callers_db_test.go is the part of TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit that
// reads each route's caller rule (route_callers.go), which the base's routes do not declare: the
// rows of the base's table a decision changes (callerDecided), and passes (b), (c) and (d). Pass
// (b) holds every 401 and 403 the base gives a caller, and its 409 LOGIN_CHANGED: each is either a
// refusal the router makes before the handler (a credential that does not resolve, the
// limited-token gate, the login and sign-in checks of a write, the route's caller rule, the project
// check and the sight gate, holdToSight), which keeps the caller from the handler and answers as
// the base did; or a check of one value of the request that callerValueChecks names, which keeps
// the caller from the handler where a layer of the router makes it, and which admits the same
// caller once that value changes, or refuses it in the rule's late part with the handler not run;
// or a check the handler makes of the server's own state that callerHandlerChecks names, which
// admits the caller once that state does; or the test fails. Those checks, and the varied requests
// that hold them, are route_callers_vary_test.go's. Pass (b) reads whether the rule admits a
// caller, and where it refuses it, off the test's own table of rules (callerRuleTable), never the
// head's rule. Pass (c) holds each refusal the router makes before any layer reads the request to
// that refusal, its headers among them, whatever the request's query, body and path ids. Pass (d)
// holds the head's rule to that table on every send whose credential resolves.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
// decided it: the caller gate answers a caller its rule refuses before the sight gate (holdToSight)
// and before E1's missing answer to an ask its caller does not see (withinSeenTarget); a Legion
// daemon's rule refuses a credential that holds person before the project check; and three /api/v1
// writes answer a request with no credential the rule's 401 whether or not it carries an
// Idempotency-Key; and the router's refusal of a keyed write names no key. The base's handlers
// already refuse a request with no credential on every test hook, so the decided 401 there changes
// no row.
const (
	decisionBeforeSight = "decided difference at point 4 of dispatch://INFRA-7328/comment/1ab99368-fa98-42ea-a453-4dfe23f33cbc: " +
		"the caller gate answers a member before the sight gate"
	decisionDaemonPerson = "decided difference at dispatch://INFRA-7328/comment/34617589-2345-432c-9cc5-f5ea40a93c36: " +
		"a Legion daemon's rule refuses a credential that holds person before the project check"
	decisionUnkeyed = "decided difference at dispatch://INFRA-7328/comment/9c6bc8d8-141c-4c4c-98ac-8d83f33fb022: " +
		"a request with no credential gets the rule's 401 whether or not it carries an Idempotency-Key"
	decisionKeyUnnamed = "decided difference at dispatch://INFRA-7328/comment/0a781c73-b398-4c8a-aac7-f7e1500fd7e7: " +
		"the router's refusal of a keyed write names no key and stores nothing under it"
)

// callerDecided is the decided difference that changes the base's answer want for kind on mount,
// and the answer the head gives under it, read off the base's answers alone but for the last,
// which reads got, the head's answer:
//
//   - The restricted member and the full member who does not see the row, where the base answered
//     the sight gate's 404 or 403 RESTRICTED_MEMBER, on a mount whose rule refuses a person at a
//     browser with its own code before the sight gate: the base's answer there to alice's own
//     browser, which sees every row, and which the base refused with the rule's own code.
//
//   - Any caller the base answered 404 on a mount the hidden-target check holds, which the base
//     refused with the rule's own code in the world whose projects are public, where it sees the
//     ask: that refusal, which the head gives whether the ask is hidden or missing.
//
//   - A personal token that holds person, where the base answered 404, on a Legion daemon's mount,
//     whose rule refuses a credential that holds person with its own code before the project
//     check: again the base's answer to alice's browser.
//
//   - A request with no credential and no Idempotency-Key, where the base answered otherwise than
//     the same request with one, which it answered 401: that 401.
//
//   - An answer of the base's that named the request's key back, where the head's answer is the
//     same but names none: a refusal the router now makes in front of the keyed layer, which
//     callerJudge holds to the router.
//
// The decided answer of each class but the last is the rule's own refusal as the base gave it,
// never the head's answer, with the row's own headers and no key named back (callerReply.refusedAs);
// the last is the base's own answer with no key named back.
func callerDecided(mount callerMount, kind capturedCaller, want callerAnswer, got callerReply, base, public func(string) (callerAnswer, bool)) (string, callerReply, bool) {
	rule := mount.rule()
	switch kind.id {
	case "restricted", "outsider":
		sight := want.Status == http.StatusNotFound ||
			want.Status == http.StatusForbidden && want.Code == mount.codeName(apicode.RestrictedMember)
		if browser, refused := mount.refusesAlicesBrowser(base); sight && refused {
			return decisionBeforeSight, want.reply().refusedAs(browser), true
		}
	case "personal-person", "personal-person-approve":
		daemon := rule.Kind == callerLegionDaemon || rule.Kind == callerRoleHolderDaemon
		if browser, refused := mount.refusesAlicesBrowser(base); daemon && want.Status == http.StatusNotFound && refused {
			return decisionDaemonPerson, want.reply().refusedAs(browser), true
		}
	case "none-unkeyed":
		if keyed, ok := base("none"); ok && keyed.Status == http.StatusUnauthorized && keyed.reply() != want.reply() {
			return decisionUnkeyed, want.reply().refusedAs(keyed.reply()), true
		}
	}
	if code := rule.refusalCode(); want.Status == http.StatusNotFound && want.Projects == "" && !code.IsZero() && new(server).heldByTheHiddenTargetCheck(mount.route) {
		if seen, ok := public(kind.id); ok && seen.Status == http.StatusForbidden && seen.Code == mount.codeName(code) {
			return decisionBeforeSight, want.reply().refusedAs(seen.reply()), true
		}
	}
	if expected := want.reply(); expected.namesKey && expected.status >= http.StatusBadRequest {
		expected.namesKey = false
		if got == expected {
			return decisionKeyUnnamed, expected, true
		}
	}
	return "", callerReply{}, false
}

// refusedAs is the row's own answer reply with refusal, a refusal the router makes, in its place:
// refusal's status and code, every header reply's own, and no key named back, since the router
// refuses in front of the keyed layer (decisionKeyUnnamed).
func (reply callerReply) refusedAs(refusal callerReply) callerReply {
	reply.status, reply.code, reply.namesKey = refusal.status, refusal.code, false
	return reply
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
// in which part it refuses it, as the test's own table of rules states (admission, callerRuleTable)
// and as the head's rule answers (ruleAdmission, callerRuleAdmits), which pass (d) holds to the
// table, or why the head's rule could not be asked (unasked); and whether the hidden-target check
// marks the ask the path names as one the caller does not see (callerCall.hidden).
type callerCredential struct {
	resolves, person, hidden bool
	// session is whether the credential proves a session, which the scope part of a rule whose
	// alternative is the controller rule passes for its controller gate to judge
	// (gateControllerRule).
	session                  bool
	admission, ruleAdmission callerAdmission
	unasked                  error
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
	credential := callerCredential{resolves: true, person: call.holds(model.ScopePerson), hidden: call.hidden, session: provesControllerSession(call.actor)}
	credential.admission = call.admission(w, mount)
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
	credential.ruleAdmission = callerExpect(w.served.callerRuleAdmits(route, asked, call.actor, call.human))
	return credential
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
// check has answered where the rule says so (callerCredential.admission); and the project check's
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
	case reply.status == http.StatusForbidden && reply.code == mount.codeName(apicode.ApproveOnlyToken) && mount.route.ApproveOnly:
		// A route the approve list names admits an approve-only token past the limited-token gate,
		// and refuses it on the state its body asks for or the kind of the ask its path names,
		// which the approve-only gates behind the decoder and the id resolver read
		// (gateApproveOnlyStates, gateApproveOnlyAskAnswer).
		return "the approve-only gate of a state or an ask's kind, 403 " + reply.code, false
	case reply.status == http.StatusForbidden && slices.ContainsFunc(limitedTokenRefusals, func(code apicode.Code) bool { return reply.code == mount.codeName(code) }):
		return "the limited-token gate, 403 " + reply.code, true
	}
	if refusal, own := mount.refusedByRule(reply, credential); refusal != "" {
		return refusal, !own || credential.admission != callerRefusesLate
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
// credential rule answers so a credential it does not admit (refuseDocumentSocketCredential); with 403
// OAUTH_SCOPE_REQUIRED under the challenge of a scope the rule needs; on a route of the caller's own
// session, with 403 SESSION_SCOPE; and with its own code to a caller it does not admit, as the
// test's table of rules states (callerCredential.admission). Where the rule admits the caller, the
// same code is a handler's check of a value it reads, not the rule's.
func (mount callerMount) refusedByRule(reply callerReply, credential callerCredential) (string, bool) {
	rule := mount.rule()
	switch {
	case reply.status == http.StatusUnauthorized && mount.socket && mount.pattern == documentSocketPath.Pattern() && credential.admission != callerAdmits:
		return "the caller rule, 401", false
	case reply.status != http.StatusForbidden:
		return "", false
	}
	if code := rule.refusalCode(); !code.IsZero() && reply.code == mount.codeName(code) {
		if credential.admission == callerAdmits {
			return "", false
		}
		return "the caller rule, its own 403 " + reply.code, true
	}
	switch {
	case reply.code == mount.codeName(apicode.OAuthScopeRequired) && rule.alternative() == controllerRule && credential.session:
		// The controller gate refuses a credential that proves a session and is no controller of
		// the project the route writes, once the project check has named it (gateControllerRule).
		return "the caller rule's controller gate, 403 " + reply.code + " of a scope it needs", true
	case reply.code == mount.codeName(apicode.OAuthScopeRequired):
		for _, scope := range rule.scopes() {
			if reply.challenge == insufficientScopeChallenge(scope) {
				return "the caller rule, 403 " + reply.code + " of a scope it needs", false
			}
		}
	case reply.code == mount.codeName(apicode.SessionScope) && rule.Kind == callerOwnSession:
		return "the caller rule, 403 " + reply.code, false
	}
	if reply.code == mount.codeName(apicode.OAuthScopeRequired) && rule.Kind == callerPersonalCredential &&
		reply.challenge == insufficientScopeChallenge(model.ScopePerson) && credential.admission != callerAdmits {
		// The rule's late part refuses a credential a grant names that holds no person (refuseRunGrant).
		return "the caller rule, 403 " + reply.code + " of the person scope its late part needs", true
	}
	return "", false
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

// callerJudge holds the base's answer want, or the one a decision gave in its place, to kind on the
// mount. A 401, a 403 or a 409 LOGIN_CHANGED that is a refusal of the router's
// (callerMount.routerRefusal) is sent again through the mount's own chain, its handler replaced by
// a counter (probe): no handler may run, and the chain answers want (pass (b)); where the router
// gives that refusal before any layer reads the request, the request is sent again with each of its
// query, its body and its path ids spoiled (callerSpoils), and each is answered want, its headers
// among them, and runs no handler (pass (c)): path ids that name nothing answer as the ids of a row
// the caller may not see. Any other 401 or 403 must be a check of a request value that
// callerValueChecks names: where a layer of the router makes it (callerValueCheck.layer), the
// request sent again through the route's own chain gets want with the handler not run; and the same
// caller sent the request with that value changed (callerValueCheck.vary) passes, 2xx, or is
// refused by the rule's late part as callerVary.moved allows. Or it must be a check of the server's
// own state that callerHandlerChecks names, which the same caller passes, 2xx, on a server whose
// state it admits (callerHandlerCheck.admit). Every refusal of a keyed write that the chain gives
// with the handler not run, a refusal of the router's, is keyless, the valid request's, its
// probe's and each spoiled and varied request's alike, and a base answer that named the key may
// name none only there (pass (b), decisionKeyUnnamed). Each check that sends the request through
// the chain reads one probe of it.
// For every send whose credential resolves, the head's rule must admit and refuse the caller as
// callerRuleTable states (pass (d)).
func callerJudge(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply) {
	t.Helper()
	rule := mount.rule()
	row := callerAnswer{Method: mount.method, Pattern: mount.pattern, Caller: kind.id,
		Hooks: callerSetting(w.server.hooks), IssueCreateScope: w.server.issueCreateScopeSetting(), Projects: w.server.projectsSetting()}
	where := row.where()
	// probed is the answer of the mount's own chain, its handler replaced by a counter, to the
	// request sent again under a key of its own, how often the handler ran and the key it sent; it
	// is sent once, for the first check that asks.
	var probed struct {
		sent  bool
		reply callerReply
		ran   int
		key   string
	}
	probe := func() (callerReply, int, string) {
		if !probed.sent {
			request := kind.present(t, w, built.send.rekeyed(), built.target)
			probed.sent, probed.key = true, request.Header.Get(contracts.IdempotencyKeyHeader)
			probed.reply, probed.ran = w.probe(t, mount, request)
		}
		return probed.reply, probed.ran, probed.key
	}
	if keyedMethod(mount.route) && want.status >= http.StatusBadRequest {
		// A refusal the router makes, which the mount's own chain gives with the handler not run,
		// is keyless, and only such a refusal may name no key where the base's named it
		// (decisionKeyUnnamed). A caller that sends no key (none-unkeyed) has no key to judge.
		reply, ran, key := probe()
		base, _ := run.baseOf(row)(kind.id)
		switch {
		case key == "":
		case ran == 0:
			if !w.keyless(t, want, built.sentKey) || !w.keyless(t, reply, key) {
				run.fail(passGate, "%s: the router refuses it, %s, and its refusal through the route's own chain, %s, names a key or leaves a row under the key its request sent",
					where, want, reply)
			} else {
				run.count(passGate, "a refusal of the router's of a keyed write, naming no key and leaving no row, "+rule.Kind.String())
			}
		case base.NamesKey && !want.namesKey:
			run.fail(passGate, "%s: the base answered %s and the head %s, naming no key, which only a refusal of the router's does; the route's own chain ran the handler %d times",
				where, base.reply(), want, ran)
		}
	}
	credential := w.credentialOf(t, mount, kind, built)
	if credential.resolves {
		switch _, inTable := callerRuleTable[rule.Kind]; {
		case !inTable:
			run.fail(passRuleTable, "%s: callerRuleTable states no rule of the kind %s", where, rule.Kind)
		case credential.unasked != nil:
			run.fail(passRuleTable, "%s: the head's %s rule could not be asked: %v", where, rule.Kind, credential.unasked)
		case credential.admission != credential.ruleAdmission:
			run.fail(passRuleTable, "%s: callerRuleTable says the %s rule %s, and the head's rule %s", where, rule.Kind, credential.admission, credential.ruleAdmission)
		default:
			run.count(passRuleTable, rule.Kind.String()+" "+credential.admission.String())
		}
	}
	if credential.hidden && credential.admission != callerAdmits && strings.Contains(mount.pattern, "{id}") {
		// A caller its rule refuses learns nothing of an ask it does not see: the same request for
		// an ask nobody holds is answered alike, as decisionBeforeSight decides.
		id := mount.pathValue(built.send.target, "{id}")
		missing := built.send.rekeyed()
		missing.target = strings.Replace(missing.target, id, uuid.NewString(), 1)
		request := kind.present(t, w, missing, built.target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		switch reply := w.send(t, mount, request); {
		case reply != want:
			run.fail(passGate, "%s: on an ask the caller does not see it was answered %s, and on one nobody holds (%s) %s", where, want, missing.target, reply)
		case keyedMethod(mount.route) && !w.keyless(t, reply, key):
			run.fail(passGate, "%s: on an ask nobody holds (%s) it was answered %s and left a row under the key its request sent", where, missing.target, reply)
		default:
			run.count(passGate, "a hidden ask answered as a missing one, "+rule.Kind.String())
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
			if credential.hidden && !w.server.public && !mount.hook {
				// A caller that does not see the ask its path names gets E1's missing ask once the
				// value is admitted, so only an ask it sees holds the varied value to the handler: the
				// world whose projects are public, which is sent every mount but the test hooks and
				// where the caller sees the ask, varies it.
				run.count(passGate, "a check of a request value, varied where the caller sees the ask its path names")
				return
			}
			if check.unvaried != nil {
				if why := check.unvaried(t, vary); why != "" {
					run.count(passGate, "a check of a request value, not varied: "+why)
					return
				}
			}
			maker := "a handler's"
			if check.layer != nil && check.layer(mount, credential) {
				maker = "a router layer's"
				if reply, ran, _ := probe(); ran > 0 || reply != want {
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
	reply, ran, _ := probe()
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
		spoiled, applies := spoil.spoil(mount, built.send.rekeyed())
		if !applies {
			continue
		}
		request := kind.present(t, w, spoiled, built.target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		answer, ran := w.probe(t, mount, request)
		switch {
		case ran > 0 || answer != want:
			run.fail(passMalformed, "%s with %s (%s %s): answered %s and ran its handler %d times, want %s, %s",
				where, spoil.name, spoiled.method, spoiled.target, answer, ran, want, refusal)
		case keyedMethod(mount.route) && !w.keyless(t, answer, key):
			run.fail(passMalformed, "%s with %s (%s %s): answered %s and left a row under the key its request sent", where, spoil.name, spoiled.method, spoiled.target, answer)
		}
		run.count(passMalformed, spoil.name+", "+rule.Kind.String())
	}
}

// callerSpoils are the three ways pass (c) spoils a request: a query that no route reads, a body
// that is no JSON, and path ids that name nothing. Each is refused 400 or 404 by the first layer
// that reads it, so a caller the router refused is answered that refusal only where no such layer
// ran first. A spoil answers false where the mount leaves it nothing to change: a path with no id
// spoiledPath may replace.
var callerSpoils = []struct {
	name  string
	spoil func(mount callerMount, send callerSend) (callerSend, bool)
}{
	{name: "a query that does not decode", spoil: func(_ callerMount, send callerSend) (callerSend, bool) {
		path, query, _ := strings.Cut(send.target, "?")
		send.target = path + "?" + callerMalformedQuery
		if query != "" {
			send.target += "&" + query
		}
		return send, true
	}},
	{name: "a body that is no JSON", spoil: func(_ callerMount, send callerSend) (callerSend, bool) {
		send.body, send.raw, send.contentType = nil, []byte(callerMalformedBody), "application/json"
		return send, true
	}},
	{name: "path ids that name nothing", spoil: func(mount callerMount, send callerSend) (callerSend, bool) {
		spoiled := mount.spoiledPath(send.target)
		if spoiled == send.target {
			return send, false
		}
		send.target = spoiled
		return send, true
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
// callerSpoiledID, but the {session_id} of a rule that reads it as it was sent, before anything
// looks it up, so that it decides the refusal: the caller's own session, the follower and the
// subscription's removal (callerKindFacts.ownSession, callerKindFacts.path).
func (mount callerMount) spoiledPath(target string) string {
	facts := mount.rule().Kind.facts()
	decides := facts.ownSession || facts.path == "session_id"
	path, query, queried := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
		if at >= len(values) || !strings.HasPrefix(segment, "{") || decides && segment == "{session_id}" {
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
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return callerReplyOf(t, sent, response.Code, response.Result().Header, response.Body, key), ran
}

// keyless says whether reply, a refusal of the router's to a keyed write that sent the
// Idempotency-Key key, was made in front of the keyed layer: it carries no Idempotency-Key and
// leaves no row under key, so a repeat under the key is judged again. A request that sent no key
// leaves no row.
func (w *callerWorld) keyless(t *testing.T, reply callerReply, key string) bool {
	t.Helper()
	if reply.namesKey {
		return false
	}
	if key == "" {
		return true
	}
	var rows int
	if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&rows); err != nil {
		t.Fatalf("count the rows under the key %s: %v", key, err)
	}
	return rows == 0
}

// callerProbedDocuments is the world's document service with its upgrade replaced by serve, and
// its refusals its own.
type callerProbedDocuments struct {
	documentSocket
	serve http.HandlerFunc
}

func (d callerProbedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.serve(w, r) }
