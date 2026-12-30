//go:build testhooks

package apitest

import (
	"strings"
)

func ParagraphBody(count, width int) string {
	return strings.TrimSuffix(strings.Repeat(strings.Repeat("a", width)+"\n\n", count), "\n\n")
}
