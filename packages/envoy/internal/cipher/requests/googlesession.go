package requests

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// googleSessionRuntime gives the registered service and the account slug proved
// by its runtime. A VM's host comes from the verified Compute Engine credential
// (google.MachineHostProject), and its slug is that project under the one prefix the stored
// policy's grammar admits (secrets.GoogleSessionVMAccountPrefix).
// The caller-supplied enrollment runtime ID proves nothing about a VM's project.
func (m *Machine) googleSessionRuntime(e enrollmentRow) (service, account string) {
	switch e.Kind {
	case "pod":
		if subject := deref(e.Subject); oauthwire.AccountSubject.MatchString(subject) {
			if service = m.serviceOf(e); service != "" {
				_, account, _ = strings.Cut(strings.TrimPrefix(subject, oauthwire.AccountSubjectPrefix), ":")
				return service, account
			}
		}
	case "session":
		if e.Service == nil || m.Subjects == nil {
			break
		}
		project, onAVM := google.MachineHostProject(deref(e.Host))
		if !onAVM {
			break
		}
		proof := m.Subjects.ReadSubject(cmp.Or(deref(e.Subject), deref(e.LauncherSubject)))
		if proof.Account.Kind != google.Kind || (proof.Kind != identity.SubjectMachine && proof.Kind != identity.SubjectSignIn) {
			break
		}
		if listing, listed := m.Exchange.Listed(proof.Principal); listed && listing.Service == *e.Service {
			return listing.Service, secrets.GoogleSessionVMAccountPrefix + project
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
// costs the request. enrollment is the enrolment that asked: the gate of a secret whose first
// exchange is still being checked admits one enrolment, so the check asks as that enrolment or
// it would pass what the release then refuses.
func (m *Machine) checkGoogleSessionGrants(ctx context.Context, set *policy.Set, e evaluation, enrollment string) error {
	for _, decision := range e.decisions {
		served := set.Secrets[decision.Name]
		if served.Type() != policy.TypeGoogleSession {
			continue
		}
		mint, err := m.minterOf(decision.Name, policy.TypeGoogleSession)
		if err != nil {
			return err
		}
		_, source, _, err := policy.ParseTypeSource(decision.Source)
		if err != nil {
			return err
		}
		value, err := m.Secrets.Read(ctx, source, secretstore.ReadOptions{})
		if err != nil {
			return fmt.Errorf("check %s: %w", decision.Name, err)
		}
		if err := m.checkMintFor(ctx, mint, decision.Name, served, m.trimmedValue(value, decision.Name), nil, enrollment); err != nil {
			// No minter was asked, so this is the request's failure and not this secret's. A
			// failure a minter did answer goes to typeRefused, whatever the context did after it.
			if errors.Is(err, errCheckNotAttempted) {
				return err
			}
			return m.typeRefused(ctx, decision.Name, policy.TypeGoogleSession, set.ValueVersion(decision.Name), err)
		}
	}
	return nil
}
