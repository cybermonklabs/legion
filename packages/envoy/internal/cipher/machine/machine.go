package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/reasoncheck"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

var (
	ErrNotFound                         = errors.New("machine login not found")
	ErrCodeMismatch                     = errors.New("confirmation code does not match")
	ErrAlreadyDecided                   = errors.New("this machine login has already been decided")
	ErrLoginExpired                     = errors.New("this machine login expired before its approver acted on it")
	ErrKeyHoldsLiveCredential           = errors.New("this machine login's key already holds a live launcher credential")
	ErrApproverReplaced                 = errors.New("the account approving this machine login no longer holds its approver's address: another account holds it now")
	ErrApprovalNamesNoAccount           = fmt.Errorf("%w: this approval names no account, and another account has held the address since, so approve it again from Dispatch, which names the account that holds it now", ErrApproverReplaced)
	ErrApprovalCheckedBeforeReplacement = fmt.Errorf("%w: Dispatch checked this approval before another account took the address, so approve it again from Dispatch", ErrApproverReplaced)
	ErrKeyBindsReadToken                = errors.New("a live read token is bound to this machine login's key, and a key that signs launcher proofs is bound to no read token: make a new key and log in with it")
	ErrScopesRequired                   = errors.New("a Dispatch sign-in approval requires scopes")
	ErrScopeNotAsked                    = errors.New("the decision names a scope the sign-in did not ask for")
	ErrMachineLoginTakesNoScopes        = errors.New("a machine login takes no scopes")
	ErrDenialTakesNoScopes              = errors.New("a denial takes no scopes")
	ErrNotLive                          = fmt.Errorf("%w: this machine login's credential is revoked or expired", oauth.ErrLoginEnded)
)

const ApprovalInFlightWindow = 50 * time.Second

func NewApprovalsWithoutGeneration(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_machine_login_approvals_without_generation_total",
		"Machine-login approves that carried no approver_session_generation, from a Dispatch that sends no approver fields; the no-generation fallback (machine.ApprovalInFlightWindow) comes out once it stays at zero.")
}

type RecordWriter interface {
	CreateLogin(ctx context.Context, tx pgx.Tx, body record.Body, dispatchScopes *[]string) error
	DecideLogin(ctx context.Context, tx pgx.Tx, recordID, event, login string, credentialID *string) error
	ExpireLogins(ctx context.Context, tx pgx.Tx, now time.Time) error
}

var errNoRecordWriter = errors.New("machine: a Service writes every machine-login record through a RecordWriter, and none was given")

func New(s Service, records RecordWriter) (*Service, error) {
	if records == nil {
		return nil, errNoRecordWriter
	}
	s.records = records
	return &s, nil
}

type Service struct {
	Store  *store.Store
	Enroll *enroll.Service
	Policy *policy.Current

	Audience           string
	EdgeAudience       string
	Skew               time.Duration
	PendingTTL         time.Duration
	CredentialLifetime time.Duration
	Clock              clock.Clock

	OAuth *oauth.Provider

	Replay func(ctx context.Context, jti string, expires time.Time) (fresh bool, err error)

	ApprovalsWithoutGeneration *metrics.Counter

	records RecordWriter
}

const jtiRetentionMargin = time.Minute

func embeddedJWK(compact string) (json.RawMessage, error) {
	var c struct {
		JTI string `json:"jti"`
	}
	key, err := jws.Verify(jws.StripSpaces(compact), record.RequestTyp, &c, &c.JTI)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", record.ErrRequestInvalid, err)
	}
	raw, err := key.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("%w: public key does not encode", record.ErrRequestInvalid)
	}
	return raw, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s *Service) AtEdge() *Service {
	if s.EdgeAudience == "" {
		return nil
	}
	edge := *s
	edge.Audience = s.EdgeAudience
	return &edge
}

func (s *Service) verifyLauncherRequest(ctx context.Context, compact string, now time.Time, check func(record.RequestObject) error) (record.RequestObject, error) {
	obj, err := s.checkLauncherRequest(compact, now, check)
	if err != nil {
		return record.RequestObject{}, err
	}
	fresh, err := s.Replay(ctx, obj.JTI, obj.Expires.Add(s.Skew+jtiRetentionMargin))
	if err != nil {
		return record.RequestObject{}, err
	}
	if !fresh {
		return record.RequestObject{}, fmt.Errorf("%w: replayed jti", record.ErrRequestInvalid)
	}
	return obj, nil
}

