//go:build intake_trial_image

package envoy_test

import (
	"flag"
	"testing"

	"github.com/sjawhar/envoy/internal/testimage"
)

var intakeTrialReaderArchive = flag.String("intake-trial-reader-image-archive", "", "trial-reader image archive")

func TestIntakeTrialReaderImageEntrypoint(t *testing.T) {
	if *intakeTrialReaderArchive == "" {
		t.Fatal("provide -intake-trial-reader-image-archive with the trial-reader archive")
	}
	const entrypoint = "/usr/local/bin/envoy-intake-trial-reader"
	t.Logf("reading trial-reader image archive %q", *intakeTrialReaderArchive)
	image := testimage.Open(t, *intakeTrialReaderArchive)
	assertIntakeImageConfig(t, image, entrypoint)
	image.AssertExecutableEntrypoint(t)
	testimage.AssertStatic(t, image.Path(t, entrypoint), *intakeImageArch)
}
