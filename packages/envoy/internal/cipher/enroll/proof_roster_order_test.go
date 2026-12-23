package enroll

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/proof"
)

type countedRoster struct {
	*groupstest.Directory
	calls int
}

func (g *countedRoster) Membership(group, login string) (bool, bool) {
	g.calls++
	return g.Directory.Membership(group, login)
}

// TestWrongProofKeyDoesNotReadRoster verifies the pinned key before the roster decision for both
// an enrollment and its launcher login. A stale roster is the control: the correct key reaches it
// and gets ErrRosterUnavailable, while a wrong key gets ErrInvalid without reading the roster.
// If this test fails because it is brittle, delete it.
func TestWrongProofKeyDoesNotReadRoster(t *testing.T) {
	t.Parallel()
	r := newPodPersonRig(t)
	ctx := context.Background()
	pod := r.start(t, adaPerson, "agent-0", "pod-uid-one")
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	tp, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Store.Pool.Exec(ctx, `update enrollments set thumbprint=$2 where id=$1`, pod.enr.ID, tp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Store.Pool.Exec(ctx, `update launcher_credentials set key_thumbprint=$2 where id=$1`, pod.cred.ID, tp); err != nil {
		t.Fatal(err)
	}
	r.groups.MarkStale(engineeringRoster)
	groups := &countedRoster{Directory: r.groups}
	r.svc.Persons.Groups = groups
	v := &proof.Verifier{Skew: time.Minute, Lookup: r.svc.Lookup, LookupLauncher: r.svc.AuthenticateLauncher, Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil }}
	const url = "https://broker.example/v1/requests"
	for _, launcher := range []bool{false, true} {
		for _, wrong := range []bool{true, false} {
			k := key
			if wrong {
				k = other
			}
			var compact string
			if launcher {
				compact, err = proof.SignLauncher(k, pod.cred.ID.String(), "POST", url, time.Now())
			} else {
				compact, err = proof.Sign(k, pod.enr.ID.String(), "POST", url, time.Now())
			}
			if err != nil {
				t.Fatal(err)
			}
			groups.calls = 0
			_, err = v.Verify(ctx, compact, "POST", url, time.Now())
			if wrong {
				if !errors.Is(err, proof.ErrInvalid) || groups.calls != 0 {
					t.Fatalf("launcher=%v, wrong key: error %v, roster reads %d; want ErrInvalid and zero reads", launcher, err, groups.calls)
				}
			} else if !errors.Is(err, podperson.ErrRosterUnavailable) || groups.calls == 0 {
				t.Fatalf("launcher=%v, enrolled key: error %v, roster reads %d; want ErrRosterUnavailable and a read", launcher, err, groups.calls)
			}
		}
	}
}
