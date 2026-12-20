package roles

import (
	"os"
	"testing"
)

// CONTROL (INFRA-6469): a temporary directory placed by hand, which testtmp's check must name.
func TestPlantedPlacement(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "planted")
	if err != nil {
		t.Fatal(err)
	}
	_ = dir
}
