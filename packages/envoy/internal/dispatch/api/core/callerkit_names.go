package core

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/oidc"
)

// These names go when their last user names them in core/callerkit.
type (
	ActorInput           = callerkit.ActorInput
	PageCaller           = callerkit.PageCaller
	ServiceTokenVerifier = callerkit.ServiceTokenVerifier
	limitedTokenFacts    = callerkit.LimitedTokenFacts
	limitedTokenMessages = callerkit.LimitedTokenMessages
)

const (
	GitHubCaller           = callerkit.GitHubCaller
	LegionPublisherService = callerkit.LegionPublisherService
)

var (
	DelegationDirectReplyMembers = callerkit.DelegationDirectReplyMembers
	ErrCredentialExpired         = callerkit.ErrCredentialExpired
	ScopelessCredential          = callerkit.ScopelessCredential
	errNoPagePerson              = callerkit.ErrNoPagePerson
	serviceAccountCredential     = callerkit.ServiceAccountCredential
)

func ActScopes(credential *model.Credential) []string {
	return callerkit.ActScopes(credential)
}

func ActingPersonOf(ctx context.Context, q wirekit.Queryer, actor model.Actor, sent string) (model.Actor, error) {
	return callerkit.ActingPersonOf(ctx, q, actor, sent)
}

func ActorNamesWriter(supplied *model.Actor) bool {
	return callerkit.ActorNamesWriter(supplied)
}

func AdmitsDelegation(p routing.Policy, method string) bool {
	return callerkit.AdmitsDelegation(p, method)
}

func AnotherSessionError() *apicode.Refused {
	return callerkit.AnotherSessionError()
}

func CredentialNeedsBrowserError() *apicode.Refused {
	return callerkit.CredentialNeedsBrowserError()
}

func CredentialProvesSession(authenticated model.Actor) bool {
	return callerkit.CredentialProvesSession(authenticated)
}

func CutText(cut time.Time) string {
	return callerkit.CutText(cut)
}

func DelegatedCaller(r *http.Request) (bool, error) {
	return callerkit.DelegatedCaller(r)
}

func DelegationRefusal(reason string) *apicode.Refused {
	return callerkit.DelegationRefusal(reason)
}

func DeploysScopeRefusal(credential *model.Credential, deploysScope bool, message string) error {
	return callerkit.DeploysScopeRefusal(credential, deploysScope, message)
}

func KeepHeldCaller(ctx context.Context) func() {
	return callerkit.KeepHeldCaller(ctx)
}

func LegionPublisher(actor model.Actor) bool {
	return callerkit.LegionPublisher(actor)
}

func LimitedCallerRefusal(actor model.Actor, facts callerkit.LimitedTokenFacts, messages callerkit.LimitedTokenMessages, method string, values wirekit.PathValues) error {
	return callerkit.LimitedCallerRefusal(actor, facts, messages, method, values)
}

func LimitedServiceRefusal(actor model.Actor, facts callerkit.LimitedTokenFacts, publisherRefusal string, method string, values wirekit.PathValues) error {
	return callerkit.LimitedServiceRefusal(actor, facts, publisherRefusal, method, values)
}

func MayNameSessionIn(q wirekit.Queryer) func(context.Context, model.Actor, string) error {
	return callerkit.MayNameSessionIn(q)
}

func MissingScopeError(scope string, message string) *apicode.Refused {
	return callerkit.MissingScopeError(scope, message)
}

func NamesDaemonSession(session string) bool {
	return callerkit.NamesDaemonSession(session)
}

func NoteActorSession(r *http.Request, noted string, supplied *model.Actor) {
	callerkit.NoteActorSession(r, noted, supplied)
}

func OutsideScopeRefusal(callerProject sightkit.ProjectTie, delegatedWrite bool) *apicode.Refused {
	return callerkit.OutsideScopeRefusal(callerProject, delegatedWrite)
}

func PathSessionPersonRefusal(ctx context.Context, q wirekit.Queryer, acting model.Actor, session string) error {
	return callerkit.PathSessionPersonRefusal(ctx, q, acting, session)
}

func PlanDocumentWriteText(write string) string {
	return callerkit.PlanDocumentWriteText(write)
}

func PolicyTokenFacts(p routing.Policy, method string) callerkit.LimitedTokenFacts {
	return callerkit.PolicyTokenFacts(p, method)
}

func PresentsAuthorization(r *http.Request) bool {
	return callerkit.PresentsAuthorization(r)
}

func RouteScopeRefusal(credential *model.Credential, scopes routing.Scopes) error {
	return callerkit.RouteScopeRefusal(credential, scopes)
}

func SessionActorOf(ctx context.Context, q wirekit.Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	return callerkit.SessionActorOf(ctx, q, authenticated, supplied)
}

func insufficientScopeChallenge(scope string) string {
	return callerkit.InsufficientScopeChallenge(scope)
}

func refuseSessionOfAnotherPerson(ctx context.Context, q wirekit.Queryer, person *string, session string) error {
	return callerkit.RefuseSessionOfAnotherPerson(ctx, q, person, session)
}

func serviceCaller(issuer string, subject string) string {
	return callerkit.ServiceCaller(issuer, subject)
}

func sessionActorOfAnyLength(ctx context.Context, q wirekit.Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	return callerkit.SessionActorOfAnyLength(ctx, q, authenticated, supplied)
}

func verifyServiceToken(ctx context.Context, verifier callerkit.ServiceTokenVerifier, raw string) (string, oidc.Claims, callerkit.ServiceTokenClaims, error) {
	return callerkit.VerifyServiceToken(ctx, verifier, raw)
}
