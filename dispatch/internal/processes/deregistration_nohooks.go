//go:build !testhooks

package processes

// registrationHooks is empty: the production build has no test hooks, so a registration never
// notifies on its delete (deregistration_testhooks.go).
type registrationHooks struct{}

func (*registrationHooks) deletesOn(r *Registration) execer { return r.pool }
