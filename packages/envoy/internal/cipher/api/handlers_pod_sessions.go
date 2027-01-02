package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

// thumbprintShape is an RFC 7638 SHA-256 thumbprint as a registrar sends it: 32 bytes,
// base64url-encoded with no padding.
var thumbprintShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// podSessionBody is POST /v1/oauth/exchange/pod-sessions's exact shape.
type podSessionBody struct {
	// The pod's own projected Kubernetes ServiceAccount token, of an audience the broker takes
	// (one BROKER_K8S_OIDC_AUDIENCE lists), the very token the registrar hands POST
	// /v1/enrollments as it enrolls that pod, or, where it is set, of
	// BROKER_POD_REGISTRATION_AUDIENCE, which no other route accepts. It is what names the pod —
	// its account is the token's subject and its uid the kubernetes.io pod uid — so a registrar
	// cannot register a pod whose token it does not hold, and nothing is taken on the
	// registrar's word but the session name.
	PodToken string `json:"pod_token"`
	// The session name that pod may exchange under.
	Session string `json:"session"`
	// The RFC 7638 thumbprint of the key the session's own role proves (its agent-secrets key),
	// which binds the registration to that key: the exchange refuses a trade for this session
	// proved with another. Absent, the registration is the pod's, as a session pod's one session
	// is registered.
	Thumbprint string `json:"thumbprint,omitempty"`
	// The registrar's own order of its writes for this pod and session, which the Legion daemon
	// sets to the role's launch generation: a write of a lower generation than the row's changes
	// nothing, so a write an old incarnation sent that the broker commits after the new
	// incarnation's leaves the new key in place. Absent is 0, as a session watch writes.
	Generation int64 `json:"generation,omitempty"`
}

// podSessionResponse is POST /v1/oauth/exchange/pod-sessions's answer: the registration as it now
// stands, so a registrar reads back which pod and name it wrote and how long the broker honours
// it without writing it again (oauthstore.PodSessionRetention past this write).
type podSessionResponse struct {
	// The uid of the pod the registration is for, read from the token the body carried.
	PodUID string `json:"pod_uid"`
	// The session name that pod may exchange under.
	Session string `json:"session"`
	// The thumbprint the registration is bound to, as it now stands; absent for one bound to the
	// pod alone.
	Thumbprint string `json:"thumbprint,omitempty"`
	// The generation of the write that last set the registration, as it now stands: a write of a
	// lower one is answered the row it did not change. Absent for one no registrar gave a
	// generation, so a registrar that sends none, as the session watch does, is answered exactly
	// the fields it was answered before generations existed (R9); a reader takes absent as 0.
	Generation int64 `json:"generation,omitempty"`
	// When the broker stops honouring the registration unless it is written again.
	ExpiresAt time.Time `json:"expires_at"`
}

