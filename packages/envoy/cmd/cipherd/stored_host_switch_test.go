// The REAL compiled broker, which holds the next generation beside the one it serves, over a database
// it has converted. The profiles file of neither generation binds the converted profile's host: its
// row is the only place that names it.
package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASwitchedProcessSignsForAHostOnlyTheStoreBinds: the process binds the proxy's port and signs a
// leaf for the stored host on the generation it started on, and still does once an activation has
// switched it, in place, to the generation it held. Each generation has a certificate authority of its
// own, so one that is given the hosts of its profiles file alone signs for nothing here.
func TestASwitchedProcessSignsForAHostOnlyTheStoreBinds(t *testing.T) {
	t.Parallel()
	s := convertStoredKind(t)
	s.raise(emptyProfilesAt(t, 2))

	next := newRollout(t, slices.Concat(s.settings, s.proxy, []string{emptyProfilesAt(t, 3)}))
	r := s.start(slices.Concat(s.proxy, []string{s.profiles}, next.Env)...)
	s.requireLimitedRead(r, "on the generation the process started on")

	next.publish(t)
	testwait.Until(t, "the process to switch to generation 3", func() (string, bool) {
		lines := recordsWith(r.broker.Log(), policy.PolicyRevisionMessage, nil)
		if len(lines) == 0 {
			return "no policy revision logged", false
		}
		text, _ := lines[len(lines)-1]["identity"].(string)
		live, err := policy.ParseHeadIdentity([]byte(text))
		return text, err == nil && live.ProfileGeneration == "3"
	})
	s.requireLimitedRead(r, "after the process switched in place")
}
