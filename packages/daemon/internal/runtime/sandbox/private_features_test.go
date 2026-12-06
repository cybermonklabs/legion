package sandbox

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Placement can turn private after the daemon resolves public arms. The runtime must strip each
// unsafe arm's whole contribution, not just its overlay, without mutating the public resolution.
func TestPrivateSpecsDropSharedAndUnknownArmsAfterPublicResolution(t *testing.T) {
	t.Parallel()
	shared := runtime.Variant{Experiment: "memory", Name: "shared", ConfigFiles: []string{"/overlays/memory.yml"}}
	unknown := runtime.Variant{Experiment: "sessions", Name: "unknown", ConfigFiles: []string{"/overlays/sessions.yml"}}
	safe := runtime.Variant{Experiment: "model", Name: "safe", ConfigFiles: []string{"/overlays/model.yml"}}
	instructionsOnly := runtime.Variant{Experiment: "instructions", Name: "only"}
	// The leading arm has no instructions, so prompt paths cannot be matched by variant index.
	safeWithoutInstructions := runtime.Variant{Experiment: "layout", Name: "safe", ConfigFiles: []string{"/overlays/layout.yml"}}
	public := runtime.SpawnSpec{
		Variants: []runtime.Variant{safeWithoutInstructions, shared, unknown, safe, instructionsOnly},
		VariantPrivacy: []runtime.VariantPrivacy{
			{Experiment: "layout", Name: "safe", Safe: true},
			{Experiment: "memory", Name: "shared", InstructionsPath: "/prompts/memory.md"},
			{Experiment: "sessions", Name: "unknown", InstructionsPath: "/prompts/sessions.md"},
			{Experiment: "model", Name: "safe", Safe: true, InstructionsPath: "/prompts/model.md"},
		},
		Prompt: runtime.PromptParts{
			Addressing:        "Public controller addressing with Slack channels.",
			PrivateAddressing: "Private controller addressing.",
			VariantInstructionsPaths: []string{
				"/prompts/memory.md", "/prompts/sessions.md", "/prompts/model.md", "/prompts/only.md",
			},
		},
	}
	private := privateSpec(public)
	if private.Prompt.Addressing != "Private controller addressing." || public.Prompt.Addressing != "Public controller addressing with Slack channels." {
		t.Fatal("private placement failed to select its addressing without changing the public prompt")
	}
	if want := []runtime.Variant{safeWithoutInstructions, safe, instructionsOnly}; !reflect.DeepEqual(private.Variants, want) {
		t.Fatalf("private variants = %+v, want only safe overlay and instructions-only arms %+v", private.Variants, want)
	}
	if want := []string{"/prompts/model.md", "/prompts/only.md"}; !reflect.DeepEqual(private.Prompt.VariantInstructionsPaths, want) {
		t.Fatalf("private instructions = %q, want %q", private.Prompt.VariantInstructionsPaths, want)
	}
	if want := []runtime.Variant{safeWithoutInstructions, shared, unknown, safe, instructionsOnly}; !reflect.DeepEqual(public.Variants, want) {
		t.Fatal("private filtering changed the public variants")
	}
	if want := []string{"/prompts/memory.md", "/prompts/sessions.md", "/prompts/model.md", "/prompts/only.md"}; !reflect.DeepEqual(public.Prompt.VariantInstructionsPaths, want) {
		t.Fatal("private filtering changed the public instructions")
	}
}

func TestAPrivateSpecTreatsMissingOverlayMetadataAsUnknown(t *testing.T) {
	t.Parallel()
	public := runtime.SpawnSpec{
		Variants: []runtime.Variant{{Experiment: "unclassified", Name: "on", ConfigFiles: []string{"/overlays/unclassified.yml"}}},
		Prompt:   runtime.PromptParts{VariantInstructionsPaths: []string{"/prompts/unclassified.md"}},
	}
	private := privateSpec(public)
	if len(private.Variants) != 0 || len(private.Prompt.VariantInstructionsPaths) != 0 {
		t.Fatalf("private spec kept an unclassified overlay arm: %+v", private)
	}
	if len(public.Variants) != 1 || len(public.Prompt.VariantInstructionsPaths) != 1 {
		t.Fatal("private filtering changed the public resolution")
	}
}
