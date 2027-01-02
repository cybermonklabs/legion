package importer

import "testing"

func TestAnswer(t *testing.T) {
	if got := answer(); got != 42 {
		t.Fatalf("the answer through two packages changed: got %d", got)
	}
}
