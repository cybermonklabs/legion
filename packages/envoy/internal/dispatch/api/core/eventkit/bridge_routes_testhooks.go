//go:build testhooks

package eventkit

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const EventFromForTest = EventFrom

type EventListOptionsFieldsForTest struct {
	Descending bool
	Limit      int
}

const MaxEventIDsForTest = MaxEventIDs

func NewEventListOptionsForTest(f EventListOptionsFieldsForTest) *EventListOptions {
	return &EventListOptions{Descending: f.Descending, Limit: f.Limit}
}
