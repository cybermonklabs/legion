package messagekit

import (
	"strings"
)

func DispatchPostKind(eventType string) string {
	switch prefix, _, _ := strings.Cut(eventType, "."); prefix {
	case "ask":
		return prefix
	case "comment", "message", "suggestion":
		return "comment"
	}
	return ""
}
