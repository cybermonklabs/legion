//go:build testhooks

package platform

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DashboardBuildsForTest = dashboardBuilds

const IndexBuildOverdueLineForTest = indexBuildOverdueLine

const IndexRetirementDeferredLineForTest = indexRetirementDeferredLine

const IndexRetirementFailedLineForTest = indexRetirementFailedLine

const IndexRetirementHeldLineForTest = indexRetirementHeldLine

const IndexesRetiredLineForTest = indexesRetiredLine

const OwedIndexBuildRetryLineForTest = owedIndexBuildRetryLine

const OwedIndexBuildWaitsLineForTest = owedIndexBuildWaitsLine

const OwedIndexReadFailedLineForTest = owedIndexReadFailedLine

var OwedIndexBuildReadsForTest = owedIndexBuildReads

var PushWaitingIDsForTest = pushWaitingIDs

var RunIndexBuildOverdueCheckOnForTest = runIndexBuildOverdueCheckOn

var RunIndexRetirementOnForTest = runIndexRetirementOn

var RunOwedIndexBuildOnForTest = runOwedIndexBuildOn

var RunUpkeepRetirementOnForTest = runUpkeepRetirementOn

const UpkeepRetiredLineForTest = upkeepRetiredLine

const UpkeepRetirementDeferredLineForTest = upkeepRetirementDeferredLine

const UpkeepRetirementFailedLineForTest = upkeepRetirementFailedLine

const UpkeepRetirementWaitsLineForTest = upkeepRetirementWaitsLine

var WriteOverdueLinesForTest = writeOverdueLines
