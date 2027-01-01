//go:build testhooks

package inbox

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentStateCutoffSkewForTest = agentStateCutoffSkew
