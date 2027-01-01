package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// LaunchBinding is what an owner's approval of a human-tier request binds for a personal Pod
// another person launched (podperson.Recipient.Delegated): the launcher and the owner, the Pod and
// its controller Sandbox, and the image digest of each container of the Pod, read while it was
// Running (podperson.Persons.LaunchImages). Create writes it on the request row
// (requests.launch_binding) in the transaction that writes the record, nothing changes it after,
// and the approval page shows it. Each release of the grant checks it against the live Pod
// (checkLaunchBinding). An agent-tier request, and a request of a Pod its owner launched, has none.
type LaunchBinding struct {
	Launcher   string   `json:"launcher"`
	Owner      string   `json:"owner"`
	PodUID     string   `json:"pod_uid"`
	SandboxUID string   `json:"sandbox_uid"`
	Images     []string `json:"images"`
}

// ReasonOwnerApprovesLaunch is why a human-tier name of a Pod another person launched is denied
// where its owner would not approve it (holdForOwner).
const ReasonOwnerApprovesLaunch = "this secret is human tier, and another person launched the Pod that asks for it, so only the Pod's owner may approve it; this policy has someone else approve it, or approve it without a person"

// ErrLaunchUnapproved refuses a release to a Pod another person launched (podperson.Recipient.Delegated)
// of a grant that holds a human-tier name while its request carries no LaunchBinding: the Pod's
// owner approved no launch of this Pod for it, as where moveHeld carried a grant of a Pod the owner
// launched to this one. It wraps podperson.ErrManagedPodImageChanged, so every caller answers it as
// that refusal.
var ErrLaunchUnapproved = fmt.Errorf("%w: the grant holds a human-tier name, another person launched this Pod, and its request carries no launch binding the owner approved", podperson.ErrManagedPodImageChanged)

// launchBindingFor is the binding a request of names by enr carries (LaunchBinding): nil unless enr
// is a personal Pod another person launched and launchNeedsOwner holds for names, the request's own
// names, and narrowed, whether it is a github_app request. It reads the enrollment's verified
// recipient and the Pod's image digests, and answers the refusal of a Pod that is not Running with a
// digest for each container (podperson.ErrManagedPodNotRunning).
func (m *Machine) launchBindingFor(ctx context.Context, enr enrollmentRow, names []string, narrowed bool) (*LaunchBinding, error) {
	if !enr.managedRecipient || enr.engineeringRole() || len(names) == 0 {
		return nil, nil
	}
	if !launchNeedsOwner(m.Policy.Get(), names, narrowed) {
		return nil, nil
	}
	var recipient *podperson.Recipient
	if err := m.Store.Pool.QueryRow(ctx, `select managed_recipient from enrollments where id=$1`, enr.ID).Scan(&recipient); err != nil {
		return nil, err
	}
	if !recipient.Delegated() {
		return nil, nil
	}
	if m.Persons == nil || m.Persons.Persons == nil {
		return nil, podperson.ErrManagedPodUnverified
	}
	images, err := m.Persons.Persons.LaunchImages(ctx, recipient)
	if err != nil {
		return nil, err
	}
	return &LaunchBinding{
		Launcher: recipient.Launcher, Owner: record.CanonicalLogin(recipient.Owner),
		PodUID: recipient.PodUID, SandboxUID: recipient.Parent.UID, Images: images,
	}, nil
}

// holdForOwner keeps each human-tier name of a request of a Pod another person launched (launch)
// for the Pod owner's own approval. A name the policy grants without a person, or puts to an
// approver who is neither the owner nor record.AnyoneApprover, is denied ReasonOwnerApprovesLaunch,
// and a request that would wait on anyone waits on the owner alone, so the launcher cannot approve
// it. It reports whether the request still waits on the owner for a human-tier name: only then
// does the request row carry launch. Create lets no model judge hold such a request.
func holdForOwner(set *policy.Set, e *evaluation, launch *LaunchBinding) bool {
	owner := record.CanonicalLogin(launch.Owner)
	ownerApproves := e.approver == record.AnyoneApprover || record.CanonicalLogin(e.approver) == owner
	held := false
	for i, d := range e.decisions {
		if d.Decision == policy.Deny || set.Secrets[d.Name].Tier != policy.TierHuman {
			continue
		}
		if d.Decision == policy.Approval && ownerApproves {
			held = true
			continue
		}
		e.decisions[i].Decision = policy.Deny
		e.denials = append(e.denials, denial{name: d.Name, reason: ReasonOwnerApprovesLaunch})
		e.state = "denied"
	}
	if e.state != "pending" || !held {
		return false
	}
	if e.approver == record.AnyoneApprover {
		e.approver = owner
	}
	return true
}

