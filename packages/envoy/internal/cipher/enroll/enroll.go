package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	ErrUnauthenticated        = errors.New("launcher credential is not valid")
	ErrOperatorMismatch       = errors.New("this launcher credential enrols a different operator")
	ErrAlreadyEnrolled        = errors.New("this runtime is already enrolled and live")
	ErrPodIdentity            = errors.New("the projected token does not identify this pod")
	ErrPodTokenExpired        = errors.New("the projected token has expired")
	ErrNotLive                = errors.New("enrollment is not live")
	ErrInvalidSlot            = errors.New("a slot is only for a pod enrollment and must match ^[a-z][a-z0-9-]{0,62}$")
	ErrNoCredential           = errors.New("no such machine login")
	ErrNotApprover            = errors.New("only the person who approved a person's machine login may revoke it, and only the person a pod acts for (BROKER_POD_OPERATORS' person, or the owner of a person's pod) may revoke that pod's login")
	ErrInvalidClaim           = errors.New("a claim is only for a pod a launcher enrols and must match ^[a-z][a-z0-9-]{0,127}$")
	ErrNotEnrollingCredential = errors.New("only the machine login that made this enrollment may end it")
	ErrPodTokenRequired       = errors.New("a pod enrollment's renewal must carry its projected token")
	ErrPodSelfEnrollOnly      = errors.New("a pod's own machine login enrols that pod alone")
	ErrPodSelfEnrollNoSession = errors.New("a pod enrolling itself states no session name")
	ErrSessionInvalid         = errors.New("an enrolment's session name breaks the broker's rule for one: " + exchange.SessionRule + "; and " + exchange.ReceiptSessionRule)
	ErrSessionReserved        = errors.New("a session name opening " + oauthwire.PersonPodSessionPrefix + " is the broker's name for a person's pod, which no enrolment states for itself")
	ErrPodNotLaunched         = errors.New("this machine login does not launch the pods of that service account")
	ErrMachineLoginEnded      = errors.New("the machine login that enrolled this session has ended")
	ErrSignInCredentialEnded  = errors.New("the sign-in that enrolled this session has ended: its credential lapsed with no new trade of the person's identity, or its machine's account is no longer listed for its service")
	ErrSessionHeld            = errors.New("another identity holds this session name")
	ErrKeyBindsReadToken      = errors.New("a live read token is bound to this key, and a key that signs launcher proofs binds no read token")
	ErrRestrictedMember       = errors.New("a restricted member's machine login enrolls no session, and the broker releases no secret to that person's agents")
	ErrProjectsInvalid        = errors.New("projects is a list of at most 16 Dispatch project keys, each once")
	ErrProjectsNeedAPerson    = errors.New("only a session or a pod that acts for a person names projects")
	ErrProjectsUnchecked      = errors.New("the broker could not check the session's projects with Dispatch")
	ErrProjectNotVisible      = errors.New("the session names a project its person cannot see")
	ErrProjectsRequired       = errors.New("a restricted member's session names its projects: set AGENT_SECRETS_PROJECTS to the projects this session works on")
)

func KeyHeld(err error) bool {
	return store.IsUniqueViolation(err)
}

type Credential struct {
	ID        uuid.UUID
	Operator  *string
	Service   *string
	Host      string
	Subject   *string
	PodUID    string
	Issuer    *string
	Recipient *podperson.Recipient
}

type LiveCredential struct {
	ID               uuid.UUID
	Host             string
	Service          *string
	Subject          *string
	DispatchScopes   *[]string
	Person           *string `db:"-"`
	Reason           string  `db:"-"`
	ApprovedBy       string
	IssuedAt         time.Time
	ExpiresAt        time.Time
	Expired          bool
	Issuer, Operator *string
	ManagedRecipient bool
}

type Enrollment struct {
	ID           uuid.UUID
	Kind         string
	RuntimeID    string
	Operator     *string
	Thumbprint   string
	SessionID    *string
	PodToken     string
	Slot         string
	Subject      *string
	LeaseExpires time.Time
	Existing     bool
	Projects     []string
	Claim        string
	carry        *string
	name         *string
	launcher     *string
	owner        *string
	issuer       *string
	personPod    personPodNaming
	recipient    *podperson.Recipient
	legacyBorn   *time.Time
}

type personPodNaming int

const (
	notPersonPod personPodNaming = iota
	personPodForUID
	personPodForSession
)

type SessionBinder interface {
	BindSession(ctx context.Context, session, principal string, fixed bool, expires time.Time) (string, error)
	PairedWith(principal string) []string
	DeclaresHandover(session, from, to string) bool
}

type PendingEnder interface {
	EndPendingRequests(ctx context.Context, tx pgx.Tx, enrollmentID, actor, reason string) (int, error)
}

var errNoPendingEnder = errors.New("enroll: a Service ends an enrollment's pending requests through a PendingEnder, and none was given")

func New(s *Service, pending PendingEnder) (*Service, error) {
	if pending == nil {
		return nil, errNoPendingEnder
	}
	s.pending = pending
	return s, nil
}

type ServiceLogin struct {
	Service string
	Issuers []string
}

