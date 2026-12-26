package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The two names one request can ask for that Create checks before it writes a row: a github-app
// secret served through a profile of its own name, human tier, so the policy sends it to its
// owner and its profile is checked at GitHub first; and a google-session secret, agent tier,
// which the policy grants at once and whose deployment binding is checked first.
const (
	mixedApp      = "MIXED_APP_KEY"
	mixedSession  = "MIXED_SESSION_KEY"
	mixedSession2 = "MIXED_SESSION_KEY_2"
)

// endingReader ends the context after a read that SUCCEEDED, which is where the store answers but
// the caller's time is already gone: the check then holds a value it may not use.
type endingReader struct {
	inner secretstore.Reader
	after func(source string)
}

func (r endingReader) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	value, err := r.inner.Read(ctx, source, opts)
	if err == nil && r.after != nil {
		r.after(source)
	}
	return value, err
}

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
	// issue is what the google-session minter reads as BROKER_GOOGLE_SESSION_ISSUE, by secret.
	issue map[string]secrets.GoogleSessionIssue
	// endDuringProfileCheck, where a test sets it, runs inside the github-app minter, so the
	// context ends where the profile check holds it rather than on a clock the test waits out.
	endDuringProfileCheck func()
	// endDuringSessionCheck runs inside the google-session minter, so the context ends between
	// two session names, after one of them has been checked.
	endDuringSessionCheck func()
	// afterRead runs after a stored value is read successfully, so the context ends during a read
	// that answered rather than one that failed.
	afterRead func(source string)
}

func newMixedFixture(t *testing.T, keyVersion string) *mixedFixture {
	t.Helper()
	m, enrollmentID, key, _ := newAppFixture(t, mixedApp)
	f := &mixedFixture{m: m, enrollmentID: enrollmentID, key: key}
	retag(t, m,
		requestTypeSecret(mixedApp, policy.TypeGitHubApp, policy.TierHuman, ""),
		requestTypeSecret(mixedSession, policy.TypeGoogleSession, policy.TierAgent, ""),
		requestTypeSecret(mixedSession2, policy.TypeGoogleSession, policy.TierAgent, ""),
	)
	// Both names are issuable, because the gate refuses a secret the deployment does not name and
	// the signer's rows need the context to end between two names that are each checkable.
	f.issue = map[string]secrets.GoogleSessionIssue{
		mixedSession:  {Keys: []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: keyVersion}}},
		mixedSession2: {Keys: []secrets.GoogleSessionAppliedKey{{Kid: "sessions-1", KeyVersion: keyVersion}}},
	}
	session := secrets.GoogleSession{
		KeyVersions: map[string]string{mixedSession: keyVersion, mixedSession2: keyVersion},
		Issue:       f.issue,
	}
	m.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
			f.gitHubChecks++
			if f.endDuringProfileCheck != nil {
				f.endDuringProfileCheck()
			}
			if err := ctx.Err(); err != nil {
				return secrets.Minted{}, err
			}
			if f.gitHubRefusal != nil {
				return secrets.Minted{}, f.gitHubRefusal
			}
			return secrets.Minted{Value: "installation-token"}, nil
		}},
		policy.TypeGoogleSession: {Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			f.sessionChecks++
			if f.endDuringSessionCheck != nil {
				f.endDuringSessionCheck()
			}
			return session.Mint(ctx, req)
		}},
	}
	m.Secrets = endingReader{inner: m.Secrets, after: func(source string) {
		if f.afterRead != nil {
			f.afterRead(source)
		}
	}}
	return f
}

// create asks for names as this session does, for the hour the google-session max-grant allows.
func (f *mixedFixture) create(t *testing.T, names ...string) (Request, error) {
	t.Helper()
	return f.createOn(t, t.Context(), names...)
}

