package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

// podVerifier verifies a projected service-account token with the shared internal/oidc verifier
// of the issuer its iss names (issuer, audience, signature, expiry, subject) and reads the pod UID
// claim from the payload that verification's signature covers (oidc.Verifier.VerifyClaims), never
// from the token's text — the check Hawk's token broker makes (_is_pod_bound). A pod's enrollment
// needs the token bound to its pod (Verify); a service's token login reads the account and, when
// the token has one, its pod (VerifyAccount).
type podVerifier struct{ issuers issuerVerifiers }

// PodVerifier verifies the projected tokens of any audience audiences lists, each against the
// issuer it names, over that issuer's one key set; nil on a provider that trusts no cluster and on
// an empty list, since a verifier of no audience takes no token. A pod presents a token of one
// listed audience and is judged as at a verifier of that audience alone (oidc.NewWithKeysFor).
func (p *Provider) PodVerifier(audiences []string) identity.PodVerifier {
	issuers := p.verifier(audiences)
	if issuers == nil {
		return nil
	}
	return podVerifier{issuers: issuers}
}

// VerifyAccount verifies raw as Verify does but accepts a token bound to no pod. Every error wraps
// one of the oidc sentinels (oidc.ErrExpired for an expired token), or is a malformed private claim.
func (v podVerifier) VerifyAccount(ctx context.Context, raw string) (identity.AccountClaims, error) {
	var registered jwt.Claims
	var private struct {
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	claims, issuer, err := v.issuers.VerifyClaims(ctx, raw, &registered, &private)
	if err != nil {
		return identity.AccountClaims{}, err
	}
	var issuedAt time.Time
	if registered.IssuedAt != nil {
		issuedAt = registered.IssuedAt.Time()
	}
	return identity.AccountClaims{
		Subject: claims.Subject, PodUID: private.Kubernetes.Pod.UID, Issuer: issuer.Name,
		Expiry: claims.Expiry, IssuedAt: issuedAt,
	}, nil
}

// Verify verifies a pod's own token, which must be bound to its pod.
func (v podVerifier) Verify(ctx context.Context, raw string) (identity.PodClaims, error) {
	claims, err := v.VerifyAccount(ctx, raw)
	if err != nil {
		return identity.PodClaims{}, err
	}
	if claims.PodUID == "" {
		return identity.PodClaims{}, fmt.Errorf("projected token is not bound to a pod")
	}
	return identity.PodClaims{Subject: claims.Subject, PodUID: claims.PodUID, Issuer: claims.Issuer}, nil
}

// callerVerifier is the pod verifier as an API or NATS caller's: the account is the token's
// subject, bound to a pod or not.
type callerVerifier struct{ pods podVerifier }

// CallerVerifier verifies a service's projected token of any audience audiences lists, each
// against the issuer it names; nil on a provider that trusts no cluster and on an empty list.
func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	issuers := p.verifier(audiences)
	if issuers == nil {
		return nil
	}
	return callerVerifier{pods: podVerifier{issuers: issuers}}
}

func (v callerVerifier) Kind() identity.Kind { return Kind }

// TakesIssuer reports whether iss is the URL of an issuer BROKER_K8S_OIDC_ISSUER names.
func (v callerVerifier) TakesIssuer(iss string) bool {
	return slices.ContainsFunc(v.pods.issuers, func(entry issuerVerifier) bool { return entry.issuer.URL == iss })
}

func (v callerVerifier) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	claims, err := v.pods.VerifyAccount(ctx, raw)
	if err != nil {
		return identity.Caller{}, err
	}
	return identity.Caller{
		Account: identity.Account{Kind: Kind, Address: claims.Subject}, Subject: claims.Subject, Pod: claims.PodUID,
		Issuer: claims.Issuer, IssuedAt: claims.IssuedAt, Expiry: claims.Expiry,
	}, nil
}

