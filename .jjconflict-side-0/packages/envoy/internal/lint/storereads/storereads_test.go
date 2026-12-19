package storereads_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/storereads"
)

// refsPackage is the package the rule reads.
const refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"

// A viewer read no record call of graphReads names (Closure, whose one record call names its read
// at run time, and whose writerSigned name is no constant, each itself reported) is reported, and
// so are a read taking no acting person that readsWithoutAViewer does not name (PlantedRead, one
// through a batch, and SignedRemovals, a read writerSigned names), an entry of the census that
// names a viewer read, one that names a read that is gone, one an init of a test file adds that
// names a read that is gone, and an entry of readsOfStoredCounts that names a read taking no acting
// person, one writerSigned names or one that is gone; viewer reads the census records (through a
// model.Actor, a *model.Actor and a batch), one readsOfStoredCounts names, reads the census names
// (a function, a method by its receiver's type, a pointer receiver without its star, one an init
// adds, one writerSigned names), an unexported read, a function that reads nothing, one whose
// Queryer is spelled through an alias and a test file's read are not.
func TestAReadNeitherCensusHoldsIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, analysistest.TestData(), storereads.Analyzer, refsPackage)
}

// A package whose source holds no read for a viewer, its one read taking a model.Actor named by
// writerSigned, is reported at its package clause, and its Node, which takes no acting person
// though readsWithoutAViewer names it, at Node's declaration.
func TestAPackageWithNoViewerReadIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), "noviewer"), storereads.Analyzer, refsPackage)
}

// A package whose source declares no Node is reported at its package clause, naming the reads
// that take the acting person.
func TestANodeThatTakesNoViewerIsReported(t *testing.T) {
	t.Parallel()
	linttest.RunTestPass(t, filepath.Join(analysistest.TestData(), "nodereader"), storereads.Analyzer, refsPackage)
}
