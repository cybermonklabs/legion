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
	ErrNotLive = errors.New("proof enrollment not live")
	// ErrStale is a proof whose iat lies outside the verifier's skew, and ErrReplayed one whose
	// jti the verifier has already taken. Each is ErrInvalid as well (errors.Is) and prints as
	// it, so a route that answers every invalid proof alike is unchanged, while a route that tells
	// a replay or an old proof apart from a forged one can.
	ErrStale    error = invalidKind{"stale"}
	ErrReplayed error = invalidKind{"replayed"}
)

// invalidKind is one named kind of ErrInvalid. Its value is comparable, so errors.Is finds
// ErrStale and ErrReplayed by equality, and it unwraps to ErrInvalid.
type invalidKind struct{ kind string }

func (invalidKind) Error() string { return ErrInvalid.Error() }

func (invalidKind) Unwrap() error { return ErrInvalid }

const jtiRetentionMargin = time.Minute

type Subject struct {
	EnrollmentID string
	LauncherID   string

	Thumbprint string

	Enrollment Enrollment
}

type Enrollment struct {
	Thumbprint string

	Kind string

	Session string

	Operator, Service, Subject, Issuer *string

	Projects []string
}

type presentedKey struct{}

func MatchesPresentedKey(ctx context.Context, pinned string) bool {
	presented, ok := ctx.Value(presentedKey{}).(string)
	return !ok || presented == pinned
}

type Verifier struct {
	Skew time.Duration

	Lookup func(ctx context.Context, enrollmentID string) (enrollment Enrollment, live bool, err error)

	LookupLauncher func(ctx context.Context, launcherID string) (thumbprint string, live bool, err error)
	Replay         func(ctx context.Context, jti string, expires time.Time) (fresh bool, err error)
}

func (v *Verifier) Verify(ctx context.Context, compact, method, url string, now time.Time) (Subject, error) {
	var c claims
	key, err := jws.Verify(jws.StripSpaces(compact), typeHeader, &c, &c.JTI)
	if err != nil {
		return Subject{}, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if (c.EnrollmentID == "") == (c.LauncherID == "") {
		return Subject{}, fmt.Errorf("%w: exactly one of eid/lid is required", ErrInvalid)
	}
	if c.IssuedAt <= 0 {
		return Subject{}, fmt.Errorf("%w: iat missing", ErrInvalid)
	}
	issued := time.Unix(c.IssuedAt, 0)
	if issued.After(now.Add(v.Skew)) || issued.Before(now.Add(-v.Skew)) {
		return Subject{}, fmt.Errorf("%w: iat outside %s", ErrStale, v.Skew)
	}
	if c.Method != method || c.URL != url {
		return Subject{}, fmt.Errorf("%w: htm/htu do not match the request", ErrInvalid)
	}
	presented, keyErr := thumbprintOf(*key)
	if keyErr != nil {
		return Subject{}, fmt.Errorf("%w: thumbprint", ErrInvalid)
	}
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
	fresh, err := v.Replay(ctx, c.JTI, issued.Add(v.Skew+jtiRetentionMargin))
	if err != nil {
		return Subject{}, err
	}
	if !fresh {
		return Subject{}, fmt.Errorf("%w: replayed jti", ErrReplayed)
	}
	return Subject{EnrollmentID: c.EnrollmentID, LauncherID: c.LauncherID, Thumbprint: presented, Enrollment: enrollment}, nil
}
