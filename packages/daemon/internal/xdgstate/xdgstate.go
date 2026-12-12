// Package xdgstate holds the XDG base directory specification's state-home rule shared by every Go
// reader of a state home in the daemon module.
package xdgstate

import "path/filepath"

// StateHome is the directory a feature keeps what it remembers between calls under, as env names
// it: XDG_STATE_HOME where it is an absolute path, else `.local/state` under HOME, the place the
// XDG base directory specification gives that variable's default; the specification takes a
// relative value as invalid, to be ignored, so a relative XDG_STATE_HOME is read as unset. "" is
// neither, where a caller keeps nothing rather than write beside whatever directory it was
// started in. env answers a name's value: a caller holding an environment slice looks up names in
// it, a caller holding a map reads that, and registry.Path answers HOME with the home its caller
// found.
//
// It is the one rule of every Go reader of a state home, so one environment names one state home
// to all of them: the leak guard's cache of the repositories GitHub answered public
// (leakguard); `legion gh`'s call log, the file its guard's visibility reads hand their counts
// through, its help cache and its session REST budget (cmd/legion); and the legions registry
// (registry.Path).
func StateHome(env func(name string) string) string {
	if state := env("XDG_STATE_HOME"); filepath.IsAbs(state) {
		return state
	}
	if home := env("HOME"); home != "" {
		return filepath.Join(home, ".local", "state")
	}
	return ""
}
