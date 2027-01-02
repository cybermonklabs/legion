//go:build testhooks

package core

// SearchStepsForTest is what the server noted of each step of a search whose context carried the trace.
func SearchStepsForTest(trace *SearchTrace) []SearchStep { return trace.steps }
