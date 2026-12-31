package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	hostedCIRuleRead     = "read"
	hostedCIRuleCensus   = "census"
	hostedCIRuleProducer = "producer"
)

const hostedCIReceiptMaxBytes = 8 << 20

var hostedCIReceiptLimit = core.BodyLimitOf(hostedCIReceiptMaxBytes,
	core.Errorf(apicode.RequestTooLarge, "a census receipt exceeds %d bytes", hostedCIReceiptMaxBytes))

var (
	hostedCITokenMissingRefusal = apicode.Refusal{Condition: apicode.HostedCITokenMissing, Code: apicode.Unauthorized}
	hostedCITokenRefusal        = apicode.Refusal{Condition: apicode.HostedCITokenRefused, Code: apicode.OIDCTokenInvalid}
	hostedCIIssuerRefusal       = apicode.Refusal{Condition: apicode.HostedCIIssuerDown, Code: apicode.OIDCIssuerUnavailable}
	hostedCICallerRefusal       = apicode.Refusal{Condition: apicode.HostedCICallerUnadmitted, Code: apicode.HostedCICallerRefused}
	hostedCIInputRefusal        = apicode.Refusal{Condition: apicode.HostedCIInputInvalid, Code: apicode.HostedCIInput}
	hostedCIRequestMissing      = apicode.Refusal{Condition: apicode.HostedCIRequestMissing, Code: apicode.HostedCICensusNotFound}
)

var hostedCIAdmissionRefusals = []apicode.Refusal{hostedCITokenMissingRefusal, hostedCITokenRefusal, hostedCIIssuerRefusal, hostedCICallerRefusal}

const hostedCIAdmissionText = "Only a GitHub-hosted job calls this route, with its GitHub Actions OIDC token as an Authorization: Bearer token. " +
	"Dispatch judges that token against DISPATCH_HOSTED_CI_ISSUER, DISPATCH_HOSTED_CI_AUDIENCE and DISPATCH_HOSTED_CI_GRANTS alone, " +
	"never as a service-account token or a broker token. A request with no bearer token shaped as a JWT is 401 UNAUTHORIZED; " +
	"a token the issuer's keys, its audience or its lifetime refuse is 401 OIDC_TOKEN_INVALID; " +
	"an issuer Dispatch cannot reach is 503 OIDC_ISSUER_UNAVAILABLE; and a verified token that no single grant admits, " +
	"or a deployment with no grant or no issuer, is 403 HOSTED_CI_CALLER_REFUSED naming the failed rule, never a claim's value."

func (s *server) decideHostedCIToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, _ := auth.BearerToken(r)
		if !oidc.LooksLikeJWT(token) {
			NameCredential(&s.Deps, r)
			s.WriteHandlerError(w, r, core.Errorf(apicode.Unauthorized,
				"this route takes a GitHub-hosted job's Actions OIDC token as an Authorization: Bearer token, and the request presents none"))
			return
		}
		admission := s.Deps.HostedCI
		if !admission.Configured() {
			NameCredential(&s.Deps, r)
			s.WriteHandlerError(w, r, hostedCIRuleRefusal(hostedci.RuleConfigured, (&hostedci.RuleRefusal{Rule: hostedci.RuleConfigured}).Error()))
			return
		}
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		timed.Name(core.CredentialHostedCIToken, nil, r)
		caller, err := admission.Admit(r.Context(), token)
		timed.Stop()
		if err != nil {
			s.WriteHandlerError(w, r, hostedCIAdmissionRefusal(err))
			return
		}
		actor := core.HostedCIActor(caller)
		core.HoldCaller(r.Context(), actor, false)
		accesslog.Note(r.Context(), accesslog.KindService, core.HostedCIServicePrefix+caller.Identity())
		ctx := core.WithHostedCICaller(r.Context(), caller)
		ctx = context.WithValue(ctx, core.ResolvedCallerKey{}, core.ResolvedCaller{Actor: actor})
		handler(w, r.WithContext(ctx))
	}
}

func hostedCIAdmissionRefusal(err error) error {
	var token *hostedci.TokenRefusal
	var rule *hostedci.RuleRefusal
	switch {
	case errors.As(err, &token):
		return core.Errorf(apicode.OIDCTokenInvalid, "hosted CI token rejected (%s)", token.Reason)
	case errors.Is(err, hostedci.ErrIssuerUnavailable):
		return core.Errorf(apicode.OIDCIssuerUnavailable, "the hosted CI token issuer cannot be reached; try again in a minute")
	case errors.As(err, &rule):
		return hostedCIRuleRefusal(rule.Rule, rule.Error())
	}
	return err
}

func hostedCIRuleRefusal(rule, why string) *apicode.Refused {
	return core.Errorf(apicode.HostedCICallerRefused, "hosted CI rule %s refuses this request: %s", rule, why)
}

