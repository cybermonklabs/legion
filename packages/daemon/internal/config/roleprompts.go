package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const rolePromptFilesKey = "role_prompt_files"

var rolePromptFileRoles = []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
var rolePromptFileRoleList = runtime.JoinRoles(rolePromptFileRoles)

// RolePromptFile is a built-in step role's prompt path, resolved against legion.yaml.
// The path's shape as written decides whether a diagnostic may print it.
type RolePromptFile struct {
	path     string
	unshaped bool
}

func rolePromptFileField(role claim.Role) string { return rolePromptFilesKey + "." + string(role) }

// PathShown returns the path for settings and logs, or the setting's key when it cannot be quoted.
func (f RolePromptFile) PathShown(role claim.Role) string {
	if f.unshaped {
		return rolePromptFileField(role)
	}
	return f.path
}

// Read reads the source at load, at boot, and before launches refresh the daemon's copy.
func (f RolePromptFile) Read(role claim.Role) ([]byte, error) {
	words, err := readPromptFile(rolePromptFileField(role), f.path, f.unshaped, readRegularPromptFile)
	if err != nil {
		return nil, fmt.Errorf("%w; allowed roles: %s", err, rolePromptFileRoleList)
	}
	return words, nil
}

func readRolePromptFiles(value *yaml.Node, key string) (map[claim.Role]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of a role to one file path; allowed roles: %s", key, rolePromptFileRoleList)
	}
	if len(value.Content) == 0 {
		return nil, nil
	}
	files := make(map[claim.Role]string, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		name, path := value.Content[i], value.Content[i+1]
		role := claim.Role(name.Value)
		roleIsString := name.Kind == yaml.ScalarNode && name.Tag == "!!str"
		if !roleIsString || !slices.Contains(rolePromptFileRoles, role) {
			field := unknownKeyAt(name, key)
			if roleIsString && roleWordShape(name.Value) {
				field = rolePromptFileField(role)
			}
			var file string
			if path.Kind == yaml.ScalarNode && path.Tag == "!!str" && pathShape(path.Value) {
				file = " for path " + path.Value
			}
			return nil, fmt.Errorf("%s%s does not name an allowed role; allowed roles: %s", field, file, rolePromptFileRoleList)
		}
		field := rolePromptFileField(role)
		if _, seen := files[role]; seen {
			return nil, fmt.Errorf("%s names %s twice; allowed roles: %s", key, role, rolePromptFileRoleList)
		}
		if path.Tag == "!!null" || path.Tag == "!!str" && strings.TrimSpace(path.Value) == "" {
			return nil, fmt.Errorf("%s must not name an empty path; allowed roles: %s", field, rolePromptFileRoleList)
		}
		if path.Kind != yaml.ScalarNode || path.Tag != "!!str" {
			return nil, fmt.Errorf("%s must be a single file path string; allowed roles: %s", field, rolePromptFileRoleList)
		}
		files[role] = path.Value
	}
	return files, nil
}

func resolveRolePromptFiles(paths map[claim.Role]string, configDir string) (map[claim.Role]RolePromptFile, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	files := make(map[claim.Role]RolePromptFile, len(paths))
	for _, role := range rolePromptFileRoles {
		path, ok := paths[role]
		if !ok {
			continue
		}
		resolved := underConfig(path, configDir)
		if !filepath.IsAbs(resolved) {
			var err error
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return nil, fmt.Errorf("%s could not resolve its file path: %w; allowed roles: %s", rolePromptFileField(role), osCause(err), rolePromptFileRoleList)
			}
		}
		files[role] = RolePromptFile{path: resolved, unshaped: !pathShape(path)}
	}
	return files, nil
}

// CheckRolePromptCopies refuses sources that name a file the daemon would replace with a
// built-in role's copy, and built-in sources that name a deployment role's copy.
func (cfg Config) CheckRolePromptCopies() error {
	if len(cfg.RolePromptFiles) == 0 {
		return nil
	}
	var copies []promptCopyFile
	addCopy := func(role claim.Role, setting string) {
		if info, err := os.Stat(RolePromptCopy(cfg.StateDir, role)); err == nil {
			copies = append(copies, promptCopyFile{setting: setting, info: info})
		}
	}
	for _, role := range rolePromptFileRoles {
		if _, ok := cfg.RolePromptFiles[role]; ok {
			addCopy(role, rolePromptFileField(role))
		}
	}
	builtInCopies := copies
	for _, role := range cfg.Roles {
		addCopy(role.Name, definedRolePromptField(role.Name))
	}
	if len(copies) == 0 {
		return nil
	}
	for _, role := range rolePromptFileRoles {
		if file, ok := cfg.RolePromptFiles[role]; ok {
			if err := checkPromptCopySource(file.path, rolePromptFileField(role), copies); err != nil {
				return err
			}
		}
	}
	if len(builtInCopies) == 0 {
		return nil
	}
	for _, role := range cfg.Roles {
		if err := checkPromptCopySource(role.PromptFile, definedRolePromptField(role.Name), builtInCopies); err != nil {
			return err
		}
	}
	for index, hook := range cfg.Hooks {
		if err := checkPromptCopySource(hook.PromptFile, fmt.Sprintf("%s[%d].prompt_file", hooksKey, index), builtInCopies); err != nil {
			return err
		}
	}
	if err := checkPromptCopySource(cfg.InstructionsPath, "instructions", builtInCopies); err != nil {
		return err
	}
	project := cfg.Projects[cfg.Project]
	field := projectField(cfg.Project, project)
	if err := checkPromptCopySource(project.Memory.InstructionsPath, field+".memory.instructions", builtInCopies); err != nil {
		return err
	}
	for _, experiment := range project.Experiments {
		for _, variant := range experiment.Variants {
			if err := checkPromptCopySource(variant.InstructionsPath, variant.field(experiment.field(field))+".instructions", builtInCopies); err != nil {
				return err
			}
		}
	}
	return nil
}

type promptCopyFile struct {
	setting string
	info    os.FileInfo
}

func checkPromptCopySource(path, setting string, copies []promptCopyFile) error {
	if path == "" {
		return nil
	}
	// Boot reads the sources separately. A missing copy cannot be the same existing file.
	source, err := os.Stat(path)
	if err != nil {
		return nil
	}
	for _, target := range copies {
		if os.SameFile(source, target.info) {
			return fmt.Errorf("%s points to the daemon's prompt copy for %s; use a separate source file", setting, target.setting)
		}
	}
	return nil
}
