package xdgstate

import "path/filepath"

func StateHome(env func(name string) string) string {
	if state := env("XDG_STATE_HOME"); filepath.IsAbs(state) {
		return state
	}
	if home := env("HOME"); home != "" {
		return filepath.Join(home, ".local", "state")
	}
	return ""
}
