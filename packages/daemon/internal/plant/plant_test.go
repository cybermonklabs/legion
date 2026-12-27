package plant

import "testing"

func TestBoth(t *testing.T) {
	if Name() != "plant" {
		t.Fatal(Name())
	}
}
