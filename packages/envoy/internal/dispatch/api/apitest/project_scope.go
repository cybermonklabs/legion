//go:build testhooks

package apitest

import (
	"strings"
)

type ProjectFixture struct {
	Key      string
	Issue    string
	Document string
	Ask      string
	Comment  string
	Message  string
	Result   string
}

func HyphenatedEveryFour(id string) string {
	digits := strings.ReplaceAll(id, "-", "")
	var spelled strings.Builder
	for group := 0; group*4 < len(digits); group++ {
		if group > 0 {
			spelled.WriteByte('-')
		}
		spelled.WriteString(digits[group*4 : min(group*4+4, len(digits))])
	}
	return spelled.String()
}
