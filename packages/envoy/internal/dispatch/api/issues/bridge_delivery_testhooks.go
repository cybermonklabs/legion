//go:build testhooks

package issues

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DeliveryRankOrderForTest = deliveryRankOrder

type DeliveryRankOrderUnreadForTest = deliveryRankOrderUnread

type DeliveryRankUnreadForTest = deliveryRankUnread