// pod answers the claims for a pod's Kubernetes service-account token. The token's own shape is
// read first — the account it was minted for, and the pod it is bound to — and the entry for that
// account second, so an operator reading the refusal learns which of the two to fix. The entry
// must name the issuer that signed the token (tradeIssuer): the same account name in another
// cluster is another ServiceAccount, so a token of an issuer the entry does not name is refused
// (exchange.ErrIssuerNotNamed).
//
// A token carrying no pod uid is refused however the account is listed: Kubernetes mints such a
// token to anyone holding the account's credentials, and it proves only that the account exists,
// where a bound one proves Kubernetes minted it for one pod of its cluster. It does not prove
// that pod still runs: the broker's exchange verifies the token offline against the issuer's
// published keys and asks the cluster nothing, so a token whose pod has been deleted is exchanged
// until its own expiry, which tolerance allows up to 24 hours ahead. What bounds the reach that
// follows is the access token each exchange mints, which lives BROKER_ACCESS_TOKEN_SECONDS (540
// seconds by default). That trades immediate revocation of a pod's token for needing no access to
// a cluster's own interface.
//
// The principal is the account, not the pod: every pod of one account is one holder, so the
// replacement pod of a rolling update, or a Legion session resumed in a relaunched pod, keeps
// writing under the name the pod before it held. What keeps the pods of one account apart from
// one another is therefore not the claim on the name but Instance, the pod uid, which this
// answers for an entry that fixes no session: the exchange mints nothing under that name unless a
// registration its deployment made says that pod uid may use it, and a relaunch is a second pod
// uid registered for the same name rather than a refusal. An entry that fixes a session answers
// no Instance and needs no registration, because the name its tokens carry is the
// configuration's, the same for every pod of the account. So does a job entry that fixes several,
// of which the request names one.
//
// An account entry that names no person names no project either (exchange.CheckGrant), and its
// token acts as the account itself: ProjectScopeNamed with no project and no person, and the
// account as its Service, which a resource server reads in place of a person and Dispatch records
// the token's writes under. A request of its pod naming a project is refused as under any entry
// naming none (exchange.ErrProjectsFixed).
//
// A read entry always fixes its session, so its pods are answered the same way, with the claims
// of a token that writes nothing: the entry's service and session, ProjectScopeNone, and no
// person, no project and no Instance. Its token names no person, so a request of its pod naming
// a project is refused (exchange.ErrProjectsNoPerson), as a machine's whose entry names no person
// is.
//
// A job entry's pods are answered with a token that names the account as its service and no
// person, with the entry's scope and whole list whatever the request names
// (exchange.Claims.Grant), and Instance as any entry's: the pod uid where the entry fixes no
// session, so a job pod registers as a person's pod does, and none where it fixes one.
//
// It answers LegionStatus for a Legion daemon's own entry alone (isLegionDaemon), and IssueCreate
// for a token bound to the one pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names for the account
// (entry.IssueCreatePod, read against the token's signed pod name), whose entry never fixes a
// session and keeps its pod uid as Instance.
//
// An account no entry lists is a person's pod's where the broker's decision says so (personPod):
// ctx is the request's and raw the token as the request carried it, which that decision has the
// pod's cluster review.
//
// Under an enforcing role front (Config.RolesDecide) no entry decides anything: rolePod answers
// from the role front's headers of the token instead.
func (p *Provider) pod(ctx context.Context, raw string, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	read, err := ReadPodToken(token)
	if err != nil {
		return exchange.Claims{}, err
	}
	if p.config.RolesDecide {
		return p.rolePod(ctx, raw, token, read, session, projects)
	}
	account, uid := read.Subject, read.PodUID
	listing, err := p.podEntry(account, uid)
	if errors.Is(err, exchange.ErrNoEntry) {
		return p.personPod(ctx, raw, token, account, uid, session, projects, err)
	}
	if err != nil {
		return exchange.Claims{}, err
	}
	issuer, taken := p.tradeIssuer(token)
	if err := listing.namesIssuer(account, issuer, taken); err != nil {
		return exchange.Claims{}, err
	}
	name, err := listing.fixed().Resolve(session, account)
	if err != nil {
		return exchange.Claims{}, err
	}
	if listing.readOnly {
		if len(projects) > 0 {
			return exchange.Claims{}, fmt.Errorf("%w: %s reads as the service %s and names no person, and the request named %s",
				exchange.ErrProjectsNoPerson, account, listing.read.Service, oauthwire.JoinProjects(projects))
		}
		return exchange.Claims{Session: name, Service: listing.read.Service, Scope: exchange.ProjectScopeNone, Principal: Principal(account)}, nil
	}
	entry := listing.account
	claims := exchange.Claims{Session: name, Principal: Principal(account)}
	if err := claims.Grant(account, account, entry.Person, entry.Project, entry.Job, projects); err != nil {
		return exchange.Claims{}, err
	}
	claims.LegionStatus = isLegionDaemon(entry)
	if entry.IssueCreatePod != "" {
		// The API server binds the signed pod name to its UID and account.
		claims.IssueCreate = read.PodName == entry.IssueCreatePod
	}
	if entry.Session == "" {
		claims.Instance = uid
	}
	return claims, nil
}

