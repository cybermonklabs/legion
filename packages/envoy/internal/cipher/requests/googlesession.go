package requests

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// googleSessionRuntime gives the registered service and the account slug proved
// by its runtime. A VM's project is the one its launcher credential proves
// (identity.Subjects.CloudProject), which is none in a broker with no Google provider, and its slug
// is that project under the one prefix the stored policy's grammar admits
// (secrets.GoogleSessionVMAccountPrefix).
// The caller-supplied enrollment runtime ID proves nothing about a VM's project.
//
// A VM's session is read by its launcher credential's subject where the enrollment has none of its
// own, so a person signed in on a service's VM proves that service here and in no other rule
// (serviceOf, which reads a machine's own subject alone). A pod's slug is its service account's
// name, which whoever makes the account chooses, so one that begins like a VM's proves nothing.
func (m *Machine) googleSessionRuntime(set *policy.Set, e enrollmentRow) (service, account string) {
	switch e.Kind {
	case "pod":
		if subject := deref(e.Subject); oauthwire.AccountSubject.MatchString(subject) {
			_, account, _ = strings.Cut(strings.TrimPrefix(subject, oauthwire.AccountSubjectPrefix), ":")
			if service = m.serviceOf(set, e); service != "" && !strings.HasPrefix(account, secrets.GoogleSessionVMAccountPrefix) {
				return service, account
			}
		}
	case "session":
		if e.Service == nil || m.Subjects == nil {
			break
		}
		subject := cmp.Or(deref(e.Subject), deref(e.LauncherSubject))
		project := m.Subjects.CloudProject(subject, deref(e.Host))
		if project == "" {
			break
		}
		proved := m.Subjects.ReadSubject(subject)
		if listing, listed := m.Exchange.Listed(proved.Principal); listed && set.Attribution().MachineService(proved.Account.Address, listing.Service) == *e.Service {
			return *e.Service, secrets.GoogleSessionVMAccountPrefix + project
		}
	}
	return "", ""
}

// checkGoogleSessionGrants validates the stored policy and deployment binding of each
// google-session secret e decided, before a grant of it exists. The check carries no release
// identity or deadline: it asks the minter the question a release asks (secrets.MintRequest.Check),
// which reads the stored value and the broker's binding of that name to one Cloud KMS key version,
// and signs nothing.
//
// Its caller (checkBeforeCreate) derives e, runs this only for a request that names a
// google-session secret and that the policy did not deny, and states there what a failure here
// costs the request.
func (m *Machine) checkGoogleSessionGrants(ctx context.Context, set *policy.Set, e evaluation) error {
	for _, decision := range e.decisions {
		served := set.Secrets[decision.Name]
		if served.Type() != policy.TypeGoogleSession {
			continue
		}
		mint := m.Minters[policy.TypeGoogleSession].Mint
		if mint == nil {
			return fmt.Errorf("secret %s is a minted type %q, but this broker has no token minter for it", decision.Name, policy.TypeGoogleSession)
		}
		_, source, _, err := policy.ParseTypeSource(decision.Source)
		if err != nil {
			return err
		}
		value, err := m.storeOf(set).Read(ctx, source, secretstore.ReadOptions{})
		if err != nil {
			return fmt.Errorf("check %s: %w", decision.Name, err)
		}
		if err := m.checkMint(ctx, set, mint, decision.Name, served, m.trimmedValue(value, decision.Name), nil); err != nil {
			// No minter was asked, so this is the request's failure and not this secret's. A
			// failure a minter did answer goes to typeRefused, which writes its line unless the
			// caller has gone away and the stored value is not what was refused.
			if errors.Is(err, errCheckNotAttempted) {
				return err
			}
			return fmt.Errorf("check %s: %w", decision.Name, m.typeRefused(ctx, set, decision.Name, policy.TypeGoogleSession, set.ValueVersion(decision.Name), err))
		}
	}
	return nil
}