// checkLauncherRequest verifies a new launcher_credential request object: a person's machine login
// or Dispatch sign-in (LoginDevice, and its preflight CheckPersonLogin) and a service's token
// login (TokenLogin). It refuses a reason in which the credential detector finds something that
// looks like a credential with reasoncheck.ErrSuspectedCredential, whose fixed message holds no
// part, length or position of the reason, before the request object's jti, the record a person
// approves or a launcher credential is written (reasoncheck.Check; on a device login the
// provider's transaction, which holds the device code, is then rolled back). A launcher signs an
// empty reason, which passes.
func (s *Service) checkLauncherRequest(compact string, now time.Time, check func(record.RequestObject) error) (record.RequestObject, error) {
	obj, err := record.VerifyRequestObject(compact, s.Audience, s.Skew, now)
	if err != nil {
		return record.RequestObject{}, err
	}
	if len(obj.Details) != 1 || obj.Details[0].Type != record.KindLauncherCredential {
		return record.RequestObject{}, fmt.Errorf("%w: exactly one launcher_credential detail is required", record.ErrRequestInvalid)
	}
	if err := reasoncheck.Check(obj.Reason); err != nil {
		return record.RequestObject{}, err
	}
	if s.Enroll.Projects != nil {
		if err := record.CheckReasonProjects(obj.Reason); err != nil {
			return record.RequestObject{}, err
		}
	}
	if err := check(obj); err != nil {
		return record.RequestObject{}, err
	}
	return obj, nil
}

func (s *Service) CheckPersonLogin(compact, dpopJKT, scope string, now time.Time) error {
	served, err := s.servedScope(scope)
	if err != nil {
		return err
	}
	_, err = s.checkLauncherRequest(compact, now, personLoginCheck(dpopJKT, served))
	return err
}

func (s *Service) LoginDevice(ctx context.Context, form url.Values, userCode string) error {
	tx, ok := oauthstore.TxFrom(ctx)
	if !ok {
		return errors.New("machine: LoginDevice runs in the provider's transaction")
	}
	scope, err := DeviceScope(form)
	if err != nil {
		return err
	}
	if scope, err = s.servedScope(scope); err != nil {
		return err
	}
	now := time.Now()
	compact := form.Get("request")
	obj, err := s.verifyPersonLogin(ctx, compact, now, form.Get("dpop_jkt"), scope)
	if err != nil {
		return err
	}
	var asked *[]string
	if scope == oauthwire.ScopeDispatch {
		actions := slices.Clone(obj.Details[0].Actions)
		if actions == nil {
			actions = []string{}
		}
		asked = &actions
	}
	body := record.Body{
		Request:         compact,
		Approver:        record.CanonicalLogin(obj.LoginHint),
		Enrollment:      record.Enrollment{Kind: "-", RuntimeID: "-", Operator: ""},
		LifetimeSeconds: new(int(s.CredentialLifetime.Seconds())),
		RulesVersion:    s.Policy.Get().Version,
		ExpiresAt:       s.clock().Now().Add(s.PendingTTL).UTC().Truncate(time.Second),
		Code:            userCode,
	}
	return s.records.CreateLogin(ctx, tx, body, asked)
}

func (s *Service) verifyPersonLogin(ctx context.Context, compact string, now time.Time, dpopJKT, scope string) (record.RequestObject, error) {
	return s.verifyLauncherRequest(ctx, compact, now, personLoginCheck(dpopJKT, scope))
}

func personLoginCheck(dpopJKT, scope string) func(record.RequestObject) error {
	return func(obj record.RequestObject) error {
		if obj.Service() != "" {
			return ErrServiceLogsInWithToken
		}
		switch record.CanonicalLogin(obj.LoginHint) {
		case "":
			return fmt.Errorf("%w: login_hint is required for a person's machine login", record.ErrRequestInvalid)
		case record.AnyoneApprover:
			return fmt.Errorf("%w: a person's machine login's login_hint names its operator, never %q", record.ErrRequestInvalid, record.AnyoneApprover)
		}
		if dpopJKT != obj.Thumbprint {
			return fmt.Errorf("%w: dpop_jkt is not the request object's key thumbprint", record.ErrRequestInvalid)
		}
		actions := obj.Details[0].Actions
		switch scope {
		case oauthwire.Scope:
			if actions != nil {
				return &oauth.Refusal{Status: http.StatusBadRequest, Code: "ACTIONS_ON_MACHINE_LOGIN",
					Message: "a machine login's launcher_credential detail carries no actions member, not even an empty list"}
			}
			return nil
		case oauthwire.ScopeDispatch:
			for _, action := range actions {
				if !oauthwire.Consentable(action) {
					return scopeNotConsentable(action)
				}
			}
			return nil
		}
		return scopeInvalid()
	}
}

