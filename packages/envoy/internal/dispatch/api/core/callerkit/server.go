package callerkit

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/oidc"
)

// ServiceTokenVerifier verifies a Kubernetes pod's projected service-account token against the
// issuer its iss names among those Dispatch trusts, and answers the name DISPATCH_OIDC_ISSUER gives
// that issuer, empty for its one bare issuer URL, with the token's claims, decoding the verified
// payload into each of into as well. *oidc.VerifierSet is the one Dispatch serves with: until a
// token's issuer is discovered its VerifyClaims fails with an error matching
// oidc.ErrIssuerUnavailable.
type ServiceTokenVerifier interface {
	VerifyClaims(ctx context.Context, raw string, into ...any) (issuer string, claims oidc.Claims, err error)
}

// GitHubCaller is the caller kind of every call to GitHub a row of the route table makes
// (githubrate.WithCaller), which the rate reading and the GitHub series on /metrics count the
// process's own calls by, unless a narrower kind tags the call: the results read's (ResultsCaller).
const GitHubCaller = "api"

// errCredentialExpired is the cause WhileCallerResolves cancels a socket's context with once the
// credential its upgrade carried has expired (identity.ErrCredentialExpired). ygo reads CloseCode
// off the cause and sends the document socket's peer that close frame, and the live socket reads
// the cause itself (liveSocket.write).
var ErrCredentialExpired error = credentialExpired{}

// credentialExpired is that cause's type: an error whose CloseCode ygo sends.
type credentialExpired struct{}

func (credentialExpired) Error() string {
	return "the credential this socket was opened with has expired; the page opens it again with a fresh one"
}

// CloseCode is the close frame ygo sends the document socket's peer: the document socket's code
// for a socket whose admission no longer stands, on which the provider reconnects and the
// reconnect is admitted again (contracts.DocumentAdmissionRevokedCloseCode).
func (credentialExpired) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// The three credentials every request of their kind shares. Each is a fact of the deployment
// rather than of one request — a browser's cookie holds every scope (model.Scopes: person,
// approve, p0, settings and issue-create), the shared agent token holds none, and a verified
// service-account token of the one bare issuer URL holds none with ServiceAccount set — and the
// cookie's is on the dashboard's hottest path, so allocating any of them per request would be
// waste. Nothing writes a Credential or appends to its Scopes: Holds reads, ActScopes copies the
// slice header onto the act it records, and tokenScopes builds a set of its own.
var (
	ScopelessCredential      = &model.Credential{}
	ServiceAccountCredential = &model.Credential{ServiceAccount: true}
)

