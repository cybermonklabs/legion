package api

import (
	"maps"
	"net/http"
	"slices"

	"github.com/swaggest/openapi-go/openapi31"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RouteFacts struct {
	Method            string
	V2                bool
	Decoded           bool
	ApproveStates     []string
	List              *core.RouteIndexList
	Offset            bool
	Position          *routing.RouteIndexPosition
	Body              routing.BodyKind
	BodyNamesWriter   bool
	AddressesSessions bool
	ActsAsPerson      bool
	Keyed             bool
	Tagged            bool
	ReportsRecipients bool
	AmbiguousID       bool
	DeletedDocument   bool
	Problem           bool
}

func Extensions(p routing.Policy, facts RouteFacts) map[string]any {
	extensions := map[string]any{"x-auth": requestkit.CallerRuleAuth(p.Caller)}
	if p.Scope != "" {
		extensions["x-write-scope"] = string(p.Scope)
	}
	if scopes := requestkit.CallerRuleScopes(p.Caller); len(scopes) > 0 {
		extensions["x-oauth-scopes"] = []string(scopes)
	}
	if alternative := requestkit.CallerRuleAlternative(p.Caller); alternative != routing.NoScopeRule {
		extensions["x-oauth-alternative"] = alternative.String()
	}
	if facts.Problem {
		extensions["x-refusal-codes"] = RefusalCodes(p, facts)
	}
	if facts.V2 && facts.Decoded {
		maps.Copy(extensions, v2Extensions(p, facts))
	}
	if facts.V2 {
		switch {
		case len(p.CLI) > 0:
			extensions["x-cli"] = map[string]any{"bindings": p.CLI}
		case p.NoCommand != "":
			extensions["x-cli"] = map[string]any{"no_command": p.NoCommand}
		}
		if len(p.DataChecks) > 0 {
			extensions["x-data-checks"] = p.DataChecks
		}
	}
	return extensions
}

func v2Extensions(p routing.Policy, facts RouteFacts) map[string]any {
	members := map[string]any{}
	if facts.Position != nil {
		members["x-position"] = *facts.Position
	}
	if facts.List != nil {
		members["x-list"] = *facts.List
	}
	if len(p.TimeFields) > 0 {
		members["x-time-fields"] = slices.Clone(p.TimeFields)
	}
	if len(p.Authorities) > 0 {
		authorities := make([]authorityExtension, 0, len(p.Authorities))
		for _, rule := range p.Authorities {
			if rule.Anyone {
				continue
			}
			authorities = append(authorities, authorityExtension{
				In: string(rule.Where.In), Name: rule.Where.Name, Value: rule.Value, Absent: rule.Absent,
				Scopes: slices.Clone([]string(rule.Scopes)), Alternative: rule.Alternative.String(),
			})
		}
		members["x-authorities"] = authorities
	}
	return members
}

type authorityExtension struct {
	In          string   `json:"in"`
	Name        string   `json:"name"`
	Value       string   `json:"value,omitempty"`
	Absent      bool     `json:"absent,omitempty"`
	Scopes      []string `json:"scopes"`
	Alternative string   `json:"alternative,omitempty"`
}

func CallerCodes() []apicode.Code {
	return []apicode.Code{
		apicode.Unauthorized, apicode.TokenRevoked, apicode.TokenExpired, apicode.OIDCTokenInvalid, apicode.OIDCIssuerUnavailable,
		apicode.BrokerTokenNotActive, apicode.BrokerTokenKeyMismatch, apicode.BrokerTokenProofInvalid,
		apicode.BrokerTokenNotASession, apicode.BrokerTokenRateLimited, apicode.BrokerUnavailable,
		apicode.ProofStoreUnavailable, apicode.TransactionTimeout,
		apicode.NoIdentity, apicode.SigninUnavailable, apicode.IdentityError,
	}
}

func RefusalCodes(p routing.Policy, facts RouteFacts) map[string]any {
	return codeStatuses(operationCodes(p, facts))
}

func codeStatuses(codes []apicode.Code) map[string]any {
	named := map[string]any{}
	for _, code := range codes {
		named[code.Name()] = CodeStatus(code)
	}
	return named
}

func operationCodes(p routing.Policy, facts RouteFacts) []apicode.Code {
	codes := append([]apicode.Code{apicode.NULCharacter, apicode.InvalidUTF8}, routeOwnRefusalCodes(p, facts)...)
	if facts.Decoded {
		codes = append(codes, apicode.QueryKeyUnknown, apicode.InvalidQuery)
	} else {
		codes = append(codes, apicode.AsOfNotServed)
	}
	if facts.Method == http.MethodGet {
		codes = append(codes, apicode.RequestTimeout)
	}
	if !p.CallerIntrospection {
		if !p.ApproveOnly || len(facts.ApproveStates) > 0 {
			codes = append(codes, apicode.ApproveOnlyToken)
		}
		if !p.ResultsScope {
			codes = append(codes, apicode.ResultsOnlyToken)
		}
		if p.Read.Writes != routing.ReadWritesNothing || p.Read.RefuseReadOnly {
			codes = append(codes, apicode.ReadOnlyToken)
		}
		if p.Read.Writes == routing.ReadWritesNothing && p.Read.AsOf == routing.AsOfNoHistory {
			codes = append(codes, apicode.AsOfTokenNotServed)
		}
		if p.Read.AsOf == routing.AsOfAnswers {
			codes = append(codes, apicode.InvalidAsOf)
		}
		if !core.AdmitsDelegation(p, facts.Method) || p.Delegation != "" {
			codes = append(codes, apicode.DelegationOnlyToken)
		}
		if !p.DeploysScope {
			codes = append(codes, apicode.DeploysOnlyToken)
		}
	} else if publisher := core.LegionPublisherService; core.LimitedServiceRefusal(model.Actor{Service: &publisher}, core.PolicyTokenFacts(p, facts.Method), "", facts.Method, nil) != nil {
		codes = append(codes, apicode.ReadOnlyToken)
	}
	if p.Caller.Kind == routing.CallerBrowserSignIn || p.CreatesCredential || len(p.CreatesCredentialStates) > 0 {
		codes = append(codes, apicode.BrowserSignInRequired)
	}
	gated := len(requestkit.CallerRuleScopes(p.Caller)) > 0 || len(p.Authorities) > 0
	if facts.List != nil {
		codes = append(codes, apicode.InvalidLimit)
	}
	if facts.Offset {
		codes = append(codes, apicode.InvalidOffset)
	}
	if gated {
		codes = append(codes, apicode.OAuthScopeRequired)
	}
	if facts.AmbiguousID {
		codes = append(codes, apicode.IDAmbiguous)
	}
	if ids := p.IDs; ids != nil && core.Resolves(*ids) {
		for _, notFound := range []apicode.Code{ids.NotFound, ids.BlockNotFound} {
			if !notFound.IsZero() {
				codes = append(codes, notFound)
			}
		}
		if ids.Kind == "comment" {
			codes = append(codes, apicode.ThreadForbidden)
		}
	}
	if p.FullMembersOnly && p.Sight != routing.SightProjectSettings {
		codes = append(codes, apicode.RestrictedMember)
	}
	switch p.Sight {
	case routing.SightProjectSettings:
		codes = append(codes, apicode.RestrictedMember)
		fallthrough
	case routing.SightPath:
		notFound, _ := access.SightNotFound(p.ProjectOf, p.IDs)
		codes = append(codes, notFound)
	case routing.SightUntilPrivate, routing.SightOpenOnly:
		codes = append(codes, apicode.RestrictedMember)
	}
	tooLarge := p.BodyLimit.Code
	if facts.Method != http.MethodGet {
		codes = append(codes, apicode.LoginChanged, apicode.GoingRequestNotFound, apicode.WriteConflict)
		if !p.CallerIntrospection {
			codes = append(codes, apicode.SignInRequired)
		}
		switch p.Scope {
		case routing.ScopeProject:
			codes = append(codes, apicode.ProjectScope)
		case routing.ScopeDeployment:
			codes = append(codes, apicode.ProjectScopeDeployment)
		}
		if !tooLarge.IsZero() {
			codes = append(codes, tooLarge)
		}
		if fenceRefuses(p, facts) {
			codes = append(codes, apicode.StaleEpoch, apicode.EpochNotRaised, apicode.EpochInput)
		}
	}
	if facts.AddressesSessions {
		codes = append(codes, apicode.SessionScope)
	}
	switch facts.Body {
	case routing.BodyJSON, routing.BodyStateUnion, routing.BodyKindUnion:
		codes = append(codes, apicode.InvalidJSON, apicode.JSONContentType, apicode.RequestBodyUnreadable, apicode.RequestBodiesBusy)
	case routing.BodyUpload:
		codes = append(codes, apicode.InvalidJSON, apicode.JSONContentType, apicode.RequestBodyUnreadable, apicode.RequestBodiesBusy,
			apicode.InvalidBody, apicode.CapExceededTooLarge)
	}
	switch facts.Body {
	case routing.BodyStateUnion:
		codes = append(codes, apicode.StateInvalid)
	case routing.BodyKindUnion:
		codes = append(codes, apicode.InvalidKind)
	}
	if !tooLarge.IsZero() && facts.Body != routing.BodyNone {
		codes = append(codes, tooLarge)
	}
	if p.RefusesClosedOwner {
		codes = append(codes, apicode.IssueClosed, apicode.IssueNotFound)
	}
	if facts.Keyed {
		codes = append(codes, apicode.KeyReused, apicode.KeyInFlight, apicode.KeyInvalid, apicode.KeyCommitted, apicode.AnswerNotKept,
			apicode.RequestBodyUnreadable, apicode.RequestBodiesBusy)
	}
	if facts.V2 {
		codes = slices.Concat(codes, handlerOnlyRefusalCodes(p, facts), []apicode.Code{apicode.ReadOnlyToken})
		if core.CallerKindFactsOf(p.Caller.Kind).NoCredential {
			codes = append(codes, apicode.Unauthorized)
		}
		if p.RefusesCut && !p.CallerIntrospection {
			codes = append(codes, apicode.AsOfTokenNotServed)
		}
	}
	return codes
}

func mountedPolicy(route core.ApiRoute) routing.Policy {
	policy := route.Policy()
	policy.BodyLimit = route.BodyLimitForAPI()
	return policy
}

func routeFactsOf(route core.ApiRoute) RouteFacts {
	facts := RouteFacts{
		Method: route.Method, V2: route.Version == core.ApiV2, Decoded: route.Decoded(),
		ApproveStates: route.ApproveStates, List: core.RouteIndexListOf(route), Position: core.RouteIndexPositionOf(route),
		Body: route.Body.Kind, BodyNamesWriter: usecases.BodyDeclaresMember(route.Body, "actor"),
		AddressesSessions: access.AddressesOneSession(route) || access.AddressesSessions(route.Body),
		ActsAsPerson:      slices.Contains(requestkit.CallerRuleScopes(route.Caller), model.ScopePerson), Keyed: usecases.KeyedMethod(route),
		Tagged: route.TagsItsAnswers(), ReportsRecipients: core.ReportsWriteRecipients(route), AmbiguousID: route.AnswersAmbiguousID(),
		DeletedDocument: route.AnswersDeletedDocument(),
		Problem:         heldToRefusals(route),
	}
	if query, err := core.CompileV2Query(route.Query); err == nil {
		_, facts.Offset = query.Field("offset")
	}
	return facts
}

func CodeStatus(code apicode.Code) any {
	if code.StatusFromCall() {
		return "*"
	}
	return code.Status()
}

func (e *openAPIEmitter) writeCodeList(spec *openapi31.Spec, codes []apicode.Code) {
	listed := map[string]any{}
	for _, code := range codes {
		if !code.InV2() {
			continue
		}
		status := CodeStatus(code)
		if held, named := listed[code.Name()]; named && held != status {
			e.fail("the code %s is answered at %v and at %v: one name has one status", code.Name(), held, status)
		}
		listed[code.Name()] = status
	}
	spec.WithMapOfAnythingItem("components", map[string]any{
		"schemas":         spec.ComponentsEns().Schemas,
		"x-refusal-codes": listed,
	})
	spec.Components = nil
}
