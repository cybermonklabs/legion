package config

import (
	"strings"
	"testing"
	"time"
)

func TestWorkerSilenceDefaultsToHalfAnHour(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerSilence != 30*time.Minute {
		t.Errorf("WorkerSilence = %s, want the half-hour default", cfg.WorkerSilence)
	}
}

func TestWorkerSilenceTakesEveryValueFromTheFloorUp(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{value: "6", want: 6 * time.Minute},
		{value: "10", want: 10 * time.Minute},
		{value: "20", want: 20 * time.Minute},
		{value: "30", want: 30 * time.Minute},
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

func TestWorkerSilenceRefusesAValueUnderTheFloor(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: 5\n"), noEnv)

	if err == nil || !strings.Contains(err.Error(), "worker_silence_minutes") {
		t.Fatalf("LoadForValidation error = %v, want a refusal naming worker_silence_minutes", err)
	}
}

func TestWorkerSilenceUnderTheFloorNamesAValueOfATokensRunByItsKey(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: 5.123456789\n"), noEnv)

	if err == nil || !strings.Contains(err.Error(), "worker_silence_minutes") {
		t.Fatalf("LoadForValidation error = %v, want a refusal naming worker_silence_minutes", err)
	}
	holdsNoPiece(t, err, "40740734")
}

func TestWorkerSilenceRefusesAValueThatIsNoPositiveBoundedNumber(t *testing.T) {
	groups := []struct {
		name   string
		values []string
	}{
		{"not numeric", []string{"soon", "\"30\"", "{}"}},
		{"not a positive duration", []string{"0", "-30", "0.0000000000001"}},
		{"over the maximum", []string{"35791.5", "1000000"}},
	}
	diagnostics := make(map[string]string)
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			var groupMessage string
			for _, value := range group.values {
				_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes: "+value+"\n"), noEnv)
				if err == nil || !strings.Contains(err.Error(), "worker_silence_minutes") {
					t.Fatalf("LoadForValidation with %q returned %v, want a refusal naming worker_silence_minutes", value, err)
				}
				message := err.Error()
				if groupMessage == "" {
					groupMessage = message
					continue
				}
				if message != groupMessage {
					t.Errorf("different %s diagnostic for %q: %q and %q", group.name, value, groupMessage, message)
				}
			}
			if other, found := diagnostics[groupMessage]; found {
				t.Errorf("%s and %s must have different diagnostics", group.name, other)
			}
			diagnostics[groupMessage] = group.name
		})
	}
}

func TestWorkerSilenceReadsAnEmptyKeyAsTheDefault(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_silence_minutes:\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerSilence != 30*time.Minute {
		t.Errorf("WorkerSilence = %s, want the half-hour default", cfg.WorkerSilence)
	}
}

func TestWorkerBackgroundDefaultsToFourHours(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if cfg.WorkerBackground != 4*time.Hour {
		t.Errorf("WorkerBackground = %s, want the four-hour default", cfg.WorkerBackground)
	}
}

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
