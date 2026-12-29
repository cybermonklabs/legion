package contracts

import (
	"regexp"
	"strings"
)

var commitIDForm = regexp.MustCompile(CommitIDPattern)

func ValidCommitID(id string) bool {
	return commitIDForm.MatchString(id)
}

// ZeroCommitID reports an all-zero id of a supported object format.
func ZeroCommitID(id string) bool {
	return strings.Trim(id, "0") == "" && ValidCommitID(id)
}
