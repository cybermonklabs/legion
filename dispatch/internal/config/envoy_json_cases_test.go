package config

import (
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/envoyjsontest"
)

// Load reads each case of the fixture set as the user file: the NATS URLs it gives, or the file
// refused with exactly its issues. cmd/natstail reads envoy.json's envoy key with a reader of its
// own, and its TestNATSServersReadEachEnvoyJSONCaseAsDispatchsLoaderDoes holds that reader to the
// same cases, so the two readers cannot drift apart.
func TestLoadReadsEachEnvoyJSONCase(t *testing.T) {
	for _, c := range envoyjsontest.Cases(t) {
		t.Run(c.Name, func(t *testing.T) {
			home := t.TempDir()
			path := userFile(home)
			mustWrite(t, path, string(c.File))
			cfg, err := Load(environment(nil), LoadOptions{CWD: t.TempDir(), HomeDir: home})
			if len(c.Issues) == 0 {
				if err != nil {
					t.Fatalf("load: %v, want %q", err, c.NatsURLs)
				}
				if !slices.Equal(cfg.Envoy.NatsURLs, c.NatsURLs) {
					t.Fatalf("envoy.natsUrls = %q, want %q", cfg.Envoy.NatsURLs, c.NatsURLs)
				}
				return
			}
			var invalid *InvalidConfigError
			if !errors.As(err, &invalid) {
				t.Fatalf("load = %+v, %v; want %s refused with %q", cfg, err, path, c.Issues)
			}
			if invalid.Path != path || !slices.Equal(invalid.Issues, c.Issues) {
				t.Fatalf("err = %+v, want %s refused with %q", invalid, path, c.Issues)
			}
		})
	}
}