// rolePod is pod's answer under an enforcing role front (Config.RolesDecide), which reads no
// entry: the role front's headers of the subject token, which the API put on ctx
// (identity.FrontRolesOf), decide what an entry decides under a front that does not enforce. A
// request that carries no reading of them is refused (identity.ErrNoFrontReading).
//
// A token bound to no pod is refused first, as pod refuses it. A roles header the front sent
// twice or malformed is refused. A pod whose roles header is missing or names none of the roles
// read-only, jobs-<project> and exchange-<project> is a person's pod's where the broker's
// decision says so (personPod, needing no role), and is otherwise refused, since such an account
// names no person. A token of an issuer the exchange does not take is refused
// (exchange.ErrIssuerNotNamed): the issuer is the one whose keys verified the token. Then the
// principal header must name the pod's workload, or the trade is refused. Roles of two of the
// three kinds, and two exchange-<project> roles, are refused as well (identity.ErrRoleRefused):
//
//   - read-only: the claims of a token that writes nothing, whose Service is the one
//     service-<name> role (identity.FrontRoles.Service) and which names no project, under the
//     one session the principal gives (identity.FrontRoles.PrincipalSession).
//   - jobs-<project>: a token over those projects, jobs-public naming the public word
//     (exchange.ParseJobProjects), acting as the account, under the one session the principal
//     gives.
//   - exchange-<project> with pod-register: that project's Legion daemon, under the one session
//     oauthwire.LegionDaemonSessionPrefix + the project, with legion-status
//     (exchange.Claims.LegionStatus), acting for the project's owner in Dispatch
//     (exchange.Claims.OwnerOf, which the exchange asks).
//   - exchange-<project> alone: a pod of that project acting for its owner, under the session
//     its trade names, held to its pod's registration (Instance, the pod uid).
//
// A session the trade names must be the one the principal or the daemon's project gives, where
// one does (exchange.FixedSessions.Resolve). IssueCreate is the issue-create role's beside
// exchange-<project> alone: a job acts for no person and a daemon's session is fixed, and the
// exchange gives neither the right to create issues.
func (p *Provider) rolePod(ctx context.Context, raw string, token map[string]any, read PodToken, session string, projects []string) (exchange.Claims, error) {
	account, uid := read.Subject, read.PodUID
	if err := podBound(account, uid); err != nil {
		return exchange.Claims{}, err
	}
	front, enforced := identity.FrontRolesOf(ctx)
	if !enforced {
		return exchange.Claims{}, fmt.Errorf("%w: the token exchange of %s", identity.ErrNoFrontReading, account)
	}
	if errors.Is(front.Err, rolefront.ErrRepeated) || errors.Is(front.Err, rolefront.ErrMalformed) {
		return exchange.Claims{}, front.Refused()
	}
	issuer, taken := p.tradeIssuer(token)
	scope, err := podScope(front, account)
	if errors.Is(err, errNoScopeRole) && taken && p.config.PersonPods != nil && p.config.PersonPods.Rostered(issuer, account) {
		return p.personPod(ctx, raw, token, account, uid, session, projects, err)
	}
	if err != nil {
		return exchange.Claims{}, err
	}
	if !taken {
		return exchange.Claims{}, fmt.Errorf("%w: %s presented a token of %q, an issuer the exchange does not take", exchange.ErrIssuerNotNamed, account, issuer)
	}
	fixed, err := front.PrincipalSession(account)
	if err != nil {
		return exchange.Claims{}, err
	}
	claims := exchange.Claims{Principal: Principal(account)}
	switch {
	case scope.daemon:
		fixed = oauthwire.LegionDaemonSessionPrefix + scope.owned
	case scope.owned != "":
		fixed, claims.Instance = "", uid
	}
	if claims.Session, err = exchange.FixedSessions(fixed).Resolve(session, account); err != nil {
		return exchange.Claims{}, err
	}
	switch {
	case scope.readOnly:
		if len(projects) > 0 {
			return exchange.Claims{}, fmt.Errorf("%w: %s reads as a service and names no person, and the request named %s",
				exchange.ErrProjectsNoPerson, account, oauthwire.JoinProjects(projects))
		}
		service, err := front.Service(account)
		if err != nil {
			return exchange.Claims{}, err
		}
		claims.Service, claims.Scope = service, exchange.ProjectScopeNone
		return claims, nil
	case scope.jobs:
		if err := claims.Grant(account, account, "", "", scope.job, projects); err != nil {
			return exchange.Claims{}, err
		}
	default:
		if err := claims.Grant(account, account, "", scope.owned, exchange.JobProjects{}, projects); err != nil {
			return exchange.Claims{}, err
		}
		claims.OwnerOf, claims.LegionStatus = scope.owned, scope.daemon
	}
	claims.IssueCreate = !scope.jobs && !scope.daemon && front.Roles.Holds(identity.IssueCreateRole)
	return claims, nil
}

