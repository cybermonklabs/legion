package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/rolefront"
)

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
