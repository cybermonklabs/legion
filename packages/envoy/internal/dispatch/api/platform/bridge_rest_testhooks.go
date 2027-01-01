//go:build testhooks

package platform

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DashboardBuildsForTest = dashboardBuilds

const FirstTriesUnsettledLineForTest = firstTriesUnsettledLine

const IndexBuildOverdueLineForTest = indexBuildOverdueLine

const OwedIndexBuildRetryLineForTest = owedIndexBuildRetryLine

const OwedIndexBuildWaitsLineForTest = owedIndexBuildWaitsLine

const OwedIndexReadFailedLineForTest = owedIndexReadFailedLine

var OwedIndexBuildReadsForTest = owedIndexBuildReads

var PushWaitingIDsForTest = pushWaitingIDs

var RunIndexBuildOverdueCheckOnForTest = runIndexBuildOverdueCheckOn

var RunOwedIndexBuildOnForTest = runOwedIndexBuildOn

var WriteOverdueLinesForTest = writeOverdueLines
