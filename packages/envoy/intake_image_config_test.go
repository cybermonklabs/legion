package envoy_test

import (
	"flag"
	"runtime"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testimage"
)

var intakeImageArch = flag.String("intake-image-arch", runtime.GOARCH, "architecture the image and its executable must have")

func assertIntakeImageConfig(t *testing.T, image *testimage.Image, entrypoint string) {
	t.Helper()
	cfg := image.Config
	if !slices.Equal(cfg.Entrypoint, []string{entrypoint}) || cfg.User != "10001:10001" || cfg.Architecture != *intakeImageArch {
		t.Fatalf("unexpected image entrypoint, user or architecture: %v %q %q", cfg.Entrypoint, cfg.User, cfg.Architecture)
	}
}