// registerPodSession is POST /v1/oauth/exchange/pod-sessions: a deployment's own daemon, logging
// in as the service BROKER_SERVICE_LOGINS names its account (serviceAuth) and listed in
// BROKER_POD_REGISTRARS for the pod's account, records that one pod may exchange under one
// session name. The token exchange binds a session name to a principal — the listed service
// account — and never to a pod, so two pods of one account are one principal there and nothing
// in that claim can tell them apart; this row is what does, and the exchange refuses a pod of a
// free-session account whose uid no registration names for the name it asks for. A relaunch is
// a second pod uid registered for the same name, so a successor is never refused what its
// predecessor held.
//
// The refusals come in this order: the role front's of the registrar, under enforce
// (refuseNoRegistrarRole); the body; the pod token; the role front's of the pod, under enforce
// (refusePodOutsideRegistrar); the list (403 POD_REGISTRAR_NOT_LISTED); the caller's own pod (403 POD_CALLER_IS_THE_POD); the thumbprint
// (400 THUMBPRINT_INVALID, then 400 THUMBPRINT_REQUIRED for an OIDC workload's token); the
// generation (400 GENERATION_INVALID); the policy's; and then the store's (409
// SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR, then 409 GENERATION_SUPERSEDED).
//
// The body's token is verified at two audiences (podSessionToken): the broker's own, with the
// verifier an enrolling pod's token is verified with (Deps.Enroll.Pod), which the serviceAuth
// class has already proved the broker has, and, when BROKER_POD_REGISTRATION_AUDIENCE is set, that
// one (Deps.PodRegistrationTokens), which no other route accepts, so a registrar can hold a pod's
// token that registers it and does nothing else. A token either verifier accepts names the pod.
// Any other is answered the verdict of the verifier whose audience it carries: an expired token
// of either audience is 401 POD_TOKEN_EXPIRED, which a registrar retries, and every other, one of
// neither audience included, 401 POD_TOKEN_INVALID. A token whose check reached no verdict,
// because the issuer's discovery document or key set could not be read, is no refusal: 503
// ISSUER_UNAVAILABLE with Retry-After (refuseIssuerUnavailable).
//
// The caller must then be listed for the pod's account: an entry of BROKER_POD_REGISTRARS
// (Deps.PodRegistrars) pairs the account it logs in as with the account the verified token
// names, or the registration is 403 POD_REGISTRAR_NOT_LISTED, naming both accounts. The list,
// and not BROKER_SERVICE_LOGINS, is the registration's authority: a session pod logs in as a
// service too, and a login alone would let it register any pod whose token it holds for a name
// of its choosing. The check needs the verified token, whose account its refusal names, and
// comes before the caller's own pod, so a login no entry names is refused it for every pod, its
// own included, and with the setting unset every registration is refused it, the one 403 a
// registrar retries.
//
// The pod the token names must not be the caller's own: a token naming the account the caller
// logs in as and the very pod the caller's own token names is 403 POD_CALLER_IS_THE_POD, reached
// through an entry that pairs an account with itself. A registrar records which pod may write
// under which name, and a pod that wrote its own row would pick the name it writes under, which
// is the one choice this row takes from it. BROKER_SERVICE_LOGINS may name an account
// BROKER_SERVICES binds to a service, so every pod of that account logs the service in and
// reaches this route; without this a session pod listed for its own account would register
// itself under the name a sibling pod holds. A registrar whose own token names no pod, and one
// registering any pod but the one it runs in, are untouched. The policy then refuses a token
// bound to no pod (400 POD_NOT_BOUND), an account none of BROKER_EXCHANGE_ACCOUNTS,
// BROKER_EXCHANGE_READ_ACCOUNTS and BROKER_EXCHANGE_JOB_ACCOUNTS lists (403 POD_ACCOUNT_NOT_LISTED,
// a code of its own, since the caller's own list refusing is ACCOUNT_NOT_LISTED and the two lists
// are two facts), an account whose entry fixes a session, which every read entry does and a job
// entry that names a session does (409 SESSION_FIXED, since such a pod needs no registration and
// registering one would say something the configuration already says), and a session name no
// request could name back (400 SESSION_INVALID). Each refusal names the account or the name it
// refused and repeats no token.
//
// A session name belongs, for good, to the registrar that first registered it: the row records
// the caller's login account (registrar.Subject, never its service, which every Legion daemon
// shares, nor its pod, which a restart changes), the name's first registration binds the name to
// that account, and a write of a name bound to another registrar is 409
// SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR, naming the session and the registrar that holds it, and
// writes nothing (oauthstore.Store.RegisterPodSession). No sweep and no route ends the binding:
// it holds whatever the name's registrations are, live, lapsed, released or deleted. Two daemons
// listed for one pod account are two registrars, so neither registers a pod, its own or the
// other's, under a name the other holds, and the exchange admits a pod under a name only when the
// registrar holding it registered that pod. The registrar holding a name registers any number of
// pods for it, as a relaunch does. The refusal is answered to the registrar alone and logged at
// Warn, naming the registrar, the holder, the pod and the session.
//
// The body may name the thumbprint of the key the session's own role proves, which binds the
// registration to that key (oauthstore.Store.RegisterPodSession), and a thumbprint that is not
// 43 base64url characters is 400 THUMBPRINT_INVALID. It may name the write's generation, the
// registrar's own order of its writes for this pod and session, and a negative one is 400
// GENERATION_INVALID. The answer is always the registration as stored after the write, its
// generation included: a write naming no key keeps the binding a live row already holds, and a
// write of a lower generation than the row's changes nothing and is answered the row unchanged.
//
// Each write is logged with what it did, since the registrar is the authority here and these
// lines are the one record of who may write under which name. A write applied is logged at Info
// as registered, naming the registrar and the thumbprint and generation it sent beside the ones
// stored, and the thumbprint it replaced when it took a key off the row, by binding the row to
// another key or by taking whole a released row, or a row of another registrar or of none
// (oauthstore.Store.RegisterPodSession); one that names no key and no generation, of a row that
// held no key and names neither after it, logs the line it logged before either existed (R9), the
// registrar included in neither. A write the generation rule refused changed nothing, so it is
// not logged as registered: it logs a line of its own at Warn, naming the registrar and what it
// sent beside the row it left as it was.
//
// An applied write also keeps the verified pod's account and the URL of the issuer whose token
// proved it with the name's permanent binding (oauthstore.PodEvidence), which a registered-session
// delegation holds to the account's current entry. A token whose issuer Deps.Enroll cannot name
// as a URL (enroll.Service.IssuerURL) may register only on the unrestricted route; its write
// keeps no evidence and clears any earlier pod's.
//
// A token of an OIDC issuer BROKER_OIDC_ISSUERS lists is a workload's (instanceTokens): it
// is verified at that issuer's own audience, its account is oidc:<issuer name>:<account claim
// value> and its instance stands for the pod uid in every check above, the registration rule
// being its provider's (oauth.Provider.RegisterPodSession), and its evidence names the URL its
// exact iss gave. Such a registration must name the thumbprint of the key the session proves, or
// it is 400 THUMBPRINT_REQUIRED: the token names the workload and no session, so the key is the
// one thing that tells two sessions of one instance apart.
//
// A registration moves its session when its account or the account the name's last registration
// verified is an OIDC workload's: a move from one workload to another, and between a Kubernetes
// pod and a workload both ways (oauthstore.Store.RegisterPodSession). Such a write takes the
// name's binding first, so registrations and releases of one session take turns. While the
// registrar's live registration of the session for another instance has a later generation, it
// is 409 GENERATION_SUPERSEDED and writes nothing, so a late write of the instance the session
// left does not move it back; it logs a line at Warn naming both generations. An applied move
// releases the session's registrations for every other instance and ends every token those
// registrations admitted, whoever released them, with the ended right that cuts their
// connections, so the instance the session moved away from is refused before the new one can
// trade.
func (s *server) registerPodSession(w http.ResponseWriter, r *http.Request, registrar machine.ServiceAccount) {
	if s.refuseNoRegistrarRole(w, r, registrar) {
		return
	}
	var body podSessionBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	claims, issuerURL, err := s.podSessionToken(r.Context(), body.PodToken)
	switch {
	case errors.Is(err, oidc.ErrExpired):
		writeError(w, http.StatusUnauthorized, "POD_TOKEN_EXPIRED", "the pod's ServiceAccount token has expired")
		return
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		refuseIssuerUnavailable(w, "verify the pod's ServiceAccount token", err)
		return
	case err != nil:
		writeError(w, http.StatusUnauthorized, "POD_TOKEN_INVALID", "the pod's ServiceAccount token does not verify")
		return
	}
	if s.refusePodOutsideRegistrar(w, r, registrar, claims.Subject) {
		return
	}
	if !s.deps.PodRegistrars.Lists(registrar.Subject, claims.Subject) {
		writeError(w, http.StatusForbidden, "POD_REGISTRAR_NOT_LISTED",
			fmt.Sprintf("%s is not listed to register pods of %s (BROKER_POD_REGISTRARS)", registrar.Subject, claims.Subject))
		return
	}
	if err := s.deps.Enroll.AuthorizeRestrictedPod(registrar.Subject, claims.Subject, claims.Issuer); err != nil {
		code := "POD_REGISTRAR_NOT_LISTED"
		if errors.Is(err, exchange.ErrIssuerNotNamed) {
			code = "POD_ISSUER_NOT_LISTED"
		}
		writeError(w, http.StatusForbidden, code, err.Error())
		return
	}
	if claims.Subject == registrar.Subject && registrar.PodUID != "" && claims.PodUID == registrar.PodUID {
		writeError(w, http.StatusForbidden, "POD_CALLER_IS_THE_POD",
			fmt.Sprintf("this is the caller's own pod, %s of %s, and a registrar registers a pod other than the one it runs in", claims.PodUID, claims.Subject))
		return
	}
	if body.Thumbprint != "" && !thumbprintShape.MatchString(body.Thumbprint) {
		writeError(w, http.StatusBadRequest, "THUMBPRINT_INVALID",
			"the thumbprint must be a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded")
		return
	}
	if issuerURL != "" && body.Thumbprint == "" {
		writeError(w, http.StatusBadRequest, "THUMBPRINT_REQUIRED",
			fmt.Sprintf("%s is a workload of an OIDC issuer BROKER_OIDC_ISSUERS lists, and its registration must name the thumbprint of the key its session proves", claims.Subject))
		return
	}
	if body.Generation < 0 {
		writeError(w, http.StatusBadRequest, "GENERATION_INVALID",
			fmt.Sprintf("the generation must be 0 or more, not %d", body.Generation))
		return
	}
	verified := oauthstore.PodEvidence{Account: claims.Subject, Issuer: issuerURL}
	if issuer, named := s.deps.Enroll.IssuerURL(claims.Issuer); issuerURL == "" && named {
		verified.Issuer = issuer
	}
	stored, err := s.deps.OAuth.RegisterPodSession(r.Context(), registrar.Subject, serviceends.Origin{Pod: registrar.PodUID}, verified, claims.PodUID, body.Session, body.Thumbprint, body.Generation)
	if refuseEndedRight(w, err) {
		return
	}
	var held *oauthstore.PodSessionHeldError
	var superseded *oauthstore.PodSessionSupersededError
	switch {
	case errors.Is(err, exchange.ErrNoPodBinding):
		writeError(w, http.StatusBadRequest, "POD_NOT_BOUND", err.Error())
	case errors.Is(err, exchange.ErrNoEntry):
		writeError(w, http.StatusForbidden, "POD_ACCOUNT_NOT_LISTED", err.Error())
	case errors.Is(err, exchange.ErrSessionFixed):
		writeError(w, http.StatusConflict, "SESSION_FIXED", err.Error())
	case errors.Is(err, exchange.ErrSessionInvalid):
		writeError(w, http.StatusBadRequest, "SESSION_INVALID", err.Error())
	case errors.As(err, &held):
		slog.Warn("broker: a pod's session registration was refused: another registrar holds the session name",
			"service", registrar.Service, "registrar", registrar.Subject, "holder", held.Holder,
			"account", claims.Subject, "pod", claims.PodUID, "session", body.Session)
		writeError(w, http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
			fmt.Sprintf("the session name %s is bound to another registrar, %s, which registered it first and holds it for good", held.Session, held.Holder))
	case errors.As(err, &superseded):
		slog.Warn("broker: a pod's session registration was refused: the session's registration for another instance has a later generation",
			"service", registrar.Service, "registrar", registrar.Subject, "account", claims.Subject, "pod", claims.PodUID,
			"session", body.Session, "sent_generation", body.Generation, "later_generation", superseded.Later)
		writeError(w, http.StatusConflict, "GENERATION_SUPERSEDED",
			fmt.Sprintf("the session %s is registered for another instance at generation %d, later than this write's %d, so the session moved on from %s", superseded.Session, superseded.Later, superseded.Generation, superseded.Instance))
	case err != nil:
		writeInternal(w, "register the pod's session name", err)
	default:
		attrs := []any{"service", registrar.Service, "account", claims.Subject, "pod", claims.PodUID, "session", body.Session}
		if body.Thumbprint != "" || body.Generation != 0 || stored.JKT != "" || stored.Generation != 0 || stored.Replaced != "" {
			attrs = append(attrs, "registrar", registrar.Subject, "sent_thumbprint", body.Thumbprint, "sent_generation", body.Generation,
				"thumbprint", stored.JKT, "generation", stored.Generation)
		}
		switch {
		case !stored.Applied:
			slog.Warn("broker: a pod's session registration was not written: the registration holds a later generation", attrs...)
		case stored.Replaced != "":
			slog.Info("broker: registered a pod to write under a session name", append(attrs, "replaced_thumbprint", stored.Replaced)...)
		default:
			slog.Info("broker: registered a pod to write under a session name", attrs...)
		}
		writeJSON(w, http.StatusOK, podSessionResponse{PodUID: claims.PodUID, Session: body.Session, Thumbprint: stored.JKT, Generation: stored.Generation, ExpiresAt: stored.ExpiresAt})
	}
}