// checkLaunchBinding refuses a release of grantID, whose preflight answered checked, whose request
// carries a LaunchBinding unless the grant's enrollment still holds that Pod, Sandbox and owner, and
// the live Pod still runs the image digests the owner approved (podperson.ErrManagedPodImageChanged).
// A grant whose request carries no binding passes unless the enrollment's Pod is one another person
// launched and launchNeedsOwner holds for the names the grant was requested as (requestedAs), so an
// agent-tier grant never reads the Pod's images.
func (m *Machine) checkLaunchBinding(ctx context.Context, grantID string, checked grantRelease) error {
	var launch *LaunchBinding
	var recipient *podperson.Recipient
	err := m.Store.Pool.QueryRow(ctx, `select r.launch_binding, e.managed_recipient from grants g
		join requests r on r.id = g.request_id join enrollments e on e.id = g.enrollment_id where g.id = $1`, grantID).Scan(&launch, &recipient)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrGrantNotLive
	}
	if err != nil {
		return err
	}
	names, narrowed := requestedAs(checked.set, checked.granted)
	return m.checkLaunch(ctx, checked.set, launch, recipient, names, narrowed)
}

// checkLaunch is checkLaunchBinding's decision for a request's launch binding (nil for none), the
// recipient the grant's enrollment holds now, and the names the grant was requested as and whether
// that was a github_app request (narrowed), read under set.
func (m *Machine) checkLaunch(ctx context.Context, set *policy.Set, launch *LaunchBinding, recipient *podperson.Recipient, names []string, narrowed bool) error {
	if launch == nil {
		if recipient.Delegated() && launchNeedsOwner(set, names, narrowed) {
			return ErrLaunchUnapproved
		}
		return nil
	}
	if recipient == nil || recipient.PodUID != launch.PodUID || recipient.Parent.UID != launch.SandboxUID ||
		!strings.EqualFold(recipient.Owner, launch.Owner) {
		return podperson.ErrManagedPodImageChanged
	}
	if m.Persons == nil || m.Persons.Persons == nil {
		return podperson.ErrManagedPodUnverified
	}
	images, err := m.Persons.Persons.LaunchImages(ctx, recipient)
	if err != nil {
		return err
	}
	if !slices.Equal(images, launch.Images) {
		return podperson.ErrManagedPodImageChanged
	}
	return nil
}

// launchNeedsOwner is the one rule for whether a request of names, by a Pod another person
// launched, needs its owner's approval of the launch (LaunchBinding): a name is human tier under
// set, or, for a github_app request (narrowed), a profile of its one name is (policy.Set.ProfilesOf),
// since the profile that request is served as is chosen after the binding is read
// (gitHubAppProfile). launchBindingFor applies it to a request, and checkLaunch to each release of
// its grant, on the names the grant was requested as (requestedAs), so a release passes without a
// binding exactly where its request would have carried none. A profile of a name a request asked
// for by its own name counts for nothing: the release hands over that name alone.
func launchNeedsOwner(set *policy.Set, names []string, narrowed bool) bool {
	human := func(name string) bool { return set.Secrets[name].Tier == policy.TierHuman }
	return slices.ContainsFunc(names, human) || (narrowed && len(names) > 0 && slices.ContainsFunc(set.ProfilesOf(names[0]), human))
}

// requestedAs is the names a grant holding granted was requested as, and whether that request was
// a github_app one (narrowed), for launchNeedsOwner. A name a github_app field granted
// (requestedSecret.gitHubAppField) is the profile gitHubAppProfile chose for the request's one name,
// so it reads as that profile's source (policy.Secret.Profile), as narrowedRelease reads it.
func requestedAs(set *policy.Set, granted []requestedSecret) ([]string, bool) {
	names := make([]string, len(granted))
	narrowed := false
	for i, g := range granted {
		names[i] = g.name
		if !g.gitHubAppField {
			continue
		}
		narrowed = true
		if profile := set.Secrets[g.name].Profile; profile != nil {
			names[i] = profile.Source
		}
	}
	return names, narrowed
}
