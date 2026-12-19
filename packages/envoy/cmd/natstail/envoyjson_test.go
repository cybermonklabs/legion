package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// envoyJSONSet is the fixture set of envoy.json cases, from the repository root.
const envoyJSONSet = "packages/contracts/fixtures/envoy-json"

// envoyJSONCase is one case of the fixture set: an envoy.json, and the NATS URLs and refusals
// Dispatch's config.Load gives for it as the user file, which natsServers must give too.
type envoyJSONCase struct {
	name     string
	file     []byte
	NatsURLs []string `json:"natsUrls"`
	Issues   []string `json:"issues"`
}

// envoyJSONCases reads every case of the fixture set. The set is found from the repository root:
// under Bazel the root of the test's runfiles (testcheckout.Runfile), which holds the files the
// target declares and no other; under go test the checkout's root, the directory above the
// package that holds .git or .jj.
func envoyJSONCases(t *testing.T) []envoyJSONCase {
	t.Helper()
	root := testcheckout.Runfile("")
	if root == "" {
		root = checkoutRoot(t)
	}
	set := filepath.Join(root, envoyJSONSet)
	entries, err := os.ReadDir(set)
	if err != nil {
		t.Fatalf("read the envoy.json fixture set: %v", err)
	}
	var cases []envoyJSONCase
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		c := envoyJSONCase{name: entry.Name()}
		if c.file, err = os.ReadFile(filepath.Join(set, c.name, "envoy.json")); err != nil {
			t.Fatalf("case %s: %v", c.name, err)
		}
		want, err := os.ReadFile(filepath.Join(set, c.name, "want.json"))
		if err != nil {
			t.Fatalf("case %s: %v", c.name, err)
		}
		if err := json.Unmarshal(want, &c); err != nil {
			t.Fatalf("case %s: want.json: %v", c.name, err)
		}
		cases = append(cases, c)
	}
	if len(cases) == 0 {
		t.Fatalf("the envoy.json fixture set %s holds no case", set)
	}
	return cases
}

// checkoutRoot is the directory above the test's package that holds .git or .jj.
func checkoutRoot(t *testing.T) string {
	t.Helper()
	here := testcheckout.Dir(t)
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no repository root above %s", here)
		}
		directory = parent
	}
}

// environment is the environment natsServers reads holding exactly values: a key present is set,
// even when its value is empty, as os.LookupEnv answers.
func environment(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, set := values[key]
		return value, set
	}
}

// userFile is the user envoy.json under home when XDG_CONFIG_HOME is unset.
func userFile(home string) string {
	return filepath.Join(home, ".config", "legion", "envoy.json")
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// natstail reads envoy.natsUrls as Dispatch's config.Load reads it, and refuses what that loader
// refuses of the file's envoy key, in the same words: each case of the fixture set, which
// internal/dispatch/config's TestLoadReadsEachEnvoyJSONCase holds Load to, is the user file here.
func TestNATSServersReadEachEnvoyJSONCaseAsDispatchsLoaderDoes(t *testing.T) {
	t.Parallel()
	for _, c := range envoyJSONCases(t) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			path := userFile(home)
			writeFile(t, path, string(c.file))
			urls, err := natsServers(environment(nil), home, statDevice)
			if len(c.Issues) == 0 {
				if err != nil {
					t.Fatalf("natsServers: %v, want %q", err, c.NatsURLs)
				}
				if !slices.Equal(urls, c.NatsURLs) {
					t.Fatalf("natsServers = %q, want %q", urls, c.NatsURLs)
				}
				return
			}
			var invalid *invalidFileError
			if !errors.As(err, &invalid) {
				t.Fatalf("natsServers = %q, %v; want %s refused with %q", urls, err, path, c.Issues)
			}
			if invalid.path != path || !slices.Equal(invalid.issues, c.Issues) || urls != nil {
				t.Fatalf("natsServers = %q, %+v; want %s refused with %q", urls, invalid, path, c.Issues)
			}
		})
	}
}

func TestNATSServersReadTheUserFileUnderXDGConfigHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	configHome := t.TempDir()
	writeFile(t, filepath.Join(configHome, "legion", "envoy.json"), `{"envoy": {"natsUrls": ["nats://xdg:4222"]}}`)
	writeFile(t, userFile(home), `{"envoy": {"natsUrls": ["nats://home:4222"]}}`)
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{name: "set", values: map[string]string{"XDG_CONFIG_HOME": configHome}, want: "nats://xdg:4222"},
		{name: "unset", want: "nats://home:4222"},
		{name: "set but empty", values: map[string]string{"XDG_CONFIG_HOME": ""}, want: "nats://home:4222"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			urls, err := natsServers(environment(tc.values), home, statDevice)
			if err != nil {
				t.Fatalf("natsServers: %v", err)
			}
			if got := strings.Join(urls, ","); got != tc.want {
				t.Fatalf("natsServers = %q, want %q", got, tc.want)
			}
		})
	}
}

// A relative XDG_CONFIG_HOME names no directory the XDG spec lets anything use, so natstail refuses
// it, as Dispatch's loader does, rather than read a file found from wherever it started.
func TestNATSServersRefuseARelativeXDGConfigHome(t *testing.T) {
	t.Parallel()
	_, err := natsServers(environment(map[string]string{"XDG_CONFIG_HOME": "relative"}), t.TempDir(), statDevice)
	if want := `XDG_CONFIG_HOME is "relative", which is not an absolute path`; err == nil || err.Error() != want {
		t.Fatalf("natsServers: %v, want %q", err, want)
	}
}

