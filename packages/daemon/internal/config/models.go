package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// readModels reads the ordered, unique model names. No key and an empty list both list none.
// Invalid input refuses the load instead of dropping a model a running plan may need.
// A refusal quotes a value only when it contains no token-shaped run. Otherwise it names the
// scalar's kind or the entry's index, including both indices of a duplicate.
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

// modelEntryNamed names an invalid entry without printing a token-shaped run.
func modelEntryNamed(key string, index int, model string) string {
	if tokenShaped(model) {
		return fmt.Sprintf("%s[%d] is a name that holds a token's run", key, index)
	}
	return fmt.Sprintf("%s[%d] is %q", key, index, model)
}

// modelArgument reports whether model may stand as one argument of the agent's command line, as a
// launch passes it after `--model`: it does not begin with "-", which the command would read as an
// option of its own (`--resume=…`), and holds no white space, no control character, NUL among them,
// and no format character, such as U+202E, which turns the text after it around where the model is
// printed (unicode.IsSpace, unicode.IsControl, unicode.Cf). An entry of `models` that is not is
// refused by its key and index, its value quoted only where it holds no token-shaped run
// (modelEntryNamed, readModels); the reader takes every other word there, a token among them.
func modelArgument(model string) bool {
	return !strings.HasPrefix(model, "-") && !strings.ContainsFunc(model, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

// ListedModels are the models a role of an owner's plan may name: `models`, in the file's order,
// as a list of its own; nil for a file that lists none.
func (c Config) ListedModels() []string {
	return slices.Clone(c.Models)
}

// ModelsShown is ListedModels as settings, `legion config check`, plan refusals and task-stop
// reasons may print it: each model as written, or, where it holds a token's run
// (redact.TokenShaped), `models entry <n>`, counted from 1, instead. Only the printing narrows,
// never the list a plan is judged by.
func (c Config) ModelsShown() []string {
	models := c.ListedModels()
	for i, model := range models {
		if redact.TokenShaped(model) {
			models[i] = fmt.Sprintf("models entry %d", i+1)
		}
	}
	return models
}
