package prompts

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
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
		return RepositoryRole{}, errors.New("its front matter opens with a line of --- that no later line of --- closes")
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return RepositoryRole{}, fmt.Errorf("its front matter is no YAML mapping: %w", err)
	}
	role := RepositoryRole{Text: strings.TrimLeft(*body, "\r\n")}
	named, held := fields["mode"]
	if !held {
		return role, nil
	}
	word, isWord := named.(string)
	mode, known := repositoryRoleModes[word]
	if !isWord || !known {
		return RepositoryRole{}, fmt.Errorf("its front matter's mode is %q, and a role file's mode is overlay or replace", fmt.Sprint(named))
	}
	role.Mode = mode
	return role, nil
}

const MostRoleFileBytes = 64 << 10

func ParseRepositoryRoleDefinition(name, file string) (plan.PlanRole, error) {
	if len(file) > MostRoleFileBytes {
		return plan.PlanRole{}, fmt.Errorf("it is %d bytes, more than the %d a role file may hold", len(file), MostRoleFileBytes)
	}
	if !utf8.ValidString(file) || strings.ContainsRune(file, 0) {
		return plan.PlanRole{}, errors.New("it is not UTF-8 text with no NUL byte")
	}
	front, body, found := cutFrontMatter(file)
	switch {
	case !found:
		return plan.PlanRole{}, errors.New("it has no front matter, and a file that defines a role of its own names the role's type in its front matter")
	case body == nil:
		return plan.PlanRole{}, errors.New("its front matter opens with a line of --- that no later line of --- closes")
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(front), &fields); err != nil {
		return plan.PlanRole{}, fmt.Errorf("its front matter is no YAML mapping: %w", err)
	}
	if _, held := fields["mode"]; held {
		return plan.PlanRole{}, errors.New("its front matter names a mode, which says how a file applies to one of Legion's roles; a file that defines a role of its own names none")
	}
	named, held := fields["type"]
	if !held {
		return plan.PlanRole{}, errors.New("its front matter names no type, and a role of its own has a type")
	}
	word, isWord := named.(string)
	if !isWord {
		return plan.PlanRole{}, fmt.Errorf("its front matter's type is %q, which is no string", fmt.Sprint(named))
	}
	if word == "" {
		return plan.PlanRole{}, errors.New("its front matter's type is empty, and a role of its own has a type")
	}
	if !claim.IsRoleName(word) {
		return plan.PlanRole{}, fmt.Errorf("its front matter's type is %q, which is not of the form [a-z][a-z0-9-]* with at most 32 characters", word)
	}
	role := plan.PlanRole{Name: name, Type: plan.Type(word), Prompt: strings.TrimLeft(*body, "\r\n")}
	if named, held := fields["model"]; held {
		model, isWord := named.(string)
		if !isWord {
			return plan.PlanRole{}, fmt.Errorf("its front matter's model is %q, and a model is a word", fmt.Sprint(named))
		}
		role.Model = model
	}
	if strings.TrimSpace(role.Prompt) == "" {
		return plan.PlanRole{}, errors.New("it holds no prompt after its front matter, and the text of a file that defines a role of its own is the role's prompt")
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
