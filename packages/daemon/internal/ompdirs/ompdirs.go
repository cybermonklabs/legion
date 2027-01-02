package ompdirs

import (
	"cmp"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
)

const ConfigRootVariable = "OMP_CONFIG_ROOT"

var (
	profileName            = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	windowsReservedProfile = regexp.MustCompile(`(?i)^(?:CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(?:\..*)?$`)
)

func ProfileRoot(env map[string]string, workDir string) (root, profile string, err error) {
	return xdgRoot(env, workDir, "XDG_DATA_HOME")
}

// AgentDir is the directory of the profile's agent, with its skills. No XDG variable moves it.
func AgentDir(env map[string]string, workDir string) (string, error) {
	root, _, err := xdgRoot(env, workDir, "")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "agent"), nil
}

func SessionsDir(env map[string]string, workDir string) (string, error) {
	root, profile, err := ProfileRoot(env, workDir)
	if err != nil {
		return "", err
	}
	if xdg, ok := xdgCandidate(env["XDG_DATA_HOME"], profile); ok && root == xdg {
		return filepath.Join(root, "sessions"), nil
	}
	return filepath.Join(root, "agent", "sessions"), nil
}

func StateRoot(env map[string]string, workDir string) (root, profile string, err error) {
	return xdgRoot(env, workDir, "XDG_STATE_HOME")
}

func StateRootCandidate(env map[string]string) (dir string, ok bool, err error) {
	profile, err := profileOf(env)
	if err != nil {
		return "", false, err
	}
	dir, ok = xdgCandidate(env["XDG_STATE_HOME"], profile)
	return dir, ok, nil
}

func xdgRoot(env map[string]string, workDir, variable string) (root, profile string, err error) {
	profile, err = profileOf(env)
	if err != nil {
		return "", "", err
	}
	base, err := configRoot(env)
	if err != nil {
		return "", "", err
	}
	root = base
	if profile != "" {
		root = filepath.Join(root, "profiles", profile)
	}
	xdgOn := true
	if agent := env["PI_CODING_AGENT_DIR"]; agent != "" && profile == "" {
		handedDown, valid := NormalizeProfile(env["PI_PROFILE"])
		if !valid || handedDown == "" || agent != filepath.Join(base, "profiles", handedDown, "agent") {
			if !filepath.IsAbs(agent) {
				agent = filepath.Join(workDir, agent)
			}
			xdgOn = filepath.Clean(agent) == filepath.Join(root, "agent")
		}
	}
	if candidate, ok := xdgCandidate(env[variable], profile); ok && xdgOn && (goruntime.GOOS == "linux" || goruntime.GOOS == "darwin") {
		if _, err := os.Stat(candidate); err == nil {
			root = candidate
		}
	}
	return root, profile, nil
}

func xdgCandidate(base, profile string) (dir string, ok bool) {
	if base == "" {
		return "", false
	}
	dir = filepath.Join(base, "omp")
	if profile != "" {
		dir = filepath.Join(dir, "profiles", profile)
	}
	return dir, true
}

func profileOf(env map[string]string) (string, error) {
	requested, set := env["OMP_PROFILE"]
	if !set {
		requested = env["PI_PROFILE"]
	}
	profile, valid := NormalizeProfile(requested)
	if !valid {
		return "", fmt.Errorf(`Invalid OMP profile %q in the environment Oh My Pi starts under. Profile names must match %s, cannot be "." or "..", cannot end with ".", and cannot be a Windows reserved device name (CON, PRN, AUX, NUL, COM0-9, LPT0-9, or any of those with an extension).`,
			requested, profileName)
	}
	return profile, nil
}

func NormalizeProfile(requested string) (string, bool) {
	profile := strings.TrimSpace(requested)
	if profile == "default" {
		profile = ""
	}
	if profile != "" && (profile == "." || profile == ".." || strings.HasSuffix(profile, ".") ||
		!profileName.MatchString(profile) || windowsReservedProfile.MatchString(profile)) {
		return "", false
	}
	return profile, true
}

func configRoot(env map[string]string) (string, error) {
	override := strings.TrimSpace(env[ConfigRootVariable])
	if filepath.IsAbs(override) {
		return filepath.Clean(override), nil
	}
	home, err := ompHome(env)
	if err != nil {
		return "", err
	}
	if override == "~" || strings.HasPrefix(override, "~/") || strings.HasPrefix(override, `~\`) {
		if expanded := home + override[1:]; filepath.IsAbs(expanded) {
			return filepath.Clean(expanded), nil
		}
	}
	return filepath.Join(home, cmp.Or(env["PI_CONFIG_DIR"], ".omp")), nil
}

func ompHome(env map[string]string) (string, error) {
	if home := env["HOME"]; home != "" {
		return home, nil
	}
	account, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("resolve the home directory Oh My Pi reads its plugins under: HOME is not set, and %w", err)
	}
	return account.HomeDir, nil
}
