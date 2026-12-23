// Package lineending normalizes line endings without loading the Dispatch body parser.
package lineending

import "strings"

var lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// ToLF replaces each CRLF pair and each lone carriage return with a line feed.
func ToLF(text string) string {
	if !strings.Contains(text, "\r") {
		return text
	}
	return lineEndings.Replace(text)
}
