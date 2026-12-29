package lineending

import "strings"

var lineEndings = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func ToLF(text string) string {
	if !strings.Contains(text, "\r") {
		return text
	}
	return lineEndings.Replace(text)
}
