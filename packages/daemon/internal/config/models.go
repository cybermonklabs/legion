package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// readModels is `models`: the models the file lists, in the file's order, which open the models a
// role of an owner's plan may name (ListedModels). A value that is not a list is refused naming the
// key and the value: a scalar quoted, a mapping or an alias by its kind, and a null as null, since
// `models:`, `models: ~` and `models: null` each write the key, and only a file without the key
// lists no models of its own. An entry that is not a string, an empty entry, an entry holding white
// space, an entry a launch cannot pass as the one argument after `--model` (modelArgument, the rule
// `roles.<name>.model` takes) and a model named twice are each refused naming the key and the
// entry: a model's name is the one word a launch passes to its harness, so a list that names one
// twice, or a name that is two words or reads as an option, is an operator's mistake rather than a
// model. An empty list lists none (nil). None of them is taken with a warning first: the release
// before refuses the key `models` itself, so no file an earlier release took holds one, and a load
// that left a bad entry out would list fewer models, so the boot would stop each task whose plan
// role names one (workflow's stopLostRoles).
func readModels(value *yaml.Node, key string) ([]string, error) {
	if value.Kind != yaml.SequenceNode {
		got := "a mapping"
		switch {
		case value.Tag == "!!null":
			got = "null"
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
			return nil, fmt.Errorf("%s[%d] is %q, which holds white space: a model's name is one word", key, index, model)
		case !modelArgument(model):
			return nil, fmt.Errorf("%s[%d] is %q, which a launch cannot pass as the one argument after --model: a model's name does not begin with %q and holds no control or format character", key, index, model, "-")
		case slices.Contains(models, model):
			return nil, fmt.Errorf("%s names %s twice", key, model)
		}
		models = append(models, model)
	}
	return models, nil
}

// ListedModels are the models a role of an owner's plan may name: `models`, then the model of
// each role of `roles` that `models` does not name yet, in the file's order. A deployment that set
// a role's model before it listed models so lists that model, and a plan that names it is taken.
// nil for a file that lists none and whose roles name none.
func (c Config) ListedModels() []string {
	listed := slices.Clone(c.Models)
	for _, role := range c.Roles {
		if role.Model != "" && !slices.Contains(listed, role.Model) {
			listed = append(listed, role.Model)
		}
	}
	return listed
}
