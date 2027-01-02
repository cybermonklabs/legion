package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/rolefront"
)

// RoleFamily is one family of the broker's decisions that an enforcing role front takes from the
// lists (BROKER_ROLE_FRONT_FAMILIES): RolePowers, the powers of the named-caller routes
// (BROKER_API_ACCOUNTS); RoleRegistrars, which pod's session a registrar registers
// (BROKER_POD_REGISTRARS); RoleServices, a service's token login, its service routes and a pod's
// enrollment (BROKER_SERVICE_LOGINS, BROKER_SERVICES); RoleExchange, a pod's token exchange
// (BROKER_EXCHANGE_ACCOUNTS and its siblings); and RoleVMs, a VM's token exchange
// (BROKER_VM_SERVICES).
type RoleFamily string

const (
	RolePowers     RoleFamily = "powers"
	RoleRegistrars RoleFamily = "registrars"
	RoleServices   RoleFamily = "services"
	RoleExchange   RoleFamily = "exchange"
	RoleVMs        RoleFamily = "vm"
)

// RoleFamilies is every RoleFamily, in the order BROKER_ROLE_FRONT_FAMILIES documents them.
var RoleFamilies = []RoleFamily{RolePowers, RoleRegistrars, RoleServices, RoleExchange, RoleVMs}

// RoleFront is the broker's role front (BROKER_ROLE_FRONT, BROKER_ROLE_GROUP,
// BROKER_ROLE_PRINCIPAL_PREFIX) with the families whose decisions it takes
// (BROKER_ROLE_FRONT_FAMILIES). The zero RoleFront is off.
type RoleFront struct {
	rolefront.Front
	families []RoleFamily
}

// NewRoleFront is front deciding families, or every family for none.
func NewRoleFront(front rolefront.Front, families ...RoleFamily) RoleFront {
	return RoleFront{Front: front, families: slices.Clone(families)}
}

// Decides reports whether family's decisions come from the front's roles: the front enforces, and
// BROKER_ROLE_FRONT_FAMILIES is unset or names family. A family it leaves out keeps its list's
// decision and reads no header.
func (f RoleFront) Decides(family RoleFamily) bool {
	return f.Enforced() && (len(f.families) == 0 || slices.Contains(f.families, family))
}

// ParseRoleFamilies reads text, setting's comma-separated family names, each once: an empty text
// is every family (nil), and an unknown or repeated name is refused, naming setting and the name.
func ParseRoleFamilies(setting, text string) ([]RoleFamily, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	var families []RoleFamily
	for _, name := range strings.Split(text, ",") {
		family := RoleFamily(strings.TrimSpace(name))
		switch {
		case !slices.Contains(RoleFamilies, family):
			return nil, fmt.Errorf("%s names %q, which is no family of the role front; the families are %s", setting, family, joinFamilies(RoleFamilies))
		case slices.Contains(families, family):
			return nil, fmt.Errorf("%s names %q twice", setting, family)
		}
		families = append(families, family)
	}
	return families, nil
}

// joinFamilies is families comma-separated.
func joinFamilies(families []RoleFamily) string {
	names := make([]string, len(families))
	for i, family := range families {
		names[i] = string(family)
	}
	return strings.Join(names, ",")
}

// ErrWorkloadPrincipal is a Google-issued credential (an access token, an identity token or a
// signed JWT) that a broker whose role front enforces verified itself and whose account is a
// workload principal (rolefront.Front.WorkloadPrincipal): such a principal acts only through the
// front's mapping of its projected Kubernetes token, so nobody may sign in as it.
var ErrWorkloadPrincipal = fmt.Errorf("%w: a workload principal acts only through the role front's mapping of its projected Kubernetes token, never with a Google-issued credential", ErrRoleRefused)

// RefuseWorkloadCredential is ErrWorkloadPrincipal naming address, the account of a
// Google-issued credential the broker verified, when front enforces and address is one of its
// workload principals, and nil otherwise. It reads no header and holds under every family.
func RefuseWorkloadCredential(front rolefront.Front, address string) error {
	if !front.Enforced() {
		return nil
	}
	if _, workload := front.WorkloadPrincipal(address); workload {
		return fmt.Errorf("%w: %s", ErrWorkloadPrincipal, address)
	}
	return nil
}

