package prompts

import (
	"bytes"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type roleVariant uint8

const (
	workerRole roleVariant = iota
	rootArchitect
	subOwnerRole
	terminalController
	headlessController
	// configuredStep keeps the phase worker's Legion protocol after a configured job prompt.
	configuredStep
)

type rolePromptKey struct {
	role    claim.Role
	variant roleVariant
}

var roleSections = [...]string{"Principles", "Workflow", "Working with Legion"}

func (c *Composer) assemblePrompts(source map[string][]byte) error {
	c.assembled = make(map[rolePromptKey]string, 2*len(compositions)+len(subOwnerRoles)+2)
	write := func(role claim.Role, variant roleVariant, body []byte) error {
		file := filepath.Join(c.dir, "composed", string(role)+"-"+strconv.Itoa(int(variant))+".md")
		if err := syncPrompt(file, body); err != nil {
			return err
		}
		c.assembled[rolePromptKey{role, variant}] = file
		return nil
	}
	put := func(role claim.Role, variant roleVariant, parts []string) error {
		return write(role, variant, renderRoleSections(parts, source, variant == subOwnerRole))
	}
	for _, role := range ComposedRoles() {
		parts := compositions[role]
		if err := put(role, workerRole, append(parts(false), issueParts...)); err != nil {
			return err
		}
		switch role {
		case claim.RoleArchitect:
			if err := put(role, rootArchitect, append(parts(true), issueParts...)); err != nil {
				return err
			}
		case claim.RolePlanner:
			if err := write(role, configuredStep, plannerProtocol(source[string(role)+".md"])); err != nil {
				return err
			}
		default:
			// The implementer, the tester and the reviewer keep their craft in core/<role>.md
			// (coreRoles), so their whole own part is Legion context, the workflow's required
			// handoff fields and completion order among it: the snapshot of that part is their
			// protocol. The merger takes no configured prompt (`role_prompt_files`).
			c.assembled[rolePromptKey{role, configuredStep}] = c.Part(string(role) + ".md")
		}
	}
	for _, role := range subOwnerRoles {
		if err := put(role, subOwnerRole, subOwnerParts(role)); err != nil {
			return err
		}
	}
	if err := put(claim.RoleController, terminalController, []string{controllerPart, commonPart, "controller-interactive.md"}); err != nil {
		return err
	}
	return put(claim.RoleController, headlessController, []string{controllerPart, commonPart, "controller-headless.md"})
}

// Each embedded role fragment has a title and contributes to one or more job sections.
// Keep the subsection headings and text within a section. Fold only the named sections.
// Each chunk of a part whose title is not the prompt's carries that title as its subsection
// heading, so a shared part reads under its own name in each section it adds to.
func renderRoleSections(parts []string, source map[string][]byte, subOwner bool) []byte {
	type segment struct {
		label []byte
		text  []byte
	}
	var segments [len(roleSections)][]segment
	title, _, _ := bytes.Cut(source[parts[0]], []byte("\n"))
	if subOwner {
		title, _, _ = bytes.Cut(source[subOwnerPart], []byte("\n"))
	}
	size := len(title) + 1
	for _, part := range parts {
		partTitle, body, _ := bytes.Cut(source[part], []byte("\n"))
		size += len(body)
		shared := part == commonPart || part == podPart
		var label []byte
		if subOwner || !bytes.Equal(partTitle, title) {
			label = bytes.TrimLeft(partTitle, "# ")
		}
		add := func(section int, body []byte) {
			if chunk := bytes.Trim(body, "\n"); len(chunk) != 0 {
				segments[section] = append(segments[section], segment{label, chunk})
				if len(label) != 0 {
					size += len(label) + 6
				}
			}
		}
		section := 0
		if shared {
			section = 2
		}
		start := body
		for len(body) != 0 {
			line, rest, _ := bytes.Cut(body, []byte("\n"))
			if next := headingSection(line, shared); next >= 0 {
				add(section, start[:len(start)-len(body)])
				section, start = next, rest
			}
			body = rest
		}
		add(section, start)
	}
	var out bytes.Buffer
	out.Grow(size)
	out.Write(title)
	out.WriteByte('\n')
	for i, heading := range roleSections {
		out.WriteString("\n## ")
		out.WriteString(heading)
		out.WriteByte('\n')
		for _, chunk := range segments[i] {
			out.WriteByte('\n')
			if len(chunk.label) != 0 {
				out.WriteString("### ")
				out.Write(chunk.label)
				out.WriteString("\n\n")
			}
			out.Write(chunk.text)
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

func headingSection(line []byte, shared bool) int {
	prefix := []byte("## ")
	if shared {
		prefix = []byte("### ")
	}
	heading, ok := bytes.CutPrefix(line, prefix)
	if !ok {
		return -1
	}
	return slices.Index(roleSections[:], string(heading))
}

// plannerProtocol is the planner's Legion protocol: its own part from its `## Workflow` heading on,
// since the planner keeps its job principles in that part, above the heading; nil where the part
// has no such heading.
func plannerProtocol(part []byte) []byte {
	start := bytes.Index(part, []byte("\n## Workflow\n"))
	if start < 0 {
		return nil
	}
	return part[start+1:]
}
