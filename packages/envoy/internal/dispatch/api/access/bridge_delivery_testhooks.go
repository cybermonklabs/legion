//go:build testhooks

package access

import (
	"encoding/json"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func DecodeLiveResumeForTest[T any](raw json.RawMessage) (*T, error) { return decodeLiveResume[T](raw) }

type DeliveryRankOrderForTest = deliveryRankOrder

type DeliveryRankOrderUnreadForTest = deliveryRankOrderUnread

type DeliveryRankUnreadForTest = deliveryRankUnread

var HasLiveResumeForTest = hasLiveResume

var LiveAgentFrameForTest = liveAgentFrame

var LiveEndedForTest = liveEnded

var ResponderEventForTest = responderEvent
