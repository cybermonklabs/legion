package app

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// TestApplyLinkedPluginsGivesAnActorsDaemonTheBinarysPair: an actors daemon whose file names no
// runtime.actors.plugins installs, at a stale-plugin relaunch, the pair the release workflow linked
// into the binary, as a kubernetes daemon does.
//
// Control: a pair the file names stays the file's, and a tmux daemon gets none.
//
//nolint:paralleltest // it sets the package variables piLegionVersion and piEnvoyVersion.
func TestApplyLinkedPluginsGivesAnActorsDaemonTheBinarysPair(t *testing.T) {
	legion, envoy := piLegionVersion, piEnvoyVersion
	t.Cleanup(func() { piLegionVersion, piEnvoyVersion = legion, envoy })
	piLegionVersion, piEnvoyVersion = "9.7.0", "9.6.1"

	cfg := config.Config{Runtime: config.Runtime{Name: config.RuntimeActors, Actors: &config.Actors{}}}
	applyLinkedPlugins(&cfg)
	if p := cfg.Runtime.Actors.Plugins; p == nil || *p != (config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}) || !cfg.Runtime.Actors.PluginsFromBinary {
		t.Fatalf("an actors daemon with no pair settled plugins %+v from the binary %t, want the linked 9.7.0 and 9.6.1 from the binary", p, cfg.Runtime.Actors.PluginsFromBinary)
	}

	file := &config.PluginsConfig{PiLegion: "9.5.0", PiEnvoy: "9.4.0"}
	cfg = config.Config{Runtime: config.Runtime{Name: config.RuntimeActors, Actors: &config.Actors{Plugins: file}}}
	applyLinkedPlugins(&cfg)
	if cfg.Runtime.Actors.Plugins != file || cfg.Runtime.Actors.PluginsFromBinary {
		t.Fatalf("an actors daemon whose file names a pair settled %+v from the binary %t, want the file's pair", cfg.Runtime.Actors.Plugins, cfg.Runtime.Actors.PluginsFromBinary)
	}

	cfg = config.Config{Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{}}}
	applyLinkedPlugins(&cfg)
	if cfg.Runtime.Actors != nil || cfg.Runtime.Kubernetes != nil {
		t.Fatalf("a tmux daemon settled a runtime block %+v, want none", cfg.Runtime)
	}
}
