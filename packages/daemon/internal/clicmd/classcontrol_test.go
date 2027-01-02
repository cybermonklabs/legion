package clicmd

import (
	"strings"
	"testing"
)

func TestClassControlDaemonFragment(t *testing.T) {
	t.Parallel()
	_, err := LoadControllerConfig("/nonexistent/class-control/config.yaml", "")
	if err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("%v", err)
	}
}