func (s *Service) ApplyDecision(ctx context.Context, recordID string, approve bool, login, code string, account store.IssuerSubject, generation *int64, scopes *[]string) (state, credentialID string, err error) {
	if approve && generation == nil {
		s.ApprovalsWithoutGeneration.Inc()
	}
	var denier serviceDenier
	if !approve {
		denier = s.readServiceDenier(ctx, recordID, login)
	}
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback(ctx)

	var canonical, storedCode string
	var createdAt time.Time
	var expired bool
	var asked *[]string
	err = tx.QueryRow(ctx, `select body, code, created_at, expires_at <= now(), dispatch_scopes from credential_requests where id=$1 and kind='launcher_credential' for no key update`, recordID).
		Scan(&canonical, &storedCode, &createdAt, &expired, &asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if oauth.NormalizeUserCode(code) != storedCode {
		return "", "", ErrCodeMismatch
	}

	body, err := record.VerifyBodyReproducesID(canonical, recordID)
	if err != nil {
		if errors.Is(err, record.ErrBodyIDMismatch) {
			return "", "", fmt.Errorf("%w: stored body does not reproduce its own id", record.ErrRequestInvalid)
		}
		return "", "", err
	}

	obj, err := record.VerifyStoredRequestObject(body.Request, s.Audience, s.EdgeAudience, s.Skew, createdAt)
	if err != nil {
		return "", "", err
	}
	login, err = body.ApproverLogin(record.KindLauncherCredential, obj.Service(), login, nil)
	if err != nil {
		return "", "", err
	}
	if !approve && obj.Service() != "" {
		switch {
		case denier.err != nil:
			return "", "", denier.err
		case denier.restricted:
			return "", "", errRestrictedDenier
		}
	}
	var decided string
	if err := tx.QueryRow(ctx, `select coalesce((select event from credential_request_events where record_id=$1 and event = any($2)), '')`, recordID, record.TerminalEventNames()).
		Scan(&decided); err != nil {
		return "", "", err
	}
	switch {
	case decided == "expired" || decided == "" && expired:
		return "", "", ErrLoginExpired
	case decided != "":
		return "", "", ErrAlreadyDecided
	}

	if approve && asked != nil && !s.servesDispatchSignIn() {
		return "", "", oauth.DispatchSignInOff()
	}
	approvedScopes, err := decisionScopes(asked, approve, scopes)
	if err != nil {
		return "", "", err
	}

	event := "denied"
	if approve {
		event = "approved"
	}

	var credID *string
	if approve {
		jwk, err := embeddedJWK(body.Request)
		if err != nil {
			return "", "", err
		}
		detail := obj.Details[0]
		if detail.Service != "" {
			return "", "", ErrServiceLogsInWithToken
		}
		if body.LifetimeSeconds == nil {
			return "", "", fmt.Errorf("machine login record has no credential lifetime")
		}
		switch err := store.LockPersonAs(ctx, tx, login, account); {
		case errors.Is(err, store.ErrSubjectReplaced):
			return "", "", ErrApproverReplaced
		case err != nil:
			return "", "", err
		}
		switch {
		case generation != nil:
			checkedBefore, err := store.SubjectReplacedAfter(ctx, tx, login, *generation)
			if err != nil {
				return "", "", err
			}
			if checkedBefore {
				return "", "", ErrApprovalCheckedBeforeReplacement
			}
		case !account.Recorded():
			recent, err := store.SubjectReplacedWithin(ctx, tx, login, ApprovalInFlightWindow)
			if err != nil {
				return "", "", err
			}
			if recent {
				return "", "", ErrApprovalNamesNoAccount
			}
		}
		id, err := s.Enroll.MintLauncherCredentialTx(ctx, tx, login, detail.Identifier, obj.Thumbprint, jwk, recordID,
			s.clock().Now().Add(time.Duration(*body.LifetimeSeconds)*time.Second), account, approvedScopes)
		if enroll.KeyHeld(err) {
			return "", "", ErrKeyHoldsLiveCredential
		}
		if errors.Is(err, enroll.ErrKeyBindsReadToken) {
			return "", "", ErrKeyBindsReadToken
		}
		if err != nil {
			return "", "", err
		}
		idStr := id.String()
		credID = &idStr
	}

	if err := s.records.DecideLogin(ctx, tx, recordID, event, login, credID); store.IsUniqueViolation(err) {
		return "", "", ErrLoginExpired
	} else if err != nil {
		return "", "", err
	}
	if err := s.decideDevice(ctx, tx, body.Code, approve, recordID, credID, approvedScopes, login, obj.Details[0].Identifier); err != nil {
		return "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", err
	}
	if approve {
		return "issued", *credID, nil
	}
	return "denied", "", nil
}

var errRestrictedDenier = projectaccess.NoApprover(record.ErrNotApprover, "a secret or of a service's machine login, so they deny no service's machine login")

type serviceDenier struct {
	restricted bool
	err        error
}

func (s *Service) readServiceDenier(ctx context.Context, recordID, login string) serviceDenier {
	if s.Enroll == nil || s.Enroll.Projects == nil {
		return serviceDenier{}
	}
	var canonical string
	var createdAt time.Time
	err := s.Store.Pool.QueryRow(ctx, `select body, created_at from credential_requests where id=$1 and kind='launcher_credential'`, recordID).
		Scan(&canonical, &createdAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return serviceDenier{}
	case err != nil:
		return serviceDenier{err: err}
	}
	body, err := record.ParseBody(canonical)
	if err != nil {
		return serviceDenier{}
	}
	obj, err := record.VerifyStoredRequestObject(body.Request, s.Audience, s.EdgeAudience, s.Skew, createdAt)
	if err != nil || obj.Service() == "" {
		return serviceDenier{}
	}
	ctx, cancel := s.clock().WithTimeout(ctx, projectaccess.RelayedReadBound)
	defer cancel()
	restricted, err := projectaccess.Restricted(ctx, s.Enroll.Projects, record.CanonicalLogin(login))
	return serviceDenier{restricted: restricted, err: err}
}

func (s *Service) decideDevice(ctx context.Context, tx pgx.Tx, code string, approve bool, recordID string, credID *string, scopes *[]string, login, host string) error {
	if s.OAuth == nil {
		return nil
	}
	claims := oauthwire.Claims{RecordID: recordID, Operator: login, Host: host, DispatchScopes: scopes}
	if credID != nil {
		claims.CredentialID = *credID
	}
	err := s.OAuth.ApproveDevice(oauthstore.WithTx(ctx, tx), code, approve, claims)
	switch {
	case errors.Is(err, oauth2.ErrNotFound):
		return nil
	case errors.Is(err, oauth2.ErrInvalidGrant):
		return ErrLoginExpired
	}
	return err
}

func (s *Service) Refreshed(ctx context.Context, credentialID string) (time.Time, error) {
	tx, err := tokenTx(ctx)
	if err != nil {
		return time.Time{}, err
	}
	var expires time.Time
	err = tx.QueryRow(ctx, `update launcher_credentials set expires_at = now() + make_interval(secs => $2)
		where id = $1 and revoked_at is null and expires_at > clock_timestamp() returning expires_at`, credentialID, s.CredentialLifetime.Seconds()).Scan(&expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotLive
	}
	return expires, err
}

func (s *Service) clock() clock.Clock {
	if s.Clock == nil {
		return clock.Real()
	}
	return s.Clock
}

func (s *Service) Live(ctx context.Context, credentialID string) error {
	if _, err := tokenTx(ctx); err != nil {
		return err
	}
	if err := oauthstore.LockCredential(ctx, credentialID); err != nil {
		if errors.Is(err, oauthstore.ErrCredentialEnded) {
			return ErrNotLive
		}
		return err
	}
	return nil
}

func tokenTx(ctx context.Context) (pgx.Tx, error) {
	tx, ok := oauthstore.TxFrom(ctx)
	if !ok {
		return nil, errors.New("machine: the token hooks run in the provider's transaction")
	}
	return tx, nil
}

func (s *Service) TokenHooks() oauth.TokenHooks {
	var hooks oauth.TokenHooks
	hooks.Before = func(ctx context.Context, grant oauth2.GrantType, extra map[string]any) error {
		login, err := loginOf(extra)
		if err != nil {
			return err
		}
		if login.DispatchScopes != nil && !s.servesDispatchSignIn() {
			return oauth.DispatchSignInOff()
		}
		id := login.CredentialID
		switch grant {
		case oauth2.GrantTypeRefreshToken:
			_, err = s.Refreshed(ctx, id)
			return err
		case oauth2.GrantTypeDeviceCode:
			return s.Live(ctx, id)
		default:
			return fmt.Errorf("machine: a device login has no %q grant", grant)
		}
	}
	hooks.After = func(ctx context.Context, _ oauth2.GrantType, extra map[string]any) (map[string]any, error) {
		login, err := loginOf(extra)
		if err != nil {
			return nil, err
		}
		id := login.CredentialID
		tx, err := tokenTx(ctx)
		if err != nil {
			return nil, err
		}
		var expires time.Time
		var dispatchScopes *[]string
		if err := tx.QueryRow(ctx, `select expires_at, dispatch_scopes from launcher_credentials where id=$1`, id).Scan(&expires, &dispatchScopes); err != nil {
			return nil, err
		}
		fields := map[string]any{oauthwire.ExtraCredentialID: id, oauthwire.ExtraCredentialExpiresAt: expires.UTC().Format(time.RFC3339)}
		if dispatchScopes != nil {
			fields[oauthwire.ExtraDispatchScopes] = *dispatchScopes
		}
		return fields, nil
	}
	return hooks
}

func loginOf(extra map[string]any) (oauthwire.Claims, error) {
	login, err := oauthwire.ReadClaims(extra)
	if err != nil {
		var malformed *oauthwire.ClaimsError
		if errors.As(err, &malformed) && malformed.Names(oauthwire.ClaimCredentialID) {
			return oauthwire.Claims{}, fmt.Errorf("%w: the login's session names no credential: %w", oauth.ErrLoginEnded, err)
		}
		return oauthwire.Claims{}, fmt.Errorf("machine: the login's session claims: %w", err)
	}
	if login.CredentialID == "" {
		return oauthwire.Claims{}, fmt.Errorf("%w: the login's session names no credential", oauth.ErrLoginEnded)
	}
	return login, nil
}

func (s *Service) recordState(ctx context.Context, recordID string) (state, credentialID string, err error) {
	var event string
	var credID *string
	err = s.Store.Pool.QueryRow(ctx, `select event, credential_id from credential_request_events where record_id=$1 and event = any($2)`, recordID, record.TerminalEventNames()).
		Scan(&event, &credID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "pending", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if event == "approved" {
		return "issued", deref(credID), nil
	}
	return event, "", nil
}

type RecordView struct {
	RecordID       string
	Kind           string
	Host           string
	Service        string
	Approver       string
	State          string
	CredentialID   string
	DispatchScopes *[]string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	MachineAccount string
	Thumbprint     string
	DecidedAt      *time.Time
}

func (s *Service) LookupByCode(ctx context.Context, code string) (RecordView, error) {
	code = oauth.NormalizeUserCode(code)
	var id, canonical, approver string
	var createdAt, expiresAt time.Time
	var asked *[]string
	err := s.Store.Pool.QueryRow(ctx, `select id, body, approver, created_at, expires_at, dispatch_scopes from credential_requests
		where code=$1 and kind='launcher_credential' order by created_at desc limit 1`, code).
		Scan(&id, &canonical, &approver, &createdAt, &expiresAt, &asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.lookupSignInApprove(ctx, code)
	}
	if err != nil {
		return RecordView{}, err
	}
	body, err := record.ParseBody(canonical)
	if err != nil {
		return RecordView{}, err
	}
	obj, err := record.VerifyStoredRequestObject(body.Request, s.Audience, s.EdgeAudience, s.Skew, createdAt)
	if err != nil {
		return RecordView{}, err
	}
	detail := obj.Details[0]
	state, credentialID, err := s.recordState(ctx, id)
	if err != nil {
		return RecordView{}, err
	}
	return RecordView{
		Kind:     record.KindLauncherCredential,
		RecordID: id, Host: detail.Identifier, Service: detail.Service, Approver: approver,
		State: state, CredentialID: credentialID, DispatchScopes: asked, CreatedAt: createdAt, ExpiresAt: expiresAt,
	}, nil
}

func (s *Service) ExpirePending(ctx context.Context, now time.Time) error {
	return pgx.BeginFunc(ctx, s.Store.Pool, func(tx pgx.Tx) error {
		return s.records.ExpireLogins(ctx, tx, now)
	})
}
