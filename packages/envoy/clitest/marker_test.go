package clitest

import (
	"testing"

	"github.com/sjawhar/envoy/serverentry"
)

func TestMarkerIsServerentrys(t *testing.T) {
	if markerName != serverentry.MarkerName {
		t.Errorf("the trace looks for the marker %q, and serverentry makes %q", markerName, serverentry.MarkerName)
	}
}
