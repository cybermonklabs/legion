//go:build testhooks

package legion

import legionwire "github.com/sjawhar/envoy/dispatchwire/legion"

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentPodRowForTest = agentPodRow

type IssueWorkflowReadForTest = IssueWorkflowRead

type LegionAdmissionBlocksResponseForTest = legionwire.AdmissionBlocks

type LegionObservationItemForTest = legionObservationItem

const LegionObservationsBatchForTest = legionObservationsBatch

const PodSeriesUnavailableForTest = podSeriesUnavailable

type PreparedPullCheckResultForTest = preparedPullCheckResult
