package prompts

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// RepositoryRoleMode is how a repository's role file, `.legion/roles/<role>.md`, applies to
// Legion's own role text: the `mode` its YAML front matter names.
type RepositoryRoleMode uint8

const (
	// Overlay is `mode: overlay`, and the mode of a file whose front matter names no mode or that
	// has none: the launch composes Legion's whole role text, and the file after it, which applies
	// over it for that repository's work (runtime.RepositoryRolePreamble).
	Overlay RepositoryRoleMode = iota
	// Replace is `mode: replace`: the file takes the place of Legion's own role text. Of that
	// text the launch keeps only what tells the role how it works with Legion, its task, its
	// handoff and its `legion` operations: the `Working with Legion` section of its composition
	// (WorkingWithLegion, ControllerWorkingWithLegion), which the file follows as in Overlay.
	Replace
)

// repositoryRoleModes are the words a role file's `mode` may be, each with its mode.
var repositoryRoleModes = map[string]RepositoryRoleMode{"overlay": Overlay, "replace": Replace}

// RepositoryRole is a repository's role file as a launch composes it: its mode, and its text
// without its front matter, "" for no file.
type RepositoryRole struct {
	Mode  RepositoryRoleMode
	Text  string
	Type  string
	Model string
}

// frontMatterFence is the line that opens a file's YAML front matter, on its first line, and the
// next line that closes it.
const frontMatterFence = "---"

// ParseRepositoryRole reads file, the text of a repository's role file, into the role a launch
// composes. A file whose first line is not `---` has no front matter, and its whole text is the
// role's, in Overlay. Front matter is the YAML mapping between that line and the next line of
// `---`, and the text after it is the role's, with the blank lines it opens with dropped: the
// model reads no front matter. The mapping's `mode` is overlay or replace, and a mapping that names
// no mode is Overlay; `type` and `model` name the role's launch defaults. A `mode` of any other value, front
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
	for _, field := range [...]struct {
		name string
		dest *string
	}{{"type", &role.Type}, {"model", &role.Model}} {
		if raw, found := fields[field.name]; found {
			word, ok := raw.(string)
			if !ok || strings.TrimSpace(word) == "" {
				return RepositoryRole{}, fmt.Errorf("its front matter's %s must be a nonempty string", field.name)
			}
			*field.dest = word
		}
	}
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
