// Package jjrevset constructs Jujutsu revision expressions used by the daemon.
package jjrevset

import "strings"

var stringLiteral = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// Origin selects only the named branch on origin, even when a tag has the same name.
func Origin(branch string) string {
	return `remote_bookmarks(exact:"` + stringLiteral.Replace(branch) + `", exact:"origin")`
}

// OneOrigin selects one commit on the named origin branch or refuses the selection.
func OneOrigin(branch string) string {
	return "exactly(" + Origin(branch) + ", 1)"
}

// OneOriginShell renders OneOrigin as one POSIX shell argument.
func OneOriginShell(branch string) string {
	return "'" + strings.ReplaceAll(OneOrigin(branch), "'", `'\''`) + "'"
}