// refuseNoRegistrarRole is registerPodSession's first step under an enforcing role front: a
// request whose header the front did not set is 403 ROLE_HEADER_REFUSED (server.roles), and a
// registrar whose header names no group of identity.PodRegisterRole is 403 ROLE_REQUIRED, naming
// that group, each before the body is read. The front then decides who is a registrar, as
// BROKER_POD_REGISTRARS does while it is off; the pairs of that list still hold each registrar to
// the pod accounts it names, and refusePodOutsideRegistrar holds the pod to the registrar's
// project. It writes nothing and reports false with the front off.
func (s *server) refuseNoRegistrarRole(w http.ResponseWriter, r *http.Request, registrar machine.ServiceAccount) bool {
	if !s.deps.RoleFront.Decides(identity.RoleRegistrars) {
		return false
	}
	roles, ok := s.roles(w, r)
	if !ok {
		return true
	}
	if !roles.Holds(identity.PodRegisterRole) {
		writeError(w, http.StatusForbidden, "ROLE_REQUIRED", fmt.Sprintf("%s is not in the group %s, which registers a pod's session", registrar.Subject, s.deps.RoleFront.Group(identity.PodRegisterRole)))
		return true
	}
	return false
}

// refusePodOutsideRegistrar is registerPodSession's role check of the pod, account, under an
// enforcing role front, beside BROKER_POD_REGISTRARS' pairs, which still stand: the role front's
// subject headers of the registration's token must name it in the group of exactly one
// exchange-<project> role, which the registrar's own header names too, and in no group of
// read-only, jobs-<project> or pod-register, whose pods' tokens all name the one session their
// roles fix (the Kubernetes provider's rolePod) and are registered for none. It answers 403
// ROLE_HEADER_REFUSED for a subject header the front refused, 409 SESSION_FIXED for a pod whose
// roles fix its session and 403 ROLE_REQUIRED for any other pod, so a registrar registers the pods
// of its own project alone, whose sessions a delegation then acts for. It writes nothing and
// reports false with the front off.
func (s *server) refusePodOutsideRegistrar(w http.ResponseWriter, r *http.Request, registrar machine.ServiceAccount, account string) bool {
	front := s.deps.RoleFront
	if true || !front.Decides(identity.RoleRegistrars) {
		return false
	}
	own, ok := s.roles(w, r)
	if !ok {
		return true
	}
	pod := identity.ReadFrontRoles(front.Front, r.Header, rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader)
	if pod.Err != nil {
		writeError(w, http.StatusForbidden, "ROLE_HEADER_REFUSED", pod.Err.Error())
		return true
	}
	if pod.Roles.Holds(identity.ReadOnlyRole) || pod.Roles.Holds(identity.PodRegisterRole) || len(pod.Roles.Named(identity.JobsRolePrefix)) > 0 {
		writeError(w, http.StatusConflict, "SESSION_FIXED",
			fmt.Sprintf("%s's roles fix the session its tokens name, so its pods are registered for no name", account))
		return true
	}
	projects, registrars := pod.Roles.Named(identity.ExchangeRolePrefix), own.Named(identity.ExchangeRolePrefix)
	if len(projects) != 1 || !slices.Contains(registrars, projects[0]) {
		writeError(w, http.StatusForbidden, "ROLE_REQUIRED",
			fmt.Sprintf("%s registers the pods of its own %s<project> roles (%s), and the role front names %s in the groups of %s",
				registrar.Subject, identity.ExchangeRolePrefix, strings.Join(registrars, ", "), account, strings.Join(projects, ", ")))
		return true
	}
	return false
}

