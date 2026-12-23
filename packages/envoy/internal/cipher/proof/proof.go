package proof

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-jose/go-jose/v4"
)

var (
	ErrInvalid = errors.New("proof invalid")
	ErrNotLive = errors.New("proof enrollment not live")
)

const jtiRetentionMargin = time.Minute

type Subject struct {
	EnrollmentID string
	LauncherID   string
	Thumbprint   string
}

type presentedKey struct{}

func MatchesPresentedKey(ctx context.Context, pinned string) bool {
	presented, ok := ctx.Value(presentedKey{}).(string)
	return !ok || presented == pinned
}

type Verifier struct {
	Skew           time.Duration
	Lookup         func(ctx context.Context, enrollmentID string) (thumbprint string, live bool, err error)
	LookupLauncher func(ctx context.Context, launcherID string) (thumbprint string, live bool, err error)
	Replay         func(ctx context.Context, jti string, expires time.Time) (fresh bool, err error)
}

func (v *Verifier) Verify(ctx context.Context, compact, method, url string, now time.Time) (Subject, error) {
	sig, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(sig.Signatures) != 1 {
		return Subject{}, fmt.Errorf("%w: not a single ES256 JWS", ErrInvalid)
	}
	header := sig.Signatures[0].Protected
	if typ, _ := header.ExtraHeaders[jose.HeaderType].(string); typ != typeHeader {
		return Subject{}, fmt.Errorf("%w: typ is not %s", ErrInvalid, typeHeader)
	}
	if header.JSONWebKey == nil {
		return Subject{}, fmt.Errorf("%w: no embedded key", ErrInvalid)
	}
	pub, ok := header.JSONWebKey.Key.(*ecdsa.PublicKey)
	if !ok || pub.Curve.Params().Name != "P-256" {
		return Subject{}, fmt.Errorf("%w: key is not EC P-256", ErrInvalid)
	}
	payload, err := sig.Verify(pub)
	if err != nil {
		return Subject{}, fmt.Errorf("%w: signature", ErrInvalid)
	}
	var c claims
	if err := json.Unmarshal(payload, &c); err != nil || c.JTI == "" {
		return Subject{}, fmt.Errorf("%w: claims", ErrInvalid)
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
	presented, keyErr := thumbprintOf(*header.JSONWebKey)
	if keyErr != nil {
		return Subject{}, fmt.Errorf("%w: thumbprint", ErrInvalid)
	}
	lookupCtx := context.WithValue(ctx, presentedKey{}, presented)
	var thumbprint string
	var live bool
	if c.EnrollmentID != "" {
		thumbprint, live, err = v.Lookup(lookupCtx, c.EnrollmentID)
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
		return Subject{}, fmt.Errorf("%w: replayed jti", ErrInvalid)
	}
	return Subject{EnrollmentID: c.EnrollmentID, LauncherID: c.LauncherID, Thumbprint: presented}, nil
}
