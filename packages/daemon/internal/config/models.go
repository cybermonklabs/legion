package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

func readModels(value *yaml.Node, key string) ([]string, error) {
	if value.Kind != yaml.SequenceNode {
		got := "a mapping"
		switch {
		case value.Tag == "!!null":
			got = "null"
		case value.Kind == yaml.ScalarNode && tokenShaped(value.Value):
			got = "a scalar that holds a token's run"
		case value.Kind == yaml.ScalarNode:
			got = strconv.Quote(value.Value)
		case value.Kind == yaml.AliasNode:
			got = "an alias"
		}
		return nil, fmt.Errorf("%s must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got %s", key, got)
	}
	if len(value.Content) == 0 {
		return nil, nil
	}
	models := make([]string, 0, len(value.Content))
	for index, entry := range value.Content {
		var model string
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" || entry.Decode(&model) != nil {
			return nil, fmt.Errorf("%s[%d] must be a model's name", key, index)
		}
		switch {
		case model == "":
			return nil, fmt.Errorf("%s[%d] is empty", key, index)
		case strings.ContainsFunc(model, unicode.IsSpace):
			return nil, fmt.Errorf("%s, which holds white space: a model's name is one word", modelEntryNamed(key, index, model))
		case !modelArgument(model):
			return nil, fmt.Errorf("%s, which a launch cannot pass as the one argument after --model: a model's name does not begin with %q and holds no control or format character",
				modelEntryNamed(key, index, model), "-")
		}
		if first := slices.Index(models, model); first >= 0 {
			if tokenShaped(model) {
				return nil, fmt.Errorf("%s[%d] names the model %s[%d] names", key, index, key, first)
			}
			return nil, fmt.Errorf("%s names %s twice", key, model)
		}
		models = append(models, model)
	}
	return models, nil
}

func modelEntryNamed(key string, index int, model string) string {
	if tokenShaped(model) {
		return fmt.Sprintf("%s[%d] is a name that holds a token's run", key, index)
	}
	return fmt.Sprintf("%s[%d] is %q", key, index, model)
}

func modelArgument(model string) bool {
	return !strings.HasPrefix(model, "-") && !strings.ContainsFunc(model, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

func (c Config) ListedModels() []string {
	return slices.Clone(c.Models)
}

func (c Config) ModelsShown() []string {
	models := c.ListedModels()
	for i, model := range models {
		if redact.TokenShaped(model) {
			models[i] = fmt.Sprintf("models entry %d", i+1)
		}
	}
	return models
}
