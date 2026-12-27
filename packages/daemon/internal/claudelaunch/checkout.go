package claudelaunch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ShareCheckout gives a role the guides, rules, skills, commands and agents of the repository checked out at
// checkout, through its own configuration directory: Argv has Claude Code read no settings but that
// directory's, and Claude Code then reads none of these from the checkout itself.
func ShareCheckout(configDir, checkout string) error {
	if !filepath.IsAbs(configDir) || !filepath.IsAbs(checkout) {
		return fmt.Errorf("the Claude Code directory %q and the checkout %q must be absolute", configDir, checkout)
	}
	for _, kind := range []string{"agents", "commands", "rules", "skills"} {
		if err := link(filepath.Join(checkout, ".claude", kind), filepath.Join(configDir, kind)); err != nil {
			return fmt.Errorf("share the repository's Claude Code %s: %w", kind, err)
		}
	}
	var guides strings.Builder
	for _, guide := range []string{"CLAUDE.md", ".claude/CLAUDE.md"} {
		fmt.Fprintf(&guides, "@%s\n", strings.ReplaceAll(filepath.Join(checkout, guide), " ", `\ `))
	}
	if err := os.WriteFile(filepath.Join(configDir, "CLAUDE.md"), []byte(guides.String()), 0o600); err != nil {
		return fmt.Errorf("share the repository's guides with Claude Code: %w", err)
	}
	return nil
}

func link(target, path string) error {
	if found, err := os.Readlink(path); err == nil {
		if found == target {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(err, fmt.Errorf("%s is there and is no link: move it away", path))
	}
	return os.Symlink(target, path)
}
