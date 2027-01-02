package claude

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/agenthost/abi"
)

var bareValue = regexp.MustCompile(`^[A-Za-z0-9._:~-]+$`)

func quoted(value string) string {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return strings.TrimSuffix(text.String(), "\n")
}

func card(m abi.Message) string {
	id := m.ID
	if !bareValue.MatchString(id) {
		id = quoted(id)
	}
	lines := []string{"envoy:", "  from: " + quoted(m.From), "  at: " + quoted(m.At), "  id: " + id}
	if m.Topic != "" {
		lines = append(lines, "  topic: "+quoted(m.Topic))
	}
	lines = append(lines, "  message: "+quoted(m.Text))
	return strings.Join(lines, "\n")
}
