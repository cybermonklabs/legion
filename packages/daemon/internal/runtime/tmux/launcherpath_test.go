package tmux

import "testing"

// The PATH a launch gives its pane: the pane's own, with the directories the spec adds in front
// of it and the launcher directory first (launchPath). The rows are the shapes a deployment
// makes — a launch whose spec names no PATH, a reviewer's spec over an operator's own
// `runtime.tmux.pane_env` PATH, and a spec that names a directory of the daemon's PATH again in
// front, which is a directory it means to be searched first.
func TestLaunchPath(t *testing.T) {
	const launcher = "/state/bin"
	for _, tc := range []struct {
		name                     string
		spec, pane, daemon, want string
	}{
		{
			name:   "no spec PATH leaves the pane's own as it is",
			pane:   launcher + ":/opt/toolchain/bin:/usr/bin",
			daemon: launcher + ":/usr/bin",
			want:   launcher + ":/opt/toolchain/bin:/usr/bin",
		},
		{
			name:   "a reviewer's git shim over the operator's own PATH",
			spec:   "/state/review-git/bin:" + launcher + ":/opt/go/bin",
			pane:   launcher + ":/opt/toolchain/bin:/usr/bin",
			daemon: launcher + ":/opt/go/bin",
			want:   launcher + ":/state/review-git/bin:/opt/toolchain/bin:/usr/bin",
		},
		{
			name:   "a directory of the daemon's PATH the spec names again in front",
			spec:   launcher + ":/usr/bin:" + launcher + ":/opt/go/bin:/usr/bin",
			pane:   launcher + ":/opt/go/bin:/usr/bin",
			daemon: launcher + ":/opt/go/bin:/usr/bin",
			want:   launcher + ":/usr/bin:/opt/go/bin:/usr/bin",
		},
		{
			name:   "the launcher directory only the spec names leads the result",
			spec:   launcher + ":/usr/bin",
			pane:   "/usr/bin",
			daemon: "/usr/bin",
			want:   launcher + ":/usr/bin",
		},
		{
			name:   "a pane PATH that holds the launcher directory elsewhere",
			pane:   "/opt/toolchain/bin:" + launcher,
			daemon: launcher + ":/usr/bin",
			want:   launcher + ":/opt/toolchain/bin",
		},
		{
			name:   "no launcher directory anywhere",
			spec:   "/spec/bin:/usr/bin",
			pane:   "/opt/toolchain/bin:/usr/bin",
			daemon: "/usr/bin",
			want:   "/spec/bin:/opt/toolchain/bin:/usr/bin",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launchPath(tc.spec, tc.pane, tc.daemon, launcher); got != tc.want {
				t.Errorf("launchPath = %q, want %q", got, tc.want)
			}
		})
	}
}
