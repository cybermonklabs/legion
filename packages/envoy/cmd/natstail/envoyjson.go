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

type invalidFileError struct {
	path   string
	issues []string
}

func (e *invalidFileError) Error() string {
	return fmt.Sprintf("invalid config %s: %s", e.path, strings.Join(e.issues, "; "))
}

var envoyKeys = []string{"enabled", "url", "natsUrls", "nativeNatsUrls", "token", "natsSeed", "natsAuth", "inbound"}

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
	servers := map[string][]string{}
	for _, key := range []string{"natsUrls", "nativeNatsUrls"} {
		v, ok := envoy[key]
		if !ok {
			continue
		}
		var urls []string
		issues = append(issues, checkType("envoy."+key, "string array", v, &urls)...)
		for i, natsURL := range urls {
			urls[i] = strings.TrimSpace(natsURL)
			if urls[i] == "" {
				issues = append(issues, fmt.Sprintf("envoy.%s.%d: must not be empty", key, i))
			}
		}
		servers[key] = urls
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
	return servers["natsUrls"], nil
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func checkType(field, want string, raw json.RawMessage, into any) []string {
	if isNull(raw) || json.Unmarshal(raw, into) != nil {
		return []string{field + ": Expected " + want}
	}
	return nil
}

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

func jsonError(data []byte, err error) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return ": Expected object"
	}
	before := data[:max(0, min(int(syntax.Offset)-1, len(data)))]
	line := bytes.Count(before, []byte("\n")) + 1
	column := len(before) - bytes.LastIndexByte(before, '\n')
	return fmt.Sprintf(": invalid JSON at line %d, column %d", line, column)
}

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
