package intake

import (
	"strings"
)

// droppedDuplicateLine is the line logDuplicate writes for a fact ApplyFact answers
// Result{Duplicate: true} for, which the rows below are here for.
const droppedDuplicateLine = "an intake fact was delivered again and dropped as already applied"

// logValue is what a slog text line holds for key: what follows " key=" up to the next space, or
// "" when the line carries no such key. Call it only for a value slog writes unquoted: slog quotes
// a value that holds a space, and this reads such a value only as far as that space.
func logValue(line, key string) string {
	_, after, found := strings.Cut(line, " "+key+"=")
	if !found {
		return ""
	}
	value, _, _ := strings.Cut(after, " ")
	return value
}
