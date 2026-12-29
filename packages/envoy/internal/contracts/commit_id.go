package contracts

import (
	"regexp"
	"strings"
)

var commitIDPattern = regexp.MustCompile(CommitIDPattern)

// ValidCommitID reports whether id has one of the supported whole commit ID forms.
func ValidCommitID(id string) bool {
	return commitIDPattern.MatchString(id)
}

// ZeroCommitID reports whether id is the all-zero sentinel at a supported width.
func ZeroCommitID(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0") == ""
}

// NonzeroCommitID reports whether id names a whole commit and is not a zero sentinel.
func NonzeroCommitID(id string) bool {
	return ValidCommitID(id) && !ZeroCommitID(id)
}
