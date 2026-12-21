// Package jjrevset constructs Jujutsu revision expressions used by the daemon.
package jjrevset

import "strings"

var stringLiteral = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// Origin selects only the named branch on origin, even when a tag has the same name.
func Origin(branch string) string {
	return `remote_bookmarks(exact:"` + stringLiteral.Replace(branch) + `", exact:"origin")`
}

// OriginShell renders Origin as one POSIX shell argument.
func OriginShell(branch string) string {
	return "'" + strings.ReplaceAll(Origin(branch), "'", `'\''`) + "'"
}
