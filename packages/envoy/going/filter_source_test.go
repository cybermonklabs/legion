package going

import "testing"

func TestFilterUsesTheEnginesResourceBoundaries(t *testing.T) {
	for _, row := range []struct {
		input, literal string
		drops          int
	}{
		{"Read [x](a(b)c) now.", "Read x now.", 1},
		{`Read <b title=">">x</b> now.`, "Read x now.", 2},
		{`Read \[x](/not-a-link) now.`, `Read \[x](/not-a-link) now.`, 0},
	} {
		for _, size := range []int{1, 4, 1000} {
			emitted := drive(t, nil, pieces(row.input, size)...)
			if got := literalAnswer(t, emitted.text()); got != row.literal {
				t.Errorf("%q size%d: %q, want %q", row.input, size, got, row.literal)
			}
			plainText(t, emitted.text())
			if got := emitted.dropped(t); got != row.drops {
				t.Errorf("%q size%d: drops%d, want%d", row.input, size, got, row.drops)
			}
		}
	}
}
