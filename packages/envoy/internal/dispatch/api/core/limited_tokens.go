package core

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// insufficientScopeChallenge is the WWW-Authenticate header RFC 6750 section 3.1 gives a refusal
// for a scope the credential does not hold. Both ways of writing that refusal go through it, so
// a caller cannot tell them apart by the challenge.
func insufficientScopeChallenge(scope string) string {
	return fmt.Sprintf("Bearer error=%q, scope=%q", "insufficient_scope", scope)
}

// refuseMissingScope answers 403 OAUTH_SCOPE_REQUIRED for one scope the request's credential
// does not hold, under the challenge RFC 6750 section 3.1 gives that refusal. writeError sets no
// header, so the header goes on here and the body through it, which keeps the refusal the same
// shape as every other.
func RefuseMissingScope(w http.ResponseWriter, r *http.Request, scope, message string) {
	w.Header().Set("WWW-Authenticate", insufficientScopeChallenge(scope))
	WriteError(w, r, apicode.OAuthScopeRequired, message)
}

// missingScopeError is refuseMissingScope as an error, for a check that cannot run at the gate
// because what it reads is known only once a row is loaded (the kind of an ask, for its answer).
// writeHandlerError writes the challenge header from the error's scope, so such a refusal is the
// gate's own answer in every part a caller can see.
func MissingScopeError(scope, message string) *apicode.Refused {
	return &apicode.Refused{Code: apicode.OAuthScopeRequired, Message: message, Scope: scope}
}

