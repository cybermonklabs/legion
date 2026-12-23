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
	a2Role
)

type rolePromptKey struct {
	role    claim.Role
	variant roleVariant
}

var roleSections = [...]string{"Principles", "Workflow", "Working with Legion"}

// workingWithLegion is the index in roleSections of the section that tells a role how it works
// with Legion: its task, its handoff and its `legion` operations. Under a repository role file's
// `mode: replace` it is all a launch keeps of Legion's text (Composer.WorkingWithLegion).
const workingWithLegion = 2

func (c *Composer) assemblePrompts(source map[string][]byte) error {
	c.assembled = make(map[rolePromptKey]string, 3*len(compositions)+len(subOwnerRoles)+4)
	c.legion = make(map[rolePromptKey]string, 2*len(compositions)+4)
	write := func(role claim.Role, variant roleVariant, body []byte) error {
		file := filepath.Join(c.dir, "composed", string(role)+"-"+strconv.Itoa(int(variant))+".md")
		if err := syncPrompt(file, body); err != nil {
			return err
		}
		c.assembled[rolePromptKey{role, variant}] = file
		return nil
	}
	put := func(role claim.Role, variant roleVariant, parts []string) error {
		return write(role, variant, roleTextOf(parts, source, variant == subOwnerRole).render(0))
	}
	// putLaunched is put for a composition whose launch reads its repository's role file, which
	// also writes the composition's Working with Legion section alone: the text the launch keeps of
	// it under the file's `mode: replace`.
	putLaunched := func(role claim.Role, variant roleVariant, parts []string) error {
		text := roleTextOf(parts, source, false)
		if err := write(role, variant, text.render(0)); err != nil {
			return err
		}
		file := filepath.Join(c.dir, "composed", string(role)+"-"+strconv.Itoa(int(variant))+"-legion.md")
		if err := syncPrompt(file, text.render(workingWithLegion)); err != nil {
			return err
		}
		c.legion[rolePromptKey{role, variant}] = file
		return nil
	}
	for _, role := range ComposedRoles() {
		parts := compositions[role]
		if err := putLaunched(role, workerRole, append(parts(false), issueParts...)); err != nil {
			return err
		}
		if err := putLaunched(role, a2Role, a2Parts(role)); err != nil {
			return err
		}
		switch role {
		case claim.RoleArchitect:
			if err := putLaunched(role, rootArchitect, append(parts(true), issueParts...)); err != nil {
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
	if err := putLaunched(claim.RoleRetro, a2Role, a2Parts(claim.RoleRetro)); err != nil {
		return err
	}
	for _, role := range subOwnerRoles {
		if err := put(role, subOwnerRole, subOwnerParts(role)); err != nil {
			return err
		}
	}
	if err := putLaunched(claim.RoleController, terminalController, []string{controllerPart, commonPart, "controller-interactive.md"}); err != nil {
		return err
	}
	return putLaunched(claim.RoleController, headlessController, []string{controllerPart, commonPart, "controller-headless.md"})
}

// roleSegment is one chunk of one part in one section of a role's text, under the part's title as
// its label where it carries one.
type roleSegment struct {
	label []byte
	text  []byte
}

// roleText is a role's text before it is written: its title, and each section's chunks in the
// order of roleSections.
type roleText struct {
	title    []byte
	sections [len(roleSections)][]roleSegment
}

// Each embedded role fragment has a title and contributes to one or more job sections.
// Keep the subsection headings and text within a section. Fold only the named sections.
// Each chunk of a part whose title is not the prompt's carries that title as its subsection
// heading, so a shared part reads under its own name in each section it adds to.
func roleTextOf(parts []string, source map[string][]byte, subOwner bool) roleText {
	var text roleText
	text.title, _, _ = bytes.Cut(source[parts[0]], []byte("\n"))
	if subOwner {
		text.title, _, _ = bytes.Cut(source[subOwnerPart], []byte("\n"))
	}
	for _, part := range parts {
		partTitle, body, _ := bytes.Cut(source[part], []byte("\n"))
		shared := part == commonPart || part == podPart || part == podA2Part || part == workerA2Part
		var label []byte
		if subOwner || !bytes.Equal(partTitle, text.title) {
			label = bytes.TrimLeft(partTitle, "# ")
		}
		add := func(section int, body []byte) {
			if chunk := bytes.Trim(body, "\n"); len(chunk) != 0 {
				text.sections[section] = append(text.sections[section], roleSegment{label, chunk})
			}
		}
		section := 0
		if shared {
			section = workingWithLegion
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
	return text
}

// render writes the text's title, then each of its sections from roleSections[first] on under its
// heading, which is written whether or not a chunk stands under it.
func (t roleText) render(first int) []byte {
	size := len(t.title) + 1
	for i := first; i < len(roleSections); i++ {
		size += len("\n## ") + len(roleSections[i]) + 1
		for _, chunk := range t.sections[i] {
			size += 1 + len(chunk.text) + 1
			if len(chunk.label) != 0 {
				size += len("### ") + len(chunk.label) + len("\n\n")
			}
		}
	}
	var out bytes.Buffer
	out.Grow(size)
	out.Write(t.title)
	out.WriteByte('\n')
	for i := first; i < len(roleSections); i++ {
		out.WriteString("\n## ")
		out.WriteString(roleSections[i])
		out.WriteByte('\n')
		for _, chunk := range t.sections[i] {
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
