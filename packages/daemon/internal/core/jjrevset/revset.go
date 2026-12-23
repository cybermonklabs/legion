package jjrevset

import "strings"

var stringLiteral = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func Origin(branch string) string {
	return `remote_bookmarks(exact:"` + stringLiteral.Replace(branch) + `", exact:"origin")`
}

func OneOrigin(branch string) string {
	return "exactly(" + Origin(branch) + ", 1)"
}

func OneOriginShell(branch string) string {
	return "'" + strings.ReplaceAll(OneOrigin(branch), "'", `'\''`) + "'"
}
