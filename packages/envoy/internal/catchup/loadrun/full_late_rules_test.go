//go:build catchupload

package loadrun

import (
	"testing"
	"time"
)

func TestFullLate(t *testing.T) {
	at := func(seconds int) time.Time { return time.Unix(int64(seconds), 0) }
	looks := []fullLateLook{{at(10), at(11), 100, 900}, {at(20), at(21), 500, 901}, {at(30), at(31), 902, 902}}
	for _, row := range []struct {
		name            string
		made, there     int
		server, mailbox uint64
	}{
		{"it lacks most", 12, 13, 500, 900},
		{"it is made while somebody looks", 20, 21, 902, 900},
		{"it has all when somebody looks again", 22, 23, 902, 901},
		{"nobody looked before", 5, 6, 0, 0},
		{"nobody looked after", 32, 33, 0, 0},
	} {
		on := fullLanded(looks, []fullLateConsumer{{at: at(row.there), made: at(row.made)}})
		if len(on) != 1 || on[0].server != row.server || on[0].mailbox != row.mailbox {
			t.Errorf("%s: the consumer came to lie on %+v, want a server up to %d and a mailbox up to %d", row.name, on, row.server, row.mailbox)
		}
	}
}
