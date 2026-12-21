package fixture

import "testing"

func TestAnswer(t *testing.T) {
	if got := answer(); got != 42 {
		t.Fatalf("the fixture answer changed: got %d", got)
	}
}