// The OpenCode-era user file is not read. While it is the only user file beside the current one's
// directory, natstail refuses, naming both paths and the move, whatever NATS_URLS says; the move
// is no mv where the two directories are on different devices. Once the new file exists the old
// one is ignored, and an XDG_CONFIG_HOME naming another directory is not where the old file
// belongs, so nothing refuses there.
func TestNATSServersRefuseTheOldUserFile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	oldPath := filepath.Join(home, ".config", "opencode", "envoy.json")
	writeFile(t, oldPath, `{"natsUrls": ["nats://old:4222"]}`)
	newPath := userFile(home)
	for _, tc := range []struct {
		name     string
		values   map[string]string
		deviceOf func(string) (uint64, bool)
		want     string
	}{
		{name: "no environment", deviceOf: statDevice,
			want: oldPath + " is not read: mkdir -p " + filepath.Dir(newPath) + " && mv " + oldPath + " " + newPath},
		{name: "XDG_CONFIG_HOME is ~/.config", values: map[string]string{"XDG_CONFIG_HOME": filepath.Join(home, ".config") + "/"}, deviceOf: statDevice,
			want: oldPath + " is not read: mkdir -p " + filepath.Dir(newPath) + " && mv " + oldPath + " " + newPath},
		{name: "NATS_URLS set", values: map[string]string{"NATS_URLS": "nats://environment:4222"}, deviceOf: statDevice,
			want: oldPath + " is not read: mkdir -p " + filepath.Dir(newPath) + " && mv " + oldPath + " " + newPath},
		{name: "another device", deviceOf: func(directory string) (uint64, bool) {
			if directory == filepath.Dir(oldPath) {
				return 1, true
			}
			return 2, true
		}, want: oldPath + " is not read, and is on another filesystem than " + newPath + " (a mount): create " + newPath + ", and move " + oldPath + " on the machine that owns it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := natsServers(environment(tc.values), home, tc.deviceOf)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("natsServers: %v, want %q", err, tc.want)
			}
		})
	}

	urls, err := natsServers(environment(map[string]string{"XDG_CONFIG_HOME": t.TempDir()}), home, statDevice)
	if err != nil || urls != nil {
		t.Fatalf("natsServers under another XDG_CONFIG_HOME = %q, %v; want nothing from the old file", urls, err)
	}
	second := t.TempDir()
	writeFile(t, filepath.Join(second, ".config", "opencode", "envoy.json"), `{"natsUrls": ["nats://old:4222"]}`)
	writeFile(t, userFile(second), `{"envoy": {"natsUrls": ["nats://new:4222"]}}`)
	urls, err = natsServers(environment(nil), second, statDevice)
	if err != nil || strings.Join(urls, ",") != "nats://new:4222" {
		t.Fatalf("natsServers with both files = %q, %v; want the new file's", urls, err)
	}
}

// NATS_URLS, where it is set, names the servers whatever the file says, and an empty entry of it
// is refused by its position, never quoting the value: a URL's userinfo is where a person writes a
// credential.
func TestNATSURLSOverridesTheFile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, userFile(home), `{"envoy": {"natsUrls": ["nats://file:4222"]}}`)
	urls, err := natsServers(environment(map[string]string{"NATS_URLS": " nats://one:4222 ,nats://two:4222"}), home, statDevice)
	if err != nil || strings.Join(urls, ",") != "nats://one:4222,nats://two:4222" {
		t.Fatalf("natsServers = %q, %v; want NATS_URLS' two, trimmed", urls, err)
	}
	const madeUp = "madeUpNatsPassword"
	_, err = natsServers(environment(map[string]string{"NATS_URLS": "nats://legion:" + madeUp + "@one:4222,"}), home, statDevice)
	if want := "NATS_URLS entry 2 of 2 is empty (expected a comma-separated list of NATS URLs)"; err == nil || err.Error() != want {
		t.Fatalf("natsServers: %v, want %q", err, want)
	}
}

// A file that is not JSON is refused by its line and column, and the refusal quotes none of it.
func TestNATSServersRefuseMalformedJSONWithoutQuotingIt(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	path := userFile(home)
	writeFile(t, path, "{\n  \"envoy\": {\"token\": hunter2secret}\n}")
	_, err := natsServers(environment(nil), home, statDevice)
	var invalid *invalidFileError
	if want := ": invalid JSON at line 2, column 22"; !errors.As(err, &invalid) || invalid.path != path || !slices.Equal(invalid.issues, []string{want}) {
		t.Fatalf("natsServers: %v, want %s refused with %q", err, path, want)
	}
	if want := "invalid config " + path + ": : invalid JSON at line 2, column 22"; err.Error() != want {
		t.Fatalf("natsServers: %q, want %q", err, want)
	}
}

// No user file, or a path to it through a regular file, is no servers and no refusal.
func TestNATSServersWithoutAUserFileAreNone(t *testing.T) {
	t.Parallel()
	urls, err := natsServers(environment(nil), t.TempDir(), statDevice)
	if err != nil || urls != nil {
		t.Fatalf("natsServers with no file = %q, %v; want none", urls, err)
	}
	configHome := t.TempDir()
	writeFile(t, filepath.Join(configHome, "legion"), "a file where the directory goes")
	urls, err = natsServers(environment(map[string]string{"XDG_CONFIG_HOME": configHome}), t.TempDir(), statDevice)
	if err != nil || urls != nil {
		t.Fatalf("natsServers through a regular file = %q, %v; want none", urls, err)
	}
}
