package policywrite

// Hooks is the test build's view of the write path's seams, and it exists only in a test binary
// of this package: the Service a deployment builds exposes no field, no setting and no
// environment that skips a check, so no importer and no operator can turn one off. A separate
// end-to-end package therefore cannot reach them either, and proves a deliberate weakening with a
// source mutation instead.
type Hooks = hooks

// SetHooks installs the seams one test needs. It is the only way in, and there is no exported
// constructor or option beside it.
func (s *Service) SetHooks(h Hooks) { s.hooks = h }
