package mcpclient

import "strings"

// MaxModelName is the longest tool name the providers take. A caller leaves a tool whose model name
// is longer out of the window and names it in its server's ServerStatus.Omitted.
const MaxModelName = 64

// ModelName is the name the model calls server's tool by: mcp__<server>__<tool>, with every
// character outside [A-Za-z0-9_-] replaced by _. It adds no suffix, so one tool has one name in
// every window, and two tools whose names meet here collide: the caller leaves out a name over
// MaxModelName characters and a name another tool already has.
func ModelName(server, tool string) string {
	return "mcp__" + modelNamePart(server) + "__" + modelNamePart(tool)
}

func modelNamePart(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, s)
}
