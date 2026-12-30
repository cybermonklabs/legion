//go:build testhooks

package platform

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DashboardBuildsForTest = dashboardBuilds

const IndexRetirementDeferredLineForTest = indexRetirementDeferredLine

const IndexRetirementFailedLineForTest = indexRetirementFailedLine

const IndexRetirementHeldLineForTest = indexRetirementHeldLine

const IndexesRetiredLineForTest = indexesRetiredLine

var PushWaitingIDsForTest = pushWaitingIDs

var RunIndexRetirementOnForTest = runIndexRetirementOn