// createOn is create with a context of the caller's own, for a test that ends it mid-check.
// Create's fourth argument is the request body's session-id override, which this session sends
// none of, and not the request's reason: the reason is in the signed object.
func (f *mixedFixture) createOn(t *testing.T, ctx context.Context, names ...string) (Request, error) {
	t.Helper()
	return f.m.Create(ctx, fixturePrincipal(t, f.m, f.enrollmentID), signRequestFor(t, f.m, f.key, 60*60, names...), "")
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

// TestAMixedRequestMeetsTheIssuanceGateAsTheEnrolmentThatAsked: the pre-create check asks the
// google-session gate as the enrolment making the request, so an entry pinned to one enrolment
// lets that one through to its approver and refuses every other before a row is written, as the
// release would. Control: ask as no enrolment (checkGoogleSessionGrants), and the pinned
// enrolment's own request is refused.
func TestAMixedRequestMeetsTheIssuanceGateAsTheEnrolmentThatAsked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		gate    func(f *mixedFixture)
		refused bool
	}{
		{"an entry pinned to the enrolment that asks", func(f *mixedFixture) {
			entry := f.issue[mixedSession]
			entry.Enrollment = f.enrollmentID
			f.issue[mixedSession] = entry
		}, false},
		{"an entry pinned to another enrolment", func(f *mixedFixture) {
			entry := f.issue[mixedSession]
			entry.Enrollment = "another-enrolment"
			f.issue[mixedSession] = entry
		}, true},
		{"no entry, which is every deployment's default", func(f *mixedFixture) {
			delete(f.issue, mixedSession)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newMixedFixture(t, policytest.FixtureGoogleSessionKeyVersion)
			row.gate(f)
			request, err := f.create(t, mixedApp, mixedSession)
			if f.gitHubChecks != 1 || f.sessionChecks != 1 {
				t.Fatalf("the checks made %d profile mints and %d session checks; want one of each", f.gitHubChecks, f.sessionChecks)
			}
			if !row.refused {
				if err != nil || request.State != "pending" || request.RecordID == nil {
					t.Fatalf("Create = %+v, %v; want a request waiting on its person", request, err)
				}
				return
			}
			if class := secrets.MintErrorClass(err); class != "issuance" || request.RecordID != nil || request.GrantID != nil {
				t.Fatalf("Create = %+v, %v (class %s); want the issuance refusal and no record", request, err, class)
			}
			if rows := rowsWritten(t, f.m); rows != 0 {
				t.Fatalf("the refused request wrote %d rows; want none", rows)
			}
		})
	}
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

