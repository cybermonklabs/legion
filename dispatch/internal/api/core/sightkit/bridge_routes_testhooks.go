//go:build testhooks

package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const CanonicalWriteValueHeaderForTest = canonicalWriteValueHeader

var DeliverWriteAnswerForTest = DeliverWriteAnswer

var KeyedAnswerDeliverForTest = (*KeyedAnswer).Deliver

var KeyedAnswerFinalStatusForTest = (*KeyedAnswer).FinalStatus

func KeyedAnswerPassedForTest(v *KeyedAnswer) bool { return v.Passed }

func KeyedAnswerRecipientsForTest(v *KeyedAnswer) *model.WriteRecipients { return v.Recipients }

const ServiceListPrivacyStoresForTest = ServiceListPrivacyStores

var WriteEventCaptureFinishForTest = (*WriteEventCapture).Finish

type WriteEventCaptureForTest = WriteEventCapture

func WriteEventCaptureIdsForTest(v *WriteEventCapture) []int64 { return v.Ids }

func WriteEventCaptureObserveFuncForTest(v *WriteEventCapture) func(id int64) { return v.Observe }

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
