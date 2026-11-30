package prompts

//ci:reads packages/pi-legion/agents/*.md TestEveryTaskAgentARolePromptDispatchesIsShipped stats agents/<name>.md for each task agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// rolePart is one embedded role prompt part, by its file name under roles/.
func rolePart(t *testing.T, name string) string {
	t.Helper()
	body, err := roleParts.ReadFile(partsDir + "/" + name)
	if err != nil {
		t.Fatalf("read role prompt part %s: %v", name, err)
	}
	return string(body)
}

// embeddedParts are the file names of every embedded role prompt part, in lexical order.
func embeddedParts(t *testing.T) []string {
	t.Helper()
	var names []string
	if err := eachPart(func(name string, _ []byte) error {
		names = append(names, name)
		return nil
	}); err != nil {
		t.Fatalf("read the embedded role prompt parts: %v", err)
	}
	return names
}

// Every embedded part is joined by a composition or named by a backend as the part its launches
// are told (runtime.Backends' PromptPart), and every part a composition or a backend names is
// embedded. A part nothing joins reaches no agent, and a composition that names a missing part
// fails every launch of its role.
func TestEveryPartIsComposedAndEveryComposedPartExists(t *testing.T) {
	named := map[string]bool{}
	for _, c := range everyComposition() {
		for _, part := range c.parts {
			named[part] = true
		}
	}
	for backend, info := range runtime.Backends {
		if info.PromptPart != "" {
			named[info.PromptPart] = true
			if _, err := roleParts.ReadFile(partsDir + "/" + info.PromptPart); err != nil {
				t.Errorf("the backend %s names the part %s, which is not embedded: %v", backend, info.PromptPart, err)
			}
		}
	}
	embedded := embeddedParts(t)
	for _, part := range embedded {
		if !named[part] {
			t.Errorf("roles/%s is embedded, and no composition joins it and no backend names it", part)
		}
	}
	for part := range named {
		if !slices.Contains(embedded, part) {
			t.Errorf("a composition joins roles/%s, which is not embedded", part)
		}
	}
}

// The runtimes join the parts byte for byte, so each starts with a heading, ends with one newline,
// and is not blank: a blank part boots an agent with nothing of its role.
func TestEveryPartStartsWithAHeadingAndEndsWithOneNewline(t *testing.T) {
	for _, file := range embeddedParts(t) {
		text := rolePart(t, file)
		if !strings.HasPrefix(text, "#") {
			t.Errorf("%s does not start with a heading", file)
		}
		if !strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\n\n") {
			t.Errorf("%s does not end with exactly one newline", file)
		}
		if strings.Count(strings.TrimSpace(text), "\n") == 0 {
			t.Errorf("%s holds a heading and nothing else", file)
		}
	}
}

// No line is in two parts: a composition joins several parts, so a line two parts share reaches an
// agent twice, and an edit of one copy leaves the other behind. Headings, table rows and the
// lines of a fenced block are left out, since parts share those by their form, not their content.
// This compares the parts with each other, never with a text of its own.
func TestNoLineIsInTwoParts(t *testing.T) {
	seen := map[string]string{}
	for _, file := range embeddedParts(t) {
		fenced := false
		for _, line := range strings.Split(rolePart(t, file), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") {
				fenced = !fenced
				continue
			}
			if fenced || trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "|") {
				continue
			}
			if first, ok := seen[trimmed]; ok && first != file {
				t.Errorf("roles/%s and roles/%s both hold the line %q", first, file, trimmed)
				continue
			}
			seen[trimmed] = file
		}
	}
}

// Every task agent a role prompt dispatches, as the program reads the role prompts for the boot
// gate (RoleReferences), is shipped in the plugin's agents/, where Oh My Pi finds it in a pane and
// in a pod. RoleReferences reading no task agent at all would leave the loop nothing to check, so
// that fails too.
func TestEveryTaskAgentARolePromptDispatchesIsShipped(t *testing.T) {
	agents := RoleReferences()[promptrefs.TaskAgents]
	if len(agents) == 0 {
		t.Fatal("RoleReferences reads no task agent in the role prompts, so no agent is checked")
	}
	for agent, files := range agents {
		if _, err := os.Stat(filepath.Join("..", "..", "..", "pi-legion", "agents", agent+".md")); err != nil {
			t.Errorf("task agent %s, dispatched by %q, is not shipped in the plugin's agents/: %v", agent, files, err)
		}
	}
}