// errNoScopeRole is podScope's refusal of roles of none of the kinds that give a pod's token its
// scope, a missing roles header among them.
var errNoScopeRole = fmt.Errorf("%w: it holds none of the roles %s, %s<project> and %s<project> that give a pod's token its scope",
	identity.ErrRoleRefused, identity.ReadOnlyRole, identity.JobsRolePrefix, identity.ExchangeRolePrefix)

type podRoles struct {
	readOnly, jobs, daemon bool
	job                    exchange.JobProjects
	owned                  string
}

// podScope reads the scope front's roles give account's pod (rolePod), refused as errNoScopeRole
// for a missing roles header or roles of no kind, and as identity.ErrRoleRefused for roles of two
// kinds and two exchange-<project> roles.
func podScope(front identity.FrontRoles, account string) (podRoles, error) {
	if errors.Is(front.Err, rolefront.ErrMissing) {
		return podRoles{}, fmt.Errorf("%w: %s: %w", errNoScopeRole, account, front.Err)
	}
	if refused := front.Refused(); refused != nil {
		return podRoles{}, refused
	}
	owned, err := front.Projects(identity.ExchangeRolePrefix)
	if err != nil {
		return podRoles{}, err
	}
	job, jobs, err := jobRoles(front)
	if err != nil {
		return podRoles{}, err
	}
	scope := podRoles{readOnly: front.Roles.Holds(identity.ReadOnlyRole), jobs: jobs, job: job}
	switch kinds := boolCount(scope.readOnly, jobs, len(owned) > 0); {
	case kinds == 0:
		return podRoles{}, fmt.Errorf("%w: %s", errNoScopeRole, account)
	case kinds > 1:
		return podRoles{}, fmt.Errorf("%w: %s holds roles of two of %s, %s<project> and %s<project>, and a pod's token takes its scope from one",
			identity.ErrRoleRefused, account, identity.ReadOnlyRole, identity.JobsRolePrefix, identity.ExchangeRolePrefix)
	case len(owned) > 1:
		return podRoles{}, fmt.Errorf("%w: %s holds the roles of the projects %s, and a pod's token acts for one project's owner",
			identity.ErrRoleRefused, account, oauthwire.JoinProjects(owned))
	case len(owned) == 1:
		scope.owned, scope.daemon = owned[0], front.Roles.Holds(identity.PodRegisterRole)
	}
	return scope, nil
}