// TestOnlyAnAttemptedMintIsAnsweredAsAMintFailure: a mint failure, and the MintFailedMessage line
// an operator reads, belong to a minter that was actually asked. Each row ends the request's
// context at a different stage of the pre-create checks and asks what Create answers: the
// context's own error, with no mint failure and no line, for every stage at which no minter ran;
// and, for the last row, the real binding refusal with its line, which is what the others must
// not look like. Each row ends the context from inside the call that holds it, so none waits on a
// real clock, and every assertion is non-fatal so one wrong answer cannot hide the rest.
// If this test fails because it is brittle, delete it.
func TestOnlyAnAttemptedMintIsAnsweredAsAMintFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// stage ends the request's context, from inside whichever call the row names.
		stage func(f *mixedFixture, cancel context.CancelFunc, fake *clocktest.Fake)
		names []string
		// ended is the context error Create must answer, or nil where the row expects no
		// context failure at all.
		ended error
		// mintFailure is whether Create's error must be a classified mint failure, and lines the
		// MintFailedMessage lines an operator must read.
		mintFailure bool
		lines       int
		// profileMints and sessionMints are how many times each minter must have been asked, so a
		// row pins the stage its context ended at and not only the answer.
		profileMints int
		sessionMints int
		keyVersion   string
	}{
		{
			name:         "the caller goes away during the profile check",
			stage:        func(f *mixedFixture, cancel context.CancelFunc, _ *clocktest.Fake) { f.endDuringProfileCheck = cancel },
			names:        []string{mixedApp, mixedSession},
			ended:        context.Canceled,
			profileMints: 1,
			keyVersion:   policytest.FixtureGoogleSessionKeyVersion,
		},
		{
			name: "the deadline passes during the profile check",
			stage: func(f *mixedFixture, _ context.CancelFunc, fake *clocktest.Fake) {
				f.endDuringProfileCheck = func() { fake.Advance(2 * time.Minute) }
			},
			names:        []string{mixedApp, mixedSession},
			ended:        context.DeadlineExceeded,
			profileMints: 1,
			keyVersion:   policytest.FixtureGoogleSessionKeyVersion,
		},
		{
			name: "the caller goes away during a read of the stored value that SUCCEEDED",
			stage: func(f *mixedFixture, cancel context.CancelFunc, _ *clocktest.Fake) {
				f.afterRead = func(string) { cancel() }
			},
			names:      []string{mixedSession},
			ended:      context.Canceled,
			keyVersion: policytest.FixtureGoogleSessionKeyVersion,
		},
		{
			name: "the caller goes away between two session names",
			stage: func(f *mixedFixture, cancel context.CancelFunc, _ *clocktest.Fake) {
				f.endDuringSessionCheck = cancel
			},
			names:        []string{mixedSession, mixedSession2},
			ended:        context.Canceled,
			sessionMints: 1,
			keyVersion:   policytest.FixtureGoogleSessionKeyVersion,
		},
		{
			name:         "CONTROL the context stays live",
			names:        []string{mixedApp, mixedSession},
			profileMints: 1,
			sessionMints: 1,
			keyVersion:   policytest.FixtureGoogleSessionKeyVersion,
		},
		{
			name:         "CONTROL a mint the minter DID answer keeps its failure and its line",
			names:        []string{mixedSession},
			mintFailure:  true,
			lines:        1,
			sessionMints: 1,
			keyVersion:   "projects/acme/locations/global/keyRings/sessions/cryptoKeys/oidc/cryptoKeyVersions/2",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newMixedFixture(t, row.keyVersion)
			capture := captureRecords(f.m)
			fake := clocktest.New(time.Now())
			f.m.Clock = fake
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			bounded, stop := fake.WithTimeout(ctx, time.Minute)
			defer stop()
			if row.stage != nil {
				row.stage(f, cancel, fake)
			}
			request, err := f.createOn(t, bounded, row.names...)

			if row.ended != nil && !errors.Is(err, row.ended) {
				t.Errorf("Create = %v; want the context's own %v", err, row.ended)
			}
			if got := errors.Is(err, ErrMintFailed); got != row.mintFailure {
				t.Errorf("Create = %v, a classified mint failure: %t; want %t", err, got, row.mintFailure)
			}
			if lines := loggedLines(t, capture, MintFailedMessage); len(lines) != row.lines {
				t.Errorf("the run logged %d %q lines; want %d: only a minter that was asked may write one", len(lines), MintFailedMessage, row.lines)
			}
			if f.gitHubChecks != row.profileMints {
				t.Errorf("the github-app minter was asked %d times; want %d: the row pins the stage, not only the answer", f.gitHubChecks, row.profileMints)
			}
			if f.sessionChecks != row.sessionMints {
				t.Errorf("the google-session minter was asked %d times; want %d", f.sessionChecks, row.sessionMints)
			}
			if row.mintFailure {
				if class := secrets.MintErrorClass(err); class != "binding" {
					t.Errorf("the refusal's class is %q; want binding, the refusal the minter answered", class)
				}
				if !errors.Is(err, secrets.ErrMintNotBound) {
					t.Errorf("the refusal = %v; want the minter's own %v", err, secrets.ErrMintNotBound)
				}
				return
			}
			if row.ended == nil {
				if err != nil || request.State != "pending" {
					t.Errorf("the live control = %+v, %v; want a request waiting on its person", request, err)
				}
				return
			}
			if request.RecordID != nil || request.GrantID != nil {
				t.Errorf("Create whose context ended = %+v; want no record and no grant", request)
			}
			if rows := rowsWritten(t, f.m); rows != 0 {
				t.Errorf("Create whose context ended wrote %d rows; want none", rows)
			}
		})
	}
}
