package sandbox

import (
	"io"
	"log/slog"
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestImageJudgeKeepsMissingOverlayClassificationsUnknown(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}
	for _, tc := range []struct {
		name, report string
		arms         bool
		want         map[string]bool
	}{
		{"public without overlays retains old image behavior", "", false, nil},
		{"private without public arm mounts", "", false, nil},
		{"old public image leaves arm unknown", "", true, nil},
		{"partial report leaves other files unknown", bootprobe.OverlaySharedStoreLine(map[string]bool{"/shared": true}), true, map[string]bool{"/shared": true}},
		{"unknown verdict invalidates whole report", `probe-image: overlay-shared-store={"/shared":true,"/safe":null}`, true, nil},
		{"malformed report", `probe-image: overlay-shared-store={`, true, nil},
		{"explicit safe and shared", bootprobe.OverlaySharedStoreLine(map[string]bool{"/shared": true, "/safe": false}), true, map[string]bool{"/shared": true, "/safe": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Runtime{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if tc.arms {
				r.experimentVariants = []runtime.Variant{{Experiment: "stores", Name: "on", ConfigFiles: []string{"/shared", "/safe"}}}
			}
			outcome := r.judge("probe", "sha256:test", pod, tc.report+"\n"+okLine(3), nil, 3)
			if !outcome.Passed || outcome.Refusal != nil {
				t.Fatalf("classification changed public probe behavior: %+v", outcome)
			}
			if !maps.Equal(outcome.Report.OverlaySharedStore, tc.want) || (tc.want == nil && outcome.Report.OverlaySharedStore != nil) {
				t.Fatalf("typed report = %v, want %v", outcome.Report.OverlaySharedStore, tc.want)
			}
		})
	}
}
