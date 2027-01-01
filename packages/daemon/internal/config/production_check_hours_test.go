package config

import (
	"strings"
	"testing"
	"time"
)

// production_check_hours is a removed key: a file that sets it loads with one warning whatever the
// value, and the value sets nothing.
func TestProductionCheckHoursIsReadForNothingWithOneWarning(t *testing.T) {
	t.Parallel()
	loads := map[string]func(string, func(string) string) (Config, error){
		"the boot's load": Load, "legion config check's load": LoadForValidation,
	}
	for name, load := range loads {
		cfg, err := load(writeConfigFile(t, minimalFile), noEnv)
		if err != nil || len(cfg.Warnings) != 0 {
			t.Errorf("%s of a file that sets no production_check_hours = %#v, %v; want no warning", name, cfg.Warnings, err)
		}
	}
	for _, value := range []string{"48", "336", "0", "soon", "null"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			path := writeConfigFile(t, minimalFile+"production_check_hours: "+value+"\n")
			for name, load := range loads {
				cfg, err := load(path, noEnv)
				if err != nil {
					t.Fatalf("%s of production_check_hours: %s = %v, want it accepted", name, value, err)
				}
				if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], "setting production_check_hours changes nothing: ") ||
					!strings.Contains(cfg.Warnings[0], "no bound and no last look") {
					t.Fatalf("%s warns %#v, want the one line that says production_check_hours changes nothing", name, cfg.Warnings)
				}
				if cfg.ProductionCheckBound != 336*time.Hour || cfg.Linger != 72*time.Hour {
					t.Errorf("%s: ProductionCheckBound = %s and Linger = %s, want both defaults: the file's %s sets nothing",
						name, cfg.ProductionCheckBound, cfg.Linger, value)
				}
			}
		})
	}
}
