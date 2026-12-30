//go:build testhooks

package core

// What the tests of roundtrips alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AskReadAskReachForTest(v *AskRead) AskReach { return v.AskReach }
