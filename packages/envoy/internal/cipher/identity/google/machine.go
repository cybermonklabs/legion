package google

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func (p *Provider) machine(token map[string]any, session string, projects []string) (exchange.Claims, error) {
	identity := ReadIdentity(token)
	if identity.Account == "" {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token carries no email claim, so it names no account (ask for it with format=full)", exchange.ErrClaimMissing)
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

func allowedMachine(entry GoogleEntry, identity Identity) error {
	if entry.UniqueID == "" {
		return fmt.Errorf("%w: the entry for %s has no Google service account unique ID (BROKER_VM_UNIQUE_IDS)",
			exchange.ErrMachineNotAllowed, identity.Account)
	}
	if identity.Subject != entry.UniqueID {
		return fmt.Errorf("%w: %s presented token sub %q, but its entry requires Google service account unique ID %q",
			exchange.ErrMachineNotAllowed, identity.Account, identity.Subject, entry.UniqueID)
	}
	if entry.CloudProject == "" && entry.InstanceID == "" {
		return nil
	}
	if !identity.Compute.Whole() {
		return fmt.Errorf("%w: %s presented a token carrying no Compute Engine identity, and its entry requires project %s and instance ID %s",
			exchange.ErrNoComputeEngine, identity.Account, entry.CloudProject, entry.InstanceID)
	}
	if identity.Compute.Project != entry.CloudProject {
		return fmt.Errorf("%w: %s presented a token minted in the project %s, and its entry takes machines of %s",
			exchange.ErrMachineNotAllowed, identity.Account, identity.Compute.Project, entry.CloudProject)
	}
	if identity.Compute.InstanceID != entry.InstanceID {
		return fmt.Errorf("%w: %s presented a token minted on instance ID %s, but its entry requires %s",
			exchange.ErrMachineNotAllowed, identity.Account, identity.Compute.InstanceID, entry.InstanceID)
	}
	return nil
}