// jobRoles is the job list of front's jobs-<project> roles, jobs-public naming the public word
// (exchange.ParseJobProjects: one project alone, or the public word and the private projects), and
// whether it holds any; a set that is no job list is refused as identity.ErrRoleRefused.
func jobRoles(front identity.FrontRoles) (exchange.JobProjects, bool, error) {
	rests := front.Roles.Named(identity.JobsRolePrefix)
	if len(rests) == 0 {
		return exchange.JobProjects{}, false, nil
	}
	var words []string
	if slices.Contains(rests, oauthwire.ProjectScopePublic) {
		words = append(words, oauthwire.ProjectScopePublic)
	}
	for _, rest := range rests {
		if rest != oauthwire.ProjectScopePublic {
			words = append(words, strings.ToUpper(rest))
		}
	}
	job, err := exchange.ParseJobProjects(strings.Join(words, ","))
	if err != nil {
		return exchange.JobProjects{}, false, fmt.Errorf("%w: the roles %s%s give no job list: %w",
			identity.ErrRoleRefused, identity.JobsRolePrefix, strings.Join(rests, ", "+identity.JobsRolePrefix), err)
	}
	return job, true, nil
}

func boolCount(values ...bool) int {
	count := 0
	for _, value := range values {
		if value {
			count++
		}
	}
	return count
}

// personPod answers the trade of a pod that no entry lists, unlisted being podEntry's refusal of
// it, where the broker's decision of whom a person's pod acts for (Config.PersonPods) calls its
// account, of the issuer that signed its token, a person's pod's: a role namespace's shared
// account that no setting names. The token acts as the person the pod's cluster says the pod acts
// for (PersonOfPod: a review of the very token traded, a read of the pod it is bound to, its owner
// label and its namespace's roster group), as a token of the person's own machine login does: the
// person scope, the projects the trade names, of which the exchange keeps those that Dispatch says are
// public and the person sees, and the session the trade names. That name is held under the
// person's own principal (exchange.PersonPrincipal), which holds the person's machine logins'
// names too, and needs no registration (no Instance). Envoy reads the token as the person's own
// (person:<email>), the principal it reads the person's dev box token as. So a session resumed in
// another of the person's pods, or moved from the person's dev box into a pod, keeps its Dispatch
// name and its Envoy principal, and with it the listener's message handover and Dispatch's
// routing of its replies, which compare that principal. The claims are marked PersonPod, for
// which the exchange asks Dispatch the person's member kind. A restricted member's pod never
// acts as its person.
//
// podEntry has already refused a token bound to no pod. A token of an issuer the exchange does not
// take, and an account the decision calls no person's pod's, are refused as podEntry refused them.
// A trade naming no session is refused naming the account as a person's pod's, since no entry
// lists it, and a session that is not one is refused as a machine login's is; neither asks the
// cluster. The decision's own refusal is the trade's.
func (p *Provider) personPod(ctx context.Context, raw string, token map[string]any, account, uid, session string, projects []string, unlisted error) (exchange.Claims, error) {
	issuer, taken := p.tradeIssuer(token)
	if !taken || p.config.PersonPods == nil || !p.config.PersonPods.Rostered(issuer, account) {
		return exchange.Claims{}, unlisted
	}
	if session == "" {
		return exchange.Claims{}, fmt.Errorf("%w: %s is the account of a person's pod, whose token writes under the session its trade names, and this trade names none",
			exchange.ErrSessionRequired, account)
	}
	name, err := exchange.ResolveSession("", session, account)
	if err != nil {
		return exchange.Claims{}, err
	}
	person, sandbox, err := p.config.PersonPods.PersonOfPodForExchange(ctx, raw, identity.PodClaims{Subject: account, PodUID: uid, Issuer: issuer})
	if err != nil {
		return exchange.Claims{}, err
	}
	claims := exchange.Claims{
		Session: name, Person: person, Scope: exchange.ProjectScopePerson, Projects: slices.Clone(projects),
		Principal: exchange.PersonPrincipal(person), PersonPod: true,
	}
	// The watch's record, never the trade's own words: a pod that names a session the watch did
	// not record for its Sandbox, a subagent's among them, trades as it did before, with no Sandbox
	// evidence on its token.
	if sandbox.Attested(name) {
		claims.SandboxUID = sandbox.UID
		claims.PriorRegistrationAnnotation = sandbox.PriorRegistrationAnnotation
	}
	return claims, nil
}

