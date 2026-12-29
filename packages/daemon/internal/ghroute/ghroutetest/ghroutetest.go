package ghroutetest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
)

func SavedHelp(dir string) func(path []string) (string, error) {
	return func(path []string) (string, error) {
		if len(path) == 0 {
			data, err := os.ReadFile(filepath.Join(dir, "gh.txt"))
			return string(data), err
		}
		for p := path; len(p) > 0; p = p[:len(p)-1] {
			data, err := os.ReadFile(filepath.Join(dir, strings.Join(p, "_")+".txt"))
			if err == nil {
				return string(data), nil
			}
		}
		return "", fmt.Errorf("unknown command %q for \"gh\"", path[0])
	}
}

func OwnersOwnDirectories(owner, _ string) (string, error) {
	return ghconfig.Dir("/owners", owner), nil
}
