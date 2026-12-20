package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// natsServers is the NATS servers natstail connects to: envoy.natsUrls of the user's envoy.json,
// ${XDG_CONFIG_HOME:-<home>/.config}/legion/envoy.json, or NATS_URLS where environment sets it. It
// finds that file, reads that key and refuses what it refuses as Dispatch's loader does
// (internal/dispatch/config's Load), in the same words, so one envoy.json gives both programs the
// same servers or the same refusal; the fixture set packages/contracts/fixtures/envoy-json holds
// both to that. It reads nothing else of the file, and no checkout's file: those hold the dispatch
// section, which natstail does not use.
//
// environment answers as os.LookupEnv does. An XDG_CONFIG_HOME that is not an absolute path is
// refused. A missing user file is no servers, except that while the user file is
// <home>/.config/legion/envoy.json, a file still at its OpenCode-era path beside it,
// <home>/.config/opencode/envoy.json, is refused, naming both and the move (moveFix, which compares
// the two directories' devices through deviceOf).
func natsServers(environment func(string) (string, bool), home string, deviceOf func(string) (uint64, bool)) ([]string, error) {
	configHome, _ := environment("XDG_CONFIG_HOME")
	switch {
	case configHome == "":
		configHome = filepath.Join(home, ".config")
	case !filepath.IsAbs(configHome):
		return nil, fmt.Errorf("XDG_CONFIG_HOME is %q, which is not an absolute path", configHome)
	}
	userPath := filepath.Join(configHome, "legion", "envoy.json")
	var urls []string
	data, err := os.ReadFile(userPath)
	switch {
	case err == nil:
		var issues []string
		if urls, issues = readEnvoyKey(data); len(issues) > 0 {
			return nil, &invalidFileError{path: userPath, issues: issues}
		}
	case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
		return nil, err
	case userPath == filepath.Join(home, ".config", "legion", "envoy.json"):
		if err := refuseOpenCodeUserFile(filepath.Join(home, ".config", "opencode", "envoy.json"), userPath, deviceOf); err != nil {
			return nil, err
		}
	}
	if raw, set := environment("NATS_URLS"); set {
		overridden, err := splitNATSURLs(raw)
		if err != nil {
			return nil, fmt.Errorf("NATS_URLS %w (expected a comma-separated list of NATS URLs)", err)
		}
		urls = overridden
	}
	return urls, nil
}

// invalidFileError is a user file natstail refuses, worded as Dispatch's loader words its refusal
// of the same file (config.InvalidConfigError).
type invalidFileError struct {
	path   string
	issues []string
}

func (e *invalidFileError) Error() string {
	return fmt.Sprintf("invalid config %s: %s", e.path, strings.Join(e.issues, "; "))
}

// envoyKeys are the keys an envoy section may hold.
var envoyKeys = []string{"enabled", "url", "natsUrls", "token", "natsSeed", "natsAuth", "inbound"}

// readEnvoyKey reads envoy.natsUrls of a user file's bytes, trimmed, or what refuses the file: a
// file that is no JSON object, the top-level natsUrls, which is envoy.natsUrls, and an envoy
// section that is no object, holds a key it may not hold or a value of the wrong type, names a url
// that is not an http(s) URL with a host, or an empty NATS URL. JSON null is no value for any key.
func readEnvoyKey(data []byte) ([]string, []string) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, []string{jsonError(data, err)}
	}
	if raw == nil {
		return nil, []string{": Expected object"}
	}
	var issues []string
	if _, ok := raw["natsUrls"]; ok {
		issues = append(issues, "natsUrls: no longer read; write it as envoy.natsUrls")
	}
	section, ok := raw["envoy"]
	if !ok {
		return nil, issues
	}
	var envoy map[string]json.RawMessage
	if isNull(section) || json.Unmarshal(section, &envoy) != nil {
		return nil, append(issues, "envoy: Expected object")
	}
	for _, key := range slices.Sorted(maps.Keys(envoy)) {
		if !slices.Contains(envoyKeys, key) {
			issues = append(issues, "envoy."+key+": Unrecognized key")
		}
	}
	if v, ok := envoy["enabled"]; ok {
		var enabled bool
		issues = append(issues, checkType("envoy.enabled", "boolean", v, &enabled)...)
	}
	if v, ok := envoy["url"]; ok {
		issues = append(issues, checkURL("envoy.url", v)...)
	}
	var urls []string
	if v, ok := envoy["natsUrls"]; ok {
		issues = append(issues, checkType("envoy.natsUrls", "string array", v, &urls)...)
		for i, natsURL := range urls {
			urls[i] = strings.TrimSpace(natsURL)
			if urls[i] == "" {
				issues = append(issues, fmt.Sprintf("envoy.natsUrls.%d: must not be empty", i))
			}
		}
	}
	for _, key := range []string{"token", "natsSeed", "natsAuth", "inbound"} {
		if v, ok := envoy[key]; ok {
			var s string
			issues = append(issues, checkType("envoy."+key, "string", v, &s)...)
		}
	}
	if len(issues) > 0 {
		return nil, issues
	}
	return urls, nil
}