// tradeIssuer is the name of the exchange's issuer that signed token, a subject token the exchange
// has checked, and true: its one issuer, whose URL the library held the token's iss to, or, of two
// or more, the one whose URL the token's iss is, whose keys checked its signature (TokenTypes). A
// provider whose exchange takes no issuer decides no trade the library lets through, and answers
// the issuer of no name. A token whose iss no exchange issuer has answers that iss, and false.
func (p *Provider) tradeIssuer(token map[string]any) (string, bool) {
	issuers := p.config.ExchangeIssuers
	switch len(issuers) {
	case 0:
		return "", true
	case 1:
		return issuers[0].Name, true
	}
	iss, _ := token["iss"].(string)
	if name, ok := oidc.IssuerName(issuers, &iss); ok {
		return name, true
	}
	return iss, false
}

// isLegionDaemon reports whether entry is a Legion daemon's own entry
// (exchange.Claims.LegionStatus): an account entry that names a project and fixes the session
// oauthwire.LegionDaemonSessionPrefix + that project, compared exactly. It reads the session the
// entry fixes, never the one a request names, and a job entry names no Project, so it is never
// one.
func isLegionDaemon(entry AccountEntry) bool {
	project, fixesDaemonSession := strings.CutPrefix(string(entry.Session), oauthwire.LegionDaemonSessionPrefix)
	return fixesDaemonSession && entry.Project != "" && project == entry.Project
}

// podListing is the entry that lists a pod's account: its AccountEntry, or, when readOnly is set,
// its ReadEntry. New refuses an account both lists name, so exactly one of them answers.
type podListing struct {
	account  AccountEntry
	read     ReadEntry
	readOnly bool
}

// fixed is the session the listing fixes: a read entry's always, an account entry's when it fixes
// one, a job entry's one or several, and empty for an entry that leaves the name to the request.
func (l podListing) fixed() exchange.FixedSessions {
	if l.readOnly {
		return exchange.FixedSessions(l.read.Session)
	}
	return l.account.Session
}

// issuers is the names of the issuers whose tokens the listing's entry takes.
func (l podListing) issuers() []string {
	if l.readOnly {
		return l.read.Issuers
	}
	return l.account.Issuers
}

// namesIssuer refuses, as exchange.ErrIssuerNotNamed, a token of the issuer named issuer that the
// listing's entry does not take (oidc.NamesIssuer), and a token of no issuer the broker takes
// (taken false, issuer then being the URL it names): the same account name in another cluster is
// another ServiceAccount. pod and IssuerNamed share it, so a delegation holds a registered pod to
// the rule its own trade is held to.
func (l podListing) namesIssuer(account, issuer string, taken bool) error {
	if issuers := l.issuers(); !taken || !oidc.NamesIssuer(issuers, issuer) {
		return fmt.Errorf("%w: the entry of %s names the issuers %q, and its token is of %q", exchange.ErrIssuerNotNamed, account, issuers, issuer)
	}
	return nil
}

