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

func (fixture ProjectFixture) Fill(pattern string) string {
	return strings.NewReplacer("{key}", fixture.Key, "{issue}", fixture.Issue, "{document}", fixture.Document, "{ask}", fixture.Ask,
		"{comment}", fixture.Comment, "{message}", fixture.Message, "{result}", fixture.Result).Replace(pattern)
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
