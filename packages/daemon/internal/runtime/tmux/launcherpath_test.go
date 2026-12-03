package tmux

import "testing"

// The PATH a launch gives its pane: the launcher directory first, then any directories the spec
// adds, then the pane's own PATH with the launcher directory removed (launchPath).
func TestLaunchPath(t *testing.T) {
	const launcher = "/state/bin"
	for _, tc := range []struct {
		name     string
		specDirs []string
		pane     string
		want     string
	}{
		{
			name: "no added directories leaves a launcher-led pane PATH as it is",
			pane: launcher + ":/opt/toolchain/bin:/usr/bin",
			want: launcher + ":/opt/toolchain/bin:/usr/bin",
		},
		{
			name:     "a reviewer's git shim over the operator's own PATH",
			specDirs: []string{"/state/review-git/bin"},
			pane:     launcher + ":/opt/toolchain/bin:/usr/bin",
			want:     launcher + ":/state/review-git/bin:/opt/toolchain/bin:/usr/bin",
		},
		{
			name:     "a directory of the pane's PATH the spec adds again in front",
			specDirs: []string{launcher, "/usr/bin"},
			pane:     launcher + ":/opt/go/bin:/usr/bin",
			want:     launcher + ":/usr/bin:/opt/go/bin:/usr/bin",
		},
		{
			name:     "the launcher directory leads even when pane PATH omits it",
			specDirs: []string{"/spec/bin"},
			pane:     "/opt/toolchain/bin:/usr/bin",
			want:     launcher + ":/spec/bin:/opt/toolchain/bin:/usr/bin",
		},
		{
			name: "a pane PATH that holds the launcher directory elsewhere",
			pane: "/opt/toolchain/bin:" + launcher,
			want: launcher + ":/opt/toolchain/bin",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launchPath(tc.specDirs, tc.pane, launcher); got != tc.want {
				t.Errorf("launchPath = %q, want %q", got, tc.want)
			}
		})
	}
}