func hostedCIRefusal(err error) error {
	var input *hostedci.InputError
	var receipt *hostedci.ReceiptError
	switch {
	case errors.As(err, &input):
		return core.Errorf(apicode.HostedCIInput, "%s", input.Reason)
	case errors.As(err, &receipt):
		return core.Errorf(apicode.HostedCIReceiptInvalid, "the receipt %s", receipt.Reason)
	case errors.Is(err, hostedci.ErrRepositoryRefused):
		return hostedCIRuleRefusal(hostedCIRuleRead, "the caller's grant does not read the repository")
	case errors.Is(err, hostedci.ErrScopeRefused):
		return hostedCIRuleRefusal(hostedCIRuleCensus, "the caller's grant does not count the scope")
	case errors.Is(err, hostedci.ErrNotProducer):
		return hostedCIRuleRefusal(hostedCIRuleProducer, "the caller is not the census's producer")
	case errors.Is(err, hostedci.ErrNotServed):
		return core.Errorf(apicode.HostedCINotServed, "Dispatch cannot vouch for its copy of this repository's runs on this deployment: "+
			"no grant reads it, the durable's filter does not name it, the worker has not read the durable yet, or nothing shows "+
			"GitHub names it in the lower case the filter matches. The job reads GitHub instead.")
	case errors.Is(err, hostedci.ErrRequestNotFound):
		return core.Errorf(apicode.HostedCICensusNotFound, "no census request of this job has this id")
	case errors.Is(err, hostedci.ErrCensusNotFound):
		return core.Errorf(apicode.HostedCICensusNotFound, "no census has this id")
	case errors.Is(err, hostedci.ErrReceiptConflict):
		return core.Errorf(apicode.HostedCIReceiptConflict, "the census already published another receipt")
	case errors.Is(err, hostedci.ErrCensusExpired):
		return core.Errorf(apicode.HostedCICensusExpired, "the census's deadline has passed")
	}
	return err
}

func (s *server) hostedCICall(w http.ResponseWriter, r *http.Request) (hostedci.Caller, hostedci.DB, bool) {
	caller, admitted := core.HostedCICallerOf(r.Context())
	if !admitted {
		s.WriteHandlerError(w, r, hostedCIRuleRefusal(hostedci.RuleConfigured, "the request reached the route with no admitted hosted job"))
		return hostedci.Caller{}, nil, false
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return hostedci.Caller{}, nil, false
	}
	return caller, pool, true
}

type hostedCIRegistered struct {
	RequestID string `json:"request_id" description:"The new census request's opaque id: 128 random bits in hex. Only the job that registered it reads it."`
}

type hostedCIReceiptQuery struct {
	RequestID string `query:"request_id" required:"true"`
}

func (s *server) postHostedCIFacts(w http.ResponseWriter, r *http.Request) {
	caller, db, ok := s.hostedCICall(w, r)
	if !ok {
		return
	}
	request := core.V2Body[hostedci.FactsRequest](r)
	if err := request.Check(); err != nil {
		s.WriteHandlerError(w, r, hostedCIRefusal(err))
		return
	}
	facts, err := hostedci.ReadFacts(r.Context(), db, caller, request, s.Clock())
	if err != nil {
		s.WriteHandlerError(w, r, hostedCIRefusal(err))
		return
	}
	core.WriteJSON(w, http.StatusOK, facts)
}

func (s *server) postHostedCICensusRequest(w http.ResponseWriter, r *http.Request) {
	caller, db, ok := s.hostedCICall(w, r)
	if !ok {
		return
	}
	request := core.V2Body[hostedci.CensusRequest](r)
	if err := request.Check(); err != nil {
		s.WriteHandlerError(w, r, hostedCIRefusal(err))
		return
	}
	id, err := hostedci.Register(r.Context(), db, caller, request, s.Clock().Now())
	if err != nil {
		s.WriteHandlerError(w, r, hostedCIRefusal(err))
		return
	}
	core.WriteJSON(w, http.StatusCreated, hostedCIRegistered{RequestID: id})
}

func (s *server) getHostedCICensusRequest(w http.ResponseWriter, r *http.Request) {
	caller, db, ok := s.hostedCICall(w, r)
	if !ok {
		return
	}
	answer, err := hostedci.ReadRequest(r.Context(), db, caller, r.PathValue("request_id"), s.Clock().Now())
	if err != nil {
		s.WriteHandlerError(w, r, hostedCIRefusal(err))
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) putHostedCIReceipt(w http.ResponseWriter, r *http.Request) {
	caller, db, ok := s.hostedCICall(w, r)
	if !ok {
		return
	}
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	body, err := core.ReadBounded(r, hostedCIReceiptLimit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[hostedCIReceiptQuery](r)
	created, err := hostedci.PublishReceipt(r.Context(), db, caller, r.PathValue("census_id"), query.RequestID, body, s.Clock().Now())
	if err != nil {
		s.WriteHandlerError(w, r, hostedCIRefusal(err))
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	core.WriteJSON(w, status, hostedCIPublished{CensusID: r.PathValue("census_id"), Created: created})
}

type hostedCIPublished struct {
	CensusID string `json:"census_id" description:"The census the receipt was published for."`
	Created  bool   `json:"created" description:"True where this request published the receipt (201), false where the census already held the same receipt (200)."`
}