func RouteScopeRefusal(credential *model.Credential, scopes routing.Scopes) error {
	for _, scope := range scopes {
		if !credential.Holds(scope) {
			return MissingScopeError(scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which this route requires", scope))
		}
	}
	return nil
}

func (s *Server) RefuseLimitedToken(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := LimitedTokenFactsOf(&route)
	// A client may percent-encode a value that a pattern's wildcard takes, so only a pattern with none holds a path to its literal form.
	literalPath := !strings.Contains(route.Pattern, "{")
	return func(w http.ResponseWriter, r *http.Request) {
		timed := AuthTimeOf(r.Context())
		timed.Start()
		r = s.resolvePersonalToken(r)
		// Before any answer, so a refusal here or by any layer behind carries it too.
		w = nameTokenExpiry(w, r)
		var err error
		if actor, decided := resolvedActor(r.Context()); decided {
			asked := facts
			asked.escapedPath = literalPath && r.URL.EscapedPath() != r.URL.Path
			err = LimitedCallerRefusal(actor, asked, s.LimitedTokenMessages(), r.Method, r)
		}
		timed.Stop()
		if err != nil {
			NoteLimitedCaller(r)
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func LimitedCallerRefusal(actor model.Actor, facts limitedTokenFacts, messages limitedTokenMessages, method string, values PathValues) error {
	if err := DeploysScopeRefusal(actor.Credential, facts.deploysScope || facts.introspection, messages.deploys); err != nil {
		return err
	}
	if err := LimitedServiceRefusal(actor, facts, messages.publisher, method, values); err != nil {
		return err
	}
	return limitedTokenRefusal(actor.Credential, facts, messages)
}

func LimitedServiceRefusal(actor model.Actor, facts limitedTokenFacts, publisherRefusal, method string, values PathValues) error {
	if isDispatchJudge(actor) && (!hasDispatchJudgeShape(actor.Credential) ||
		(!facts.introspection && !judgeAdmits(facts.judge, method, values))) {
		return JudgeRefusal()
	}
	if LegionPublisher(actor) && (actor.Credential == nil || !actor.Credential.ReadOnly ||
		(!facts.introspection && (method != http.MethodGet || facts.escapedPath || !facts.publisherReads))) {
		return &apicode.Refused{Code: apicode.ReadOnlyToken, Message: publisherRefusal}
	}
	return nil
}

// The broker verifies the service name before this gate. A session name or an
// HTTP header cannot give a caller the Legion publisher's permission.
func LegionPublisher(actor model.Actor) bool {
	return actor.Service != nil && *actor.Service == LegionPublisherService
}

const LegionPublisherService = "legion-full-suite-publisher"

type limitedTokenFacts struct {
	name                                                        string
	judge                                                       *routing.JudgeAdmission
	read, refusesACut, refuseReadOnly, publisherReads           bool
	resultsScope, approveOnly, createsCredential, introspection bool
	delegationAdmitted, deploysScope                            bool
	escapedPath                                                 bool
}

func LimitedTokenFactsOf(route *ApiRoute) limitedTokenFacts {
	facts := PolicyTokenFacts(route.Policy(), route.Method)
	method, pattern := route.CalledAddress()
	facts.name = method + " " + pattern
	return facts
}

func PolicyTokenFacts(p routing.Policy, method string) limitedTokenFacts {
	read := p.Read.Writes == routing.ReadWritesNothing
	return limitedTokenFacts{
		judge: p.Judge, publisherReads: p.PublisherReads,
		read: read, refuseReadOnly: p.Read.RefuseReadOnly,
		// A cut holds no answer on a route that refuses it, either socket's, nor on a read that holds no
		// history (asOfNoHistory). whoami and GET /api/v2/me (asOfCaller) name the cut, and a row of
		// kind answers answers at it. The reads of several records (asOfMemberReads) leave each single
		// read to answer that token.
		refusesACut:  p.RefusesCut || (read && p.Read.AsOf == routing.AsOfNoHistory),
		resultsScope: p.ResultsScope, approveOnly: p.ApproveOnly, deploysScope: p.DeploysScope,
		createsCredential: p.CreatesCredential, introspection: p.CallerIntrospection,
		delegationAdmitted: AdmitsDelegation(p, method),
	}
}

type limitedTokenMessages struct {
	results, approve, readOnly, deploys, publisher string
}

func (s *Server) LimitedTokenMessages() limitedTokenMessages {
	return limitedTokenMessages{
		results: s.ResultsRefusal, approve: s.ApproveRefusal, readOnly: s.ReadOnlyRefusal,
		deploys: s.DeploysRefusal, publisher: s.PublisherRefusal,
	}
}

func limitedTokenRefusal(credential *model.Credential, facts limitedTokenFacts, messages limitedTokenMessages) error {
	if facts.introspection || credential == nil {
		return nil
	}
	if !facts.resultsScope && credential.ResultsOnly {
		return &apicode.Refused{Code: apicode.ResultsOnlyToken, Message: messages.results}
	}
	if !facts.approveOnly && credential.ApproveOnly {
		return &apicode.Refused{Code: apicode.ApproveOnlyToken, Message: messages.approve}
	}
	if !facts.delegationAdmitted && credential.Delegated {
		return DelegationRefusal("this route is not a session read or a permitted text answer operation")
	}
	if facts.createsCredential && credential.SignInApprove {
		return CredentialNeedsBrowserError()
	}
	if !credential.ReadOnly {
		return nil
	}
	if facts.refusesACut && !credential.Cut.IsZero() {
		return &apicode.Refused{Code: apicode.AsOfTokenNotServed, Message: "this token reads Dispatch as of " + CutText(credential.Cut) + "; " + facts.name + " holds no past answer"}
	}
	if !facts.read || facts.refuseReadOnly {
		return &apicode.Refused{Code: apicode.ReadOnlyToken, Message: messages.readOnly}
	}
	return nil
}

// CredentialNeedsBrowserRefusal is the message of the refusal shared by the whole-route gate
// (RefuseLimitedToken) and the state gate (CredentialNeedsBrowserError).
const CredentialNeedsBrowserRefusal = "this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route"

func CredentialNeedsBrowserError() *apicode.Refused {
	return Errorf(apicode.BrowserSignInRequired, CredentialNeedsBrowserRefusal)
}

func DeploysScopeRefusal(credential *model.Credential, deploysScope bool, message string) error {
	if credential != nil && credential.DeploysOnly && !deploysScope {
		return &apicode.Refused{Code: apicode.DeploysOnlyToken, Message: message}
	}
	return nil
}
