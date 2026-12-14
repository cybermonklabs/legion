package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

const (
	second = core.Time(1000)
	minute = 60 * second
)

// Defaults is the delivery core's Limits where the deployment sets none.
func Defaults() Limits {
	return Limits{
		StartBound:   15 * minute,
		DeliverBound: 2 * minute,
		NoticeBound:  15 * minute,
		TurnBound:    2 * minute,
		// worker_rpc_timeout_seconds' default (internal/config/keytable.go:492).
		ResultBound: 5 * second,
		// probe_interval_seconds' default (internal/config/keytable.go:512).
		ProbeInterval: 30 * second,
		// One probe interval: no measurement sets it.
		PublishRetry: 30 * second,
		// prompt_failure_limit's and prompt_retire_limit's defaults (internal/config/keytable.go:467, 472).
		PromptFailureLimit: 3,
		PromptRetireLimit:  2,
		// The provider-error ladder (internal/supervise/providererror.go:26-27).
		ProviderRetryFirst: 30 * second,
		ProviderRetryMax:   10 * minute,
		// controller_turn_bound_minutes' default (internal/config/config.go:463).
		ControllerTurnBound: 90 * minute,
		// StallBounds stays empty: each role's bound is config.Config.StallBackstopFor, which the
		// deployment's own stall limits decide, so the runner builds the list at boot.
	}
}
