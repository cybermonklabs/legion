package config

import (
	"testing"
)

// The pod-update keys are refused under a runtime that replaces no pod: the rounds they limit open
// only where the runtime reports a pod's drift, and the release the grace bounds runs only where the
// runtime lists the project's pods, which only runtime.kubernetes does. The controls are the same
// keys under runtime.kubernetes, which load, and a key left empty under tmux, which sets nothing.
func TestThePodUpdateKeysAreRefusedOutsideTheKubernetesRuntime(t *testing.T) {
	t.Parallel()
	uses := map[string]string{
		"pod_update_max_open_rounds":   "it limits the pod-update rounds, which replace the issue pods of runtime.kubernetes",
		"pod_update_rounds_per_minute": "it limits the pod-update rounds, which replace the issue pods of runtime.kubernetes",
		"pod_update_grace_minutes":     "it bounds a project release, which moves the pods of runtime.kubernetes",
	}
	for key, use := range uses {
		if _, err := LoadForValidation(writeConfigFile(t, kubernetesFile+key+": 2\n"), noEnv); err != nil {
			t.Errorf("control: %s under runtime.kubernetes: %v", key, err)
		}
		if _, err := LoadForValidation(writeConfigFile(t, minimalFile+key+":\n"), noEnv); err != nil {
			t.Errorf("control: %s left empty under tmux: %v, want it loaded, since it sets nothing", key, err)
		}
		for runtime, file := range map[string]string{"tmux": minimalFile, "actors": actorsFile(t, "", "")} {
			want := key + " is not used when runtime is " + runtime + ": " + use + ", and a daemon under runtime " + runtime +
				" runs no pod; remove " + key
			if _, err := LoadForValidation(writeConfigFile(t, file+key+": 2\n"), noEnv); err == nil || err.Error() != want {
				t.Errorf("%s under runtime %s: LoadForValidation error = %v, want %q", key, runtime, err, want)
			}
		}
	}
}

func TestPodUpdateRoundsKeys(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.PodUpdateMaxOpenRounds != nil || cfg.PodUpdateRoundsPerMinute != nil {
		t.Errorf("PodUpdateMaxOpenRounds = %v, PodUpdateRoundsPerMinute = %v; want nil for both, the no-limit a file that names neither key asks for",
			cfg.PodUpdateMaxOpenRounds, cfg.PodUpdateRoundsPerMinute)
	}

	cfg, err = LoadForValidation(writeConfigFile(t,
		kubernetesFile+"pod_update_max_open_rounds: 3\npod_update_rounds_per_minute: 2\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.PodUpdateMaxOpenRounds == nil || cfg.PodUpdateRoundsPerMinute == nil {
		t.Fatalf("PodUpdateMaxOpenRounds = %v, PodUpdateRoundsPerMinute = %v; want the file's 3 and 2",
			cfg.PodUpdateMaxOpenRounds, cfg.PodUpdateRoundsPerMinute)
	}
	if *cfg.PodUpdateMaxOpenRounds != 3 || *cfg.PodUpdateRoundsPerMinute != 2 {
		t.Errorf("PodUpdateMaxOpenRounds = %d, PodUpdateRoundsPerMinute = %d; want the file's 3 and 2",
			*cfg.PodUpdateMaxOpenRounds, *cfg.PodUpdateRoundsPerMinute)
	}

	for _, key := range []string{"pod_update_max_open_rounds", "pod_update_rounds_per_minute"} {
		for _, tc := range []struct{ value, want string }{
			{"0", key + " must be a positive integer"},
			{"-1", key + " must be a positive integer"},
			{"2.5", key + " must be an integer"},
			{"three", key + " must be an integer"},
		} {
			t.Run(key+" "+tc.value, func(t *testing.T) {
				_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+key+": "+tc.value+"\n"), noEnv)
				if err == nil || err.Error() != tc.want {
					t.Errorf("LoadForValidation error = %v, want %q", err, tc.want)
				}
			})
		}
	}
}
