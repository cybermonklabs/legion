package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The two names one request can ask for that Create checks before it writes a row: a github-app
// secret served through a profile of its own name, human tier, so the policy sends it to its
// owner and its profile is checked at GitHub first; and a google-session secret, agent tier,
// which the policy grants at once and whose deployment binding is checked first.
const (
	mixedApp     = "MIXED_APP_KEY"
	mixedSession = "MIXED_SESSION_KEY"
)

// mixedFixture is a broker holding both, with a minter of each kind the checks reach.
// gitHubRefusal is what the github-app minter answers the check mint, nil for a profile GitHub
// would serve; the google-session minter is the real one, over the binding keyVersion gives it.
type mixedFixture struct {
	m             *Machine
	enrollmentID  string
	key           *ecdsa.PrivateKey
	gitHubRefusal error
	gitHubChecks  int
	sessionChecks int
}

func newMixedFixture(t *testing.T, keyVersion string) *mixedFixture {
	t.Helper()
	m, enrollmentID, key, _ := newAppFixture(t, mixedApp)
	f := &mixedFixture{m: m, enrollmentID: enrollmentID, key: key}
	retag(t, m,
		requestTypeSecret(mixedApp, policy.TypeGitHubApp, policy.TierHuman, ""),
		requestTypeSecret(mixedSession, policy.TypeGoogleSession, policy.TierAgent, ""),
	)
	session := secrets.GoogleSession{KeyVersions: map[string]string{mixedSession: keyVersion}}
	m.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			f.gitHubChecks++
			if f.gitHubRefusal != nil {
				return secrets.Minted{}, f.gitHubRefusal
			}
			return secrets.Minted{Value: "installation-token"}, nil
		}},
		policy.TypeGoogleSession: {Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			f.sessionChecks++
			return session.Mint(ctx, req)
		}},
	}
	return f
}

// create asks for names as this session does, for the hour the google-session max-grant allows.
// Create's fourth argument is the request body's session-id override, which this session sends
// none of, and not the request's reason: the reason is in the signed object.
func (f *mixedFixture) create(t *testing.T, names ...string) (Request, error) {
	t.Helper()
	return f.m.Create(t.Context(), fixturePrincipal(t, f.m, f.enrollmentID), signRequestFor(t, f.m, f.key, 60*60, names...), "")
}

