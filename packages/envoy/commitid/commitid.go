// Package commitid is the one rule a whole commit id is held to: 40 lowercase hex digits, a commit
// of a SHA-1 repository, or 64, a commit of a SHA-256 one, as GitHub and git write each. A
// repository has one object format, and GitHub names its commits, trees and merge bases in it, so
// every reader that takes a commit from GitHub, git or a caller takes either length and no other.
// The rule is packages/contracts' COMMIT_ID_PATTERN and COMMIT_ID_RULE_WORDS, generated into Go as
// contracts.CommitIDPattern and contracts.CommitIDRule, so the tools a client calls and every
// Dispatch route hold one rule and cannot drift. The SQL checks on the columns that store a commit
// are held to Valid by the store's check-constraint registry.
package commitid

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Words is Valid as a person reads it, the one spelling of the rule every refusal and route
// description names.
const Words = contracts.CommitIDRule

var pattern = regexp.MustCompile(contracts.CommitIDPattern)

// Valid reports whether id is a whole commit id: 40 or 64 lowercase hex digits.
func Valid(id string) bool {
	return pattern.MatchString(id)
}

// Zero reports whether id is GitHub's zero commit, the `before` of a push that created a branch and
// the `after` of one that deleted it: every digit 0, in either length.
func Zero(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0") == ""
}
