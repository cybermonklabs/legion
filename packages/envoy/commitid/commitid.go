// Package commitid is the one rule a whole commit id is held to: 40 lowercase hex digits, a commit
// of a SHA-1 repository, or 64, a commit of a SHA-256 one, as GitHub and git write each. A
// repository has one object format, and GitHub names its commits, trees and merge bases in it, so
// every reader that takes a commit from GitHub, git or a caller takes either length and no other.
// The SQL checks on the columns that store a commit spell the same rule (Pattern).
package commitid

import "strings"

// Pattern is Valid as a regular expression, the form a Postgres check, a JavaScript test and a Go
// regexp each read alike.
const Pattern = `^([0-9a-f]{40}|[0-9a-f]{64})$`

const lowerHex = "0123456789abcdef"

// Valid reports whether id is a whole commit id: 40 or 64 lowercase hex digits.
func Valid(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, lowerHex) == ""
}

// Zero reports whether id is GitHub's zero commit, the `before` of a push that created a branch and
// the `after` of one that deleted it: every digit 0, in either length.
func Zero(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0") == ""
}