// IssuerNamed refuses a pod of account whose token the issuer at the URL issuer signed, as pod
// refuses that pod's own token for its issuer (namesIssuer): an account no entry lists
// (exchange.ErrNoEntry), and an issuer the entry does not name (exchange.ErrIssuerNotNamed),
// which an issuer BROKER_K8S_OIDC_ISSUER no longer holds never is. issuer is the URL a
// registration recorded of the token it verified (oauthstore.PodEvidence), read as that issuer's
// current name (oidc.IssuerName), so a renamed issuer keeps the registrations it proved and a
// name moved to another URL takes none of them.
//
// Under an enforcing role front (Config.RolesDecide) no entry is read: an issuer
// BROKER_K8S_OIDC_ISSUER still holds, and BROKER_EXCHANGE_K8S_ISSUER names where it names any, is
// named, and any other is refused (exchange.ErrIssuerNotNamed), as rolePod refuses a token of an
// issuer the exchange does not take.
func (p *Provider) IssuerNamed(account, issuer string) error {
	name, held := oidc.IssuerName(p.config.Issuers, &issuer)
	if p.config.RolesDecide {
		taken := held
		if exchangeIssuers := p.config.ExchangeIssuers; held && len(exchangeIssuers) > 0 {
			_, taken = oidc.IssuerName(exchangeIssuers, &issuer)
		}
		if !taken {
			return fmt.Errorf("%w: %s's registered token is of %q, an issuer the exchange does not take", exchange.ErrIssuerNotNamed, account, issuer)
		}
		return nil
	}
	listing, err := p.listing(account)
	if err != nil {
		return err
	}
	if !held {
		name = issuer
	}
	return listing.namesIssuer(account, name, held)
}

// podEntry is the reading of a pod's identity that pod and Registration both begin with: the
// pod uid the token must carry, refused first because a token bound to no pod proves only that
// the account exists, and then the entry that lists the account (listing). Both refuse in this
// order, in these words, because they are this one helper: a registrar and the exchange that
// reads its row refuse the same pods for the same reasons, which Registration's doc promises.
func (p *Provider) podEntry(account, uid string) (podListing, error) {
	if err := podBound(account, uid); err != nil {
		return podListing{}, err
	}
	return p.listing(account)
}

// podBound refuses, as exchange.ErrNoPodBinding, a token of account bound to no pod (uid ""),
// which proves only that the account exists: podEntry's first refusal, and rolePod's and
// Registration's under an enforcing role front.
func podBound(account, uid string) error {
	if uid == "" {
		return fmt.Errorf("%w: %s presented a token bound to no pod, which proves only that the account exists", exchange.ErrNoPodBinding, account)
	}
	return nil
}

// listing is the entry that lists account, an account entry or a read entry, and
// exchange.ErrNoEntry where none does.
func (p *Provider) listing(account string) (podListing, error) {
	if entry, listed := p.accounts[account]; listed {
		return podListing{account: entry}, nil
	}
	if entry, listed := p.reads[account]; listed {
		return podListing{read: entry, readOnly: true}, nil
	}
	return podListing{}, fmt.Errorf("%w: no entry lists the service account %s", exchange.ErrNoEntry, account)
}

// Registration refuses what a pod-session registration must refuse before it is written: a token
// bound to no pod, an account no entry lists, an entry that fixes a session, which needs no
// registration because its name is the configuration's, and a Legion daemon's session, which only
// that daemon's own entry fixes (exchange.DaemonNamed). A read entry is always the third: it
// fixes the session its token names. The first two refusals are podEntry, the one reading of a
// pod's identity the exchange's decision makes too, so a registrar and the exchange that reads
// its row refuse the same pods for the same reasons. What it does not decide is whether the name
// belongs to the account, which only the claim on the name answers (oauthstore.Store.BindSession),
// and whether the entry names the issuer of a token: pod decides that on the token the pod
// exchanges, and IssuerNamed on the registered token's issuer when a daemon delegates for it.
//
// Under an enforcing role front (Config.RolesDecide) no entry is read: it refuses a token bound to
// no pod and a session no registration may name (identity.RegisteredSessionRefusal), and the
// registration route holds the pod's roles to the registrar's (the API's registerPodSession), so
// a pod whose roles fix its session is refused there.
func (p *Provider) Registration(account, podUID, session string) error {
	if p.config.RolesDecide {
		if err := podBound(account, podUID); err != nil {
			return err
		}
		return identity.RegisteredSessionRefusal(account, session)
	}
	listing, err := p.podEntry(account, podUID)
	if err != nil {
		return err
	}
	if fixed := listing.fixed(); fixed != "" {
		return fmt.Errorf("%w: %s's tokens all name the session %s, which every pod of it may use, so its pods are registered for no name", exchange.ErrSessionFixed, account, fixed)
	}
	return identity.RegisteredSessionRefusal(account, session)
}

