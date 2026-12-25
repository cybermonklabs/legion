package heldpulumi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/urn"

	"github.com/sjawhar/envoy/internal/redact"
)

// PreviewFile is the output of a `pulumi preview --json` that another job ran. It names no commit.
type PreviewFile struct {
	steps []previewStep
}

type previewStep struct {
	Op  apitype.OpType `json:"op"`
	URN urn.URN        `json:"urn"`
}

// ReadPreview reads file, and refuses one that holds no whole preview: a preview that ended early
// prints no summary, and one that failed prints an error among its diagnostics. No refusal prints
// what the file holds.
func ReadPreview(file string) (*PreviewFile, error) {
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, redact.File(err)
	}
	var printed struct {
		Steps       []previewStep `json:"steps"`
		Diagnostics []struct {
			Severity string `json:"severity"`
		} `json:"diagnostics"`
		ChangeSummary map[string]int `json:"changeSummary"`
	}
	if json.Unmarshal(text, &printed) != nil {
		return nil, errors.New("it is not the output of `pulumi preview --json` (not echoed)")
	}
	if printed.ChangeSummary == nil {
		return nil, errors.New("it holds no summary of changes, so it is no whole preview")
	}
	for _, diagnostic := range printed.Diagnostics {
		if diagnostic.Severity == "error" {
			return nil, errors.New("the preview it holds failed")
		}
	}
	return &PreviewFile{steps: printed.Steps}, nil
}

// Change answers as Plan.Change does, but for a resource the preview lists no step of, which is Kept
// whether or not the stack holds it: the output leaves out what stays as it is.
func (p *PreviewFile) Change(typ, name string) (Change, error) {
	steps := map[urn.URN][]apitype.OpType{}
	for _, step := range p.steps {
		if step.URN.IsValid() && string(step.URN.Type()) == typ && step.URN.Name() == name {
			steps[step.URN] = append(steps[step.URN], step.Op)
		}
	}
	if len(steps) > 1 {
		return "", fmt.Errorf("the preview holds %d resources of type %s named %s", len(steps), typ, name)
	}
	for _, ops := range steps {
		// Of a replace's steps the output lists this one, unless its --show-replacement-steps was set.
		if slices.Contains(ops, apitype.OpReplace) {
			return Replaced, nil
		}
		change, known := changeOf(ops)
		if !known {
			return "", fmt.Errorf("the preview's steps for the %s named %s are %q, which say neither what stays nor what goes", typ, name, ops)
		}
		return change, nil
	}
	return Kept, nil
}