// isNull reports a JSON null.
func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// checkType refuses a value that is null or does not decode into into.
func checkType(field, want string, raw json.RawMessage, into any) []string {
	if isNull(raw) || json.Unmarshal(raw, into) != nil {
		return []string{field + ": Expected " + want}
	}
	return nil
}

// checkURL refuses a value that is not an absolute http or https URL with a host.
func checkURL(field string, raw json.RawMessage) []string {
	var s string
	if issues := checkType(field, "string", raw, &s); issues != nil {
		return issues
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return []string{field + ": must be an http or https URL"}
	}
	return nil
}

// jsonError describes why data is not a JSON object without quoting it: a syntax error by its line
// and column, since the decoder's message quotes the character it stopped at, which can be the
// start of an unquoted token or seed.
func jsonError(data []byte, err error) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return ": Expected object"
	}
	// Offset counts the byte the decoder stopped at; the position named is that byte's.
	before := data[:max(0, min(int(syntax.Offset)-1, len(data)))]
	line := bytes.Count(before, []byte("\n")) + 1
	column := len(before) - bytes.LastIndexByte(before, '\n')
	return fmt.Sprintf(": invalid JSON at line %d, column %d", line, column)
}

// splitNATSURLs is raw split on its commas, each entry trimmed; an empty entry is refused by its
// position alone, since a URL's userinfo is where a person writes a credential.
func splitNATSURLs(raw string) ([]string, error) {
	values := strings.Split(raw, ",")
	for i, value := range values {
		values[i] = strings.TrimSpace(value)
		if values[i] == "" {
			return nil, fmt.Errorf("entry %d of %d is empty", i+1, len(values))
		}
	}
	return values, nil
}

// refuseOpenCodeUserFile refuses a user file still at oldPath, which nothing reads, while none is
// at userPath, naming both and what to do (moveFix).
func refuseOpenCodeUserFile(oldPath, userPath string, deviceOf func(string) (uint64, bool)) error {
	_, err := os.Stat(oldPath)
	switch {
	case err == nil:
		return errors.New(moveFix(oldPath, userPath, deviceOf))
	case errors.Is(err, fs.ErrNotExist):
		return nil
	default:
		return fmt.Errorf("check for the unread %s: %w", oldPath, err)
	}
}

// moveFix is what to do with oldPath, which is not read, so that newPath holds it: the mv, unless
// the old file's directory and the nearest existing ancestor of the new file's directory are on
// different devices (as for a directory an agent box bind-mounts from its host). There a mv would
// move the host's file into the box's own filesystem, so it names the file to create and says to
// move the old one on the machine that owns it, with no command.
func moveFix(oldPath, newPath string, deviceOf func(string) (uint64, bool)) string {
	oldDevice, oldKnown := deviceOf(filepath.Dir(oldPath))
	ancestor := filepath.Dir(newPath)
	newDevice, newKnown := deviceOf(ancestor)
	for !newKnown && filepath.Dir(ancestor) != ancestor {
		ancestor = filepath.Dir(ancestor)
		newDevice, newKnown = deviceOf(ancestor)
	}
	if oldKnown && newKnown && oldDevice != newDevice {
		return oldPath + " is not read, and is on another filesystem than " + newPath + " (a mount): create " + newPath + ", and move " + oldPath + " on the machine that owns it"
	}
	return oldPath + " is not read: mkdir -p " + filepath.Dir(newPath) + " && mv " + oldPath + " " + newPath
}

// statDevice is the device stat gives for directory, false when it cannot be read.
func statDevice(directory string) (uint64, bool) {
	info, err := os.Stat(directory)
	if err != nil {
		return 0, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(stat.Dev), true //nolint:unconvert // Dev is int32 on darwin
}
