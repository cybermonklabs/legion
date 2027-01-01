//go:build testhooks

package platform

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