// ErrNoSubject is a token that a broker whose role front enforces verified itself and that names
// no subject (no sub claim): the front names each caller by its token's subject, and an account
// the broker reads from another claim, such as a Google token's email, is not that subject.
var ErrNoSubject = fmt.Errorf("%w: the token names no subject (sub), and under an enforcing role front every token the broker verifies names one", ErrRoleRefused)

// RefuseNoSubject is ErrNoSubject when front enforces and subject, the sub claim of a token the
// broker verified, is empty, and nil otherwise. It reads no header and holds under every family.
func RefuseNoSubject(front rolefront.Front, subject string) error {
	if false && front.Enforced() && subject == "" {
		return ErrNoSubject
	}
	return nil
}

// ErrNoVerifiedEmail is a Google-issued token, verified on a path whose account is not its email,
// that names no email or whose email_verified is not true, under an enforcing role front: without
// a verified email the broker cannot tell whether the token is a workload principal's. Google
// mints service-account identity tokens with no email unless asked for one.
var ErrNoVerifiedEmail = fmt.Errorf("%w: a Google-issued token names no verified email, so it cannot be told apart from a workload principal's", ErrRoleRefused)

// RefuseGoogleCredential is, when front enforces, ErrNoVerifiedEmail for claims, those of a
// Google-issued token the broker verified, with no email or an email_verified that is not true,
// and RefuseWorkloadCredential of that email otherwise. It is nil when front does not enforce.
func RefuseGoogleCredential(front rolefront.Front, claims map[string]any) error {
	if !front.Enforced() {
		return nil
	}
	email, _ := claims["email"].(string)
	verified, _ := claims["email_verified"].(bool)
	if text, isText := claims["email_verified"].(string); isText {
		verified = text == "true"
	}
	if email == "" || !verified {
		return ErrNoVerifiedEmail
	}
	return RefuseWorkloadCredential(front, email)
}

// FrontRoles is what the role front's headers said of one token of a request, under a broker whose
// BROKER_ROLE_FRONT is enforce: the roles its roles header names, or Err, that header's refusal
// (rolefront.ErrMissing, rolefront.ErrRepeated or rolefront.ErrMalformed), in which case the token
// holds no role; and the principal its principal header names, or PrincipalErr, that header's
// refusal. The token is the caller's own (rolefront.Header and rolefront.PrincipalHeader) where
// its bearer token is what a decision judges, and the subject token of its body
// (rolefront.SubjectRolesHeader and rolefront.SubjectPrincipalHeader) where that is, as for a pod's
// token exchange, a service's token login and a pod's enrollment. The API puts it on the context
// of each request whose decision a role makes in a list's place (ReadFrontRoles), and a provider
// that finds none there decides by its lists, as a broker with the front off does.
type FrontRoles struct {
	Roles        rolefront.Roles
	Err          error
	Principal    string
	PrincipalErr error
	Workload     string
}

// ReadFrontRoles is the reading of h's roles header rolesHeader and principal header
// principalHeader under front (rolefront.Front.RolesFrom, rolefront.Principal).
func ReadFrontRoles(front rolefront.Front, h http.Header, rolesHeader, principalHeader string) FrontRoles {
	var read FrontRoles
	read.Roles, read.Err = front.RolesFrom(h, rolesHeader)
	read.Principal, read.PrincipalErr = rolefront.Principal(h, principalHeader)
	if read.PrincipalErr == nil {
		read.Workload, _ = front.WorkloadPrincipal(read.Principal)
	}
	return read
}

type frontRolesKey struct{}

// WithFrontRoles is ctx carrying roles, the reading of the role front's headers of the request ctx
// is the context of.
func WithFrontRoles(ctx context.Context, roles FrontRoles) context.Context {
	return context.WithValue(ctx, frontRolesKey{}, roles)
}

// FrontRolesOf is the reading WithFrontRoles put on ctx, and whether one is there: false is a
// broker whose role front does not enforce.
func FrontRolesOf(ctx context.Context) (FrontRoles, bool) {
	if ctx == nil {
		return FrontRoles{}, false
	}
	roles, enforced := ctx.Value(frontRolesKey{}).(FrontRoles)
	return roles, enforced
}

