//go:build testhooks

package envoybus

import "github.com/sjawhar/envoy/clock"

// EndCallsAtForTest ends each call of s to an endpoint at deadline, in place of 5 s after the call starts. A
// read of the presence records keeps its window. The zero deadline keeps each call's window too. It goes before
// the first call.
func (s *DispatchSessions) EndCallsAtForTest(deadline clock.Deadline) { s.callDeadline = deadline }
