//go:build e2e

package plant

import "testing"

func TestOnlyWithTheTag(t *testing.T) {
	if Name() != "plant" {
		t.Fatal(Name())
	}
}
