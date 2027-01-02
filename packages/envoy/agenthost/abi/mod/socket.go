package mod

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
)

// SocketPath uses the same pathname as the import-free Claude Code mod.
func SocketPath(sessionID string, getenv func(string) string) (string, error) {
	if sessionID == "" || sessionID == "." || sessionID == ".." || strings.ContainsAny(sessionID, "/\\\x00") {
		quoted, _ := json.Marshal(sessionID)
		return "", fmt.Errorf("%s is not a plain path segment, so it names no socket of its own", quoted)
	}
	file := "/" + PluginName + "/ce-" + hashedSessionID(sessionID) + ".sock"
	var passedOver []string
	for _, base := range socketBases(getenv) {
		path := base + file
		if len(path) <= SocketPathMaxBytes {
			return path, nil
		}
		passedOver = append(passedOver, path)
	}
	if len(passedOver) == 0 {
		return "", errors.New("none of XDG_RUNTIME_DIR, CLAUDE_CONFIG_DIR and HOME names an absolute directory only this user can create in, and a session's socket never goes in a base other users share")
	}
	return "", fmt.Errorf("every private base makes a socket path longer than %d bytes (%s); name a shorter directory only this user can write in XDG_RUNTIME_DIR", SocketPathMaxBytes, strings.Join(passedOver, ", "))
}

func socketBases(getenv func(string) string) []string {
	var bases []string
	for _, variable := range []string{"XDG_RUNTIME_DIR", "CLAUDE_CONFIG_DIR"} {
		if base := getenv(variable); strings.HasPrefix(base, "/") {
			bases = append(bases, strings.TrimRight(base, "/"))
		}
	}
	if home := getenv("HOME"); strings.HasPrefix(home, "/") {
		base := strings.TrimRight(home, "/") + "/.claude"
		if !slices.Contains(bases, base) {
			bases = append(bases, base)
		}
	}
	return bases
}

func hashedSessionID(value string) string {
	const prime = uint32(0x01000193)
	first, second := uint32(0x811c9dc5), uint32(0xcbf29ce4)
	for _, unit := range utf16.Encode([]rune(value)) {
		first = (first ^ uint32(unit)) * prime
		second = (second ^ uint32(unit)) * prime
	}
	return fmt.Sprintf("%08x%08x", first, second)
}