// podSessionToken verifies a registration's token, raw, and answers its claims and, for a token of
// an OIDC issuer an instanceTokens verifier takes by its exact iss, that issuer's URL: such a token
// is that verifier's alone to judge. Every other token is a pod's (kubernetesPodToken), answered
// no URL, as before the OIDC issuers existed.
func (s *server) podSessionToken(ctx context.Context, raw string) (identity.AccountClaims, string, error) {
	if iss, err := oidc.UnverifiedIssuer(raw); err == nil {
		for _, instances := range s.instanceTokens() {
			if instances.TakesIssuer(iss) {
				claims, err := instances.VerifyAccount(ctx, raw)
				return claims, iss, err
			}
		}
	}
	claims, err := s.kubernetesPodToken(ctx, raw)
	return claims, "", err
}

// instanceTokens are the verifiers of the registration tokens of the OIDC issuers the identity
// registry lists (identity.Registry.Instances, through Deps.OAuth, whose rule the route then
// runs), so every server built on that registry takes those workloads' tokens and no caller sets
// them apart.
func (s *server) instanceTokens() []identity.InstanceVerifier {
	if s.deps.OAuth == nil {
		return nil
	}
	return s.deps.OAuth.Instances()
}

// kubernetesPodToken verifies a registration's pod token, raw: at the audiences the broker's own
// BROKER_K8S_OIDC_AUDIENCE lists (Deps.Enroll.Pod) and, where BROKER_POD_REGISTRATION_AUDIENCE is
// set, at that audience too (Deps.PodRegistrationTokens). A token either verifier accepts is
// answered its claims. Any other is answered the error of the verifier whose audience it carries:
// an oidc.ErrAudience from one verifier yields to the other's error. A verifier judges a token's
// audience before its expiry, so an expired token of any of those audiences answers
// oidc.ErrExpired, and the daemon retries it; a token of none of them answers the second
// verifier's oidc.ErrAudience. registerPodSession is the one caller, so no other route accepts a
// token of the registration audience.
func (s *server) kubernetesPodToken(ctx context.Context, raw string) (identity.AccountClaims, error) {
	claims, err := s.deps.Enroll.Pod.VerifyAccount(ctx, raw)
	if err == nil || s.deps.PodRegistrationTokens == nil {
		return claims, err
	}
	registration, registrationErr := s.deps.PodRegistrationTokens.VerifyAccount(ctx, raw)
	switch {
	case registrationErr == nil:
		return registration, nil
	case errors.Is(err, oidc.ErrAudience):
		return identity.AccountClaims{}, registrationErr
	default:
		return identity.AccountClaims{}, err
	}
}

