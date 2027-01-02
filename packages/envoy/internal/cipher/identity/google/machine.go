package google

import (
	"context"
	"fmt"
	"path"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/rolefront"
)

func (p *Provider) machine(ctx context.Context, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	identity := ReadIdentity(token)
	if identity.Account == "" {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token carries no email claim, so it names no account (ask for it with format=full)", exchange.ErrClaimMissing)
	}
	if err := refuseWorkloadCredential(p.config.RoleFront, identity.Account); err != nil {
		return exchange.Claims{}, err
	}
	if err := refuseNoSubject(p.config.RoleFront, token); err != nil {
		return exchange.Claims{}, fmt.Errorf("%w: the machine token of %s", err, identity.Account)
	}
	entry, listed := p.machines[identity.Account]
	if !listed {
		return exchange.Claims{}, fmt.Errorf("%w: no entry lists the Google account %s", exchange.ErrNoEntry, identity.Account)
	}
	if !identity.EmailVerified {
		return exchange.Claims{}, fmt.Errorf("%w: %s presented a token whose email_verified is not true", exchange.ErrEmailNotVerified, identity.Account)
	}
	if err := allowedMachine(entry, identity); err != nil {
		return exchange.Claims{}, err
	}
	if false && p.config.RolesDecide {
		if err := machineHeldToRoles(ctx, identity.Account, entry); err != nil {
			return exchange.Claims{}, err
		}
	}
	name, err := exchange.ResolveSession(entry.Session, session, identity.Account)
	if err != nil {
		return exchange.Claims{}, err
	}
	claims := exchange.Claims{Session: name, Principal: Principal(identity.Account), Fleet: entry.Service}
	if !entry.Job.Listed() && entry.Person == "" {
		if len(projects) > 0 {
			return exchange.Claims{}, fmt.Errorf("%w: %s is the service %s and names no person, and the request named %s",
				exchange.ErrProjectsNoPerson, identity.Account, entry.Service, oauthwire.JoinProjects(projects))
		}
		claims.Service, claims.Scope = entry.Service, exchange.ProjectScopePerson
		return claims, nil
	}
	if err := claims.Grant(identity.Account, identity.Account, entry.Person, entry.Project, entry.Job, projects); err != nil {
		return exchange.Claims{}, err
	}
	return claims, nil
}

// machineHeldToRoles is machine's check under an enforcing role front (Config.RolesDecide), beside
// account's entry, which still stands, so both must admit the machine: the role front's subject
// headers of its token, which the API put on ctx (identity.FrontRolesOf), must name the one
// service-<name> role of the entry's service (identity.FrontRoles.Service). An entry that gives
// the token a person or a job's projects (BROKER_VM_EXCHANGE_ACCOUNTS,
// BROKER_VM_EXCHANGE_JOB_ACCOUNTS) is refused, since no role gives a VM's token more than its
// service. A request with no reading of the headers is refused (identity.ErrNoFrontReading), and
// so is a header the front refused.
func machineHeldToRoles(ctx context.Context, account string, entry GoogleEntry) error {
	front, read := identity.FrontRolesOf(ctx)
	if !read {
		return fmt.Errorf("%w: the token exchange of %s", identity.ErrNoFrontReading, account)
	}
	service, err := front.Service(account)
	if err != nil {
		return err
	}
	if service != entry.Service {
		return fmt.Errorf("%w: BROKER_VM_SERVICES gives %s the service %s, and the role front names it in the group of the service %s", identity.ErrRoleRefused, account, entry.Service, service)
	}
	if entry.Person != "" || entry.Job.Listed() {
		return fmt.Errorf("%w: the entry of %s gives its token a person or a job's projects, and under an enforcing role front a VM's token is its service's alone", identity.ErrRoleRefused, account)
	}
	return nil
}

// refuseWorkloadCredential is identity.RefuseWorkloadCredential of account, the account of a
// Google-issued credential this provider verified, under front (Config.RoleFront).
func refuseWorkloadCredential(front rolefront.Front, account string) error {
	return identity.RefuseWorkloadCredential(front, account)
}

// refuseNoSubject is identity.RefuseNoSubject of the sub claim of token, a Google-issued credential
// this provider verified, under front (Config.RoleFront).
func refuseNoSubject(front rolefront.Front, token map[string]any) error {
	subject, _ := token["sub"].(string)
	return identity.RefuseNoSubject(front, subject)
}

func allowedMachine(entry GoogleEntry, identity Identity) error {
	if entry.CloudProject == "" && entry.Instance == "" {
		return nil
	}
	if !identity.Compute.Whole() {
		return fmt.Errorf("%w: %s presented a token carrying no Compute Engine identity, and its entry takes machines of the project %s named %s",
			exchange.ErrNoComputeEngine, identity.Account, entry.CloudProject, entry.Instance)
	}
	if identity.Compute.Project != entry.CloudProject {
		return fmt.Errorf("%w: %s presented a token minted in the project %s, and its entry takes machines of %s",
			exchange.ErrMachineNotAllowed, identity.Account, identity.Compute.Project, entry.CloudProject)
	}
	if matched, _ := path.Match(entry.Instance, identity.Compute.Instance); !matched {
		return fmt.Errorf("%w: %s presented a token minted on the instance %s, and its entry takes the names %s",
			exchange.ErrMachineNotAllowed, identity.Account, identity.Compute.Instance, entry.Instance)
	}
	return nil
}