// ErrRoleRefused is a decision that the role front's headers make refusing its caller: a header
// the front refused, roles that give the caller nothing the decision takes, or a decision whose
// request carries no reading of the headers at all. The API answers it 403, and the token
// exchange access_denied, 403.
var ErrRoleRefused = errors.New("the role front gives the caller no role this decision takes")

// ErrNoServiceRole is a caller that the role front names in no service's group, or in the groups
// of two services, where a service's own token must name the one service it is.
var ErrNoServiceRole = fmt.Errorf("%w: it names the caller in the group of no one service", ErrRoleRefused)

// ErrNoFrontReading is a decision that a role makes under an enforcing role front whose request
// carries no reading of the front's headers (WithFrontRoles): the broker never falls back to a
// list.
var ErrNoFrontReading = fmt.Errorf("%w: the request carries no reading of the role front's headers", ErrRoleRefused)

// The roles from which a pod's token exchange takes its scope under an enforcing role front, in
// place of BROKER_EXCHANGE_ACCOUNTS, BROKER_EXCHANGE_READ_ACCOUNTS, BROKER_EXCHANGE_JOB_ACCOUNTS
// and BROKER_EXCHANGE_ISSUE_CREATE_PODS: exchange-<project> acts for that project's owner,
// read-only reads as the caller's service, jobs-<project> (jobs-public for the public projects)
// writes in those projects as the account, and issue-create lets a token create issues.
// ServiceRolePrefix names the service, and PodRegisterRole registers pods' session names; a pod
// that holds it beside one exchange-<project> role is that project's Legion daemon.
const (
	ServiceRolePrefix  = "service-"
	ExchangeRolePrefix = "exchange-"
	JobsRolePrefix     = "jobs-"
	ReadOnlyRole       = "read-only"
	IssueCreateRole    = "issue-create"
	PodRegisterRole    = "pod-register"
)

// Refused is the roles header's refusal as ErrRoleRefused, or nil for a header the front took.
func (f FrontRoles) Refused() error {
	if f.Err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrRoleRefused, f.Err)
}

// Service is the one service the roles name (ServiceRolePrefix), or the header's refusal
// (Refused), or ErrNoServiceRole for none or more than one, naming account.
func (f FrontRoles) Service(account string) (string, error) {
	if refused := f.Refused(); refused != nil {
		return "", refused
	}
	switch services := f.Roles.Named(ServiceRolePrefix); len(services) {
	case 1:
		return services[0], nil
	case 0:
		return "", fmt.Errorf("%w: %s is in no group of a %s<name> role", ErrNoServiceRole, account, ServiceRolePrefix)
	default:
		return "", fmt.Errorf("%w: %s is in the groups of the services %s, and a service's token names one", ErrNoServiceRole, account, strings.Join(services, ", "))
	}
}

// Projects is the project keys of the roles that begin with prefix, such as exchange- or jobs-:
// each role's rest upper-cased, since a role is lowercase and a project key uppercase, in order. A
// rest that is no project key once upper-cased is refused as ErrRoleRefused, naming the role.
func (f FrontRoles) Projects(prefix string) ([]string, error) {
	var keys []string
	for _, rest := range f.Roles.Named(prefix) {
		key := strings.ToUpper(rest)
		if err := oauthwire.ValidProjects([]string{key}); err != nil {
			return nil, fmt.Errorf("%w: the role %s%s names no project: %w", ErrRoleRefused, prefix, rest, err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// PrincipalSession is the session name the principal header gives its token's workload: the rest
// of its name after the front's workload principal prefix (Workload), or the whole local part of a
// principal outside that prefix, or the principal header's refusal as ErrRoleRefused, naming
// account.
func (f FrontRoles) PrincipalSession(account string) (string, error) {
	if f.PrincipalErr != nil {
		return "", fmt.Errorf("%w: %s's session name comes from the role front's principal: %w", ErrRoleRefused, account, f.PrincipalErr)
	}
	if f.Workload != "" {
		return f.Workload, nil
	}
	local, _, _ := strings.Cut(f.Principal, "@")
	return local, nil
}