// maxReleasedSessions is the most entries a release's session list may hold, counted as sent,
// before a name given twice is dropped: with readJSON's 1 MiB it bounds what one call asks of the
// store, by count as well as by bytes, so a caller with more names, or with many long ones, sends
// them in more than one call.
const maxReleasedSessions = 4096

// podSessionReleaseBody is POST /v1/oauth/exchange/pod-sessions/release's exact shape.
type podSessionReleaseBody struct {
	// The session names whose registrations by the caller's login account the call releases: 1 to
	// 4096 entries, counted as sent, each a string, so a null entry is refused. Any string is a
	// name: one the registration route could never have taken (empty, over 200 bytes, or with
	// white space or an unprintable character, a NUL byte among them) matches no registration, so
	// it is released with nothing to release, and a name given twice counts once. The broker drops
	// such a name before it queries its store, which is also what keeps a NUL byte, which Postgres
	// refuses in text, from failing the release.
	Sessions []string `json:"sessions"`
}

// UnmarshalJSON reads a release's body as readJSON reads every body, with no field the body does
// not declare, and refuses a null entry of sessions, naming its index. Decoded into a []string, as
// readJSON alone would, a null entry is the empty string, which is a name released with nothing to
// release, so {"sessions": [null]} would be answered 200 for a body outside the route's shape,
// where {"sessions": [1]} is refused. The refusal is a decode error, so readJSON answers it 400
// INVALID_REQUEST, as it answers an entry that is not a string. readJSON's own
// DisallowUnknownFields does not reach a method of this kind, which decodes the bytes it is handed
// itself, so the decoder here sets its own. A sessions that is absent or null, and a body of null,
// which encoding/json hands this method too, leave Sessions empty, which the handler refuses 400
// SESSIONS_INVALID with the count.
func (b *podSessionReleaseBody) UnmarshalJSON(data []byte) error {
	type podSessionReleaseBody struct {
		Sessions []*string `json:"sessions"`
	}
	var sent podSessionReleaseBody
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sent); err != nil {
		return err
	}
	sessions := make([]string, len(sent.Sessions))
	for i, session := range sent.Sessions {
		if session == nil {
			return fmt.Errorf("sessions[%d] is null, and each session name is a string", i)
		}
		sessions[i] = *session
	}
	b.Sessions = sessions
	return nil
}

