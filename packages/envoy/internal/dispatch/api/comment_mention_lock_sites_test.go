package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"testing"
)

// lockSite is whose goroutine calls a function of the mention sender that takes its lock
// (mentionSender.mu), as the sender claim model reads it (cmCaller).
type lockSite uint8

const (
	// lockSiteNone is a function the list does not name: the claim model panics if it takes the
	// lock, since a locked section the model does not know of would run outside every step.
	lockSiteNone lockSite = iota
	// lockSiteLane is a function only a lane goroutine calls (serve), each of whose locked
	// sections the model makes a step of its own.
	lockSiteLane
	// lockSiteRefresh is a function only the refresh calls (keepClaims), the same.
	lockSiteRefresh
	// lockSiteModel is a function only the model's own calls make (enqueue, unpark, wait), which
	// take the lock as they come.
	lockSiteModel
	// lockSiteOutsideTheModel is a function the model never calls: the held gauges' read, which no
	// scrape makes in the model. It panics there, as an unnamed one does.
	lockSiteOutsideTheModel
)

// mentionSenderLockSites is every function of the package that takes the mention sender's lock,
// by whose goroutine calls it. The claim model reads a lock's caller off the stack by its
// function's name (cmCaller) and parkGate reads park's the same way (lockCaller, parkLockSite),
// so this list must name those functions as their frames name them: the code-rule analyzer
// senderlocks (internal/lint/senderlocks) holds it to the package's source in every vet run,
// where the model itself runs only in its own job (envoy-go-claim-model).
var mentionSenderLockSites = map[string]lockSite{
	"next": lockSiteLane, "claimKnown": lockSiteLane, "markTrying": lockSiteLane, "claimedDuring": lockSiteLane,
	"park": lockSiteLane, "reportLate": lockSiteLane,
	"refreshHeldClaims": lockSiteRefresh, "rereadUnsure": lockSiteRefresh,
	"enqueue": lockSiteModel, "unpark": lockSiteModel, "wait": lockSiteModel,
	"heldSamples": lockSiteOutsideTheModel,
}

// parkLockSite is the function whose Lock parkGate holds at its gate: park, a lane's.
const parkLockSite = "park"

// lockSiteImporter imports each package as an empty one, so plantedTypeErrors
// (search_record_test.go) type-checks this package's own source in every run with nothing built
// for its imports.
type lockSiteImporter map[string]*types.Package

func (l lockSiteImporter) Import(importPath string) (*types.Package, error) {
	if pkg, ok := l[importPath]; ok {
		return pkg, nil
	}
	pkg := types.NewPackage(importPath, path.Base(importPath))
	pkg.MarkComplete()
	l[importPath] = pkg
	return pkg, nil
}

// parseSources parses sources into positions.
func parseSources(t *testing.T, positions *token.FileSet, sources map[string][]byte) []*ast.File {
	t.Helper()
	var files []*ast.File
	for name, source := range sources {
		file, err := parser.ParseFile(positions, name, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	return files
}