// PodIssuers is the URLs of the issuers BROKER_K8S_OIDC_ISSUER names, whose pods' tokens this
// provider verifies (identity.Registry.PodsOf).
func (p *Provider) PodIssuers() []string {
	urls := make([]string, 0, len(p.config.Issuers))
	for _, issuer := range p.config.Issuers {
		urls = append(urls, issuer.URL)
	}
	return urls
}

// PodToken is a verified projected service-account token's claims, read once: the subject and the
// pod it is bound to, which the pod decision reads (pod), and the registered issuer, audience and
// times, which the library's handler already judged and the typed-claims fixture holds to the
// capture (boot's TestEveryIdentityProviderHasATypedClaimsFixture). Numbers are as the verified
// claim map holds them (a JSON number). The pod is kubernetes.io → pod → uid, a non-empty string on
// a pod-bound mounted projection and "" for a token bound to no pod, such as one kubectl create
// token mints. ReadPodToken reads it out of the claim map of a token the exchange's verifier has
// already checked (rfc8693.CustomJWTTypeHandler, the library's handler of a JWT subject token, with
// the key the token type's oauth.keyFunc looks up on the issuer's key set); it parses no token. A
// subject that is absent or no non-empty string is refused; any other claim that is absent or of
// another JSON type reads as empty, which the decision's own rule refuses.
type PodToken struct {
	// Issuer is the `iss` claim.
	Issuer string
	// Subject is the `sub` claim, system:serviceaccount:<namespace>:<name>.
	Subject string
	// Audience is the `aud` claim, a string or a list of them.
	Audience []string
	// Expiry, IssuedAt and NotBefore are `exp`, `iat` and `nbf` in Unix seconds, 0 for none.
	Expiry, IssuedAt, NotBefore int64
	// PodUID is the bound pod's uid.
	PodUID string
	// PodName is the bound pod's name, kubernetes.io → pod → name, which the API server signs
	// with its uid.
	PodName string
}

// ReadPodToken is token, a verified claim map, as a PodToken. A token whose `sub` is absent, null,
// or no non-empty string is refused exchange.ErrClaimMissing (exchange.ClaimString), naming the
// claim.
func ReadPodToken(token map[string]any) (PodToken, error) {
	subject, err := exchange.ClaimString(token, "sub")
	if err != nil {
		return PodToken{}, err
	}
	read := PodToken{Subject: subject, Expiry: unixClaim(token["exp"]), IssuedAt: unixClaim(token["iat"]), NotBefore: unixClaim(token["nbf"])}
	read.Issuer, _ = token["iss"].(string)
	switch audience := token["aud"].(type) {
	case string:
		read.Audience = []string{audience}
	case []string:
		read.Audience = audience
	case []any:
		for _, entry := range audience {
			if text, ok := entry.(string); ok {
				read.Audience = append(read.Audience, text)
			}
		}
	}
	kubernetes, _ := token["kubernetes.io"].(map[string]any)
	pod, _ := kubernetes["pod"].(map[string]any)
	read.PodUID, _ = pod["uid"].(string)
	read.PodName, _ = pod["name"].(string)
	return read, nil
}

// unixClaim is a registered time claim as a verified claim map holds it: a float64 from JSON, an
// int64 the library wrote, or 0 for anything else.
func unixClaim(claim any) int64 {
	switch value := claim.(type) {
	case float64:
		return int64(value)
	case int64:
		return value
	}
	return 0
}
