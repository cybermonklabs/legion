package catchup

import "testing"

func TestEachWitnessAttemptHasItsOwnMessageID(t *testing.T) {
	const connection = "0123456789abcdef0123456789abcdef"
	rows := []struct {
		identity string
		pass     uint64
		conn     string
		attempt  uint64
	}{
		{"control-first", 0, connection, 1},
		{"control-first", 41, connection, 1},
		{"control-first", 41, connection, 2},
		{"control-restored", 41, connection, 1},
		{"control-first", 41, "1123456789abcdef0123456789abcdef", 1},
		{"control-first", 42, connection, 1},
		{"control-first", 42, connection, 2},
	}
	seen := map[string]bool{}
	for _, row := range rows {
		got := string(witnessMessageID(row.identity, row.pass, row.conn, row.attempt))
		if got == "" || seen[got] {
			t.Fatalf("witness %+v reuses the publication id %q", row, got)
		}
		seen[got] = true
		if again := witnessMessageID(row.identity, row.pass, row.conn, row.attempt); string(again) != got {
			t.Fatalf("one witness attempt changes its publication id from %q to %q", got, again)
		}
	}
}
