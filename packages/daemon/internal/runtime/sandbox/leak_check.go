package sandbox

import (
	"context"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const leakCheckPushedAnnotation = "legion.dev/leak-check-pushed-manifest-sha256"

type pushedLeakCheck struct {
	Pod            string `json:"pod"`
	ManifestSHA256 string `json:"manifestSHA256"`
}

func recordedLeakChecker(template, own map[string]string, podUID string) (string, bool) {
	if held, recorded := template[leakCheckerAnnotation]; recorded {
		return held, true
	}
	raw, ok := own[leakCheckPushedAnnotation]
	if !ok {
		return "", false
	}
	var pushed pushedLeakCheck
	if err := json.Unmarshal([]byte(raw), &pushed); err != nil || pushed.Pod == "" || pushed.Pod != podUID {
		return "", false
	}
	return pushed.ManifestSHA256, true
}

func (r *Runtime) recordLeakCheckPushed(ctx context.Context, s *sandbox, podUID, manifestSHA256 string) error {
	record, err := json.Marshal(pushedLeakCheck{Pod: podUID, ManifestSHA256: manifestSHA256})
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid":         string(s.UID),
		"annotations": map[string]string{leakCheckPushedAnnotation: string(record)},
	}})
	if err != nil {
		return err
	}
	if _, err := r.sandboxClient().Patch(ctx, s.Name, types.MergePatchType, body, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("record the leak check pushed into pod %s on sandbox %s: %w", podUID, s.Name, err)
	}
	return nil
}

func (r *Runtime) leakCheckDrift(held string, recorded bool) runtime.DriftReasons {
	if !recorded || held == r.leakCheck.ManifestSHA256 {
		return nil
	}
	now := r.leakCheck.ManifestSHA256
	if now == "" {
		now = "none"
	}
	return runtime.DriftReasons{{Kind: runtime.DriftLeakCheck, Text: "leak check manifest " + held + ", now " + now}}
}
