package main

import "time"

// The red run of the repair's tests at the head before it: knownRecordLeaderRead is the repair's
// own, and the tests name it.
func knownRecordLeaderRead() time.Duration { return knownRecordWriteBound() / 4 }
