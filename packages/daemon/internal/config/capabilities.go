package config

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
)

type Capabilities struct {
	Decided map[capabilities.Name]string
}

func readCapabilities(value *yaml.Node, key string) (*Capabilities, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, "capabilities")
	if err != nil {
		return nil, err
	}
	block := &Capabilities{}
	decided, decidedKey := fields["decided"], key+".decided"
	if decided == nil {
		return block, nil
	}
	if decided.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of capability to reason", decidedKey)
	}
	names := capabilities.Decidable()
	for i := 0; i+1 < len(decided.Content); i += 2 {
		name, reason := capabilities.Name(decided.Content[i].Value), decided.Content[i+1]
		field := decidedKey + "." + string(name)
		if !slices.Contains(names, name) {
			if !keyShape(string(name)) {
				return nil, fmt.Errorf("%s: a decision may name %s", unknownKeyAt(decided.Content[i], decidedKey), orList(names))
			}
			return nil, fmt.Errorf("unknown key %s: a decision may name %s", field, orList(names))
		}
		if _, twice := block.Decided[name]; twice {
			return nil, fmt.Errorf("%s names %s twice", decidedKey, name)
		}
		read, err := readNonEmptyString(reason, field)
		if err != nil {
			return nil, err
		}
		if read == nil {
			return nil, fmt.Errorf("%s must not be empty", field)
		}
		if block.Decided == nil {
			block.Decided = map[capabilities.Name]string{}
		}
		block.Decided[name] = *read
	}
	return block, nil
}

func orList(names []capabilities.Name) string {
	words := make([]string, len(names))
	for i, name := range names {
		words[i] = string(name)
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}
