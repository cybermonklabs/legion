package google

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/oidc"
)

func (p *Provider) person(token, actor map[string]any, session string, projects []string) (exchange.Claims, error) {
	if actor == nil {
		return exchange.Claims{}, fmt.Errorf("%w: a person signs in on a machine, so the machine's own Google identity token is presented as the actor token (%s)", exchange.ErrNoActorToken, ActorTokenTypeMachine)
	}
	machine := ReadIdentity(actor)
	if machine.Account == "" {
		return exchange.Claims{}, fmt.Errorf("%w: the actor token carries no email claim, so it names no machine (ask for it with format=full)", exchange.ErrClaimMissing)
	}
	if err := refuseWorkloadCredential(p.config.RoleFront, machine.Account); err != nil {
		return exchange.Claims{}, err
	}
	if err := refuseNoSubject(p.config.RoleFront, actor); err != nil {
		return exchange.Claims{}, fmt.Errorf("%w: the actor token of the machine %s", err, machine.Account)
	}
	if err := refuseWorkloadCredential(p.config.RoleFront, ReadIdentity(token).Account); err != nil {
		return exchange.Claims{}, err
	}
	entry, listed := p.machines[machine.Account]
	if !listed {
		return exchange.Claims{}, fmt.Errorf("%w: no entry lists the Google account %s, which the actor token names as the machine", exchange.ErrNoEntry, machine.Account)
	}
	if !machine.EmailVerified {
		return exchange.Claims{}, fmt.Errorf("%w: the machine %s presented an actor token whose email_verified is not true", exchange.ErrEmailNotVerified, machine.Account)
	}
	if err := allowedMachine(entry, machine); err != nil {
		return exchange.Claims{}, err
	}
	login, err := oidc.WorkspaceLogin(ReadPerson(token), p.config.SignInDomain)
	switch {
	case errors.Is(err, oidc.ErrNoSubject):
		return exchange.Claims{}, fmt.Errorf("%w: the subject token carries no sub claim, so it names no person", exchange.ErrClaimMissing)
	case errors.Is(err, oidc.ErrNoEmail):
		return exchange.Claims{}, fmt.Errorf("%w: the subject token carries no email claim of an address's shape, so it names no person", exchange.ErrClaimMissing)
	case errors.Is(err, oidc.ErrNotInDomain):
		return exchange.Claims{}, fmt.Errorf("%w: %s signed in, and this broker takes the Google Workspace domain BROKER_SIGNIN_DOMAIN names; sign in again with `agent-secrets login` as an account of that domain", exchange.ErrNotInDomain, login)
	case errors.Is(err, oidc.ErrEmailNotVerified):
		return exchange.Claims{}, fmt.Errorf("%w: %s presented a token whose email_verified is not true", exchange.ErrEmailNotVerified, login)
	case err != nil:
		return exchange.Claims{}, fmt.Errorf("%w: the subject token is not a person's Google identity token (%v)", exchange.ErrClaimMissing, err)
	}
	name, err := exchange.ResolveSession("", session, login)
	if err != nil {
		return exchange.Claims{}, err
	}
	return exchange.Claims{
		Session:   name,
		Person:    login,
		Scope:     exchange.ProjectScopePerson,
		Projects:  slices.Clone(projects),
		Principal: exchange.PersonPrincipal(login),
		Actor:     machine.Account,
		Fleet:     entry.Service,
	}, nil
}

func ReadPerson(token map[string]any) oidc.Claims {
	subject, _ := token["sub"].(string)
	email, _ := token["email"].(string)
	domain, _ := token["hd"].(string)
	return oidc.Claims{
		Subject:       subject,
		Email:         email,
		EmailVerified: isVerified(token["email_verified"]),
		HostedDomain:  domain,
	}
}