type Service struct {
	Store   *store.Store
	Lease   time.Duration
	Carry   time.Duration
	Pod     identity.PodVerifier
	Issuers []oidc.NamedIssuer

	Projects projectaccess.Access

	Sessions SessionBinder

	Chain *record.ChainVerifier

	ServiceLogins     map[string]ServiceLogin
	PodOperators      map[string]string
	Persons           *podperson.Persons
	ServicesByAccount map[string]string
	ServiceEnrollers  map[string][]string
	Subjects          identity.Subjects
	Policy            *exchange.Set

	// PodEnrollmentRegistrars restricts selected pod accounts to one launcher subject and
	// the single issuer in their exchange entry, instead of any launcher of the same service.
	PodEnrollmentRegistrars map[string]string

	jtiPruneMu    sync.Mutex
	jtiPruneAfter time.Time

	testConflictHook func()

	pending PendingEnder
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (s *Service) mintLauncherCredential(ctx context.Context, db oauthstore.Querier, operator, service *string, host, thumbprint string, jwk json.RawMessage, recordID string, expires time.Time, approver store.IssuerSubject, dispatchScopes *[]string) (uuid.UUID, error) {
	if operator != nil {
		operator = new(record.CanonicalLogin(*operator))
	}
	if err := keyBindsReadToken(ctx, db, thumbprint); err != nil {
		return uuid.Nil, err
	}
	id := uuid.New()
	_, err := db.Exec(ctx, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, record_id, expires_at, approver_issuer, approver_subject, dispatch_scopes)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		id, operator, service, host, thumbprint, []byte(jwk), nullable(recordID), expires, nullable(approver.Issuer), nullable(approver.Subject), dispatchScopes)
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func keyBindsReadToken(ctx context.Context, db oauthstore.Querier, thumbprint string) error {
	held, err := oauthstore.KeyHoldsReadToken(ctx, db, thumbprint)
	if err != nil {
		return err
	}
	if held {
		return fmt.Errorf("%w: the key %s", ErrKeyBindsReadToken, thumbprint)
	}
	return nil
}

func (s *Service) MintLauncherCredentialTx(ctx context.Context, tx pgx.Tx, operator, host, thumbprint string, jwk json.RawMessage, recordID string, expires time.Time, approver store.IssuerSubject, dispatchScopes *[]string) (uuid.UUID, error) {
	return s.mintLauncherCredential(ctx, tx, &operator, nil, host, thumbprint, jwk, recordID, expires, approver, dispatchScopes)
}

type TokenLogin struct {
	Subject, Service, Host, PodUID string
	Operator                       string
	Issuer                         string
	TokenExpires                   time.Time
	Thumbprint                     string
	JWK                            json.RawMessage
	Expires                        time.Time
	Recipient                      *podperson.Recipient
}

func (s *Service) IssueTokenLogin(ctx context.Context, login TokenLogin) (uuid.UUID, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	id, err := s.IssueTokenLoginTx(ctx, tx, login)
	if err != nil {
		return uuid.Nil, err
	}
	return id, tx.Commit(ctx)
}

func (s *Service) IssueTokenLoginTx(ctx context.Context, tx pgx.Tx, login TokenLogin) (uuid.UUID, error) {
	var operator *string
	if login.Operator != "" {
		operator = new(record.CanonicalLogin(login.Operator))
	}
	if managed := login.Recipient; managed != nil && !managed.IsEngineering() {
		if err := store.LockPersonAs(ctx, tx, managed.Owner, store.IssuerSubject{Issuer: managed.OwnerIssuer, Subject: managed.OwnerSubject}); err != nil {
			if errors.Is(err, store.ErrSubjectReplaced) {
				return uuid.Nil, podperson.ErrManagedPodUnverified
			}
			return uuid.Nil, err
		}
		subject, err := s.Store.LiveVerifiedSubject(oauthstore.WithTx(ctx, tx), managed.Owner, managed.OwnerIssuer)
		if err != nil {
			return uuid.Nil, err
		}
		if subject == "" || subject != managed.OwnerSubject {
			return uuid.Nil, podperson.ErrManagedPodUnverified
		}
	}
	if err := keyBindsReadToken(ctx, tx, login.Thumbprint); err != nil {
		return uuid.Nil, err
	}
	conflict := `(subject) where subject is not null and pod_uid is null and revoked_at is null`
	if login.PodUID != "" {
		conflict = `(subject, pod_uid) where subject is not null and pod_uid is not null and revoked_at is null`
		if _, err := tx.Exec(ctx, `update launcher_credentials set pod_uid=$1
			where subject=$2 and key_thumbprint=$3 and pod_uid is null and revoked_at is null
			  and not exists (select 1 from launcher_credentials held
				where held.subject=$2 and held.pod_uid=$1 and held.revoked_at is null)`,
			login.PodUID, login.Subject, login.Thumbprint); err != nil {
			return uuid.Nil, err
		}
	}
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, record_id, subject, pod_uid, issuer, expires_at, managed_recipient)
		values ($1, $2, $3, $4, $5, $6, null, $7, nullif($8::text,''), nullif($9::text,''), $10, $11)
		on conflict `+conflict+`
		do update set operator=excluded.operator, service=excluded.service, host=excluded.host,
			key_thumbprint=excluded.key_thumbprint, public_jwk=excluded.public_jwk,
			pod_uid=excluded.pod_uid, issuer=excluded.issuer, expires_at=excluded.expires_at, managed_recipient=excluded.managed_recipient
		where launcher_credentials.managed_recipient is null or launcher_credentials.managed_recipient=excluded.managed_recipient
		returning id`,
		uuid.New(), operator, login.Service, login.Host, login.Thumbprint, []byte(login.JWK), login.Subject, login.PodUID, login.Issuer, login.Expires, login.Recipient).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, podperson.ErrManagedPodUnverified
		}
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `insert into audit (kind, actor, detail) values ('launcher_credential.token_login',$1,
		jsonb_strip_nulls(jsonb_build_object('credential_id',$2::text,'service',$3::text,'subject',$4::text,'pod_uid',nullif($5::text,''),
			'operator',nullif($6::text,''),'issuer',nullif($7::text,''),'key_thumbprint',$8::text,'expires_at',$9::timestamptz,'token_expires_at',$10::timestamptz)))`,
		record.LauncherActor(id.String()), id.String(), login.Service, login.Subject, login.PodUID, login.Operator, login.Issuer,
		login.Thumbprint, login.Expires, login.TokenExpires); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func NewChainVerifier(st *store.Store, audience string, skew time.Duration) *record.ChainVerifier {
	return st.ChainVerifier(record.KindLauncherCredential, audience, skew)
}

func (s *Service) AuthenticateLauncher(ctx context.Context, lid string) (string, bool, error) {
	if _, err := uuid.Parse(lid); err != nil {
		return "", false, nil
	}
	var thumbprint string
	var recordID, service, subject, issuer, operator *string
	var dispatchScopes *[]string
	var expiresAt time.Time
	var managed bool
	err := s.Store.Pool.QueryRow(ctx, `select key_thumbprint, record_id, service, subject, issuer, operator, dispatch_scopes, expires_at, managed_recipient is not null
		from launcher_credentials where id=$1 and revoked_at is null`, lid).
		Scan(&thumbprint, &recordID, &service, &subject, &issuer, &operator, &dispatchScopes, &expiresAt, &managed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !expiresAt.After(time.Now()) || dispatchScopes != nil {
		return "", false, nil
	}
	if !proof.MatchesPresentedKey(ctx, thumbprint) {
		return thumbprint, true, nil
	}
	if subject != nil {
		if loginOperator(service) == podperson.EngineeringLoginService {
			return thumbprint, managed && operator == nil, nil
		}
		if *service == podperson.LoginService {
			snapshot := s.Persons.SnapshotForRecipient(s.issuerName(issuer), *subject, loginOperator(operator), managed)
			if err := snapshot.Err(); err != nil {
				if errors.Is(err, podperson.ErrRosterUnavailable) {
					return thumbprint, false, err
				}
				return "", false, nil
			}
			return thumbprint, true, nil
		}
		if !s.tokenLoginListed(*subject, *service, issuer, operator) {
			return "", false, nil
		}
		return thumbprint, true, nil
	}
	if recordID == nil {
		return "", false, nil
	}
	if _, err := s.Chain.Verify(ctx, *recordID); err != nil {
		if errors.Is(err, record.ErrChainBroken) {
			return "", false, nil
		}
		return "", false, err
	}
	return thumbprint, true, nil
}

func (s *Service) tokenLoginListed(subject, service string, issuer, operator *string) bool {
	if read := s.Subjects.ReadSubject(subject); read.Kind != identity.SubjectOther {
		listing, listed := s.Policy.Listed(read.Principal)
		return listed && listing.Service == service
	}
	login, found := s.ServiceLogins[subject]
	if !found {
		return false
	}
	return login.Service == service && s.loginIssuerNamed(login.Issuers, issuer)
}

func (s *Service) personPodSnapshot(cred Credential) podperson.RosterSnapshot {
	return s.Persons.SnapshotForRecipient(s.issuerName(cred.Issuer), *cred.Subject, *cred.Operator, cred.Recipient != nil)
}

func (s *Service) issuerName(url *string) string {
	name, _ := oidc.IssuerName(s.Issuers, url)
	return name
}

func (s *Service) loginIssuerNamed(names []string, issuer *string) bool {
	name, ok := oidc.IssuerName(s.Issuers, issuer)
	return ok && oidc.NamesIssuer(names, name)
}

func (s *Service) IssuerURL(name string) (url string, ok bool) {
	for _, issuer := range s.Issuers {
		if issuer.Name == name && issuer.URL != "" {
			return issuer.URL, true
		}
	}
	return "", false
}

func (s *Service) CredentialForKey(ctx context.Context, id, thumbprint string) (Credential, error) {
	var cred Credential
	err := s.Store.Pool.QueryRow(ctx, `select id, operator, service, host, subject, coalesce(pod_uid,''), issuer, managed_recipient
		from launcher_credentials where id=$1 and key_thumbprint=$2`, id, thumbprint).
		Scan(&cred.ID, &cred.Operator, &cred.Service, &cred.Host, &cred.Subject, &cred.PodUID, &cred.Issuer, &cred.Recipient)
	if errors.Is(err, pgx.ErrNoRows) {
		return Credential{}, ErrNoCredential
	}
	if err != nil {
		return Credential{}, err
	}
	return cred, nil
}

// Create records in as an enrollment. Its session, the name a caller states or the name the broker
// gives a person's pod, is where the broker sends the receipt for each of its requests, through
// Envoy's listener, so Create takes only a name exchange.ReceiptSession takes.
func (s *Service) Create(ctx context.Context, cred Credential, in Enrollment) (Enrollment, error) {
	if in.Slot != "" && (in.Kind != "pod" || !record.ValidSlot(in.Slot)) {
		return Enrollment{}, ErrInvalidSlot
	}
	if in.Claim != "" && (in.Kind != "pod" || !claimPattern.MatchString(in.Claim)) {
		return Enrollment{}, ErrInvalidClaim
	}
	if in.SessionID != nil && exchange.PersonPodNamed(*in.SessionID) {
		return Enrollment{}, ErrSessionReserved
	}
	if in.SessionID != nil && *in.SessionID != "" && !exchange.ReceiptSession(*in.SessionID) {
		return Enrollment{}, ErrSessionInvalid
	}
	if in.Operator != nil && (cred.Operator == nil || record.CanonicalLogin(*in.Operator) != *cred.Operator) {
		return Enrollment{}, ErrOperatorMismatch
	}
	if cred.Recipient == nil && s.RetiredPersonPod(cred.Issuer, cred.Service, cred.Subject) {
		return Enrollment{}, podperson.ErrManagedPodUnverified
	}
	in.Operator = cred.Operator
	var snapshot *podperson.RosterSnapshot
	if s.podPersonLogin(cred) {
		captured := s.personPodSnapshot(cred)
		snapshot = &captured
		if err := snapshot.Err(); errors.Is(err, podperson.ErrRosterUnavailable) {
			return Enrollment{}, err
		}
	}
	if !s.authorized(cred, in.Kind, in.Operator, snapshot) {
		return Enrollment{}, ErrOperatorMismatch
	}
	in.Subject = nil
	if in.Kind == "session" && s.machineCredential(cred) {
		in.Subject = cred.Subject
	}
	if in.Kind == "pod" {
		claims, err := s.verifyPodToken(ctx, in.PodToken)
		if err != nil {
			return Enrollment{}, err
		}
		if claims.PodUID != in.RuntimeID {
			return Enrollment{}, ErrPodIdentity
		}
		if err := s.podUnderTokenLogin(cred, claims, in); err != nil {
			return Enrollment{}, err
		}
		issuer, ok := s.IssuerURL(claims.Issuer)
		if !ok {
			return Enrollment{}, fmt.Errorf("enroll: the pod's token is of the issuer %q, which the broker's BROKER_K8S_OIDC_ISSUER issuers do not hold, so its enrollment cannot record its issuer", claims.Issuer)
		}
		in.Subject, in.issuer = &claims.Subject, &issuer
		if cred.Recipient != nil {
			assigned, err := s.checkManagedRecipient(ctx, in.PodToken, claims, cred.Issuer, cred.Subject, cred.Operator, cred.PodUID, cred.Recipient)
			if err != nil {
				return Enrollment{}, err
			}
			in.recipient = cred.Recipient
			in.SessionID = &cred.Recipient.Session
			switch {
			case cred.Recipient.IsEngineering():
				if cred.Operator != nil || len(in.Projects) != 0 || in.Slot != "" {
					return Enrollment{}, podperson.ErrManagedPodUnverified
				}
			case assigned.Session != "" && assigned.Session == cred.Recipient.Session:
				in.personPod = personPodForSession
			default:
				name, err := personPodSessionName(claims.PodUID)
				if err != nil {
					return Enrollment{}, err
				}
				in.SessionID, in.personPod = &name, personPodForUID
			}
		} else if s.podPersonLogin(cred) {
			sandbox, born, err := s.podOwnerNow(ctx, in.PodToken, claims, *cred.Operator, *snapshot)
			if err != nil {
				return Enrollment{}, err
			}
			if !born.IsZero() {
				in.legacyBorn = &born
			}
			name, err := personPodSessionName(claims.PodUID)
			if err != nil {
				return Enrollment{}, err
			}
			if recorded := sandbox.Recorded(); exchange.ValidSession(recorded) {
				in.SessionID, in.personPod = &recorded, personPodForSession
			} else {
				in.SessionID, in.personPod = &name, personPodForUID
			}
		} else if err := s.Persons.RequireOrdinaryPod(ctx, in.PodToken, claims); err != nil {
			return Enrollment{}, err
		}
	}
	in.Projects = slices.Sorted(slices.Values(in.Projects))
	if len(in.Projects) == 0 {
		in.Projects = nil
	}
	if err := checkProjectList(in); err != nil {
		return Enrollment{}, err
	}
	if err := s.checkMember(ctx, cred, in); err != nil {
		return Enrollment{}, err
	}
	if err := s.checkProjects(ctx, in); err != nil {
		return Enrollment{}, err
	}
	in.carry, in.name = s.carryPrincipal(cred, in), s.namePrincipal(cred, in)
	if in.Kind == "pod" {
		in.launcher = cred.Subject
	}
	in.owner = s.ownerKey(cred, in)
	in.ID = uuid.New()
	in.LeaseExpires = time.Now().Add(s.Lease).Truncate(time.Microsecond)

	const maxAttempts = 3
	for range maxAttempts {
		result, retry, err := s.createAttempt(ctx, cred, in)
		if retry {
			continue
		}
		return result, err
	}
	return Enrollment{}, fmt.Errorf("create enrollment: exhausted retries after concurrent changes to runtime %s", in.RuntimeID)
}

func (s *Service) checkMember(ctx context.Context, cred Credential, in Enrollment) error {
	if s.Projects == nil || in.Operator == nil || s.signInCredential(cred.Subject) {
		return nil
	}
	restricted, err := projectaccess.Restricted(ctx, s.Projects, *in.Operator)
	switch {
	case err != nil:
		return err
	case restricted:
		return fmt.Errorf("%w: %s is a restricted member", ErrRestrictedMember, *in.Operator)
	}
	return nil
}

func checkProjectList(in Enrollment) error {
	if err := oauthwire.ValidProjects(in.Projects); err != nil {
		return fmt.Errorf("%w: %v", ErrProjectsInvalid, err)
	}
	if len(in.Projects) > 0 && in.Operator == nil {
		return ErrProjectsNeedAPerson
	}
	return nil
}

func (s *Service) checkProjects(ctx context.Context, in Enrollment) error {
	if s.Projects == nil || in.Operator == nil {
		if len(in.Projects) > 0 {
			return fmt.Errorf("%w: this broker holds no client of Dispatch's project access (BROKER_PROJECT_ACCESS_URL)", ErrProjectsUnchecked)
		}
		return nil
	}
	err := projectaccess.ListAllowed(ctx, s.Projects, *in.Operator, in.Projects)
	var unseen *projectaccess.NotVisibleError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &unseen):
		return fmt.Errorf("%w: %s", ErrProjectNotVisible, unseen.Project)
	case errors.Is(err, projectaccess.ErrListRequired):
		return ErrProjectsRequired
	case errors.Is(err, projectaccess.ErrUnchecked) && len(in.Projects) == 0:
		slog.WarnContext(ctx, "broker: a session naming no project enrolled unchecked, since Dispatch could not be asked what kind of member its person is",
			"person", *in.Operator, "runtime_id", in.RuntimeID, "error", err)
		return nil
	case errors.Is(err, projectaccess.ErrUnknownMemberKind):
		err = &projectaccess.UnreadKindError{Err: err}
	}
	return fmt.Errorf("%w: %w", ErrProjectsUnchecked, err)
}

func (s *Service) createAttempt(ctx context.Context, cred Credential, in Enrollment) (result Enrollment, retry bool, err error) {
	tx, err := s.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return Enrollment{}, false, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `select 1 from launcher_credentials where id=$1 and revoked_at is null
		and managed_recipient is not distinct from $2::jsonb for share`, cred.ID, cred.Recipient).Scan(nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return Enrollment{}, false, ErrUnauthenticated
	}
	if err != nil {
		return Enrollment{}, false, err
	}
	if in.legacyBorn != nil && s.RetiredPersonPod(in.issuer, cred.Service, in.Subject) {
		return Enrollment{}, false, podperson.ErrManagedPodUnverified
	}
	taken, err := s.bindSessionName(ctx, tx, in)
	if err != nil {
		return Enrollment{}, false, err
	}
	_, err = tx.Exec(ctx, `insert into enrollments (id, kind, runtime_id, slot, operator, thumbprint, session_id, carry_principal, subject, launcher_credential_id, lease_expires_at, claim, owner, projects, issuer, managed_recipient, legacy_pod_created_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,coalesce($14::text[], '{}'),$15,$16,$17)`,
		in.ID, in.Kind, in.RuntimeID, in.Slot, in.Operator, in.Thumbprint, in.SessionID, in.carry, in.Subject, cred.ID, in.LeaseExpires, nullable(in.Claim), in.owner, in.Projects, in.issuer, in.recipient, in.legacyBorn)
	if store.IsUniqueViolation(err) {
		if err := tx.Rollback(ctx); err != nil {
			return Enrollment{}, false, err
		}
		if s.testConflictHook != nil {
			s.testConflictHook()
		}
		return s.recoverConflict(ctx, cred, in)
	}
	if err != nil {
		return Enrollment{}, false, err
	}
	if _, err := tx.Exec(ctx, `insert into audit (kind, enrollment_id, actor, detail) values ('enrollment.created',$1,$2,
		jsonb_strip_nulls(jsonb_build_object('kind',$3::text,'runtime_id',$4::text,'thumbprint',$5::text,'slot',nullif($6::text,''),'claim',nullif($7::text,''))))`,
		in.ID, record.LauncherActor(cred.ID.String()), in.Kind, in.RuntimeID, in.Thumbprint, in.Slot, in.Claim); err != nil {
		return Enrollment{}, false, err
	}
	var paired []string
	if s.Sessions != nil && in.name != nil {
		paired = s.Sessions.PairedWith(*in.name)
	}
	if err := s.adopt(ctx, tx, in, paired, record.LauncherActor(cred.ID.String())); err != nil {
		return Enrollment{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Enrollment{}, false, err
	}
	switch {
	case taken != "" && s.Sessions.DeclaresHandover(*in.SessionID, taken, *in.name):
		slog.Info("broker: an enrollment took a session name as BROKER_SESSION_HANDOVERS declares",
			"session", *in.SessionID, "from", taken, "to", *in.name, "enrollment", in.ID)
	case taken != "" && oauthstore.SignInOfPerson(taken, *in.name):
		slog.Warn("broker: an enrollment took a session name from a Dispatch sign-in of its own person",
			"session", *in.SessionID, "from", taken, "to", *in.name, "enrollment", in.ID)
	case taken != "":
		slog.Warn("broker: an enrollment took a session name from the account paired with its own",
			"session", *in.SessionID, "from", taken, "to", *in.name, "enrollment", in.ID)
	}
	return in, false, nil
}

func (s *Service) bindSessionName(ctx context.Context, tx pgx.Tx, in Enrollment) (string, error) {
	if s.Sessions == nil || in.name == nil {
		return "", nil
	}
	taken, err := s.Sessions.BindSession(oauthstore.WithTx(ctx, tx), *in.SessionID, *in.name, false, in.LeaseExpires)
	var held *oauthstore.SessionHeldError
	if errors.As(err, &held) {
		return "", &sessionHeldError{held: held, text: fmt.Sprintf("%s: %s, held by %s. Enrol under a name of your own.", ErrSessionHeld, *in.SessionID, held.HolderKind(*in.name))}
	}
	if err != nil {
		return "", fmt.Errorf("bind the enrollment's session name: %w", err)
	}
	return taken, nil
}

type sessionHeldError struct {
	held *oauthstore.SessionHeldError
	text string
}

func (e *sessionHeldError) Error() string { return e.text }

func (e *sessionHeldError) Unwrap() []error { return []error{ErrSessionHeld, e.held} }

func (s *Service) carryPrincipal(cred Credential, in Enrollment) *string {
	if in.SessionID == nil || *in.SessionID == "" || in.recipient.IsEngineering() {
		return nil
	}
	if in.Kind == "pod" && in.Subject != nil && in.personPod != personPodForSession {
		switch {
		case cred.Subject == nil:
			return nil
		case in.personPod == personPodForUID:
			return nullable(exchange.BoundToPod(s.Subjects.PodPrincipal(*in.Subject), in.RuntimeID, record.CanonicalLogin(loginOperator(cred.Operator))))
		}
		return nullable(exchange.LaunchedBy(s.Subjects.PodPrincipal(*in.Subject), s.Subjects.PodPrincipal(*cred.Subject)))
	}
	return s.namePrincipal(cred, in)
}

func (s *Service) namePrincipal(cred Credential, in Enrollment) *string {
	if in.SessionID == nil || *in.SessionID == "" {
		return nil
	}
	return nullable(NamePrincipal(s.Subjects, NameRow{Kind: in.Kind, Operator: loginOperator(in.Operator),
		Subject: loginOperator(in.Subject), LauncherService: loginOperator(cred.Service), Session: *in.SessionID}))
}

// NameRow is what an enrollment's row records that decides whose its session name is
// (NamePrincipal): its kind; the person it acts for (operator), "" for none; its subject, a pod's
// account or the machine subject of a machine's own session, "" for none; the service of its
// launcher credential, "" for none; and the session it records, "" for none.
type NameRow struct {
	Kind, Operator, Subject, LauncherService, Session string
}

// NamePrincipal is the principal the session name of the enrollment row records binds to. For a
// pod whose row records its account (Subject) it is that account's
// (identity.Subjects.PodPrincipal), also under a person's login, except for a person's pod named
// for the session its Sandbox recorded, which is the person's: a pod under a person's pod login
// (podperson.LoginService) whose session is not the broker's name for the pod
// (exchange.PersonPodNamed). Otherwise it is the person's for an enrollment under a person's login
// (exchange.PersonPrincipal of the canonical login), a pod whose row records no account included,
// and the machine's for a machine's own session. It is "" for any other enrollment. Only the pod's
// account's and the machine's principal are read from subjects: where subjects is nil, those
// answers are "", and an enrollment whose name is the person's still answers the person.
//
// Create binds an enrollment's name to it (namePrincipal), and package requests reads with it
// whether another principal holds the name an ended request named, so the two read one rule.
func NamePrincipal(subjects identity.Subjects, row NameRow) string {
	namedForItsSession := row.Operator != "" && row.LauncherService == podperson.LoginService &&
		row.Session != "" && !exchange.PersonPodNamed(row.Session)
	switch {
	case row.Kind == "pod" && row.Subject != "" && !namedForItsSession:
		if subjects == nil {
			return ""
		}
		return subjects.PodPrincipal(row.Subject)
	case row.Operator != "":
		return exchange.PersonPrincipal(record.CanonicalLogin(row.Operator))
	case subjects == nil || row.Kind != "session" || row.Subject == "":
		return ""
	}
	if read := subjects.ReadSubject(row.Subject); read.Kind == identity.SubjectMachine {
		return read.Principal
	}
	return ""
}

var claimPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

const claimOwnerPrefix = "claim:"

func (s *Service) ownerKey(cred Credential, in Enrollment) *string {
	switch {
	case cred.Operator != nil:
		return nullable(exchange.PersonPrincipal(*cred.Operator))
	case cred.Service == nil:
		return nil
	case in.Kind == "pod" && in.Claim != "" && cred.Subject != nil:
		return new(claimOwnerPrefix + *cred.Subject + "/" + in.Claim)
	case in.Kind == "pod" && in.Slot != "":
		return new("machine:" + *cred.Service + "/" + in.RuntimeID + "/" + in.Slot)
	case in.Kind == "pod":
		return new("machine:" + *cred.Service + "/" + in.RuntimeID)
	case s.machineCredential(cred):
		return new("machine:" + *cred.Service + "/" + *cred.Subject)
	}
	return nil
}

const holdsForItsSession = `exists (select 1 from grants g where g.enrollment_id=e.id and g.revoked_at is null and coalesce(g.expires_at, 'infinity'::timestamptz) > now())
				or exists (select 1 from requests r where r.enrollment_id=e.id and r.state='pending')`

const carriesForItsSession = `(e.revoked_at is null or e.dormant_since is not null) and (` + holdsForItsSession + `)`

func (s *Service) adopt(ctx context.Context, tx pgx.Tx, in Enrollment, paired []string, actor string) error {
	claim := in.owner
	if claim != nil && !strings.HasPrefix(*claim, claimOwnerPrefix) {
		claim = nil
	}
	if in.carry == nil && claim == nil {
		return nil
	}
	if in.carry != nil {
		if err := store.LockSession(ctx, tx, *in.SessionID, *in.carry); err != nil {
			return err
		}
	}
	var carries, legacy []string
	var launcher *string
	if in.carry != nil {
		carries = []string{*in.carry}
		if in.Kind == "pod" && in.launcher != nil && in.personPod == notPersonPod {
			legacy, launcher = slices.Concat([]string{*in.name}, paired), in.launcher
			for _, account := range paired {
				carries = append(carries, exchange.LaunchedBy(account, s.Subjects.PodPrincipal(*in.launcher)))
			}
		}
	}
	const ofThisSession = `e.session_id=$2 and (e.carry_principal = any($1::text[])
				or (e.carry_principal = any($5::text[]) and e.kind='pod' and exists (select 1 from launcher_credentials c
					where c.id=e.launcher_credential_id and c.subject=$6::text)))`
	rows, err := tx.Query(ctx, `select e.id, e.dormant_since is not null,
			coalesce(`+ofThisSession+`, false),
			coalesce(`+ofThisSession+`, false) and `+carriesForItsSession+`
		from enrollments e
		where e.id <> $3
			and ((`+ofThisSession+`
					and ($7::text = 'pod' or e.kind <> 'pod' or e.revoked_at is not null)
					and (`+carriesForItsSession+`
						or exists (select 1 from withheld_secrets w where w.enrollment_id=e.id)))
				or (e.owner=$4 and e.owner like '`+claimOwnerPrefix+`%' and e.dormant_since is not null
					and (`+holdsForItsSession+`)))
		order by e.id for update of e`, carries, in.SessionID, in.ID, claim, legacy, launcher, in.Kind)
	if err != nil {
		return err
	}
	type predecessor struct {
		ID      uuid.UUID
		Dormant bool
		Session bool
		Carries bool
	}
	predecessors, err := pgx.CollectRows(rows, pgx.RowToStructByPos[predecessor])
	if err != nil {
		return err
	}
	for _, from := range predecessors {
		rule := "session"
		if !from.Session {
			rule = "claim"
		}
		var grants, requests, withheld int64
		if from.Carries || !from.Session {
			grants, requests, err = moveHeld(ctx, tx, from.ID, in.ID, actor, !from.Session, in.SessionID)
			if err != nil {
				return err
			}
		}
		if from.Session {
			moved, err := tx.Exec(ctx, `with moved as (
					delete from withheld_secrets where enrollment_id=$1 returning name, created_at
				)
				insert into withheld_secrets (enrollment_id, name, created_at)
				select $2, name, created_at from moved on conflict do nothing`, from.ID, in.ID)
			if err != nil {
				return err
			}
			withheld = moved.RowsAffected()
		}
		if from.Dormant {
			if _, err := tx.Exec(ctx, `update enrollments set dormant_since=null where id=$1`, from.ID); err != nil {
				return err
			}
		}
		if err := auditAdoption(ctx, tx, from.ID, in.ID, actor, from.Dormant, rule, grants, requests, withheld); err != nil {
			return err
		}
	}
	return nil
}

func moveHeld(ctx context.Context, tx pgx.Tx, from, to uuid.UUID, actor string, byClaim bool, session *string) (grants, requests int64, err error) {
	movedGrants, err := tx.Exec(ctx, `with moved as (
			update grants set enrollment_id=$2 where enrollment_id=$1 returning id
		)
		insert into audit (kind, enrollment_id, grant_id, actor, detail)
		select 'grant.moved', $2, id, $3, jsonb_build_object('from',$1::uuid,'to',$2::uuid) from moved`,
		from, to, actor)
	if err != nil {
		return 0, 0, err
	}
	movedRequests, err := tx.Exec(ctx, `update requests set enrollment_id=$2,
			session_id = case when $3::boolean and state='pending' and session_id is not null then $4::text else session_id end
		where enrollment_id=$1`, from, to, byClaim, session)
	if err != nil {
		return 0, 0, err
	}
	return movedGrants.RowsAffected(), movedRequests.RowsAffected(), nil
}

func auditAdoption(ctx context.Context, tx pgx.Tx, from, to uuid.UUID, actor string, dormant bool, rule string, grants, requests, withheld int64) error {
	_, err := tx.Exec(ctx, `insert into audit (kind, enrollment_id, actor, detail) values ('enrollment.adopted',$1,$2,
		jsonb_build_object('from',$3::uuid,'to',$1::uuid,'dormant',$4::boolean,'rule',$8::text,
			'grants',$5::bigint,'requests',$6::bigint,'withheld_secrets',$7::bigint))`,
		to, actor, from, dormant, grants, requests, withheld, rule)
	return err
}

func (s *Service) recoverConflict(ctx context.Context, cred Credential, in Enrollment) (Enrollment, bool, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return Enrollment{}, false, err
	}
	defer tx.Rollback(ctx)
	var existing Enrollment
	var live bool
	err = tx.QueryRow(ctx, `select id, thumbprint, lease_expires_at, enrollment_lease_live(lease_expires_at), managed_recipient from enrollments
		where launcher_credential_id=$1 and runtime_id=$2 and slot=$3 and revoked_at is null for update`, cred.ID, in.RuntimeID, in.Slot).
		Scan(&existing.ID, &existing.Thumbprint, &existing.LeaseExpires, &live, &existing.recipient)
	if errors.Is(err, pgx.ErrNoRows) {
		return Enrollment{}, true, nil
	}
	if err != nil {
		return Enrollment{}, false, err
	}
	if !live {
		if _, err := s.endLapsed(ctx, tx, existing.ID.String()); err != nil {
			return Enrollment{}, false, err
		}
		return Enrollment{}, true, tx.Commit(ctx)
	}
	if !sameRecipient(existing.recipient, in.recipient) {
		return Enrollment{}, false, podperson.ErrManagedPodUnverified
	}
	if existing.Thumbprint != in.Thumbprint {
		return Enrollment{}, false, ErrAlreadyEnrolled
	}
	if err := tx.QueryRow(ctx, `select projects from enrollments where id=$1`, existing.ID).Scan(&existing.Projects); err != nil {
		return Enrollment{}, false, err
	}
	if !slices.Equal(existing.Projects, in.Projects) {
		return Enrollment{}, false, fmt.Errorf("%w under the projects %q, not %q", ErrAlreadyEnrolled, oauthwire.JoinProjects(existing.Projects), oauthwire.JoinProjects(in.Projects))
	}
	in.ID, in.LeaseExpires, in.Existing = existing.ID, existing.LeaseExpires, true
	return in, false, nil
}

type endMode int

const (
	endMayCarry endMode = iota
	endTerminal
)

type endedEnrollment struct {
	GrantsRevoked     int64
	RequestsCancelled int
	Dormant           bool
	HandedTo          string
}

func (s *Service) endEnrollment(ctx context.Context, tx pgx.Tx, id, actor, kind, reason string, mode endMode) (endedEnrollment, error) {
	var dormant bool
	var owner *string
	if mode == endMayCarry {
		if err := tx.QueryRow(ctx, `select coalesce(e.session_id,'') <> '' and e.carry_principal is not null and (
				`+holdsForItsSession+`), e.owner
			from enrollments e where e.id=$1`, id).Scan(&dormant, &owner); err != nil {
			return endedEnrollment{}, err
		}
	}
	if dormant {
		if _, err := tx.Exec(ctx, `select 1 from grants where enrollment_id=$1 and revoked_at is null for no key update`, id); err != nil {
			return endedEnrollment{}, err
		}
	}
	if dormant && owner != nil && strings.HasPrefix(*owner, claimOwnerPrefix) {
		handed, err := handOver(ctx, tx, id, *owner, actor, kind, reason)
		if err != nil || handed.HandedTo != "" {
			return handed, err
		}
	}
	if dormant {
		if _, err := tx.Exec(ctx, `update enrollments set revoked_at=now(), dormant_since=now() where id=$1`, id); err != nil {
			return endedEnrollment{}, err
		}
		if _, err := tx.Exec(ctx, `insert into audit (kind, enrollment_id, actor, detail) values ($1,$2,$3,
			jsonb_build_object('reason',$4::text,'dormant',true))`, kind, id, actor, reason); err != nil {
			return endedEnrollment{}, err
		}
		return endedEnrollment{Dormant: true}, nil
	}
	if _, err := tx.Exec(ctx, `update enrollments set revoked_at=coalesce(revoked_at, now()), dormant_since=null where id=$1`, id); err != nil {
		return endedEnrollment{}, err
	}
	tag, err := tx.Exec(ctx, `update grants set revoked_at=now(), revoked_by=$2 where enrollment_id=$1 and revoked_at is null`, id, actor)
	if err != nil {
		return endedEnrollment{}, err
	}
	cancelled, err := s.pending.EndPendingRequests(ctx, tx, id, actor, reason)
	if err != nil {
		return endedEnrollment{}, err
	}
	if _, err := tx.Exec(ctx, `insert into audit (kind, enrollment_id, actor, detail) values ($1,$2,$3, jsonb_build_object('reason',$4::text))`, kind, id, actor, reason); err != nil {
		return endedEnrollment{}, err
	}
	return endedEnrollment{GrantsRevoked: tag.RowsAffected(), RequestsCancelled: cancelled}, nil
}

func handOver(ctx context.Context, tx pgx.Tx, id, owner, actor, kind, reason string) (endedEnrollment, error) {
	var to uuid.UUID
	var session *string
	err := tx.QueryRow(ctx, `select e.id, e.session_id from enrollments e
		where e.owner=$1 and e.owner like '`+claimOwnerPrefix+`%' and e.revoked_at is null and e.id <> $2
			and enrollment_lease_live(e.lease_expires_at)
		order by e.created_at desc, e.id limit 1 for update skip locked`, owner, id).Scan(&to, &session)
	if errors.Is(err, pgx.ErrNoRows) {
		return endedEnrollment{}, nil
	}
	if err != nil {
		return endedEnrollment{}, err
	}
	from, err := uuid.Parse(id)
	if err != nil {
		return endedEnrollment{}, err
	}
	if session != nil && !exchange.ReceiptSession(*session) {
		session = nil
	}
	grants, requests, err := moveHeld(ctx, tx, from, to, actor, true, session)
	if err != nil {
		return endedEnrollment{}, err
	}
	if _, err := tx.Exec(ctx, `update enrollments set revoked_at=now(), dormant_since=null where id=$1`, id); err != nil {
		return endedEnrollment{}, err
	}
	if err := auditAdoption(ctx, tx, from, to, actor, false, "claim", grants, requests, 0); err != nil {
		return endedEnrollment{}, err
	}
	if _, err := tx.Exec(ctx, `insert into audit (kind, enrollment_id, actor, detail) values ($1,$2,$3,
		jsonb_build_object('reason',$4::text,'handed_to',$5::uuid))`, kind, id, actor, reason, to); err != nil {
		return endedEnrollment{}, err
	}
	return endedEnrollment{HandedTo: to.String()}, nil
}

func (s *Service) endLapsed(ctx context.Context, tx pgx.Tx, id string) (endedEnrollment, error) {
	return s.endEnrollment(ctx, tx, id, "broker", "enrollment.expired", "its lease lapsed", endMayCarry)
}

type LapsedEnrollment struct {
	ID                string
	Kind              string
	RuntimeID         string
	Slot              string
	LeaseExpires      time.Time
	GrantsRevoked     int64
	RequestsCancelled int
	Dormant           bool
	HandedTo          string
}

const lapsedBatch = 100

func (s *Service) EndLapsed(ctx context.Context) ([]LapsedEnrollment, error) {
	var ended []LapsedEnrollment
	for {
		batch, err := s.endLapsedBatch(ctx)
		ended = append(ended, batch...)
		if err != nil || len(batch) < lapsedBatch {
			return ended, err
		}
	}
}

func (s *Service) endLapsedBatch(ctx context.Context) ([]LapsedEnrollment, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select id, kind, runtime_id, slot, lease_expires_at from enrollments
		where revoked_at is null and lease_expires_at <= now() and not enrollment_lease_live(lease_expires_at)
		order by lease_expires_at limit $1 for update skip locked`, lapsedBatch)
	if err != nil {
		return nil, err
	}
	batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (LapsedEnrollment, error) {
		var e LapsedEnrollment
		err := row.Scan(&e.ID, &e.Kind, &e.RuntimeID, &e.Slot, &e.LeaseExpires)
		return e, err
	})
	if err != nil {
		return nil, err
	}
	for i := range batch {
		ended, err := s.endLapsed(ctx, tx, batch[i].ID)
		if err != nil {
			return nil, err
		}
		batch[i].GrantsRevoked, batch[i].RequestsCancelled, batch[i].Dormant, batch[i].HandedTo = ended.GrantsRevoked, ended.RequestsCancelled, ended.Dormant, ended.HandedTo
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return batch, nil
}

