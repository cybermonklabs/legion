package engine

import "testing"

func TestSessionGeneration(t *testing.T) {
	for _, tc := range []struct {
		name              string
		current, received Generation
		advance           bool
		want              bool
	}{
		{"first open", 0, 1, true, true},
		{"zero open", 0, 0, true, false},
		{"rebind to higher generation", 7, 9, true, true},
		{"rebind to same generation", 7, 7, true, false},
		{"rebind to old generation", 7, 6, true, false},
		{"old request", 7, 6, false, false},
		{"current request", 7, 7, false, true},
		{"unopened request", 0, 7, false, false},
		{"future request", 7, 8, false, false},
		{"integer past JSON safe range", 0, 1 << 53, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckGeneration(tc.current, tc.received, tc.advance)
			if (err == nil) != tc.want {
				t.Fatalf("CheckGeneration(%d, %d, %t) = %v, want accepted=%t", tc.current, tc.received, tc.advance, err, tc.want)
			}
		})
	}
}
