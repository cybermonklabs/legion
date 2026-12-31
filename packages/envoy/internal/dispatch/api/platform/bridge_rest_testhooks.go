//go:build testhooks

package platform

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

var WriteOverdueLinesForTest = writeOverdueLines
