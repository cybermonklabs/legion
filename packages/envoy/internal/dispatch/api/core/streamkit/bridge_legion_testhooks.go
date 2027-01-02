//go:build testhooks

package streamkit

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func DeliveryHubNoteChannelForTest(v *DeliveryHubNote) string { return v.Channel }

func DeliveryHubNotePayloadForTest(v *DeliveryHubNote) string { return v.Payload }

func DeliverySubscriptionReaderEpochForTest(v *DeliverySubscription) *<-chan struct{} {
	return &v.ReaderEpoch
}

const TelemetryNotConfiguredForTest = telemetryNotConfigured

const ViewMaxWaitForTest = ViewMaxWait
