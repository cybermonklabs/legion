package bustest

import (
	"encoding/json"
	"strings"
)

// NamedInfo gives answer, where it is about a stream and does not say so, the type and the name of the stream
// that subject asks for, as a server does.
func NamedInfo(subject string, answer []byte) []byte {
	_, stream, asked := strings.Cut(subject, ".STREAM.INFO.")
	var info map[string]any
	if !asked || json.Unmarshal(answer, &info) != nil || info == nil || info["type"] != nil || info["error"] != nil {
		return answer
	}
	config, _ := info["config"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	if config["name"] == nil {
		config["name"] = stream
	}
	info["type"], info["config"] = "io.nats.jetstream.api.v1.stream_info_response", config
	named, err := json.Marshal(info)
	if err != nil {
		return answer
	}
	return named
}
