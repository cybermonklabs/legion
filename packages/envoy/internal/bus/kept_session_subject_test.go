package bus_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A kept session subject names a session that can receive its notice, so its letter stays within
// the bound of every letter a session can receive (rolenotice.Ceiling). An id no session can hold,
// one with a character outside the session-id alphabet or one past the longest session id, gets no
// subject: its MaxBody would pass that ceiling.
func TestTheKeptSessionSubjectRefusesAnIDNoSessionCanHold(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	for name, row := range map[string]struct {
		sid   string
		built bool
	}{
		"1,000 < characters":           {strings.Repeat("<", 1000), false},
		"one byte past the longest id": {longest + "s", false},
		"the longest id":               {longest, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			subject, err := bus.KeptSessionSubject("INFRA", row.sid)
			if built := err == nil; built != row.built {
				t.Errorf("KeptSessionSubject of a %d-byte id built %t (%v), want %t", len(row.sid), built, err, row.built)
			}
			if err != nil {
				return
			}
			if want := bus.KeptSessionSubjectPrefix + "INFRA." + row.sid; subject != want {
				t.Errorf("the subject is %q, want %q", subject, want)
			}
			if bound := rolenotice.MaxBody(row.sid); bound > rolenotice.Ceiling {
				t.Errorf("MaxBody of the id the subject names is %d, past the ceiling %d", bound, rolenotice.Ceiling)
			}
		})
	}
}
