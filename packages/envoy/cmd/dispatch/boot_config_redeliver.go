package main

import "time"

// redeliverBootConfig holds the redeliver module's part of bootConfig.
type redeliverBootConfig struct {
	// RedeliveryHook is DISPATCH_REDELIVERY_HOOK, the hook whose state the webhook redelivery
	// sweep keeps (redeliver.Sweeper.Hook, redeliveryHook); empty keeps the bucket's unprefixed
	// keys, the state of whichever App's sweep ran with no hook before.
	RedeliveryHook string
	// RedeliveryInterval is how often the webhook redelivery sweep runs, zero for
	// redeliver.Interval's two minutes; only DISPATCH_TEST_REDELIVERY_INTERVAL, under the test
	// hooks, sets it, since no process-level test can wait two minutes for a sweep.
	RedeliveryInterval time.Duration
}

func resolveBootRedeliverFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.RedeliveryHook, err = redeliveryHook(env); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}
