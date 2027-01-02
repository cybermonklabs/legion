package podsafety

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
)

const placesSessions = "it decides where Oh My Pi keeps the session a resume reads"

var baseline = []struct{ name, value, reserved string }{
	{"PI_CONFIG_DIR", ".omp", placesSessions},
	{"OMP_SESSION_STORAGE", "file", placesSessions},
}

type Variable struct {
	Name, Reserved string
}

func Variables() []Variable {
	variables := make([]Variable, 0, len(baseline))
	for _, v := range baseline {
		variables = append(variables, Variable{Name: v.name, Reserved: v.reserved})
	}
	return variables
}

func Apply(environ []string) []string {
	out := make([]string, 0, len(environ)+len(baseline))
	set := map[string]bool{}
	for _, pair := range environ {
		name, value, _ := strings.Cut(pair, "=")
		if value != "" {
			set[name] = true
		}
		out = append(out, pair)
	}
	for _, v := range baseline {
		if !set[v.name] {
			out = append(removed(out, v.name), v.name+"="+v.value)
		}
	}
	return out
}

func removed(environ []string, name string) []string {
	return slices.DeleteFunc(environ, func(pair string) bool { return strings.HasPrefix(pair, name+"=") })
}

func CheckOverlay(file string) error {
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", file)
	}
	opened, err := os.Open(file)
	if err != nil {
		return err
	}
	return opened.Close()
}

// StateHome is the directory that Oh My Pi keeps its state in once it exists, or empty where environ names no
// state home.
func StateHome(environ []string) (string, error) {
	env := lookup(environ)
	dir, ok, err := ompdirs.StateRootCandidate(env)
	if err != nil {
		return "", fmt.Errorf("pod safety: no state directory to make under XDG_STATE_HOME=%s: %w", env["XDG_STATE_HOME"], err)
	}
	if !ok {
		return "", nil
	}
	return dir, nil
}

var ScratchVariables = []string{"TMPDIR", "XDG_CACHE_HOME", "XDG_DATA_HOME", "GOCACHE", "GOMODCACHE", "BUN_INSTALL_CACHE_DIR"}

const GhExtensionsDir = "/opt/legion/gh-extensions"

const prepareVolume = `umask 077
shipped=$1; shift
mkdir -p -- "$@" || exit
case $TMPDIR in /*) [ ! -g "$TMPDIR" ] || chmod g-s -- "$TMPDIR" || exit ;; esac
case $XDG_DATA_HOME in /*) ;; *) exit 0 ;; esac
for extension in "$shipped"/gh-*/; do
	extension=${extension%/}
	link=$XDG_DATA_HOME/gh/extensions/${extension##*/}
	[ -d "$extension" ] && [ ! -L "$extension" ] || continue
	mkdir -p -- "${link%/*}" || exit
	[ -e "$link" ] || ln -sn -- "$extension" "$link" || [ -L "$link" ] || exit
done`

// VolumeCommand is the command that makes the directories that environ names for scratch and links the gh
// extensions of the directory shipped, for a process that has another one do that work with its own rights.
// It makes the directories in others too. The command runs with environ. It is nil where there is no directory to make.
func VolumeCommand(environ []string, shipped string, others ...string) []string {
	env := lookup(environ)
	argv := []string{"/bin/sh", "-c", prepareVolume, "sh", shipped}
	named := len(argv)
	for _, name := range ScratchVariables {
		if filepath.IsAbs(env[name]) {
			argv = append(argv, env[name])
		}
	}
	argv = append(argv, others...)
	if len(argv) == named {
		return nil
	}
	return argv
}

func lookup(environ []string) map[string]string {
	env := make(map[string]string, len(environ))
	for _, pair := range environ {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	return env
}
