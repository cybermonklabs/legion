//go:build testhooks

package sightkit

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentResponseForTest = AgentResponse
