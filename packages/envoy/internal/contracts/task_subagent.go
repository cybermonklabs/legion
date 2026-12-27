package contracts

import (
	"encoding/base64"
	"strings"
)

const TaskSubagentPrefix = "subagent~"

func TaskSubagentOwner(address string) (string, bool) {
	rest, ok := strings.CutPrefix(address, TaskSubagentPrefix)
	if !ok {
		return "", false
	}
	encoded, child, ok := strings.Cut(rest, "~")
	if !ok || len(encoded) == 0 || len(encoded) > base64.RawURLEncoding.EncodedLen(255) || len(child) == 0 || len(child) > 128 {
		return "", false
	}
	for i := range len(child) {
		c := child[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return "", false
		}
	}
	parent, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.RawURLEncoding.EncodeToString(parent) != encoded || strings.HasPrefix(string(parent), TaskSubagentPrefix) {
		return "", false
	}
	return string(parent), true
}

func TaskSubagentTopicOwner(topic string) (string, bool) {
	address, ok := strings.CutPrefix(topic, AgentTopicPrefix)
	if !ok {
		return "", false
	}
	if strings.ContainsRune(address, '.') {
		legacy, ok := LegacyTwin(topic)
		if !ok {
			return "", false
		}
		address = strings.TrimPrefix(legacy, AgentTopicPrefix)
	}
	return TaskSubagentOwner(address)
}
