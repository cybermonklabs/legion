package prompts

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

type RepositoryRoleMode uint8

const (
	Overlay RepositoryRoleMode = iota
	Replace
)

var repositoryRoleModes = map[string]RepositoryRoleMode{"overlay": Overlay, "replace": Replace}

type RepositoryRole struct {
	Mode RepositoryRoleMode
	Text string
}

const frontMatterFence = "---"

func ParseRepositoryRole(file string) (RepositoryRole, error) {
	front, body, found := cutFrontMatter(file)
	switch {
	case !found:
		return RepositoryRole{Text: file}, nil
	case body == nil:
		return RepositoryRole{}, errors.New("no --- line closes the front matter")
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return RepositoryRole{}, fmt.Errorf("the front matter must be a YAML mapping: %w", err)
	}
	role := RepositoryRole{Text: strings.TrimLeft(*body, "\r\n")}
	named, held := fields["mode"]
	if !held {
		return role, nil
	}
	word, isWord := named.(string)
	mode, known := repositoryRoleModes[word]
	if !isWord || !known {
		return RepositoryRole{}, fmt.Errorf("the front matter's mode is %q (use overlay or replace)", fmt.Sprint(named))
	}
	role.Mode = mode
	return role, nil
}

const MostRoleFileBytes = 64 << 10

func ParseRepositoryRoleDefinition(name, file string) (plan.PlanRole, error) {
	if len(file) > MostRoleFileBytes {
		return plan.PlanRole{}, fmt.Errorf("the role file is %d bytes (maximum %d)", len(file), MostRoleFileBytes)
	}
	if !utf8.ValidString(file) || strings.ContainsRune(file, 0) {
		return plan.PlanRole{}, errors.New("the role file must be UTF-8 text without NUL bytes")
	}
	front, body, found := cutFrontMatter(file)
	switch {
	case !found:
		return plan.PlanRole{}, errors.New("the role file has no front matter (declare its type there)")
	case body == nil:
		return plan.PlanRole{}, errors.New("no --- line closes the front matter")
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return plan.PlanRole{}, fmt.Errorf("the front matter must be a YAML mapping: %w", err)
	}
	if _, held := fields["mode"]; held {
		return plan.PlanRole{}, errors.New("the front matter names a mode, which applies only to a file for one of Legion's roles")
	}
	named, held := fields["type"]
	if !held {
		return plan.PlanRole{}, errors.New("the front matter names no type")
	}
	word, isWord := named.(string)
	if !isWord {
		return plan.PlanRole{}, fmt.Errorf("the front matter's type is %q, which is no string", fmt.Sprint(named))
	}
	if word == "" {
		return plan.PlanRole{}, errors.New("the front matter's type is empty")
	}
	if !claim.IsRoleName(word) {
		return plan.PlanRole{}, fmt.Errorf("the front matter's type %q must match [a-z][a-z0-9-]* and have at most 32 characters", word)
	}
	role := plan.PlanRole{Name: name, Type: plan.Type(word), Prompt: strings.TrimLeft(*body, "\r\n")}
	if named, held := fields["model"]; held {
		model, isWord := named.(string)
		if !isWord {
			return plan.PlanRole{}, fmt.Errorf("the front matter's model %q must be a string", fmt.Sprint(named))
		}
		role.Model = model
	}
	if strings.TrimSpace(role.Prompt) == "" {
		return plan.PlanRole{}, errors.New("the role file needs prompt text after the front matter")
	}
	return role, nil
}

func cutFrontMatter(file string) (front string, body *string, found bool) {
	first, rest, _ := strings.Cut(file, "\n")
	if strings.TrimSuffix(first, "\r") != frontMatterFence {
		return "", nil, false
	}
	for start := 0; start < len(rest); {
		line, _, more := strings.Cut(rest[start:], "\n")
		end := start + len(line)
		if more {
			end++
		}
		if strings.TrimSuffix(line, "\r") == frontMatterFence {
			after := rest[end:]
			return rest[:start], &after, true
		}
		start = end
	}
	return "", nil, true
}
