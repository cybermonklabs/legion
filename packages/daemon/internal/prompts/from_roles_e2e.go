//go:build e2e

package prompts

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// NewFromRoles is New over the role parts in rolesDir, a copy of roles/, not the embedded ones.
func NewFromRoles(stateDir, rolesDir string) (*Composer, error) {
	source := make(map[string][]byte)
	for _, pattern := range []string{"*.md", "core/*.md"} {
		names, err := fs.Glob(os.DirFS(rolesDir), pattern)
		if err != nil {
			return nil, fmt.Errorf("list the role parts in %s: %w", rolesDir, err)
		}
		for _, name := range names {
			body, err := os.ReadFile(filepath.Join(rolesDir, filepath.FromSlash(name)))
			if err != nil {
				return nil, fmt.Errorf("read role part %s: %w", name, err)
			}
			source[name] = body
		}
	}
	for _, role := range ComposedRoles() {
		for _, isRoot := range []bool{false, true} {
			for _, part := range append(compositions[role](isRoot), issueParts...) {
				if _, ok := source[part]; !ok {
					return nil, fmt.Errorf("%s holds no role part %s, which the %s composition joins", rolesDir, part, role)
				}
			}
		}
	}
	return newComposer(filepath.Join(stateDir, "prompts", partsDir), source)
}
