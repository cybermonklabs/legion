package intake

import "strings"

const droppedDuplicateLine = "an intake fact was delivered again and dropped as already applied"

func logValue(line, key string) string {
	_, after, found := strings.Cut(line, " "+key+"=")
	if !found {
		return ""
	}
	value, _, _ := strings.Cut(after, " ")
	return value
}