// rowsWritten counts the request and credential-request rows the broker holds: a refusal before
// the transaction writes neither. storetest.Open gives each test a database of its own, so these
// are this test's alone.
func rowsWritten(t *testing.T, m *Machine) int {
	t.Helper()
	var rows int
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests) + (select count(*) from credential_requests)`).Scan(&rows); err != nil {
		t.Fatalf("count the rows a request would have written: %v", err)
	}
	return rows
}

// skippedReasons are the reason= of each NarrowingCheckSkippedMessage capture holds, in order.
func skippedReasons(capture *logtest.Recorder) []string {
	var reasons []string
	for _, r := range capture.Records() {
		if r.Message != NarrowingCheckSkippedMessage {
			continue
		}
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "reason" {
				reasons = append(reasons, a.Value.String())
			}
			return true
		})
	}
	return reasons
}

// TestARequestOfBothCheckedKindsGetsBothChecks: a request naming a GitHub profile and a
// google-session secret is checked for each before any row is written, in that order. Both
// checks hold and the request reaches its approver; the session's binding alone is wrong and the
// request is refused as the binding it is (secrets.MintErrorClass "binding"), with the profile
// checked all the same; and where both would refuse it, the profile's refusal is the one the
// caller reads and the session check never runs.
// If this test fails because it is brittle, delete it.
func TestARequestOfBothCheckedKindsGetsBothChecks(t *testing.T) {
	t.Parallel()
	const otherVersion = "projects/acme/locations/global/keyRings/sessions/cryptoKeys/oidc/cryptoKeyVersions/2"

	t.Run("both checks hold", func(t *testing.T) {
		t.Parallel()
		f := newMixedFixture(t, policytest.FixtureGoogleSessionKeyVersion)
		request, err := f.create(t, mixedApp, mixedSession)
		if err != nil || request.State != "pending" || request.RecordID == nil {
			t.Fatalf("Create(%s, %s) = %+v, %v; want a request waiting on its person", mixedApp, mixedSession, request, err)
		}
		if f.gitHubChecks != 1 || f.sessionChecks != 1 {
			t.Fatalf("the checks made %d profile mints and %d session checks; want one of each", f.gitHubChecks, f.sessionChecks)
		}
	})

	t.Run("the session binding is wrong", func(t *testing.T) {
		t.Parallel()
		f := newMixedFixture(t, otherVersion)
		request, err := f.create(t, mixedApp, mixedSession)
		if class := secrets.MintErrorClass(err); class != "binding" || request.RecordID != nil || request.GrantID != nil {
			t.Fatalf("Create with a session bound to another key version = %+v, %v (class %s); want the binding refusal and no record", request, err, class)
		}
		if f.gitHubChecks != 1 || f.sessionChecks != 1 {
			t.Fatalf("the checks made %d profile mints and %d session checks; want one of each: the profile is checked before the session", f.gitHubChecks, f.sessionChecks)
		}
		if rows := rowsWritten(t, f.m); rows != 0 {
			t.Fatalf("the refused request wrote %d rows; want none", rows)
		}
	})

	t.Run("the profile is refused and the session binding is wrong", func(t *testing.T) {
		t.Parallel()
		f := newMixedFixture(t, otherVersion)
		f.gitHubRefusal = fmt.Errorf("%w: the App has no installation on acme", secrets.ErrMintNoInstallation)
		request, err := f.create(t, mixedApp, mixedSession)
		if !errors.Is(err, secrets.ErrMintNoInstallation) || request.RecordID != nil {
			t.Fatalf("Create with both checks refusing = %+v, %v; want the profile's refusal", request, err)
		}
		if f.sessionChecks != 0 {
			t.Fatalf("the session check ran %d times after the profile was refused; want none: the first refusal is the request's", f.sessionChecks)
		}
	})
}

// TestAReadingTheCheckCannotMakeSkipsTheProfileAndRefusesTheSession pins the one place the two
// pre-create checks answer the same failure differently, which they do on purpose
// (checkBeforeCreate), for each of the two readings they share. A request naming a GitHub profile
// is let through unchecked, since trouble reading a verdict must not stop every GitHub App
// request of the fleet and the transaction answers the same failure a moment later. A request
// naming a google-session secret is refused with that failure instead, since this check is the
// only proof before a grant exists that the deployment can sign the name. A request naming both
// is let through for its profile and refused for its session. Of the two readings, only an
// unreadable requester writes a skip line.
// If this test fails because it is brittle, delete it.
func TestAReadingTheCheckCannotMakeSkipsTheProfileAndRefusesTheSession(t *testing.T) {
	t.Parallel()
	f := newMixedFixture(t, policytest.FixtureGoogleSessionKeyVersion)
	principal := fixturePrincipal(t, f.m, f.enrollmentID)
	set := f.m.Policy.Get()
	enr := enrollmentRow{ID: f.enrollmentID, Kind: "session"}
	scope := requestScope{enrollmentID: f.enrollmentID}
	check := func(t *testing.T, names, skips []string, refused bool) {
		t.Helper()
		capture := captureRecords(f.m)
		blocked, err := f.m.checkBeforeCreate(t.Context(), principal, enr, scope, names, sortedCopy(names), set, projectFacts{}, "why", record.Target{}, true)
		if blocked || (err != nil) != refused {
			t.Fatalf("checkBeforeCreate(%v) = %t, %v; want blocked false, refused %t", names, blocked, err, refused)
		}
		if got := skippedReasons(capture); !slices.Equal(got, skips) {
			t.Fatalf("checkBeforeCreate(%v) logged the skips %q; want %q", names, got, skips)
		}
		if f.gitHubChecks != 0 || f.sessionChecks != 0 {
			t.Fatalf("a check reached its minter with no verdict: %d profile mints, %d session checks", f.gitHubChecks, f.sessionChecks)
		}
	}
	// The evaluation, which the policy cannot make for a request naming a secret it does not
	// serve (policy.ErrUnknownSecret). The requester still reads, so the answer is this reading's
	// alone.
	const unserved = "NO_SUCH_KEY"
	for _, row := range []struct {
		name    string
		names   []string
		refused bool
	}{
		{"a GitHub profile, no evaluation", []string{mixedApp, unserved}, false},
		{"a google-session secret, no evaluation", []string{mixedSession, unserved}, true},
		{"both, no evaluation", []string{mixedApp, mixedSession, unserved}, true},
	} {
		t.Run(row.name, func(t *testing.T) { check(t, row.names, nil, row.refused) })
	}
	// The requester, which the check reads from the table of withheld names. The rows above run
	// before this drop and none of these subtests is parallel, which they must stay: a t.Parallel()
	// in either loop would have the rows above read a table that is already gone.
	if _, err := f.m.Store.Pool.Exec(t.Context(), `drop table withheld_secrets`); err != nil {
		t.Fatalf("drop withheld_secrets: %v", err)
	}
	for _, row := range []struct {
		name    string
		names   []string
		refused bool
		skips   []string
	}{
		{"a GitHub profile, no requester", []string{mixedApp}, false, []string{"the requester could not be read"}},
		{"a google-session secret, no requester", []string{mixedSession}, true, nil},
		{"both, no requester", []string{mixedApp, mixedSession}, true, []string{"the requester could not be read"}},
	} {
		t.Run(row.name, func(t *testing.T) { check(t, row.names, row.skips, row.refused) })
	}
}
