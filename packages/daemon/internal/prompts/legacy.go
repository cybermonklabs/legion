package prompts

import (
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

//go:embed legacy/roles legacy/go
var legacyParts embed.FS

type legacyComposer struct {
	sharedDir string
	goDir     string
}

func eachLegacyPart(visit func(name string, body []byte) error) error {
	return fs.WalkDir(legacyParts, "legacy", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := legacyParts.ReadFile(path)
		if err != nil {
			return err
		}
		return visit(strings.TrimPrefix(path, "legacy/"), body)
	})
}

func legacyReferences() promptrefs.Names {
	names := promptrefs.New()
	if err := eachLegacyPart(func(name string, body []byte) error {
		names.Text("legacy/"+name, body)
		return nil
	}); err != nil {
		panic(fmt.Sprintf("prompts: read legacy role prompts: %v", err))
	}
	return names
}

func newLegacy(stateDir string) (*legacyComposer, error) {
	dir := filepath.Join(stateDir, "prompts", "legacy")
	if err := eachLegacyPart(func(name string, body []byte) error {
		return syncPrompt(filepath.Join(dir, name), body)
	}); err != nil {
		return nil, err
	}
	return &legacyComposer{sharedDir: filepath.Join(dir, "roles"), goDir: filepath.Join(dir, "go")}, nil
}

func legacyArchitect(isRoot bool) string {
	if isRoot {
		return "architect-root.md"
	}
	return "architect.md"
}

// legacyWorkerCommon is the daemon part every phase worker ends with, and every step's prompt too.
const legacyWorkerCommon = "worker-common.md"

// legacyRoleParts preserves the legacy catalog's fragment order. The built-in role set is shared
// with Compose.
func legacyRoleParts(role claim.Role, isRoot bool) (shared, daemon []string) {
	switch role {
	case claim.RoleArchitect:
		name := legacyArchitect(isRoot)
		return []string{name}, []string{name, "architect-common.md"}
	case claim.RoleMerger:
		return []string{"mechanics/headless.md", "merger.md"}, []string{"merger.md", legacyWorkerCommon}
	default:
		name := string(role) + ".md"
		return []string{"core/common.md", "core/" + name, "mechanics/headless.md", name}, []string{name, legacyWorkerCommon}
	}
}

func (c *legacyComposer) parts(shared, daemon []string) Parts {
	paths := make([]string, 0, len(shared)+len(daemon))
	for _, part := range shared {
		paths = append(paths, filepath.Join(c.sharedDir, part))
	}
	for _, part := range daemon {
		paths = append(paths, filepath.Join(c.goDir, part))
	}
	return Parts{RolePromptPaths: paths}
}

func (c *legacyComposer) compose(role claim.Role, isRoot bool) Parts {
	shared, daemon := legacyRoleParts(role, isRoot)
	return c.parts(shared, daemon)
}

func (c *legacyComposer) subOwner(role claim.Role) Parts {
	shared, _ := legacyRoleParts(role, false)
	return c.parts(shared, []string{"architect-common.md", "sub-owner.md"})
}

func (c *legacyComposer) controller(headless bool) []string {
	launch := "controller-interactive.md"
	if headless {
		launch = "controller-headless.md"
	}
	return c.parts([]string{"controller-root.md"}, []string{launch}).RolePromptPaths
}

// step puts a step's own prompt file after the headless mechanics, then the daemon parts.
func (c *legacyComposer) step(promptFile string, daemon []string) Parts {
	paths := make([]string, 0, 2+len(daemon))
	paths = append(paths, filepath.Join(c.sharedDir, "mechanics", "headless.md"), promptFile)
	for _, part := range daemon {
		paths = append(paths, filepath.Join(c.goDir, part))
	}
	return Parts{RolePromptPaths: paths}
}
