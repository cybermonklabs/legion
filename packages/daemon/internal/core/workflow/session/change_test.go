package session

import "testing"

func TestChangeOfLaunch(t *testing.T) {
	t.Parallel()
	omp := Launch{Backend: "omp", Role: "implementer"}
	claude := Launch{Backend: "claude", Role: "implementer"}
	for _, tc := range []struct {
		name           string
		recorded, next Launch
		wrongClaudeDir bool
		want           Change
	}{
		{"Oh My Pi to Claude Code", omp, claude, false, BackendChanged},
		{"Claude Code to Oh My Pi", claude, omp, false, BackendChanged},
		{"another Claude Code role", claude, Launch{Backend: "claude", Role: "tester"}, false, ClaudeRoleChanged},
		{"another Oh My Pi role", omp, Launch{Backend: "omp", Role: "tester"}, false, ""},
		{"transcript outside the Claude Code directory", Launch{}, claude, true, ClaudeRoleChanged},
		{"unknown recorded backend or role", Launch{}, claude, false, ""},
		{"unchanged Claude Code role", claude, claude, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangeOfLaunch(tc.recorded, tc.next, tc.wrongClaudeDir); got != tc.want {
				t.Errorf("session change = %q, want %q", got, tc.want)
			}
		})
	}
}
