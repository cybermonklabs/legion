package contracts

import (
	"regexp"
	"strings"
)

var commitIDForm = regexp.MustCompile(CommitIDPattern)

func ValidCommitID(id string) bool {
	return commitIDForm.MatchString(id)
}

// ZeroCommitID reports the id that GitHub sends where a branch has no commit: before the push that
// makes it and after the one that deletes it. ValidCommitID takes that id too.
func ZeroCommitID(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0") == ""
}
