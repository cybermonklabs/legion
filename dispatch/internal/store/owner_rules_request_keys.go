package store

import "github.com/cybermonklabs/legion/dispatch/internal/platform/ownerrule"

// OwnerMaintainsRequestKeys keeps deduplication identity and committed recovery state findable
// after the caller loses access. Cached answers still require current source authorization.
const OwnerMaintainsRequestKeys ownerrule.Rule = "maintain a keyed request's execution identity and recovery"
