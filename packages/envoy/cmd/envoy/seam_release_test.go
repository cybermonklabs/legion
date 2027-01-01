package main

import (
	"bytes"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// testSeamVariables are the variables of envoyopstest/seam that the testhooks build reads.
var testSeamVariables = []string{"ENVOY_TEST_ANCESTRY", "ENVOY_TEST_SOCKET_TIMEOUT", "ENVOY_TEST_DETECTION", "ENVOY_TEST_LISTENER_REFUSED_DIALS"}

// The test seams are in the testhooks build alone: the release binary holds no text that starts
// ENVOY_TEST_, so it can read no seam variable. The control: the testhooks binary holds the name
// of each seam variable, so the scan sees the names it looks for.
func TestReleaseBuildNamesNoTestSeam(t *testing.T) {
	hooks, err := os.ReadFile(cmdtest.Build(t, "envoy", "testhooks"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range testSeamVariables {
		if !bytes.Contains(hooks, []byte(name)) {
			t.Errorf("control: the testhooks build holds no %s, so the scan cannot see a seam name: UNKNOWN", name)
		}
	}
	release, err := os.ReadFile(cmdtest.Build(t, "envoy"))
	if err != nil {
		t.Fatal(err)
	}
	if len(release) == 0 {
		t.Fatal("the release build is empty: UNKNOWN")
	}
	for rest, offset := release, 0; ; {
		i := bytes.Index(rest, []byte("ENVOY_TEST_"))
		if i < 0 {
			break
		}
		end := i + len("ENVOY_TEST_")
		for end < len(rest) && (rest[end] == '_' || rest[end] >= 'A' && rest[end] <= 'Z') {
			end++
		}
		t.Errorf("the release build holds %q at byte %d: a production build must read no test seam", rest[i:end], offset+i)
		offset += end
		rest = rest[end:]
	}
}
