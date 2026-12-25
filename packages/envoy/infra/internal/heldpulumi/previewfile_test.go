package heldpulumi_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/heldpulumi"
)

// previewJSON is what `pulumi preview --json` prints for steps: the config, one step for each
// operation, the diagnostics and the summary (display.PreviewDigest of pulumi's pkg/v3/display).
func previewJSON(steps string) string {
	return fmt.Sprintf(`{
    "config": {"envoy-cluster:secret": "%s"},
    "steps": [%s],
    "diagnostics": [{"message": "a note", "severity": "info"}],
    "duration": 12,
    "changeSummary": {"same": 40}
}`, inputText, steps)
}

func step(op, resource string) string {
	return fmt.Sprintf(`{"op": %q, "urn": %q, "detailedDiff": null}`, op, resource)
}

// A `pulumi preview --json` that another job ran answers of a resource what a saved plan does. Its
// output names a replace by one step, and lists no resource that stays as it is.
//
// Control: a reader that looks for the steps a saved plan holds, which this output leaves out.
func TestAPreviewFileSaysWhatAnApplyDoesToAResource(t *testing.T) {
	t.Parallel()
	pod := stackURN + "kubernetes:core/v1:Pod::" + jobName
	for _, c := range []struct {
		name, steps string
		want        heldpulumi.Change
	}{
		{"a replace", step("same", stackURN+"pulumi:pulumi:Stack::envoy-cluster-prod") + "," + step("replace", jobURN), heldpulumi.Replaced},
		{"a replace with its parts", step("create-replacement", jobURN) + "," + step("replace", jobURN) + "," + step("delete-replaced", jobURN), heldpulumi.Replaced},
		{"a create", step("create", jobURN), heldpulumi.Created},
		{"an update in place", step("update", jobURN), heldpulumi.Kept},
		{"a delete", step("delete", jobURN), heldpulumi.Absent},
		{"another type of the same name", step("replace", pod), heldpulumi.Kept},
		{"no step", "", heldpulumi.Kept},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "preview.json")
			require.NoError(t, os.WriteFile(file, []byte(previewJSON(c.steps)), 0o600))
			preview, err := heldpulumi.ReadPreview(file)
			require.NoError(t, err)
			got, err := preview.Change(jobType, jobName)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// A file that is no whole preview is refused, and no refusal prints what it holds.
//
// Control: a reader that takes an output with no summary, as a preview that stopped leaves one.
func TestAFileThatIsNoWholePreviewIsRefused(t *testing.T) {
	t.Parallel()
	_, err := heldpulumi.ReadPreview(filepath.Join(t.TempDir(), "absent.json"))
	require.ErrorIs(t, err, os.ErrNotExist)
	for name, text := range map[string]string{
		"empty":        "",
		"not JSON":     inputText,
		"cut short":    previewJSON(step("replace", jobURN))[:60],
		"no summary":   `{"config": {"a": "` + inputText + `"}, "steps": [` + step("replace", jobURN) + `]}`,
		"it failed":    `{"steps": [` + step("replace", jobURN) + `], "diagnostics": [{"message": "` + inputText + `", "severity": "error"}], "changeSummary": {"replace": 1}}`,
		"a saved plan": planJSON(t, pinned, nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "preview.json")
			require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
			_, err := heldpulumi.ReadPreview(file)
			requireNoValue(t, err)
		})
	}
	twice := filepath.Join(t.TempDir(), "preview.json")
	other := "urn:pulumi:prod::envoy-cluster::envoy:Hub$" + jobType + "::" + jobName
	require.NoError(t, os.WriteFile(twice, []byte(previewJSON(step("replace", jobURN)+","+step("create", other))), 0o600))
	preview, err := heldpulumi.ReadPreview(twice)
	require.NoError(t, err)
	_, err = preview.Change(jobType, jobName)
	require.ErrorContains(t, err, "2 resources")
}