// serviceTokenClaims are the verified claims beyond oidc.Claims read from a Kubernetes projected
// service-account token to key its database-time charge: its jti, else the bound pod's uid
// under kubernetes.io.
type ServiceTokenClaims struct {
	JTI        string `json:"jti"`
	Kubernetes struct {
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// tokenID is the token's own key for database-time charging: its verified jti, else its bound
// pod's uid, or "" when the token carries neither.
func (c ServiceTokenClaims) TokenID() string {
	return cmp.Or(strings.TrimSpace(c.JTI), strings.TrimSpace(c.Kubernetes.Pod.UID))
}

// verifyServiceToken verifies raw with verifier and reads its registered and Kubernetes projected
// token claims from the verified payload, with the name of the issuer that took it
// (ServiceTokenVerifier).
func VerifyServiceToken(ctx context.Context, verifier ServiceTokenVerifier, raw string) (string, oidc.Claims, ServiceTokenClaims, error) {
	var extra ServiceTokenClaims
	issuer, claims, err := verifier.VerifyClaims(ctx, raw, &extra)
	if err != nil {
		return "", oidc.Claims{}, ServiceTokenClaims{}, err
	}
	return issuer, claims, extra, nil
}

// serviceCaller is the caller the access-log line names for a verified service-account token: its
// subject, after the name of its issuer and a slash where DISPATCH_OIDC_ISSUER names its issuers,
// so two trusted clusters' service accounts of one name are two callers on the line.
func ServiceCaller(issuer, subject string) string {
	if issuer == "" {
		return subject
	}
	return issuer + "/" + subject
}

func NoteActorSession(r *http.Request, noted string, supplied *model.Actor) {
	if noted == "" {
		return
	}
	accesslog.Note(r.Context(), accesslog.KindSession, noted)
	if named := apiform.NamedSession(supplied); named != "" {
		accesslog.NoteActingSession(r.Context(), named)
	}
}

// credentialProvesSession is whether the request's credential proved a session of its own - a
// broker-issued token, which the broker binds to one session - rather than a caller that must
// name its session in the body.
func CredentialProvesSession(authenticated model.Actor) bool {
	return authenticated.Kind == "session" && authenticated.ID != ""
}

// actorNamesWriter is whether a request body names a writer at all: an actor carrying a kind or
// an id, either of which is the caller saying who writes. A body that names neither leaves the
// writer to the credential.
func ActorNamesWriter(supplied *model.Actor) bool {
	return supplied != nil && (strings.TrimSpace(supplied.ID) != "" || strings.TrimSpace(supplied.Kind) != "")
}

// ActScopes is the scopes an act records of credential: the ones of model.Scopes, which an act's
// reader may ask about (ActorAct.Holds; DISPATCH_SCOPES and ActorActSchema in @legion/contracts).
// An act records the credential's whole set, so the act of a personal token that holds p0 records
// p0, though no reader of a recorded act asks for it: they ask for approve alone.
// legion-status, which a Legion daemon's own broker token holds and holds alone, proves that token
// for the records a daemon writes of an issue, its step records, its plans, its role holders and
// the step_session of its own project's handoffs (isIssueDaemon). It is not a grant an act
// carries, so such a credential's act records no scope.
// No credential holds it beside another
// scope (model.Credential), so every other credential's scopes are recorded whole, with no copy.
func ActScopes(credential *model.Credential) []string {
	if credential.Holds(model.ScopeLegionStatus) {
		return nil
	}
	return credential.Scopes
}

func SessionActorOf(ctx context.Context, q wirekit.Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	actor, err := SessionActorOfAnyLength(ctx, q, authenticated, supplied)
	if err == nil {
		err = apiform.RefuseLongWriter(actor, graphstore.MaxAddressBytes)
	}
	if err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func SessionActorOfAnyLength(ctx context.Context, q wirekit.Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	supplied = actorWithOriginLineFeeds(supplied)
	if CredentialProvesSession(authenticated) {
		named := ActorNamesWriter(supplied)
		if named && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != authenticated.ID) {
			return model.Actor{}, wirekit.Errorf(apicode.ActorSessionMismatch,
				"this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session")
		}
		actor := authenticated.Recorded()
		if supplied != nil {
			actor.Origin = supplied.Origin
		}
		// A delegated actor already names the daemon that acted for its subject.
		if actor.Act == nil && actor.Owner != nil && *actor.Owner != "" && authenticated.Credential != nil &&
			authenticated.Credential.Session == authenticated.ID {
			actor.Act = &model.ActorAct{
				Session:       authenticated.ID,
				SessionProven: true,
				Scopes:        ActScopes(authenticated.Credential),
			}
		}
		return actor, nil
	}
	if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
		return model.Actor{}, wirekit.Errorf(apicode.ActorKind, "bearer callers require actor.kind session")
	}
	if err := RefuseSessionOfAnotherPerson(ctx, q, authenticated.Owner, supplied.ID); err != nil {
		return model.Actor{}, err
	}
	return model.Actor{
		Kind:    "session",
		ID:      supplied.ID,
		Origin:  supplied.Origin,
		Owner:   authenticated.Owner,
		Service: authenticated.Service,
	}, nil
}

func RefuseSessionOfAnotherPerson(ctx context.Context, q wirekit.Queryer, person *string, session string) error {
	if person == nil {
		return nil
	}
	login, named := model.CanonicalLogin(*person), strings.TrimSpace(session)
	if login == "" || named == "" {
		return nil
	}
	if NamesDaemonSession(named) {
		return wirekit.Errorf(apicode.ActorSessionMismatch,
			"the session this request names is a Legion daemon's, which no person's token may name as its own; GET /api/v1/whoami names the person this request's credential acts for")
	}
	defer sightkit.AuthTimeOf(ctx).Span()()
	another, err := access.SessionOfAnotherPerson(ctx, q, named, login)
	if err != nil {
		return err
	}
	if another {
		return wirekit.Errorf(apicode.ActorSessionMismatch,
			"the session this request names acts for another person, whose credential proved it; GET /api/v1/whoami names the person this request's credential acts for")
	}
	return nil
}

// NamesDaemonSession is whether session is a Legion daemon's. Its name holds the key of a project
// that the caller may not see, so a route asks it before it asks whether the caller sees the session:
// every such name gets one answer, whether or not its project or its daemon exists.
func NamesDaemonSession(session string) bool {
	return strings.HasPrefix(strings.TrimSpace(session), sightkit.LegionDaemonSessionPrefix)
}

func PathSessionPersonRefusal(ctx context.Context, q wirekit.Queryer, acting model.Actor, session string) error {
	if acting.Act == nil {
		return nil
	}
	return RefuseSessionOfAnotherPerson(ctx, q, &acting.ID, session)
}

// actorWithOriginLineFeeds is supplied, a body's actor, with each member of its origin written
// with line feeds alone (pmdoc.LineFeeds): supplied itself where no member holds a carriage
// return, else a copy, so the actor the body decoded is left as it was. The id stays as sent.
func actorWithOriginLineFeeds(supplied *model.Actor) *model.Actor {
	if supplied == nil || supplied.Origin == nil {
		return supplied
	}
	origin := supplied.Origin
	lined := *origin
	lined.Host, lined.Machine, lined.Cwd = lineending.ToLF(origin.Host), lineending.ToLF(origin.Machine), lineending.ToLF(origin.Cwd)
	lined.Tmux, lined.Pane, lined.SessionTitle = lineending.ToLF(origin.Tmux), lineending.ToLF(origin.Pane), lineending.ToLF(origin.SessionTitle)
	if lined == *origin {
		return supplied
	}
	// Copied to the heap only here: taking lined's address would move it there on every call.
	actor := *supplied
	actor.Origin = new(lined)
	return &actor
}

// insufficientScopeChallenge is the WWW-Authenticate header RFC 6750 section 3.1 gives a refusal
// for a scope the credential does not hold. Both ways of writing that refusal go through it, so
// a caller cannot tell them apart by the challenge.
func InsufficientScopeChallenge(scope string) string {
	return fmt.Sprintf("Bearer error=%q, scope=%q", "insufficient_scope", scope)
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

func LimitedCallerRefusal(actor model.Actor, facts LimitedTokenFacts, messages LimitedTokenMessages, method string, values wirekit.PathValues) error {
	if err := DeploysScopeRefusal(actor.Credential, facts.deploysScope || facts.introspection, messages.Deploys); err != nil {
		return err
	}
	if err := LimitedServiceRefusal(actor, facts, messages.Publisher, method, values); err != nil {
		return err
	}
	return limitedTokenRefusal(actor.Credential, facts, messages)
}

func LimitedServiceRefusal(actor model.Actor, facts LimitedTokenFacts, publisherRefusal, method string, values wirekit.PathValues) error {
	if sightkit.IsDispatchJudge(actor) && (!sightkit.HasDispatchJudgeShape(actor.Credential) ||
		(!facts.introspection && !sightkit.JudgeAdmits(facts.judge, method, values))) {
		return sightkit.JudgeRefusal()
	}
	if LegionPublisher(actor) && (actor.Credential == nil || !actor.Credential.ReadOnly ||
		(!facts.introspection && (method != http.MethodGet || facts.EscapedPath || !facts.publisherReads))) {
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

type LimitedTokenFacts struct {
	Name                                                        string `json:"-" dispatch:"private"`
	judge                                                       *routing.JudgeAdmission
	read, refusesACut, refuseReadOnly, publisherReads           bool
	resultsScope, approveOnly, createsCredential, introspection bool
	delegationAdmitted, deploysScope                            bool
	EscapedPath                                                 bool `json:"-" dispatch:"private"`
}

func PolicyTokenFacts(p routing.Policy, method string) LimitedTokenFacts {
	read := p.Read.Writes == routing.ReadWritesNothing
	return LimitedTokenFacts{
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

type LimitedTokenMessages struct {
	Results, Approve, ReadOnly, Deploys, Publisher string `json:"-" dispatch:"private"`
}

func limitedTokenRefusal(credential *model.Credential, facts LimitedTokenFacts, messages LimitedTokenMessages) error {
	if facts.introspection || credential == nil {
		return nil
	}
	if !facts.resultsScope && credential.ResultsOnly {
		return &apicode.Refused{Code: apicode.ResultsOnlyToken, Message: messages.Results}
	}
	if !facts.approveOnly && credential.ApproveOnly {
		return &apicode.Refused{Code: apicode.ApproveOnlyToken, Message: messages.Approve}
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
		return &apicode.Refused{Code: apicode.AsOfTokenNotServed, Message: "this token reads Dispatch as of " + CutText(credential.Cut) + "; " + facts.Name + " holds no past answer"}
	}
	if !facts.read || facts.refuseReadOnly {
		return &apicode.Refused{Code: apicode.ReadOnlyToken, Message: messages.ReadOnly}
	}
	return nil
}

// CredentialNeedsBrowserRefusal is the message of the refusal shared by the whole-route gate
// (RefuseLimitedToken) and the state gate (CredentialNeedsBrowserError).
const CredentialNeedsBrowserRefusal = "this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route"

func CredentialNeedsBrowserError() *apicode.Refused {
	return wirekit.Errorf(apicode.BrowserSignInRequired, CredentialNeedsBrowserRefusal)
}

func DeploysScopeRefusal(credential *model.Credential, deploysScope bool, message string) error {
	if credential != nil && credential.DeploysOnly && !deploysScope {
		return &apicode.Refused{Code: apicode.DeploysOnlyToken, Message: message}
	}
	return nil
}

// cutText is a cut (model.Credential.Cut) as Dispatch writes it, in the answers of GET
// /api/v1/whoami and GET /api/v2/me and in the refusal of a token that carries a cut: RFC 3339 in
// UTC, with every fractional digit it has.
func CutText(cut time.Time) string {
	return cut.UTC().Format(time.RFC3339Nano)
}

func ActingPersonOf(ctx context.Context, q wirekit.Queryer, actor model.Actor, sent string) (model.Actor, error) {
	session := actor.Credential.Session
	if actor.Credential.TokenID != "" || session != "" {
		named := strings.TrimSpace(sent)
		if named != "" {
			if session != "" && named != session {
				return model.Actor{}, AnotherSessionError()
			}
			if session == "" {
				person, _ := apiform.PersonLogin(actor)
				if err := RefuseSessionOfAnotherPerson(ctx, q, &person, named); err != nil {
					return model.Actor{}, err
				}
			}
			session = named
		}
	}
	return personActor(actor, session), nil
}

// AnotherSessionError refuses a request whose session parameter names a session other than the one
// its credential acts for.
func AnotherSessionError() *apicode.Refused {
	return wirekit.Errorf(apicode.ActorSessionMismatch,
		"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
}

// personActor is the actor of the person caller's credential acts for, as actingPerson answers
// it: the cookie caller's own login, else the owner the credential names, in its canonical form,
// with an act naming the credential that acted where that credential names an agent (a personal
// token, or a broker-issued token's session), session the session the act records. The credential
// holds the person scope, so it is not nil.
func personActor(caller model.Actor, session string) model.Actor {
	credential := caller.Credential
	person := caller.ID
	if caller.Owner != nil {
		person = *caller.Owner
	}
	var act *model.ActorAct
	if credential.TokenID != "" || credential.Session != "" {
		act = &model.ActorAct{
			Session: session,
			// Only the session the credential itself proved; one a personal token's `?session=`
			// names is the caller's word.
			SessionProven: session != "" && session == credential.Session,
			TokenID:       credential.TokenID,
			TokenName:     credential.TokenName,
			Scopes:        ActScopes(credential),
		}
	}
	// Proven: every credential that holds the person scope proves its person - the cookie its
	// login, a personal or broker-issued token the owner it names.
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(person), Act: act, Proven: true}
}

func MayNameSessionIn(q wirekit.Queryer) func(ctx context.Context, person model.Actor, session string) error {
	return func(ctx context.Context, person model.Actor, session string) error {
		return PathSessionPersonRefusal(ctx, q, person, session)
	}
}

// actorInput is the body of every route whose only input is who acts.
type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}
