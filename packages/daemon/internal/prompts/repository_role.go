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

// RepositoryRoleMode is how a repository's role file, `.legion/roles/<role>.md`, applies to
// Legion's own role text: the `mode` its YAML front matter names.
type RepositoryRoleMode uint8

const (
	// Overlay is `mode: overlay`, and the mode of a file whose front matter names no mode or that
	// has none: the launch composes Legion's whole role text, and the file after it, which applies
	// over it for that repository's work (runtime.RepositoryRolePreamble).
	Overlay RepositoryRoleMode = iota
	// Replace is `mode: replace`: the file takes the place of the role's own parts. The launch
	// keeps the parts its role shares, which hold the role's task rules, its handoff and its
	// `legion` operations: an issue role's pod guidance and shared guidance (ComposeReplaced), and
	// the controller's shared guidance and the part that says how it runs
	// (ControllerReplacedPromptPaths). The file follows them as in Overlay. The role's own notes on
	// how it works with Legion stand in its own parts, so the launch does not keep them.
	Replace
)

// repositoryRoleModes are the words a role file's `mode` may be, each with its mode.
var repositoryRoleModes = map[string]RepositoryRoleMode{"overlay": Overlay, "replace": Replace}

// RepositoryRole is a repository's role file as a launch composes it: its mode, and its text
// without its front matter, "" for no file.
type RepositoryRole struct {
	Mode RepositoryRoleMode
	Text string
}

// frontMatterFence is the line that opens a file's YAML front matter, on its first line, and the
// next line that closes it.
const frontMatterFence = "---"

// ParseRepositoryRole reads file, the text of a repository's role file, into the role a launch
// composes. A file whose first line is not `---` has no front matter, and its whole text is the
// role's, in Overlay. Front matter is the YAML mapping between that line and the next line of
// `---`, and the text after it is the role's, with the blank lines it opens with dropped: the
// model reads no front matter. The mapping's `mode` is overlay or replace, and a mapping that names
// no mode is Overlay; its other keys say nothing to Legion. A `mode` of any other value, front
// matter that no line closes, and front matter that is no YAML mapping are each refused, naming
// what is wrong, so that no launch reads a file as other than its writer meant.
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

// MostRoleFileBytes is the most bytes a role file that defines a role of its own may hold: the
// plan records the role it defines, its prompt whole, with each version of the plan, so a file is
// bounded as a document a person writes is. 64 KiB holds a role's prompt many times over.
const MostRoleFileBytes = 64 << 10

// ParseRepositoryRoleDefinition reads file, the text of a repository's role file for name, a name
// none of Legion's (plan.IsLegionName), into the role it defines, as a plan_role block defines one:
// the YAML mapping of its front matter (as ParseRepositoryRole cuts it) names the role's `type`, a
// word of the role grammar (claim.IsRoleName), and may name its `model`; the text after the front
// matter, with the blank lines it opens with dropped, is the role's prompt. The mapping's other keys
// say nothing to Legion. A type is a label: any word of that grammar is taken, as plan.Validate
// takes it of a block. Each of these is refused, naming what is wrong: a file of more than
// MostRoleFileBytes, text that is not UTF-8 or holds a NUL byte, which the store's text column
// cannot hold, no front matter, front matter no line closes or that is no mapping, a `mode` (which
// says how a file applies to one of Legion's roles, and means nothing for a role of its own), a
// type that is missing, empty, outside the role grammar or no string, a model that is no string,
// and no prompt.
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

// cutFrontMatter cuts file's front matter off its text: front is what stands between a first line
// of `---` and the next line of `---`, and body what follows that line, nil where no line closes
// it. found is false for a file whose first line is not `---`. A `\r` before a line's newline is no
// part of the line, so a file kept with Windows line ends reads the same.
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
