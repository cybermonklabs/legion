//go:build testhooks

package resultkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// CloseDeploySampleForTest is what the read of a close holds of one repository's deploys.
type CloseDeploySampleForTest struct {
	Held, Implicit bool
	Deploys        []model.Deploy
}

func CloseDeploySampleForTestForAPI(reads CloseDeployReads, repo string) CloseDeploySampleForTest {
	read, held := reads[repo]
	return CloseDeploySampleForTest{Held: held, Implicit: read.Implicit, Deploys: read.Before}
}

func CloseDeploysForTest(read *CloseCheckRead, repo string) CloseDeploySampleForTest {
	return CloseDeploySampleForTestForAPI(read.Comparisons.Deploys, repo)
}
