//go:build testhooks

package eventkit

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AcceptedDeliveryForTest = AcceptedDelivery

const MaxEventPageForTest = MaxEventPage

var UnsubscribeRequestsForTest = UnsubscribeRequests
