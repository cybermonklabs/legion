package shimwire

import "strings"

// RestoreSavedWorkEnv is set to "1" on the launch of a role whose issue a move to backlog saved and
// a todo brought back at the same generation: the role's shim then puts each working copy back on
// its saved work (workspace.RestoreSaved) before the agent starts, and the role's `legion
// working-copy` puts back a task's copy the shim did not reach.
const RestoreSavedWorkEnv = "LEGION_RESTORE_SAVED_WORK"

// EnvValue is name's value in env, the last entry naming it, as it does for a process started with
// env; "" where none does. An entry names name only by its whole `NAME=` prefix.
func EnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}

// WithoutEnv is env with every entry naming any of names dropped, by its whole `NAME=` prefix, and
// every other entry kept in its order. Giving a name a value cannot take it away: a process that
// must be told nothing of a name has to find it unset, as a role that read an empty DSN would take
// it for a server at libpq's defaults rather than for none.
func WithoutEnv(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
entries:
	for _, entry := range env {
		for _, name := range names {
			if strings.HasPrefix(entry, name+"=") {
				continue entries
			}
		}
		out = append(out, entry)
	}
	return out
}
