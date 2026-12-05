package main

import (
	"testing"

	configpkg "github.com/sjawhar/legion/daemon/internal/config"
)

func TestShippedLegionYAMLExampleCheckConfigReadsTheTwoWaitBoundsItStates(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (checkShippedExample).
	stated, err := configpkg.LoadForValidation(checkShippedExample(t, func(example string) string {
		return uncommentExample(t, example, "# worker_take_timeout_seconds: 300", "# worker_turn_start_timeout_seconds: 1500")
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := configpkg.LoadForValidation(stageShippedExample(t, func(example string) string { return example }), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stated.WorkerTakeTimeout != defaults.WorkerTakeTimeout || stated.WorkerTurnStartTimeout != defaults.WorkerTurnStartTimeout {
		t.Fatalf("example's waits = %s and %s, want the defaults %s and %s", stated.WorkerTakeTimeout, stated.WorkerTurnStartTimeout, defaults.WorkerTakeTimeout, defaults.WorkerTurnStartTimeout)
	}
}
