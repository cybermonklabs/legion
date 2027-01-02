//go:build testhooks

package core

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func HubGenerationConnsForTest(v *hubGeneration) map[deliveryLiveConn]map[string]*deliverySub {
	return v.conns
}

var SubscriptionOwnerColumnForTest = SubscriptionOwnerColumn
