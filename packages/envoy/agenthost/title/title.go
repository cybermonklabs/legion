// Package title reads the chosen Claude Code title and resolves titles for host registration.
package title

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/agentsession"
)

const paneFormat = "#{session_name}\t#{window_name}\t#{automatic-rename}\t#{session_group}\t#{pid}\t#{pane_pid}"

var terminalEscape = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
var digits = regexp.MustCompile(`^[0-9]+$`)

// ChosenFile identifies the chosen title file written by the Claude Code prompt hook.
func ChosenFile(pluginData, sessionID string) string {
	id := strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(url.QueryEscape(sessionID))
	return filepath.Join(pluginData, "titles", id+".txt")
}

// Resolve returns an explicit or chosen title, else an owned tmux pane or directory title with the session ID.
func Resolve(ctx context.Context, pluginData, directory, sessionID string, lookup agentsession.Lookup, displayMessage func(context.Context, string, string, string) (string, error)) string {
	return resolve(ctx, pluginData, directory, sessionID, lookup, displayMessage, func(pid int) bool {
		ancestors, _ := agentsession.ProcessAncestry()
		return slices.ContainsFunc(ancestors, func(process agentsession.Process) bool { return process.PID == pid })
	})
}

func resolve(ctx context.Context, pluginData, directory, sessionID string, lookup agentsession.Lookup, displayMessage func(context.Context, string, string, string) (string, error), owns func(int) bool) string {
	get := func(name string) string {
		if lookup == nil {
			return ""
		}
		value, _ := lookup(name)
		return strings.TrimSpace(value)
	}
	if explicit := oneLine(get("ENVOY_SESSION_TITLE")); visible(explicit) {
		return explicit
	}
	if pluginData != "" {
		path := ChosenFile(pluginData, sessionID)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 1<<20 {
			if data, err := os.ReadFile(path); err == nil {
				if chosen := oneLine(string(data)); visible(chosen) {
					return chosen
				}
			}
		}
	}
	name := ""
	parts := strings.Split(get("TMUX"), ",")
	if pane := get("TMUX_PANE"); len(parts) >= 3 && pane != "" && displayMessage != nil {
		socket := strings.Join(parts[:len(parts)-2], ",")
		pid := parts[len(parts)-2]
		if socket != "" && digits.MatchString(pid) {
			if reply, err := displayMessage(ctx, socket, pane, paneFormat); err == nil {
				name = paneTitle(reply, pid, owns)
			}
		}
	}
	if name == "" {
		name = oneLine(filepath.Base(directory))
		if directory == "" || !visible(name) {
			name = "session"
		}
	}
	id := []rune(sessionID)
	return name + " " + string(id[:min(len(id), 8)])
}

func paneTitle(reply, serverPID string, owns func(int) bool) string {
	parts := strings.Split(strings.TrimRight(reply, "\r\n"), "\t")
	if len(parts) < 6 || oneLine(parts[4]) != serverPID {
		return ""
	}
	panePID, err := strconv.Atoi(oneLine(parts[5]))
	if err != nil || panePID <= 0 || !owns(panePID) {
		return ""
	}
	name := oneLine(parts[3])
	if name == "" {
		name = oneLine(parts[0])
	}
	if !visible(name) || strings.HasPrefix(name, "#{") {
		return ""
	}
	window := oneLine(parts[1])
	automatic := oneLine(parts[2])
	if visible(window) && (automatic == "0" || automatic == "off") {
		return name + ":" + window
	}
	if digits.MatchString(name) {
		return ""
	}
	return name
}

func oneLine(value string) string {
	value = terminalEscape.ReplaceAllString(value, "")
	value = strings.Map(func(r rune) rune {
		switch {
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return -1
		case unicode.IsControl(r), r == 0xfeff:
			return ' '
		default:
			return r
		}
	}, value)
	return strings.Join(strings.Fields(value), " ")
}

func visible(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool {
		return r != 0x2800 && !unicode.IsSpace(r) && !unicode.IsControl(r) && !unicode.Is(unicode.Cf, r) && !unicode.Is(unicode.M, r) && !unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r)
	})
}