type DormantEnrollment struct {
	ID                string
	Kind              string
	RuntimeID         string
	Slot              string
	SessionID         string
	DormantSince      time.Time
	GrantsRevoked     int64
	RequestsCancelled int
}

const carriedBatch = 100

func (s *Service) EndCarried(ctx context.Context) ([]DormantEnrollment, error) {
	var ended []DormantEnrollment
	for {
		batch, err := s.endCarriedBatch(ctx, s.Carry)
		ended = append(ended, batch...)
		if err != nil || len(batch) < carriedBatch {
			return ended, err
		}
	}
}

func (s *Service) endCarriedBatch(ctx context.Context, carry time.Duration) ([]DormantEnrollment, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select id, kind, runtime_id, slot, coalesce(session_id,''), dormant_since from enrollments
		where dormant_since is not null and dormant_since <= now() - make_interval(secs => $1)
		order by dormant_since limit $2 for update skip locked`, carry.Seconds(), carriedBatch)
	if err != nil {
		return nil, err
	}
	batch, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DormantEnrollment, error) {
		var e DormantEnrollment
		err := row.Scan(&e.ID, &e.Kind, &e.RuntimeID, &e.Slot, &e.SessionID, &e.DormantSince)
		return e, err
	})
	if err != nil {
		return nil, err
	}
	for i := range batch {
		ended, err := s.endEnrollment(ctx, tx, batch[i].ID, "broker", "enrollment.carry_expired",
			"no enrollment of its session took what it held before the carry window passed", endTerminal)
		if err != nil {
			return nil, err
		}
		batch[i].GrantsRevoked, batch[i].RequestsCancelled = ended.GrantsRevoked, ended.RequestsCancelled
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return batch, nil
}

type Renewal struct {
	LeaseExpires    time.Time
	WithoutPodToken bool
	RuntimeID, Slot string
}

func (s *Service) verifyPodToken(ctx context.Context, raw string) (identity.PodClaims, error) {
	if s.Pod == nil {
		return identity.PodClaims{}, fmt.Errorf("%w: a pod's token needs BROKER_K8S_OIDC_ISSUER", ErrPodIdentity)
	}
	claims, err := s.Pod.Verify(ctx, raw)
	switch {
	case errors.Is(err, oidc.ErrExpired):
		return identity.PodClaims{}, fmt.Errorf("%w (%v)", ErrPodTokenExpired, err)
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		return identity.PodClaims{}, err
	case err != nil || claims.PodUID == "":
		return identity.PodClaims{}, ErrPodIdentity
	}
	return claims, nil
}

// renewHoldTimeout bounds the calls a managed Pod's renewal makes while it holds the enrollment's
// row: they run under a context that ends this long after the row-lock SELECT returns.
const renewHoldTimeout = 5 * time.Second

// renewRowLifetime is the transaction_timeout a managed Pod's renewal sets right after its row-lock
// SELECT returns, first setting it to 0 so that a timer a default started with the transaction is
// replaced, not kept. PostgreSQL, from version 17, starts the timer when the setting changes inside
// the transaction, and when it runs out ends the session, which rolls the transaction back, also
// while the transaction waits for its client. So the row is held at most this long after that
// statement starts the timer, plus the time before it: the rest of the row-lock SELECT and the
// round trip of that statement, which this code does not bound. A COMMIT already begun is the one
// exception, since COMMIT stops the timer. It is a second more than renewHoldTimeout, which leaves
// a check that meets its context time to commit. Other renewals set no limit; cipherd refuses
// BROKER_MANAGED_PERSON_PODS on a database older than PostgreSQL 17.
const renewRowLifetime = renewHoldTimeout + time.Second

// Renew extends the live lease of the enrollment id. For a managed Pod it makes every write the
// renewal makes before it checks the Pod against its worker's guard, reading through the
// renewal's own transaction, so only COMMIT follows the check that decides; a refusal rolls the
// writes back and leaves the lease and the token ratchet as they were. For a managed Pod, the part
// that holds the enrollment's row is bounded as renewRowLifetime says.
func (s *Service) Renew(ctx context.Context, id, podToken string) (Renewal, error) {
	withToken := podToken != ""
	var claims identity.PodClaims
	var podOwner string
	var podChecked bool
	var podErr error
	var managed managedBinding
	if withToken {
		var err error
		if claims, err = s.verifyPodToken(ctx, podToken); err != nil {
			return Renewal{}, err
		}
		managed, err = s.readManagedBinding(ctx, id)
		if err != nil {
			return Renewal{}, err
		}
		if managed.recipient == nil && s.Persons.Rostered(claims.Issuer, claims.Subject) {
			podOwner, podErr = s.Persons.PersonOfOrdinaryPod(ctx, podToken, claims)
			podChecked = true
		} else if managed.recipient == nil {
			podErr = s.Persons.RequireOrdinaryPod(ctx, podToken, claims)
		}
	}
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return Renewal{}, err
	}
	defer tx.Rollback(ctx)

	var kind string
	var subject, operator, issuer *string
	var recipient *podperson.Recipient
	var cred Credential
	var credLive bool
	var existed time.Time
	renewal := Renewal{}
	err = tx.QueryRow(ctx, `select e.kind, e.runtime_id, e.slot, e.subject, e.operator,
			c.operator, c.service, c.subject, c.revoked_at is null and c.expires_at > now(), e.issuer, e.managed_recipient,
			coalesce(e.legacy_pod_created_at, e.created_at)
		from enrollments e join launcher_credentials c on c.id = e.launcher_credential_id
		where e.id=$1 and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at) for no key update of e`, id).
		Scan(&kind, &renewal.RuntimeID, &renewal.Slot, &subject, &operator, &cred.Operator, &cred.Service, &cred.Subject, &credLive, &issuer, &recipient, &existed)
	if errors.Is(err, pgx.ErrNoRows) {
		return Renewal{}, ErrNotLive
	}
	if err != nil {
		return Renewal{}, err
	}
	hold := ctx
	if recipient != nil {
		var cancel context.CancelFunc
		hold, cancel = context.WithTimeout(ctx, renewHoldTimeout)
		defer cancel()
		if _, err := tx.Exec(hold, `select set_config('transaction_timeout', '0', true), set_config('transaction_timeout', $1, true)`, fmt.Sprintf("%dms", renewRowLifetime.Milliseconds())); err != nil {
			return Renewal{}, err
		}
	}
	if kind == "pod" && recipient == nil {
		if _, err := s.legacyOwnerDeadline(issuer, cred.Service, subject, existed); err != nil {
			return Renewal{}, err
		}
	}
	if err := s.heldCredentialEnded(kind, cred, credLive); err != nil {
		return Renewal{}, err
	}
	switch {
	case kind != "pod" && withToken:
		return Renewal{}, ErrPodIdentity
	case kind == "pod" && withToken:
		if claims.PodUID != renewal.RuntimeID || subject == nil || claims.Subject != *subject {
			return Renewal{}, ErrPodIdentity
		}
	case kind == "pod" && recipient.IsEngineering():
		return Renewal{}, ErrPodTokenRequired
	case kind == "pod" && s.podPersonLogin(cred):
		return Renewal{}, fmt.Errorf("%w: a person's pod renews only with its token, which the broker shows the cluster", ErrPodTokenRequired)
	case kind == "pod":
		ratcheted, err := podTokenRatcheted(hold, tx, renewal.RuntimeID)
		if err != nil {
			return Renewal{}, err
		}
		if ratcheted {
			return Renewal{}, ErrPodTokenRequired
		}
		renewal.WithoutPodToken = true
	}
	if !sameRecipient(managed.recipient, recipient) {
		return Renewal{}, podperson.ErrManagedPodUnverified
	}
	if recipient != nil {
		if !s.matchesManagedRecipient(claims, issuer, subject, operator, renewal.RuntimeID, recipient) {
			return Renewal{}, podperson.ErrManagedPodUnverified
		}
	} else if kind == "pod" && s.podPersonLogin(cred) {
		switch {
		case !podChecked || (issuer != nil && claims.Issuer != s.issuerName(issuer)):
			return Renewal{}, fmt.Errorf("%w: the enrollment is a person's pod's, and its account %s is no person's pod's now", ErrOperatorMismatch, claims.Subject)
		case podErr != nil:
			return Renewal{}, podErr
		case operator == nil || podOwner != *operator:
			return Renewal{}, fmt.Errorf("%w: the owner label of the pod %s names %s now, and its enrollment acts for %s; the pod logs in again", ErrOperatorMismatch, claims.PodUID, podOwner, loginOperator(operator))
		}
	} else if kind == "pod" && podErr != nil && (!podChecked || errors.Is(podErr, podperson.ErrManagedPodUnverified)) {
		return Renewal{}, podErr
	}
	renewal.LeaseExpires = time.Now().Add(s.Lease).Truncate(time.Microsecond)
	if _, err := tx.Exec(hold, `update enrollments set lease_expires_at=$2,
		pod_token_renewed_at = case when $3 then coalesce(pod_token_renewed_at, now()) else pod_token_renewed_at end
		where id=$1`, id, renewal.LeaseExpires, kind == "pod" && withToken); err != nil {
		return Renewal{}, err
	}
	if recipient != nil {
		if _, err := s.checkManagedRecipient(oauthstore.WithTx(hold, tx), podToken, claims, issuer, subject, operator, renewal.RuntimeID, recipient); err != nil {
			return Renewal{}, err
		}
	}
	if err := tx.Commit(hold); err != nil {
		return Renewal{}, err
	}
	return renewal, nil
}

func sameRecipient(first, second *podperson.Recipient) bool {
	if first == nil || second == nil {
		return first == second
	}
	return *first == *second
}

// HeldRecipients answers the managed recipient of each live pod enrollment of the Pod claims names:
// its runtime id, account subject and issuer (podperson.Persons.HeldRecipients). An enrollment
// that holds no managed recipient is not among them.
func (s *Service) HeldRecipients(ctx context.Context, claims identity.PodClaims) ([]*podperson.Recipient, error) {
	rows, err := s.Store.Pool.Query(ctx, `select issuer, managed_recipient from enrollments
		where kind='pod' and runtime_id=$1 and subject=$2 and revoked_at is null
		and enrollment_lease_live(lease_expires_at) and managed_recipient is not null`, claims.PodUID, claims.Subject)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var held []*podperson.Recipient
	for rows.Next() {
		var issuer *string
		var recipient *podperson.Recipient
		if err := rows.Scan(&issuer, &recipient); err != nil {
			return nil, err
		}
		if s.issuerName(issuer) == claims.Issuer {
			held = append(held, recipient)
		}
	}
	return held, rows.Err()
}

type managedBinding struct {
	uid                       string
	issuer, subject, operator *string
	recipient                 *podperson.Recipient
}

func (s *Service) readManagedBinding(ctx context.Context, enrollmentID string) (managedBinding, error) {
	var binding managedBinding
	err := s.Store.Pool.QueryRow(ctx, `select runtime_id, issuer, subject, operator, managed_recipient
		from enrollments where id=$1 and revoked_at is null and enrollment_lease_live(lease_expires_at)`, enrollmentID).
		Scan(&binding.uid, &binding.issuer, &binding.subject, &binding.operator, &binding.recipient)
	if errors.Is(err, pgx.ErrNoRows) {
		return managedBinding{}, ErrNotLive
	}
	return binding, err
}

// VerifyRecipient rechecks the worker and launch on a credential delivery under a proved enrollment.
func (s *Service) VerifyRecipient(ctx context.Context, enrollmentID, token string) (bool, error) {
	_, managed, err := s.VerifyRecipientPod(ctx, enrollmentID, token)
	return managed, err
}

// VerifyRecipientPod is VerifyRecipient that also answers the Pod a live token proved.
func (s *Service) VerifyRecipientPod(ctx context.Context, enrollmentID, token string) (podperson.ProvedPod, bool, error) {
	binding, err := s.readManagedBinding(ctx, enrollmentID)
	if err != nil || binding.recipient == nil {
		return podperson.ProvedPod{}, false, err
	}
	if token == "" {
		return podperson.ProvedPod{}, true, podperson.ErrManagedPodProofRequired
	}
	claims, err := s.verifyPodToken(ctx, token)
	if proved, established := podperson.ProvedPodOf(ctx); established && errors.Is(err, ErrPodTokenExpired) {
		return podperson.ProvedPod{}, true, s.checkBoundRecipient(ctx, binding, proved)
	}
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return podperson.ProvedPod{}, true, err
	}
	if err != nil {
		return podperson.ProvedPod{}, true, podperson.ErrManagedPodUnverified
	}
	_, err = s.checkManagedRecipient(ctx, token, claims, binding.issuer, binding.subject, binding.operator, binding.uid, binding.recipient)
	switch {
	case errors.Is(err, podperson.ErrPodGone):
		return podperson.ProvedPod{}, true, podperson.ErrManagedPodUnverified
	case err != nil:
		return podperson.ProvedPod{}, true, err
	}
	return s.provedPod(binding, claims.Expiry), true, nil
}

func (s *Service) provedPod(binding managedBinding, expires time.Time) podperson.ProvedPod {
	return podperson.ProvedPod{
		Issuer: s.issuerName(binding.issuer), Subject: loginOperator(binding.subject),
		Namespace: binding.recipient.Namespace, Name: binding.recipient.Pod, UID: binding.uid, Expires: expires,
	}
}

func (s *Service) checkBoundRecipient(ctx context.Context, binding managedBinding, proved podperson.ProvedPod) error {
	claims := identity.PodClaims{Subject: proved.Subject, PodUID: proved.UID, Issuer: proved.Issuer}
	if !s.matchesManagedRecipient(claims, binding.issuer, binding.subject, binding.operator, binding.uid, binding.recipient) ||
		proved != s.provedPod(binding, proved.Expires) {
		return podperson.ErrManagedPodUnverified
	}
	current, err := s.Persons.BoundManagedRecipient(ctx, claims, binding.recipient)
	switch {
	case err != nil:
		return fmt.Errorf("%w (%v)", podperson.ErrManagedPodUnverified, err)
	case !sameRecipient(current, binding.recipient):
		return podperson.ErrManagedPodUnverified
	}
	return nil
}

func (s *Service) matchesManagedRecipient(claims identity.PodClaims, issuer, subject, operator *string, uid string, held *podperson.Recipient) bool {
	return held != nil && claims.Issuer == s.issuerName(issuer) && claims.Subject == loginOperator(subject) &&
		claims.PodUID == uid && held.PodUID == uid && held.Owner == loginOperator(operator)
}

func (s *Service) checkManagedRecipient(ctx context.Context, token string, claims identity.PodClaims, issuer, subject, operator *string, uid string, held *podperson.Recipient) (identity.SandboxAssignment, error) {
	if token == "" || !s.matchesManagedRecipient(claims, issuer, subject, operator, uid, held) {
		return identity.SandboxAssignment{}, podperson.ErrManagedPodUnverified
	}
	current, assigned, err := s.Persons.ManagedRecipientAssignment(ctx, token, claims)
	if err != nil {
		return identity.SandboxAssignment{}, err
	}
	if !sameRecipient(current, held) {
		return identity.SandboxAssignment{}, podperson.ErrManagedPodUnverified
	}
	return assigned, nil
}

func personPodSessionName(podUID string) (string, error) {
	name := podperson.SessionName(podUID)
	if !exchange.ReceiptSession(name) {
		return "", fmt.Errorf("%w: the pod UID %q does not make a valid broker-generated session name", ErrPodIdentity, podUID)
	}
	return name, nil
}

func podTokenRatcheted(ctx context.Context, tx pgx.Tx, podUID string) (bool, error) {
	var ratcheted bool
	err := tx.QueryRow(ctx, `select exists(select 1 from enrollments
		where kind = 'pod' and runtime_id = $1 and pod_token_renewed_at is not null)`, podUID).Scan(&ratcheted)
	return ratcheted, err
}

func (s *Service) PersonPodLogin(cred Credential) bool {
	return cred.Operator != nil && cred.Subject != nil && s.Subjects.ReadSubject(*cred.Subject).Kind == identity.SubjectOther
}

func (s *Service) podPersonLogin(cred Credential) bool {
	return s.PersonPodLogin(cred) && cred.Service != nil && *cred.Service == podperson.LoginService
}

func (s *Service) podOwnerNow(ctx context.Context, token string, claims identity.PodClaims, operator string, snapshot podperson.RosterSnapshot) (identity.SandboxAssignment, time.Time, error) {
	person, sandbox, born, err := s.Persons.LegacyPodForEnrollment(ctx, token, claims, snapshot)
	switch {
	case errors.Is(err, podperson.ErrOwnerChanged), err == nil && person != operator:
		return identity.SandboxAssignment{}, time.Time{}, fmt.Errorf("%w: the owner label of the pod %s names %s now, and its login acts for %s; the pod logs in again", ErrOperatorMismatch, claims.PodUID, person, operator)
	case err != nil:
		return identity.SandboxAssignment{}, time.Time{}, err
	}
	return sandbox, born, nil
}

func (s *Service) livePersonPodLogin(cred Credential, snapshot *podperson.RosterSnapshot) bool {
	if !s.PersonPodLogin(cred) || cred.PodUID == "" {
		return false
	}
	if cred.Recipient == nil && record.CanonicalLogin(s.PodOperators[*cred.Subject]) != "" {
		return s.PersonOf(s.issuerName(cred.Issuer), loginOperator(cred.Service), *cred.Subject, *cred.Operator) == *cred.Operator
	}
	if loginOperator(cred.Service) != podperson.LoginService {
		return false
	}
	if snapshot == nil {
		captured := s.personPodSnapshot(cred)
		snapshot = &captured
	}
	return snapshot.Err() == nil
}

func (s *Service) loginPerson(service, subject, issuer, operator *string, managed bool) string {
	if subject == nil {
		return ""
	}
	if managed {
		return loginOperator(operator)
	}
	return s.PersonOf(s.issuerName(issuer), loginOperator(service), *subject, loginOperator(operator))
}

func loginOperator(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// RetiredPersonPod reports whether a configured worker's legacy person login can no longer be used.
func (s *Service) RetiredPersonPod(issuer, service, subject *string) bool {
	return loginOperator(service) == podperson.LoginService && subject != nil &&
		s.Persons.LegacyOwnerLabelRetired(s.issuerName(issuer), *subject)
}

func (s *Service) legacyOwnerWindow(issuer, service, subject *string) (cutover, until time.Time, scoped bool) {
	if loginOperator(service) != podperson.LoginService || subject == nil {
		return time.Time{}, time.Time{}, false
	}
	return s.Persons.LegacyOwnerLabelWindow(s.issuerName(issuer), *subject)
}

// legacyOwnerWarns reports whether the worker of a legacy person login admits a Pod created at or
// after its cutover by its owner label alone (podperson.Persons.LegacyOwnerLabelWarns).
func (s *Service) legacyOwnerWarns(issuer, service, subject *string) bool {
	return loginOperator(service) == podperson.LoginService && subject != nil &&
		s.Persons.LegacyOwnerLabelWarns(s.issuerName(issuer), *subject)
}

// legacyOwnerDeadline is when a legacy Pod enrollment of a Pod that existed from existed stops
// receiving credentials: the end of its worker's legacy window. A Pod created at or after the
// cutover, or of no known creation time, is refused ErrNotLive, except inside the window of a
// worker in warn mode, which admits such a Pod (personOfPod) and so delivers to its enrollment.
func (s *Service) legacyOwnerDeadline(issuer, service, subject *string, existed time.Time) (time.Time, error) {
	cutover, until, scoped := s.legacyOwnerWindow(issuer, service, subject)
	if scoped && (existed.IsZero() || !existed.Before(cutover)) && (until.IsZero() || !s.legacyOwnerWarns(issuer, service, subject)) {
		return time.Time{}, ErrNotLive
	}
	return until, nil
}

// LegacyEnrollmentDeadline bounds credential delivery under a legacy Pod enrollment.
// A supplied projected token also lets the broker read the original Pod by its verified name.
func (s *Service) LegacyEnrollmentDeadline(ctx context.Context, id, token string, issuer, service, subject *string) (time.Time, error) {
	_, until, scoped := s.legacyOwnerWindow(issuer, service, subject)
	if !scoped {
		return time.Time{}, nil
	}
	if until.IsZero() {
		return time.Time{}, ErrNotLive
	}
	var existed time.Time
	var uid string
	err := s.Store.Pool.QueryRow(ctx, `select coalesce(legacy_pod_created_at, created_at), runtime_id from enrollments
		where id=$1 and kind='pod' and issuer is not distinct from $2 and subject=$3 and managed_recipient is null`,
		id, issuer, subject).Scan(&existed, &uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotLive
	}
	if err != nil {
		return time.Time{}, err
	}
	until, err = s.legacyOwnerDeadline(issuer, service, subject, existed)
	if err != nil {
		return until, err
	}
	if token == "" {
		if s.LegacyDeliveryNeedsProof(issuer, subject) {
			return time.Time{}, podperson.ErrManagedPodProofRequired
		}
		return until, nil
	}
	claims, err := s.verifyPodToken(ctx, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return time.Time{}, err
	}
	if err != nil || claims.Issuer != s.issuerName(issuer) || claims.Subject != *subject || claims.PodUID != uid {
		return time.Time{}, ErrNotLive
	}
	if err := s.Persons.VerifyHeldLegacyPod(ctx, token, claims); err != nil {
		if errors.Is(err, podperson.ErrPodGone) {
			return time.Time{}, ErrNotLive
		}
		return time.Time{}, err
	}
	return s.legacyOwnerDeadline(issuer, service, subject, existed)
}

// LegacyDeliveryNeedsProof reports whether a delivery under the legacy Pod enrollment of issuer and
// subject needs the Pod's projected token: the worker of the Pod's namespace protects Pods
// (podperson.Persons.LegacyDeliveryNeedsProof), so without the token the broker cannot read that the
// enrollment's Pod is not one only a managed enrollment receives for (VerifyHeldLegacyPod).
// LegacyEnrollmentDeadline refuses a delivery with no token by it, and the release and the Airlock
// read it to ask the client for the token (requests.Machine.deliveryNeedsProof).
func (s *Service) LegacyDeliveryNeedsProof(issuer, subject *string) bool {
	return s.Persons != nil && subject != nil && s.Persons.LegacyDeliveryNeedsProof(s.issuerName(issuer), *subject)
}

func (s *Service) PersonOf(issuer, service, subject, operator string) string {
	if service == podperson.LoginService && s.Persons.LegacyOwnerLabelRetired(issuer, subject) {
		return ""
	}
	if person := record.CanonicalLogin(s.PodOperators[subject]); person != "" {
		return person
	}
	if service != podperson.LoginService || !s.Persons.Rostered(issuer, subject) {
		return ""
	}
	return record.CanonicalLogin(operator)
}

func (s *Service) ActingPerson(issuer, service, subject, operator string) string {
	person := s.PersonOf(issuer, service, subject, operator)
	if person == "" || record.CanonicalLogin(s.PodOperators[subject]) != "" || s.Persons.Admits(issuer, subject, person) {
		return person
	}
	return ""
}

func (s *Service) authorized(cred Credential, kind string, operator *string, snapshot *podperson.RosterSnapshot) bool {
	if s.PersonPodLogin(cred) {
		return kind == "pod" && operator != nil && *operator == *cred.Operator && s.livePersonPodLogin(cred, snapshot)
	}
	serviceKind := kind == "pod" || (kind == "session" && s.machineCredential(cred))
	switch {
	case cred.Operator != nil && (operator == nil || *operator != *cred.Operator):
		return false
	case cred.Operator != nil && serviceKind:
		return false
	case cred.Operator == nil && (!serviceKind || operator != nil):
		return false
	}
	return true
}

func (s *Service) podUnderTokenLogin(cred Credential, claims identity.PodClaims, in Enrollment) error {
	if in.Claim != "" && cred.Subject == nil {
		return fmt.Errorf("%w: only a launcher whose own token proved its login states a claim", ErrInvalidClaim)
	}
	if _, restricted := s.PodEnrollmentRegistrars[claims.Subject]; restricted {
		registrar := ""
		if cred.Subject != nil && cred.Operator == nil {
			registrar = *cred.Subject
		}
		if err := s.AuthorizeRestrictedPod(registrar, claims.Subject, claims.Issuer); err != nil {
			return fmt.Errorf("%w: %v", ErrPodNotLaunched, err)
		}
	}
	person := s.PersonPodLogin(cred)
	if cred.Subject == nil || (cred.Operator != nil && !person) {
		return nil
	}
	own := ownPod(cred, claims.Subject)
	if person && !own {
		return fmt.Errorf("%w: this login is account %s's, the enrollment's pod runs as %s", ErrPodSelfEnrollOnly, *cred.Subject, claims.Subject)
	}
	if own {
		if cred.PodUID != in.RuntimeID {
			return fmt.Errorf("%w: this login is pod %q's, the enrollment names %q", ErrPodSelfEnrollOnly, cred.PodUID, in.RuntimeID)
		}
		if in.SessionID != nil && *in.SessionID != "" {
			return ErrPodSelfEnrollNoSession
		}
		if in.Claim != "" {
			return fmt.Errorf("%w: a pod enrolling itself states no claim", ErrInvalidClaim)
		}
		return nil
	}
	if !s.launches(cred.Service, claims.Subject) {
		service := ""
		if cred.Service != nil {
			service = *cred.Service
		}
		return fmt.Errorf("%w: BROKER_SERVICES does not bind %s to %q, the service %s logs in as, nor to a service BROKER_SERVICE_ENROLLERS lists for it", ErrPodNotLaunched, claims.Subject, service, *cred.Subject)
	}
	return nil
}

// AuthorizeRestrictedPod holds the enrollment and registration routes to the same exact pair
// and issuer. The caller supplies claims from the verified pod token, never the request body.
func (s *Service) AuthorizeRestrictedPod(registrar, subject, issuer string) error {
	expected, restricted := s.PodEnrollmentRegistrars[subject]
	if !restricted {
		return nil
	}
	if registrar == "" || registrar != expected {
		return fmt.Errorf("%w: %s is not the registrar for %s", ErrPodNotLaunched, registrar, subject)
	}
	entry, listed := s.Policy.Listed(s.Subjects.PodPrincipal(subject))
	if !listed || len(entry.Issuers) != 1 || entry.Issuers[0] != issuer {
		return fmt.Errorf("%w: the restricted pod account %s does not name %q as its sole issuer", exchange.ErrIssuerNotNamed, subject, issuer)
	}
	if _, ok := s.IssuerURL(issuer); !ok {
		return fmt.Errorf("%w: the verified issuer %q has no configured URL", exchange.ErrIssuerNotNamed, issuer)
	}
	return nil
}

func (s *Service) launches(service *string, podAccount string) bool {
	if service == nil {
		return false
	}
	_, ok := PodService(s.ServicesByAccount, s.ServiceEnrollers, *service, podAccount)
	return ok
}

func PodService(servicesByAccount map[string]string, enrollers map[string][]string, launcherService, podAccount string) (string, bool) {
	bound, listed := servicesByAccount[podAccount]
	if !listed || (bound != launcherService && !slices.Contains(enrollers[launcherService], bound)) {
		return "", false
	}
	return bound, true
}

func ownPod(cred Credential, podAccount string) bool {
	return cred.Subject != nil && *cred.Subject == podAccount
}

func (s *Service) sameLauncher(cred Credential, enrolledLoginSubject, enrolledLoginService, enrolledPodAccount *string) bool {
	if cred.Operator != nil || cred.Subject == nil || enrolledLoginSubject == nil || enrolledPodAccount == nil {
		return false
	}
	if *enrolledLoginSubject != *cred.Subject {
		return false
	}
	if cred.Service == nil || enrolledLoginService == nil || *enrolledLoginService != *cred.Service {
		return false
	}
	if registrar, restricted := s.PodEnrollmentRegistrars[*enrolledPodAccount]; restricted && registrar != *cred.Subject {
		return false
	}
	return s.launches(cred.Service, *enrolledPodAccount)
}

func (s *Service) machineCredential(cred Credential) bool {
	if cred.Operator != nil || cred.Service == nil || cred.Subject == nil {
		return false
	}
	return s.Subjects.ReadSubject(*cred.Subject).Kind == identity.SubjectMachine
}

func (s *Service) heldCredentialEnded(kind string, cred Credential, credLive bool) error {
	if kind != "session" {
		return nil
	}
	var ended error
	switch {
	case s.machineCredential(cred):
		ended = ErrMachineLoginEnded
	case s.signInCredential(cred.Subject):
		ended = ErrSignInCredentialEnded
	default:
		return nil
	}
	if credLive && cred.Service != nil && s.tokenLoginListed(*cred.Subject, *cred.Service, nil, nil) {
		return nil
	}
	return ended
}

func (s *Service) Revoke(ctx context.Context, cred Credential, id, by string) error {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var operator, enrolledSubject, enrolledLoginSubject, enrolledLoginService *string
	var kind, enrolledRuntimeID string
	var enrolledBy uuid.UUID
	var revokedAt *time.Time
	err = tx.QueryRow(ctx, `select e.operator, e.kind, e.launcher_credential_id, e.revoked_at, e.subject, e.runtime_id, c.subject, c.service
		from enrollments e join launcher_credentials c on c.id = e.launcher_credential_id
		where e.id=$1 for update of e`, id).
		Scan(&operator, &kind, &enrolledBy, &revokedAt, &enrolledSubject, &enrolledRuntimeID, &enrolledLoginSubject, &enrolledLoginService)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotLive
	}
	if err != nil {
		return err
	}
	if !s.authorized(cred, kind, operator, nil) {
		return ErrOperatorMismatch
	}
	if cred.Operator == nil || s.PersonPodLogin(cred) {
		if kind == "pod" && enrolledSubject != nil && ownPod(cred, *enrolledSubject) {
			if cred.PodUID != enrolledRuntimeID || enrolledBy != cred.ID {
				return ErrNotEnrollingCredential
			}
		} else if enrolledBy != cred.ID &&
			!(kind == "pod" && s.sameLauncher(cred, enrolledLoginSubject, enrolledLoginService, enrolledSubject)) {
			return ErrNotEnrollingCredential
		}
	}
	if revokedAt != nil {
		return ErrNotLive
	}
	if _, err := s.endEnrollment(ctx, tx, id, by, "enrollment.revoked", "revoked by its launcher", endMayCarry); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) LiveCredentials(ctx context.Context, person string) ([]LiveCredential, error) {
	return s.liveCredentials(ctx, person, true)
}

func (s *Service) OwnLiveCredentials(ctx context.Context, person string) ([]LiveCredential, error) {
	return s.liveCredentials(ctx, person, false)
}

func (s *Service) signInCredential(subject *string) bool {
	if subject == nil {
		return false
	}
	return s.Subjects.ReadSubject(*subject).Kind == identity.SubjectSignIn
}

func (s *Service) podAccounts(person string) []string {
	mine := []string{}
	for subject, operator := range s.PodOperators {
		if record.CanonicalLogin(operator) == person {
			mine = append(mine, subject)
		}
	}
	return mine
}

func (s *Service) liveCredentials(ctx context.Context, person string, services bool) ([]LiveCredential, error) {
	person = record.CanonicalLogin(person)
	if person == "" || person == record.AnyoneApprover {
		return nil, nil
	}
	rows, err := s.Store.Pool.Query(ctx, `select c.id, c.host, c.service, c.subject, c.dispatch_scopes,
			coalesce((select ev.login from credential_request_events ev where ev.record_id = r.id and ev.event = 'approved'), ''),
			c.created_at, c.expires_at, c.expires_at <= now(), c.issuer, c.operator, c.managed_recipient is not null from launcher_credentials c
		left join credential_requests r on r.id = c.record_id and r.kind = 'launcher_credential'
		where (coalesce(c.subject = any($3::text[]), false)
				or (c.service = $4 and c.subject is not null)
				or (c.service is null and r.approver = $1)
				or ($2 and c.service is not null and (r.id is not null or c.subject is not null)))
			and c.revoked_at is null
			and (c.expires_at > now() or exists (select 1 from enrollments e where e.launcher_credential_id = c.id and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)))
		order by c.created_at desc, c.id`, person, services, s.podAccounts(person), podperson.LoginService)
	if err != nil {
		return nil, err
	}
	live, err := pgx.CollectRows(rows, pgx.RowToStructByPos[LiveCredential])
	if err != nil {
		return nil, err
	}
	kept := live[:0]
	for _, c := range live {
		if s.signInCredential(c.Subject) {
			continue
		}
		switch owner := s.loginPerson(c.Service, c.Subject, c.Issuer, c.Operator, c.ManagedRecipient); {
		case owner != "":
			if owner != person {
				continue
			}
			c.Person = &owner
		case !services && c.Service != nil && *c.Service == podperson.LoginService:
			continue
		}
		kept = append(kept, c)
	}
	if err := s.requestReasons(ctx, kept); err != nil {
		return nil, err
	}
	return kept, nil
}

func (s *Service) requestReasons(ctx context.Context, live []LiveCredential) error {
	if len(live) == 0 || s.Chain == nil {
		return nil
	}
	ids := make([]uuid.UUID, len(live))
	for i, c := range live {
		ids[i] = c.ID
	}
	rows, err := s.Store.Pool.Query(ctx, `select c.id, r.body, r.created_at from launcher_credentials c
		join credential_requests r on r.id = c.record_id and r.kind = 'launcher_credential' where c.id = any($1)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	reasons := make(map[uuid.UUID]string, len(live))
	for rows.Next() {
		var id uuid.UUID
		var canonical string
		var createdAt time.Time
		if err := rows.Scan(&id, &canonical, &createdAt); err != nil {
			return err
		}
		body, err := record.ParseBody(canonical)
		if err != nil {
			continue
		}
		obj, err := record.VerifyStoredRequestObject(body.Request, s.Chain.Audience, s.Chain.EdgeAudience, s.Chain.Skew, createdAt)
		if err != nil {
			continue
		}
		reasons[id] = obj.Reason
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range live {
		live[i].Reason = reasons[live[i].ID]
	}
	return nil
}

