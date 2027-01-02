//go:build testhooks

package texttrees

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAReadTakesNoBuildThatRunsSinceAnEarlierInstallOfItsSchema(t *testing.T) {
	built := pmdoc.ServedSchema()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	first := pmdoc.ServedSchema()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	between := pmdoc.ServedSchema()
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	again := pmdoc.ServedSchema()

	if first.Digest() != again.Digest() || first.Digest() == between.Digest() {
		t.Fatalf("the installs give the digests %s, %s and %s (built %s), want the first and the last alike", first.Digest(), between.Digest(), again.Digest(), built.Digest())
	}
	if runningUnder(first, "A text.") == runningUnder(again, "A text.") {
		t.Fatal("a read after the third install shares a build that began before the second one")
	}
}
