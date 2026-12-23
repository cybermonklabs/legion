// Package jjrevset constructs Jujutsu revision expressions used by the daemon.
package jjrevset

import "strings"

var stringLiteral = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// String quotes a Git ref for a Jujutsu expression or name pattern.
func String(name string) string { return `"` + stringLiteral.Replace(name) + `"` }

// Origin selects only the named branch on origin, even when a tag has the same name.
func Origin(branch string) string {
	return `remote_bookmarks(exact:` + String(branch) + `, exact:"origin")`
}

// OneOrigin selects one commit on the named origin branch or refuses the selection. Without the
// count, a missing branch would drop out of a `jj new` union unnoticed, and an origin bookmark in
// conflict would make every one of its tips a parent.
func OneOrigin(branch string) string {
	return "exactly(" + Origin(branch) + ", 1)"
}

// OneOriginShell renders OneOrigin as one POSIX shell argument.
func OneOriginShell(branch string) string {
	return "'" + strings.ReplaceAll(OneOrigin(branch), "'", `'\''`) + "'"
}
