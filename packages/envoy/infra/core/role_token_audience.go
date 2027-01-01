package core

import (
	"strings"
	"unicode/utf8"
)

// CheckAWSRoleTokenAudience counts runes in the audience as sent to AWS Security Token Service, including any surrounding space.
func CheckAWSRoleTokenAudience(field, audience string) error {
	if strings.TrimSpace(audience) == "" || utf8.RuneCountInString(audience) > 1000 {
		return InputErrorf(field, "%s requires a nonempty value of at most 1000 characters", field)
	}
	return nil
}
