package tmux

import "testing"

// The PATH a launch gives its pane: the launcher directory first, then the pane's own PATH with
// the launcher directory removed (launchPath).
func TestLaunchPath(t *testing.T) {
	t.Parallel()
	const launcher = "/state/bin"
	for _, tc := range []struct {
		name string
		pane string
		want string
	}{
		{
			name: "a launcher-led pane PATH stays as it is",
			pane: launcher + ":/opt/toolchain/bin:/usr/bin",
			want: launcher + ":/opt/toolchain/bin:/usr/bin",
		},
		{
			name: "the launcher directory named again, however it is spelled, leads once and other duplicates stay",
			pane: launcher + ":/usr/bin:/opt/go/bin:" + launcher + "/:/usr/bin",
			want: launcher + ":/usr/bin:/opt/go/bin:/usr/bin",
		},
		{
			name: "the launcher directory leads even when pane PATH omits it",
			pane: "/opt/toolchain/bin:/usr/bin",
			want: launcher + ":/opt/toolchain/bin:/usr/bin",
		},
		{
			name: "a pane PATH that holds the launcher directory elsewhere",
			pane: "/opt/toolchain/bin:" + launcher,
			want: launcher + ":/opt/toolchain/bin",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launchPath(tc.pane, launcher); got != tc.want {
				t.Errorf("launchPath = %q, want %q", got, tc.want)
			}
		})
	}
}
