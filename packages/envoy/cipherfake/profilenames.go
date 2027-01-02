package cipherfake

import "strings"

// ProfileNames says of each name whether the broker can hold a profile of that name. They are names
// that a program makes of a prefix from its settings and "_STAGE", so the prefix decides each answer.
func ProfileNames() map[string]bool {
	return map[string]bool{
		"A_STAGE":                        true,
		"GITHUB_MERGE_BOT_SCRATCH_STAGE": true,
		"X9_Y2_STAGE":                    true,
		strings.Repeat("LONG_", 20) + "PREFIX_STAGE": true,

		"GITHUB__X_STAGE":        false,
		"GITHUB__STAGE":          false,
		"_GITHUB_STAGE":          false,
		"9X_STAGE":               false,
		"github_merge_bot_STAGE": false,
		"github.scratch_STAGE":   false,
		"GITHUB-X_STAGE":         false,
		"GITHUB X_STAGE":         false,
	}
}
