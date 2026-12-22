package proof

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/jws"
)

var (
	ErrInvalid = errors.New("proof invalid")
	// ErrNotLive says a correctly parsed, signed proof named an enrollment or launcher the lookup
	// no longer considers live. API routes may distinguish it from invalid proof material.
	ErrNotLive = errors.New("proof enrollment not live")
)

// jtiRetentionMargin is how long past the end of a proof's acceptance window its jti is kept.
const jtiRetentionMargin = time.Minute

// Subject is who a verified proof authenticates: exactly one of EnrollmentID (an "eid" proof) or
// LauncherID (an "lid" proof, a key-bound launcher credential authenticating directly) is set.
type Subject struct {
	EnrollmentID string
	LauncherID   string
	// Thumbprint is the key this proof was signed with, which is the key the row it names was
	// pinned to when Verify read that row: the two Verify compared and found equal, and the
	// whole of what the proof proved. A caller that reads the row again reads it by this
	// thumbprint beside the id, never by the id alone, because the row's key can move between
	// the two reads; enroll.Service.CredentialForKey is that read, and its own doc says what
	// moves a key.
	Thumbprint string
	// Enrollment is an "eid" proof's enrollment row as Lookup read it, in the one read that found
	// it live and pinned to Thumbprint: the facts of the session the enrollment is, which a caller
	// normalizes the session's principal from (requests.Machine.ProvedSession) rather than read
	// the row a second time. It is the zero Enrollment for an "lid" proof.
	Enrollment Enrollment
}

// Enrollment is an enrollment's row as Verifier.Lookup reads it (enroll.Service.Lookup): the key
// the row pins, which Verify compares the proof's key with, and the facts of the session the
// enrollment is, which Verify reads nothing of and hands to its caller (Subject.Enrollment).
type Enrollment struct {
	// Thumbprint is the key the enrollment is pinned to.
	Thumbprint string
	// Kind is the enrollment's kind, "session" or "pod".
	Kind string
	// Session is the Envoy session the enrollment recorded, "" for one that names none.
	Session string
	// Operator is the person the enrollment was made for, nil for none. Service is the service of
	// the launcher credential that enrolled it, nil for a person's machine. Subject is a pod's
	// verified service account or the credential subject a machine's session recorded, nil for
	// every other session. Issuer is the URL of the issuer whose token proved a pod's Subject, nil
	// for a pod enrolled before enrollments recorded one and for every other kind.
	Operator, Service, Subject, Issuer *string
	// Projects are the Dispatch projects the enrollment named, empty for none.
	Projects []string
}

// presentedKey carries the thumbprint of a key whose signature Verify has checked. Lookups may
// compare it with their pinned key before performing authorization decisions.
type presentedKey struct{}

// MatchesPresentedKey reports whether pinned matches the verified proof key carried by ctx. It
// returns true when ctx did not come from Verify, preserving the lookup's direct-call behaviour.
// A false result lets a lookup return the pinned key without consulting authorization dependencies;
// Verify then refuses the proof as ErrInvalid.
func MatchesPresentedKey(ctx context.Context, pinned string) bool {
	presented, ok := ctx.Value(presentedKey{}).(string)
	return !ok || presented == pinned
}

type Verifier struct {
	Skew time.Duration
	// Lookup answers an "eid" proof's enrollment: its row (the key it pins and the facts of its
	// session) and whether it is still live. Verify reads the key alone and hands the row to its
	// caller as Subject.Enrollment.
	Lookup func(ctx context.Context, enrollmentID string) (enrollment Enrollment, live bool, err error)
	// LookupLauncher answers an "lid" proof's key as Lookup answers an "eid" proof's: the
	// launcher credential's own pinned thumbprint, and whether it is still live — unexpired,
	// unrevoked, and its whole issuance chain still re-verifies
	// (enroll.Service.AuthenticateLauncher).
	LookupLauncher func(ctx context.Context, launcherID string) (thumbprint string, live bool, err error)
	Replay         func(ctx context.Context, jti string, expires time.Time) (fresh bool, err error)
}

// Verify returns the Subject a proof authenticates. Lookup, LookupLauncher and Replay errors are
// returned unwrapped (never ErrInvalid) so callers can distinguish an internal failure from an
// invalid proof; every other failure is ErrInvalid wrapped with a reason that never quotes the
// proof or the key. A lookup error that comes with a thumbprint is returned only to a proof by
// that key: any other key is ErrInvalid.
func (v *Verifier) Verify(ctx context.Context, compact, method, url string, now time.Time) (Subject, error) {
	var c claims
	key, err := jws.Verify(jws.StripSpaces(compact), typeHeader, &c, &c.JTI)
	if err != nil {
		return Subject{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if (c.EnrollmentID == "") == (c.LauncherID == "") {
		return Subject{}, fmt.Errorf("%w: exactly one of eid/lid is required", ErrInvalid)
	}
	issued := time.Unix(c.IssuedAt, 0)
	if issued.After(now.Add(v.Skew)) || issued.Before(now.Add(-v.Skew)) {
		return Subject{}, fmt.Errorf("%w: iat outside %s", ErrInvalid, v.Skew)
	}
	if c.Method != method || c.URL != url {
		return Subject{}, fmt.Errorf("%w: htm/htu do not match the request", ErrInvalid)
	}
	presented, keyErr := thumbprintOf(*key)
	if keyErr != nil {
		return Subject{}, fmt.Errorf("%w: thumbprint", ErrInvalid)
	}
	// Only this package can attach the thumbprint, after the signature was verified. A lookup can
	// compare it against its stored key before asking an authorization dependency.
	lookupCtx := context.WithValue(ctx, presentedKey{}, presented)
	var thumbprint string
	var live bool
	var enrollment Enrollment
	if c.EnrollmentID != "" {
		enrollment, live, err = v.Lookup(lookupCtx, c.EnrollmentID)
		thumbprint = enrollment.Thumbprint
	} else {
		thumbprint, live, err = v.LookupLauncher(lookupCtx, c.LauncherID)
	}
	if err != nil {
		// A lookup may answer its enrolled thumbprint beside its error, as the broker's does for a
		// person's pod its roster refuses: the key is compared first, so a caller holding only an
		// enrollment id draws ErrInvalid, and never the error's answer or the log line it writes.
		if thumbprint != "" && presented != thumbprint {
			return Subject{}, fmt.Errorf("%w: key is not the enrolled key", ErrInvalid)
		}
		return Subject{}, err
	}
	if !live {
		return Subject{}, fmt.Errorf("%w: not live", ErrNotLive)
	}
	if presented != thumbprint {
		return Subject{}, fmt.Errorf("%w: key is not the enrolled key", ErrInvalid)
	}
	// The jti is remembered for as long as a proof carrying it can still pass the iat check above
	// (until issued+Skew), plus a margin for the clock skew between this process and the database
	// that prunes expired jtis.
	fresh, err := v.Replay(ctx, c.JTI, issued.Add(v.Skew+jtiRetentionMargin))
	if err != nil {
		return Subject{}, err
	}
	if !fresh {
		return Subject{}, fmt.Errorf("%w: replayed jti", ErrInvalid)
	}
	return Subject{EnrollmentID: c.EnrollmentID, LauncherID: c.LauncherID, Thumbprint: presented, Enrollment: enrollment}, nil
}
