package testenvoy

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestCheckPinnedBuildInfo(t *testing.T) {
	t.Parallel()
	const otherRevision = "another-revision"
	tests := []struct {
		name     string
		revision string
		modified string
		want     []string
	}{
		{
			name:     "another revision is refused",
			revision: otherRevision,
			modified: "false",
			want:     []string{otherRevision, PinnedRevision, "not from"},
		},
		{
			name:     "pinned clean revision is accepted",
			revision: PinnedRevision,
			modified: "false",
		},
		{
			name:     "pinned modified revision is refused",
			revision: PinnedRevision,
			modified: "true",
			want:     []string{PinnedRevision, "vcs.modified=\"true\""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			info := &debug.BuildInfo{
				Path: listenerPackage,
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: tt.revision},
					{Key: "vcs.modified", Value: tt.modified},
				},
			}
			err := checkPinnedBuildInfo("listener", info, listenerPackage)
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("clean pinned listener was refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("listener was accepted; want a refusal")
			}
			for _, text := range tt.want {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("refusal %q does not contain %q", err, text)
				}
			}
		})
	}
}
