package session

import "testing"

func TestChangeOfLaunch(t *testing.T) {
	t.Parallel()
	omp := Launch{Backend: "omp", Role: "implementer"}
	claude := Launch{Backend: "claude", Role: "implementer"}
	for _, tc := range []struct {
		name              string
		recorded, next    Launch
		keepsSystemPrompt bool
		want              Change
	}{
		{"Oh My Pi to Claude Code", omp, claude, true, BackendChanged},
		{"Claude Code to Oh My Pi", claude, omp, false, BackendChanged},
		{"another Claude Code role", claude, Launch{Backend: "claude", Role: "tester"}, true, ClaudeRoleChanged},
		{"another Oh My Pi role", omp, Launch{Backend: "omp", Role: "tester"}, false, ""},
		{"unknown recorded backend or role", Launch{}, claude, true, ""},
		{"unchanged Claude Code role", claude, claude, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangeOfLaunch(tc.recorded, tc.next, tc.keepsSystemPrompt); got != tc.want {
				t.Errorf("session change = %q, want %q", got, tc.want)
			}
		})
	}
}
