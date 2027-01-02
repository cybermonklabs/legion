//go:build testhooks

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DeliveryHubEventPageForTest = (*DeliveryHub).eventPage

func DeliveryHubLifetimeForTest(v *DeliveryHub) context.Context { return v.Lifetime }

func DeliveryHubRunningForTest(v *DeliveryHub) *duty.Work { return &v.Running }

func HubGenerationReadyForTest(v *hubGeneration) chan struct{} { return v.ready }

func HubGenerationWakeWorkForTest(v *hubGeneration) chan struct{} { return v.wakeWork }

type UndeliveredDocumentFieldsForTest struct {
	Id       *string
	IssueKey *string
	Kind     string
	Primary  bool
	Project  string
	Slug     string
}

// What the tests of delivery alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
