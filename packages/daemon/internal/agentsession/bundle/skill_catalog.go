package bundle

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
)

type skillIndex func(def agentdef.Definition, workspace string, clientSupplied bool) ([]agentdef.Skill, error)

// InstalledSkillIndex reads installed manifests and skills when admission needs
// them. It uses no bundle data directory or executable extension files.
func InstalledSkillIndex(configPath string, dirs []string) skillIndex {
	if len(dirs) == 0 {
		return nil
	}
	return func(def agentdef.Definition, workspace string, clientSupplied bool) ([]agentdef.Skill, error) {
		if err := checkClientSkillSelection(def, clientSupplied); err != nil {
			return nil, err
		}
		bundles := make([]Bundle, len(dirs))
		for i, dir := range dirs {
			if !filepath.IsAbs(dir) {
				return nil, fmt.Errorf("harness.extensions.bundles: %q is not an absolute path", dir)
			}
			path, err := realPath(dir)
			if err != nil {
				return nil, fmt.Errorf("bundle directory %s: %w", dir, err)
			}
			bundles[i].Root = path
		}
		if err := checkWorkspaceSources(configPath, def.Path, bundles, workspace); err != nil {
			return nil, err
		}
		for i, b := range bundles {
			loaded, err := readBundleSkillIndex(b)
			if err != nil {
				return nil, err
			}
			bundles[i] = loaded
		}
		return selectedBundleSkills(def, bundles)
	}
}

// PreparedSkillIndex uses the same metadata that the combined driver will use.
func PreparedSkillIndex(configPath string, prepared []Bundle) skillIndex {
	if len(prepared) == 0 {
		return nil
	}
	bundles := make([]Bundle, len(prepared))
	for i, b := range prepared {
		bundles[i] = Bundle{Name: b.Name, Root: b.Root, Skills: b.Skills}
	}
	return func(def agentdef.Definition, workspace string, clientSupplied bool) ([]agentdef.Skill, error) {
		if err := checkClientSkillSelection(def, clientSupplied); err != nil {
			return nil, err
		}
		if err := checkWorkspaceSources(configPath, def.Path, bundles, workspace); err != nil {
			return nil, err
		}
		return selectedBundleSkills(def, bundles)
	}
}

func checkClientSkillSelection(def agentdef.Definition, clientSupplied bool) error {
	if clientSupplied && def.Bundles != nil {
		return &LoadError{Path: definitionSource(def), Parts: []string{"bundles: not allowed in a client definition"}}
	}
	return nil
}

func selectedBundleSkills(def agentdef.Definition, bundles []Bundle) ([]agentdef.Skill, error) {
	available, err := indexBundleNames(bundles)
	if err != nil {
		return nil, err
	}
	problem := &LoadError{Path: definitionSource(def)}
	checkSelectedBundles(def, available, problem)
	if len(problem.Parts) != 0 {
		return nil, problem
	}
	var skills []agentdef.Skill
	for _, b := range bundles {
		if selectsBundle(def, b.Name) {
			skills = append(skills, b.Skills...)
		}
	}
	return skills, nil
}

func readBundleSkillIndex(b Bundle) (Bundle, error) {
	problem := &LoadError{Path: b.Root}
	root, err := os.OpenRoot(b.Root)
	if err != nil {
		problem.add("bundle directory", err.Error())
		return Bundle{}, problem
	}
	defer root.Close()
	files := root.FS()
	m, _, ok := readManifest(files, problem)
	if !ok || len(problem.Parts) != 0 {
		return Bundle{}, problem
	}
	b.Name = m.Name
	b.Skills = indexSkills(files, b, problem)
	if len(problem.Parts) != 0 {
		return Bundle{}, problem
	}
	return b, nil
}

func indexSkills(files fs.FS, b Bundle, problem *LoadError) []agentdef.Skill {
	entries, err := fs.ReadDir(files, "skills")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		problem.add("skills/", err.Error())
		return nil
	}
	var skills []agentdef.Skill
	for _, ent := range entries {
		if !ent.IsDir() && ent.Type()&fs.ModeSymlink == 0 {
			continue
		}
		name := ent.Name()
		path := "skills/" + name + "/SKILL.md"
		body := readPart(files, path, true, problem)
		if body == nil {
			continue
		}
		skill, err := agentdef.ParseSkill(b.Name+":"+name, filepath.Join(b.Root, filepath.FromSlash(path)), body)
		if err != nil {
			problem.add(path, err.Error())
			continue
		}
		skills = append(skills, skill)
	}
	return skills
}
