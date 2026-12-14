package sessions

import "github.com/sjawhar/legion/daemon/internal/core"

const (
	second core.Time = 1000
	minute           = 60 * second
	hour             = 60 * minute
)

// Defaults is the limits the daemon runs with when its configuration sets none.
func Defaults() Limits {
	return Limits{
		// worker_boot_timeout_seconds (120 s) times worker_boot_registration_deadline_intervals (3),
		// internal/config/keytable.go; a runtime whose pods provision first adds its
		// ProvisionBound, as runtime.RegistrationDeadline does.
		RegisterBound:          6 * minute,
		ReadyBound:             6 * minute,
		StopBound:              10 * second,
		StopRetry:              30 * second,
		ProbeInterval:          30 * second,
		LaunchFailureLimit:     3,
		LaunchWindow:           hour,
		LaunchBackoff:          2 * second,
		LaunchBackoffDoublings: 5,
		LaunchBackoffMax:       64 * second,
		ControllerRetryFirst:   minute,
		ControllerRetryMax:     30 * minute,
		// controller_session_max_age_hours, internal/config/config.go:468.
		ControllerSessionMaxAge: 72 * hour,
		ControllerSessionEnds:   2,
		// The lowest plugin contract the daemon serves, internal/api/answers.go:41 (ServingFloor).
		PluginFloor:     46,
		PodLoadBound:    2 * minute,
		PodLoadSettle:   30 * second,
		RatePerMinute:   0,
		RateBurst:       1,
		RateExemptAfter: 10 * minute,
		// pod_update_grace_minutes, internal/config/config.go:457.
		DrainBound:       30 * minute,
		OpRetryFirst:     minute,
		OpRetryMax:       10 * minute,
		ReplaceMaxOpen:   0,
		ReplacePerMinute: 0,
		// The kinds internal/runtime/drift.go declares do not drain, and the one a start waits on.
		BreakingDrift: []string{"enrollment", "exchange_identity", "floor", "gh_no_pairs", "gh_repository_dir",
			"merged_heads", "repository", "service_account", "session_store", "unreadable_shape"},
		StartWaitDrift: []string{"roles"},
	}
}
