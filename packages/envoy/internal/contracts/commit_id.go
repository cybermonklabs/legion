package contracts

import (
	"regexp"
	"strings"
)

var commitIDPattern = regexp.MustCompile(CommitIDPattern)

func ValidCommitID(id string) bool {
	return commitIDPattern.MatchString(id)
}

func ZeroCommitID(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.Trim(id, "0") == ""
}
