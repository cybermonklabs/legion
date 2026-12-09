package natscallout

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
)

// otherFails is the error OTHER's question answers with in these tests.
var otherFails = errors.New(`projectaccess: dispatch answered /api/v1/access/projects/OTHER 500 with the code ""`)

// otherPerson is the person OTHER's exchange entry acts for in the tests that give it one of its
// own.
const otherPerson = "grace@example.com"

// No rule joins the answers of one refresh: a project's own answer admits or refuses its daemon
// while another entry's project keeps failing, and a person's own member kind admits or refuses
// their daemon while another person's keeps failing. OTHER fails from the broker's start, and so
// does the member kind of OTHER's person, so OTHER's daemon is refused as not yet known, while
// PUB's daemon is admitted on PUB's first answer and its person's. Then PUB is hidden from its
// person and refused, and once its person is put back, PUB's daemon is admitted on that answer;
// then its person is answered a limited member and refused, and once a full member again,
// admitted; then PUB is taken out of Dispatch and refused as not found, OTHER and its person failing
// throughout. The control holds a refresh's answers only when every question of it is answered:
// PUB's daemon is refused on the first refresh, and the test fails naming PUB.
func TestAProjectIsAdmittedOnItsOwnAnswerWhileAnotherFails(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}, {Kind: config.NATSDaemon, Account: inCluster(otherDaemonAccount)}}
	tokens := map[string]platformToken{
		"pub-token":   {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"other-token": {account: otherDaemonAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	dispatch := &dispatchAnswers{
		projects:       map[string]bool{"PUB": true, "OTHER": true},
		private:        map[string]bool{"PUB": true},
		failingFor:     map[string]error{"OTHER": otherFails},
		kindFailingFor: map[string]error{otherPerson: errors.New("projectaccess: ask dispatch: EOF")},
	}
	deps := refreshedDeps(t, Deps{
		ServiceToken: serviceTokens(tokens),
		Exchange: exchangeWith(map[string]exchangeEntry{
			pubDaemonAccount:   {person: entryPerson, projects: []string{"PUB"}},
			otherDaemonAccount: {person: otherPerson, projects: []string{"OTHER"}},
		}),
		Access: dispatch.access, MemberKind: dispatch.memberKind,
	}, services)
	_, err := Decide(t.Context(), deps, services, serviceRequest("pub-token"))
	require.NoError(t, err, "PUB's daemon was refused on PUB's answer while OTHER failed: PUB")
	_, err = Decide(t.Context(), deps, services, serviceRequest("other-token"))
	requireRefused(t, err, labelMemberKindUnknown, "member kind of the account's person not yet known")
	dispatch.failKindOf(otherPerson, nil)
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("other-token"))
	requireRefused(t, err, labelProjectAccessUnknown, "project access not yet known: OTHER")
	dispatch.failKindOf(otherPerson, errors.New("projectaccess: ask dispatch: EOF"))

	dispatch.hide("PUB", true)
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
	requireRefused(t, err, labelProjectNotVisible, "project not visible to the account's person: PUB")

	dispatch.hide("PUB", false)
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
	require.NoError(t, err, "PUB's daemon was refused after its person was put back, while OTHER failed: PUB")

	dispatch.setKind(entryPerson, projectaccess.MemberRestricted)
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
	requireRefused(t, err, labelLimitedMember, "account's person is a limited member")

	dispatch.setKind(entryPerson, projectaccess.MemberFull)
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
	require.NoError(t, err, "PUB's daemon was refused once its person was a full member again, while OTHER's person failed: PUB")

	dispatch.drop("PUB")
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
	requireRefused(t, err, labelProjectNotFound, "project not found: PUB")
}

// An answer is held whatever else its refresh got, a refusal of the broker's token included, so a
// revocation Dispatch answered beside that refusal is not lost once the refusal clears. A first
// refresh admits PUB's daemon. In a second, Dispatch refuses the broker's token on OTHER's
// question and answers that PUB's person no longer sees PUB: the daemon is refused
// project_access_refused. In a third, OTHER is answered and PUB's question fails: the refusal
// clears, and the daemon is refused project_not_visible on the revocation the second refresh
// read. The member-kind row is the same with the revocation a member kind: beside the refusal,
// Dispatch answers PUB's person a limited member, and the daemon is refused project_access_refused,
// the refusal being read first (scopeGrant); once the refusal clears, with the person's question
// failing, the daemon is refused limited_member on the answer the second refresh read. The control
// drops a refresh's answers when it holds a refusal: the third decision admits the daemon on its
// answer from before the revocation, and the test fails naming PUB.
func TestARevocationBesideARefusalOfTheBrokersTokenIsKept(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// revoke takes PUB's daemon's access away at Dispatch; failRevoked fails the question
		// that revocation answered; label and reason are the refusal the revocation leaves once the
		// refusal of the broker's token clears.
		revoke, failRevoked func(*dispatchAnswers)
		label, reason       string
	}{
		{
			name:   "PUB hidden from its person",
			revoke: func(d *dispatchAnswers) { d.hide("PUB", true) },
			failRevoked: func(d *dispatchAnswers) {
				d.mu.Lock()
				d.failingFor = map[string]error{"PUB": errors.New(`projectaccess: dispatch answered /api/v1/access/projects/PUB 500 with the code ""`)}
				d.mu.Unlock()
			},
			label: labelProjectNotVisible, reason: "project not visible to the account's person: PUB",
		},
		{
			name:        "PUB's person answered a limited member",
			revoke:      func(d *dispatchAnswers) { d.setKind(entryPerson, projectaccess.MemberRestricted) },
			failRevoked: func(d *dispatchAnswers) { d.failKindOf(entryPerson, errors.New("projectaccess: ask dispatch: EOF")) },
			label:       labelLimitedMember, reason: "account's person is a limited member",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now()
			services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}, {Kind: config.NATSDaemon, Account: inCluster(otherDaemonAccount)}}
			tokens := map[string]platformToken{"pub-token": {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)}}
			dispatch := &dispatchAnswers{
				projects: map[string]bool{"PUB": true, "OTHER": true},
				private:  map[string]bool{"PUB": true},
			}
			deps := heldDeps(t, tokens, map[string][]string{pubDaemonAccount: {"PUB"}, otherDaemonAccount: {"OTHER"}}, dispatch, services)
			_, err := Decide(t.Context(), deps, services, serviceRequest("pub-token"))
			require.NoError(t, err, "PUB's daemon was refused on its first answer")

			dispatch.mu.Lock()
			dispatch.failingFor = map[string]error{"OTHER": fmt.Errorf("%w: dispatch answered /api/v1/access/projects/OTHER 403", dispatchread.ErrBrokerRefused)}
			dispatch.mu.Unlock()
			row.revoke(dispatch)
			deps.held.refresh(t.Context())
			_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
			requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")

			dispatch.mu.Lock()
			dispatch.failingFor = nil
			dispatch.mu.Unlock()
			row.failRevoked(dispatch)
			deps.held.refresh(t.Context())
			_, err = Decide(t.Context(), deps, services, serviceRequest("pub-token"))
			require.Error(t, err, "PUB's daemon was admitted on its answer from before the revocation: PUB")
			requireRefused(t, err, row.label, row.reason)
		})
	}
}
