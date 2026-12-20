package enroll

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

// transitionRoster always lists the person; only freshness changes between membership calls.
type transitionRoster struct {
	freshness []bool
	reads     int
}

func (g *transitionRoster) Membership(_, _ string) (bool, bool) {
	i := g.reads
	g.reads++
	if i >= len(g.freshness) {
		i = len(g.freshness) - 1
	}
	return true, g.freshness[i]
}

// TestPersonPodDecisionsUseOneRosterSnapshot exercises the actual enrollment and launcher
// decisions with a group that always lists the owner. The first freshness verdict controls the
// whole decision, and each decision reads membership exactly once. A later freshness transition
// cannot turn a listed person into a final refusal.
func TestPersonPodDecisionsUseOneRosterSnapshot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		freshness []bool
	}{
		{"fresh", []bool{true}},
		{"stale", []bool{false}},
		{"fresh-to-stale", []bool{true, false}},
		{"stale-to-fresh", []bool{false, true}},
	} {
		for _, operation := range []string{"lookup", "launcher", "create", "renew"} {
			t.Run(fmt.Sprintf("%s/%s", row.name, operation), func(t *testing.T) {
				r := newPodPersonRig(t)
				pod := r.start(t, adaPerson, "agent-0", "pod-uid-one")
				groups := &transitionRoster{freshness: row.freshness}
				r.svc.Persons.Groups = groups
				var err error
				var live bool
				switch operation {
				case "lookup":
					_, live, err = r.svc.Lookup(t.Context(), pod.enr.ID.String())
				case "launcher":
					_, live, err = r.svc.AuthenticateLauncher(t.Context(), pod.cred.ID.String())
				case "create":
					_, err = r.enroll(pod.cred, pod.token, "pod-uid-one", nil)
					live = err == nil
				case "renew":
					_, err = r.svc.Renew(t.Context(), pod.enr.ID.String(), pod.token)
					live = err == nil
				}
				if groups.reads != 1 {
					t.Errorf("%s read membership %d times; want exactly one", operation, groups.reads)
				}
				if row.freshness[0] {
					if err != nil || !live {
						t.Errorf("first reading was fresh and listed: live=%v, err=%v; want admission", live, err)
					}
				} else if !errors.Is(err, podperson.ErrRosterUnavailable) || live {
					t.Errorf("first reading was stale and listed: live=%v, err=%v; want retryable roster-unavailable", live, err)
				}
			})
		}
	}
}
