package xdgstate

import "testing"

// StateHome is the XDG base directory specification's state home: XDG_STATE_HOME where it is an
// absolute path, else `.local/state` under HOME, and "" with neither. The specification takes a
// relative XDG_STATE_HOME as invalid, so it is read as unset.
func TestStateHomeIsTheXDGRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, home, want string
	}{
		{"an absolute XDG_STATE_HOME", "/var/lib/state", "/home/legion", "/var/lib/state"},
		{"no XDG_STATE_HOME", "", "/home/legion", "/home/legion/.local/state"},
		{"a relative XDG_STATE_HOME", "relative/state", "/home/legion", "/home/legion/.local/state"},
		{"a relative XDG_STATE_HOME and no HOME", "relative/state", "", ""},
		{"neither", "", "", ""},
	} {
		env := map[string]string{"XDG_STATE_HOME": tc.state, "HOME": tc.home}
		if got := StateHome(func(name string) string { return env[name] }); got != tc.want {
			t.Errorf("%s: StateHome = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestPlantedFastFailure is a planted fault for #10768's acceptance: a fast test this change
// reaches fails, so the pull request's ci-ok must fail. It never merges.
func TestPlantedFastFailure(t *testing.T) {
	t.Fatal("planted: a failing fast test that the change reaches")
}
