//go:build testhooks

package checkins

// What the tests of issues alone borrow of this package's private parts.

type CheckInViewForTest = checkInView

type CheckInReminderViewForTest = checkInReminderView

type SessionCheckInViewForTest = sessionCheckInView
