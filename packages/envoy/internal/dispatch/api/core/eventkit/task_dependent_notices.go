package eventkit

import (
	"time"
)

// TaskTesterUntracedPrefix begins the dedupe id of the one message that tells the architect a
// tester report's failure returns no task. The delivery intent under that id is also the record
// that the message was sent.
const TaskTesterUntracedPrefix = "task-tester-untraced:"

// CheckDefectSettleBound bounds the locked part of a check defect settlement, so a close or a result
// write does not wait long for the issue's owner lock to send a notice. A settlement that runs out
// leaves the notice owed, and the next settlement sends it.
const CheckDefectSettleBound = 2 * time.Second
