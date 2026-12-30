//go:build testhooks

package access

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentPodRowForTest = agentPodRow

const AgentStateCutoffSkewForTest = agentStateCutoffSkew

type LegionObservationItemForTest = legionObservationItem

const LegionObservationsBatchForTest = legionObservationsBatch