// podSessionReleaseResponse is POST /v1/oauth/exchange/pod-sessions/release's answer: two counts,
// a fixed size whatever the list, so it fits any client's read limit.
type podSessionReleaseResponse struct {
	// The number of distinct session names the request asked to release.
	Sessions int `json:"sessions"`
	// The number of live registrations of those names that the caller's login account wrote and
	// that are released after the call, by this call or an earlier one: 0 for names that account
	// holds no registration of, which are released all the same.
	Released int `json:"released"`
}

// releasePodSessions is POST /v1/oauth/exchange/pod-sessions/release: a deployment's own daemon
// releases the session names it registered at POST /v1/oauth/exchange/pod-sessions, as it does
// when the claim those names served ends, so a pod it registered under them, still holding a
// token it can present, trades under them no more.
//
// Who may call is who may call the registration route (serviceAuth): an account
// BROKER_SERVICE_LOGINS lists, presenting its own projected ServiceAccount token for the broker's
// audience, and nothing else. The class answers before the handler, as it does for the
// registration: 401 for the token, 403 ACCOUNT_NOT_LISTED for an account the logins do not name,
// 403 PERSON_ACCOUNT for an account BROKER_POD_OPERATORS maps to a person (serviceCaller), and 429
// with Retry-After from the account class's per-address bucket. BROKER_POD_REGISTRARS does not gate
// it, so a registrar whose entry was taken out still releases what it registered while it was
// listed, unless BROKER_POD_OPERATORS then maps its account to a person: serviceCaller refuses that
// account 403 PERSON_ACCOUNT, so a registrar that is to be mapped releases before it is mapped. A
// release is the registrar account's (registrar.Subject), not a pod's: it releases every live
// registration of each named session that the account wrote, whichever pod of the account logged in
// to write it. So every pod of an account paired with itself in BROKER_POD_REGISTRARS, which
// BROKER_SERVICE_LOGINS lists so that the pair registers anything, logs in as that registrar and
// can release every registration that account wrote, by session name alone, with no token of the
// pod whose trade it ends. Every pod that runs as any registrar's account logs in as that registrar
// in the same way and can release every registration that account wrote. So a deployment lists as a
// registrar only an account whose pods may end the trades of every pod that account registers. An
// account paired with itself is the common case of an account whose pods may not. The caller stops
// every write of the names it releases first, its renewal and any write in flight: a registration
// write by the caller's login account after the release makes that registration live again.
//
// The body is exactly {"sessions": [...]}, at most 1 MiB (413 REQUEST_TOO_LARGE above it); an
// unknown field, a body that is not JSON, and an entry that is not a string are 400
// INVALID_REQUEST, a null entry naming its index (podSessionReleaseBody.UnmarshalJSON). A list
// that is missing, null or empty, a body of null included, or that holds more than
// maxReleasedSessions entries counted as sent, is 400 SESSIONS_INVALID, naming the count. Any
// string is a name and none is refused: one the registration route could never have taken
// matches no registration (exchange.ValidSession), so it is released with nothing to release. The
// store drops such a name before its query (oauthstore.Store.ReleasePodSessions), which is also
// what keeps a NUL byte, which JSON's \u0000 carries and Postgres refuses in text, out of the
// query, where it would fail the release as a 500.
//
// The release is one transaction (oauthstore.Store.ReleasePodSessions): every live registration of
// each named session that the caller's login account wrote is marked released, once, so a repeat
// does not move the mark. Nothing is deleted and no expiry moves, and no registration of another
// registrar is touched or revealed. The answer is 200 {"sessions", "released"}: the number of
// distinct names asked, and the number of live registrations of those names that the caller's
// login account wrote and that are released after the call. A 200 means every named session is
// released: from its commit on, the exchange refuses each registration of each named session that
// the caller's login account wrote (a permanent invalid_grant); the rows stay until they expire, at
// most oauthstore.PodSessionRetention after their last write; each name stays bound to that
// account, as it is for good from its first registration, so no other registrar registers it,
// then or later; and a later registration write of a pod and name by that account makes that one
// registration live again and nothing else. released: 0, for a name that account holds no
// registration of, is still released. A repeat of the call answers the same and changes nothing,
// so a retry after a lost answer is safe.
//
// Every other answer releases nothing: the refusals above, a 5xx, and a 404 or 405 from a broker
// of an older build or with no OAuth provider, which mounts no /v1/oauth/ route. Only a 200 says
// the names are released, and anything else is "not released, try again".
//
// It revokes no access token: one minted before the release commits, or by an exchange that read
// the registration just before, lives to its own expiry, at most BROKER_ACCESS_TOKEN_SECONDS (540
// seconds by default) after the release.
//
// Each release is logged at Info, naming the service, the registrar, the number of names asked
// and the number of registrations released, since the registrar is the authority here and these
// lines are the record of which registrar stopped its pods' trades, and when.
func (s *server) releasePodSessions(w http.ResponseWriter, r *http.Request, registrar machine.ServiceAccount) {
	var body podSessionReleaseBody
	if !readJSON(w, r, &body, "INVALID_REQUEST") {
		return
	}
	if len(body.Sessions) == 0 || len(body.Sessions) > maxReleasedSessions {
		writeError(w, http.StatusBadRequest, "SESSIONS_INVALID",
			fmt.Sprintf("sessions holds %d names; a release names 1 to %d, and a caller with more sends them in more than one call", len(body.Sessions), maxReleasedSessions))
		return
	}
	slices.Sort(body.Sessions)
	names := slices.Compact(body.Sessions)
	released, err := s.deps.OAuth.ReleasePodSessions(r.Context(), registrar.Subject, names)
	if err != nil {
		writeInternal(w, "release the pod session names", err)
		return
	}
	slog.Info("broker: released a registrar's pod-session registrations",
		"service", registrar.Service, "registrar", registrar.Subject, "sessions", len(names), "released", released)
	writeJSON(w, http.StatusOK, podSessionReleaseResponse{Sessions: len(names), Released: released})
}