func (s *Service) RevokeCredential(ctx context.Context, id, person, actor string) error {
	return s.revokeCredential(ctx, id, person, actor, true)
}

func (s *Service) RevokeOwnCredential(ctx context.Context, id, person, actor string) error {
	return s.revokeCredential(ctx, id, person, actor, false)
}

func (s *Service) revokeCredential(ctx context.Context, id, person, actor string, services bool) error {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var approver, host string
	var service, subject, issuer, operator *string
	var revokedAt *time.Time
	var managed bool
	err = tx.QueryRow(ctx, `select coalesce(r.approver, ''), c.service, c.subject, c.issuer, c.operator, c.host, c.revoked_at, c.managed_recipient is not null from launcher_credentials c
		left join credential_requests r on r.id = c.record_id and r.kind = 'launcher_credential'
		where c.id = $1 and (r.id is not null or c.subject is not null) for no key update of c`, id).Scan(&approver, &service, &subject, &issuer, &operator, &host, &revokedAt, &managed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoCredential
	}
	if err != nil {
		return err
	}
	if s.signInCredential(subject) {
		return ErrNoCredential
	}
	var svc string
	if owner := s.loginPerson(service, subject, issuer, operator, managed); owner != "" {
		approver = owner
	} else if service != nil {
		if !services {
			return ErrNoCredential
		}
		svc = *service
	}
	if !record.MayDecide(record.KindLauncherCredential, approver, svc, person, nil) {
		return ErrNotApprover
	}
	if revokedAt != nil {
		return nil
	}
	if _, err := s.endCredential(ctx, tx, id, host, service, actor, "its machine login was revoked"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) RetireCredential(ctx context.Context, id, actor string) error {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var host string
	var service *string
	var live bool
	err = tx.QueryRow(ctx, `select host, service, revoked_at is null and expires_at > now() from launcher_credentials
		where id = $1 for no key update`, id).Scan(&host, &service, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoCredential
	}
	if err != nil {
		return err
	}
	if !live {
		return nil
	}
	if _, err := tx.Exec(ctx, `update launcher_credentials set expires_at = now() where id = $1`, id); err != nil {
		return err
	}
	if err := oauthstore.RetireCredentialTokens(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into audit (kind, actor, detail) values ('launcher_credential.retired',$1,
		jsonb_strip_nulls(jsonb_build_object('credential_id',$2::text,'host',$3::text,'service',$4::text)))`, actor, id, host, service); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const ReuseActor = "broker:refresh-token-reuse"

func (s *Service) RevokeReusedCredential(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := s.endLiveCredential(ctx, tx, id, ReuseActor, "its machine login's refresh token was reused")
	return err
}

func (s *Service) RevokePersonSignIn(ctx context.Context, id, person, actor string) (int, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	_, ended, err := s.endSignIn(ctx, tx, id, person, actor, "the person revoked this machine's sign-in")
	if err != nil {
		return 0, err
	}
	return ended, tx.Commit(ctx)
}

func (s *Service) endSignIn(ctx context.Context, tx pgx.Tx, id, person, actor, reason string) (bool, int, error) {
	thumbprint, ended, err := store.RevokePersonSignInTx(ctx, tx, id, person)
	if err != nil || thumbprint == "" {
		return false, 0, err
	}
	more, err := s.endKeyCredential(ctx, tx, thumbprint, nil, actor, reason)
	if err != nil {
		return false, 0, err
	}
	return true, ended + more, nil
}

const NoAccountSignInActor = "broker:sign-in-recording-no-account"

func (s *Service) RecordPersonSignIn(ctx context.Context, tx pgx.Tx, in store.SignInTrade, credentialSubject string) (store.SignInState, error) {
	state, err := store.RecordPersonSignIn(ctx, tx, in)
	if err != nil || !state.Ended {
		return state, err
	}
	_, err = s.endKeyCredential(ctx, tx, in.Thumbprint, &credentialSubject, NoAccountSignInActor,
		"a trade ended the sign-in that held it, which recorded no account")
	if err != nil {
		return store.SignInState{}, err
	}
	return state, nil
}

func (s *Service) endKeyCredential(ctx context.Context, tx pgx.Tx, thumbprint string, subject *string, actor, reason string) (int, error) {
	var credential, host string
	var service *string
	err := tx.QueryRow(ctx, `select id, host, service from launcher_credentials
		where key_thumbprint = $1 and ($2::text is null or subject = $2) and revoked_at is null for no key update`,
		thumbprint, subject).Scan(&credential, &host, &service)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, err
	}
	return s.endCredential(ctx, tx, credential, host, service, actor, reason)
}

func (s *Service) endLiveCredential(ctx context.Context, tx pgx.Tx, id, actor, reason string) (bool, error) {
	var host string
	var service *string
	err := tx.QueryRow(ctx, `select host, service from launcher_credentials where id = $1 and revoked_at is null for no key update`, id).
		Scan(&host, &service)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := s.endCredential(ctx, tx, id, host, service, actor, reason); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) endCredential(ctx context.Context, tx pgx.Tx, id, host string, service *string, actor, reason string) (int, error) {
	if _, err := tx.Exec(ctx, `update launcher_credentials set revoked_at=now() where id=$1`, id); err != nil {
		return 0, err
	}
	tokens, err := oauthstore.EndCredential(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `select id from enrollments where launcher_credential_id=$1 and (revoked_at is null or dormant_since is not null) order by id for update`, id)
	if err != nil {
		return 0, err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, enrollment := range ended {
		if _, err := s.endEnrollment(ctx, tx, enrollment, actor, "enrollment.revoked", reason, endTerminal); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(ctx, `insert into audit (kind, actor, detail) values ('launcher_credential.revoked',$1,
		jsonb_strip_nulls(jsonb_build_object('credential_id',$2::text,'host',$3::text,'service',$4::text,'enrollments',coalesce(to_jsonb($5::text[]),'[]'::jsonb))))`,
		actor, id, host, service, ended); err != nil {
		return 0, err
	}
	return tokens, nil
}

func (s *Service) Lookup(ctx context.Context, id string) (proof.Enrollment, bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return proof.Enrollment{}, false, nil
	}
	var row proof.Enrollment
	var live bool
	var existed time.Time
	err := s.Store.Pool.QueryRow(ctx, `select e.thumbprint, e.revoked_at is null and enrollment_lease_live(e.lease_expires_at),
		e.kind, coalesce(e.session_id,''), e.operator, c.service, e.subject, e.issuer, e.projects, e.managed_recipient is not null,
		coalesce(e.legacy_pod_created_at, e.created_at)
		from enrollments e left join launcher_credentials c on c.id = e.launcher_credential_id where e.id=$1`, id).
		Scan(&row.Thumbprint, &live, &row.Kind, &row.Session, &row.Operator, &row.Service, &row.Subject, &row.Issuer, &row.Projects, &row.ManagedRecipient, &existed)
	if errors.Is(err, pgx.ErrNoRows) {
		return proof.Enrollment{}, false, nil
	}
	if err != nil {
		return proof.Enrollment{}, false, err
	}
	if live && !proof.MatchesPresentedKey(ctx, row.Thumbprint) {
		return row, true, nil
	}
	if live && row.Kind == "pod" && !row.ManagedRecipient {
		if _, err := s.legacyOwnerDeadline(row.Issuer, row.Service, row.Subject, existed); err != nil {
			return row, false, proof.ErrNotLive
		}
	}
	if live && loginOperator(row.Service) == podperson.LoginService && row.Subject != nil && row.Operator != nil {
		issuerName := s.issuerName(row.Issuer)
		person := record.CanonicalLogin(*row.Operator)
		refusal := &RosterRefusal{Enrollment: id, Person: person, Namespace: podperson.Namespace(*row.Subject)}
		if !row.ManagedRecipient && s.PersonOf(issuerName, podperson.LoginService, *row.Subject, *row.Operator) != person {
			refusal.Reason = "the settings make its account no person's pod's"
			return row, false, refusal
		}
		if row.ManagedRecipient || record.CanonicalLogin(s.PodOperators[*row.Subject]) == "" {
			if err := s.Persons.SnapshotForRecipient(issuerName, *row.Subject, person, row.ManagedRecipient).Err(); err != nil {
				refusal.Reason, refusal.Stale = err.Error(), errors.Is(err, podperson.ErrRosterUnavailable)
				return row, false, refusal
			}
		}
	}
	return row, live, nil
}

type RosterRefusal struct {
	Enrollment, Person, Namespace, Reason string
	Stale                                 bool
}

func (r *RosterRefusal) Unwrap() error {
	if r.Stale {
		return podperson.ErrRosterUnavailable
	}
	return proof.ErrNotLive
}

func (r *RosterRefusal) Error() string { return r.Unwrap().Error() + ": " + r.Reason }

func (s *Service) Get(ctx context.Context, id string) (Enrollment, error) {
	var e Enrollment
	err := s.Store.Pool.QueryRow(ctx, `select id, kind, runtime_id, operator, slot, lease_expires_at, projects from enrollments where id=$1 and revoked_at is null`, id).
		Scan(&e.ID, &e.Kind, &e.RuntimeID, &e.Operator, &e.Slot, &e.LeaseExpires, &e.Projects)
	if errors.Is(err, pgx.ErrNoRows) {
		return Enrollment{}, ErrNotLive
	}
	return e, err
}

const jtiPruneEvery = time.Minute

func (s *Service) Replay(ctx context.Context, jti string, expires time.Time) (bool, error) {
	var db execer = s.Store.Pool
	tx, inTx := oauthstore.TxFrom(ctx)
	if inTx {
		db = tx
	}
	tag, err := db.Exec(ctx, `insert into proof_jtis (jti, expires_at) values ($1,$2) on conflict (jti) do nothing`, jti, expires)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if !inTx && s.jtiPruneDue(time.Now()) {
		_, _ = s.Store.Pool.Exec(ctx, `delete from proof_jtis where expires_at < now()`)
	}
	return true, nil
}

func (s *Service) jtiPruneDue(now time.Time) bool {
	s.jtiPruneMu.Lock()
	defer s.jtiPruneMu.Unlock()
	if now.Before(s.jtiPruneAfter) {
		return false
	}
	s.jtiPruneAfter = now.Add(jtiPruneEvery)
	return true
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
