//go:build testhooks

package api

// What the tests of roundtrips alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AskReadAskReachForTest(v *askRead) askReach { return v.askReach }
