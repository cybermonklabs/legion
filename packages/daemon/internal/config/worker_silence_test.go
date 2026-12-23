package config

import (
	"testing"
	"time"
)

// `worker_silence_minutes` is the bound workflow.SilentPhaseWorker judges a quiet phase worker
// by, and half an hour is what a file that names the key nowhere runs on.
func TestWorkerSilenceDefaultsToHalfAnHour(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerSilence != 30*time.Minute {
		t.Errorf("WorkerSilence = %s, want the half-hour default", cfg.WorkerSilence)
	}
	if cfg.WorkerSilence < minWorkerSilence {
		t.Errorf("the default %s is under the floor %s, so no file could pass the check",
			cfg.WorkerSilence, minWorkerSilence)
	}
}

// A value the floor leaves standing is read as written, the floor itself among them: the floor is
// the shortest bound a deployment may run, not the shortest it may name.
func TestWorkerSilenceTakesEveryValueFromTheFloorUp(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{value: "6", want: 6 * time.Minute},
		{value: "10", want: 10 * time.Minute},
		{value: "20", want: 20 * time.Minute},
		{value: "90", want: 90 * time.Minute},
		{value: "20.5", want: 20*time.Minute + 30*time.Second},
		{value: "35791", want: 35791 * time.Minute},
	} {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: "+tc.value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if cfg.WorkerSilence != tc.want {
				t.Errorf("WorkerSilence = %s, want %s", cfg.WorkerSilence, tc.want)
			}
		})
	}
}

// A minute under the floor is refused, and the refusal carries all three numbers an operator
// needs to act on it: the key, the value their file names and the floor it is under. The wait the
// floor is reckoned from is named too, since it is not in the file they are reading.
func TestWorkerSilenceRefusesAValueUnderTheFloor(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: 5\n"), noEnv)

	want := "worker_silence_minutes (5m0s) is below the 6m0s floor under it: a healthy phase worker that has not completed its phase is quiet for the 5m its phase reminder waits before it comes again (DEFAULT_STALL_LIMITS.reminderMs), so a shorter bound would list as silent a worker whose own reminder is about to start a turn"
	if err == nil || err.Error() != want {
		t.Errorf("LoadForValidation error = %v, want %q", err, want)
	}
}

// A value under the floor whose text holds a token's run (tokenShaped), as a decimal of many
// places can (5.123456789 minutes is 5m7.40740734s), is refused naming the key alone: the
// refusal prints a value the operator wrote only where it holds no such run (keyWithDuration).
func TestWorkerSilenceUnderTheFloorNamesAValueOfATokensRunByItsKey(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: 5.123456789\n"), noEnv)

	want := "worker_silence_minutes is below the 6m0s floor under it: a healthy phase worker that has not completed its phase is quiet for the 5m its phase reminder waits before it comes again (DEFAULT_STALL_LIMITS.reminderMs), so a shorter bound would list as silent a worker whose own reminder is about to start a turn"
	if err == nil || err.Error() != want {
		t.Errorf("LoadForValidation error = %v, want %q", err, want)
	}
}

// readMinutes' own refusals, which run before the floor is reckoned at all: a value that is no
// number, one that is not positive, and one past the timer bound in whole minutes.
func TestWorkerSilenceRefusesAValueThatIsNoPositiveBoundedNumber(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"soon", "worker_silence_minutes must be a number"},
		{"\"30\"", "worker_silence_minutes must be a number"},
		{"{}", "worker_silence_minutes must be a number"},
		{"0", "worker_silence_minutes must be a positive number"},
		{"-30", "worker_silence_minutes must be a positive number"},
		{"0.0000000000001", "worker_silence_minutes must be a positive number"},
		{"35791.5", "worker_silence_minutes must be at most 35791"},
		{"1000000", "worker_silence_minutes must be at most 35791"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Errorf("LoadForValidation error = %v, want %q", err, tc.want)
			}
		})
	}
}

// A key the file writes with no value at all leaves the default standing, as `!!null` does for
// every other duration key (readHours, readMinutes).
func TestWorkerSilenceReadsAnEmptyKeyAsTheDefault(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes:\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerSilence != 30*time.Minute {
		t.Errorf("WorkerSilence = %s, want the half-hour default", cfg.WorkerSilence)
	}
}

// The default applies when the configuration omits worker_background_hours.
func TestWorkerBackgroundDefaultsToFourHours(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerBackground != 4*time.Hour {
		t.Errorf("WorkerBackground = %s, want the four-hour default", cfg.WorkerBackground)
	}
}

// readHours refuses values that are not positive numbers within its timer bound.
func TestWorkerBackgroundRefusesAValueThatIsNoPositiveBoundedNumber(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"soon", "worker_background_hours must be a number"},
		{"\"4\"", "worker_background_hours must be a number"},
		{"{}", "worker_background_hours must be a number"},
		{"0", "worker_background_hours must be a positive number"},
		{"-4", "worker_background_hours must be a positive number"},
		{"0.0000000000001", "worker_background_hours must be a positive number"},
		{"596.5", "worker_background_hours must be at most 596"},
		{"1000000", "worker_background_hours must be at most 596"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_background_hours: "+tc.value+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Errorf("LoadForValidation error = %v, want %q", err, tc.want)
			}
		})
	}
}

// A key the file writes with no value at all leaves the default standing, as `!!null` does for
// every other duration key (readHours).
func TestWorkerBackgroundReadsAnEmptyKeyAsTheDefault(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_background_hours:\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerBackground != 4*time.Hour {
		t.Errorf("WorkerBackground = %s, want the four-hour default", cfg.WorkerBackground)
	}
}

func TestWorkerBackgroundAndSilenceBoundsAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"0.25", 15 * time.Minute},
		{"0.5", 30 * time.Minute},
		{"1", time.Hour},
	} {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_background_hours: "+tc.value+"\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if cfg.WorkerBackground != tc.want || cfg.WorkerSilence != 30*time.Minute {
				t.Fatalf("background = %s, silence = %s; want %s, 30m", cfg.WorkerBackground, cfg.WorkerSilence, tc.want)
			}
		})
	}
}
