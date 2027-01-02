package shimwire

import (
	"errors"
	"strings"
	"testing"
)

func TestTheImageProbeFramesRefuseTheirMalformedForms(t *testing.T) {
	request := LauncherProbeImage{ID: "p1", Args: []string{"--daemon-api-version", "7"}, Env: []string{"LEGION_IMAGE_PROBE_RUN=boot", "EMPTY="}, BudgetMs: 1000}
	if err := request.Validate(); err != nil {
		t.Fatalf("LauncherProbeImage.Validate: %v", err)
	}
	for _, tc := range []struct {
		name  string
		frame LauncherProbeImage
	}{
		{"no id", LauncherProbeImage{Args: request.Args, BudgetMs: 1000}},
		{"no arguments", LauncherProbeImage{ID: "p1", BudgetMs: 1000}},
		{"no budget", LauncherProbeImage{ID: "p1", Args: request.Args}},
		{"a variable with no value", LauncherProbeImage{ID: "p1", Args: request.Args, Env: []string{"NAME"}, BudgetMs: 1000}},
		{"a variable with no name", LauncherProbeImage{ID: "p1", Args: request.Args, Env: []string{"=value"}, BudgetMs: 1000}},
	} {
		if err := tc.frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame", tc.name, err)
		}
	}
	full := LauncherProbeImageResult{ID: "p1", Output: []byte(strings.Repeat("x", MaxProbeImageOutputBytes)), Cut: true}
	if err := full.Validate(); err != nil {
		t.Fatalf("a result of MaxProbeImageOutputBytes: Validate = %v", err)
	}
	for _, tc := range []struct {
		name  string
		frame LauncherProbeImageResult
	}{
		{"no id", LauncherProbeImageResult{Output: []byte("ok")}},
		{"output over the limit", LauncherProbeImageResult{ID: "p1", Output: []byte(strings.Repeat("x", MaxProbeImageOutputBytes+1))}},
	} {
		if err := tc.frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate = %v, want ErrMalformedFrame", tc.name, err)
		}
	}
	line, err := full.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if len(line) >= MaxFrameBytes {
		t.Fatalf("a result of MaxProbeImageOutputBytes encodes as %d bytes, over MaxFrameBytes %d", len(line), MaxFrameBytes)
	}
}
