package dispatchsettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

type testFile struct {
	Path    string  `json:"path"`
	Text    *string `json:"text,omitempty"`
	Dir     bool    `json:"dir,omitempty"`
	Symlink string  `json:"symlink,omitempty"`
	Mode    string  `json:"mode,omitempty"`
}

func testRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeTestFiles(t *testing.T, root string, files []testFile) {
	t.Helper()
	expand := func(value string) string { return strings.ReplaceAll(value, "${ROOT}", root) }
	for _, file := range files {
		full := filepath.Join(root, file.Path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		switch {
		case file.Dir:
			if err := os.MkdirAll(full, 0o755); err != nil {
				t.Fatal(err)
			}
		case file.Symlink != "":
			if err := os.Symlink(expand(file.Symlink), full); err != nil {
				t.Fatal(err)
			}
		default:
			text := ""
			if file.Text != nil {
				text = expand(*file.Text)
			}
			if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if file.Mode != "" {
			mode, err := strconv.ParseUint(file.Mode, 8, 32)
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Chmod(full, uint32(mode)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func testEnv(values map[string]string) Env {
	return Env{
		Lookup: func(name string) (string, bool) {
			value, ok := values[name]
			return value, ok
		},
		Environ: func() []string {
			out := []string{}
			for name, value := range values {
				out = append(out, name+"="+value)
			}
			return out
		},
	}
}

func sectionJSON(section dispatchSection) map[string]any {
	out := map[string]any{}
	if section.Enabled != nil {
		out["enabled"] = *section.Enabled
	}
	if section.ServerURL != nil {
		out["serverUrl"] = *section.ServerURL
	}
	if section.Token != nil {
		out["token"] = *section.Token
	}
	return out
}

func configJSON(config envoyConfig) any {
	if config.Failed {
		return map[string]any{"error": config.Error}
	}
	var checkout any
	if config.Checkout != nil {
		if config.Checkout.Invalid {
			checkout = map[string]any{"path": config.Checkout.Path, "error": config.Checkout.Error}
		} else {
			checkout = map[string]any{"path": config.Checkout.Path, "dispatch": sectionJSON(config.Checkout.Dispatch)}
		}
	}
	var missing any
	if config.Missing != nil {
		fields := map[string]any{"link": nil}
		if config.Missing.Link != nil {
			fields["link"] = *config.Missing.Link
		}
		if config.Missing.OldUserFileNotice != nil {
			fields["oldUserFileNotice"] = *config.Missing.OldUserFileNotice
		}
		missing = fields
	}
	return map[string]any{"dispatch": sectionJSON(config.Dispatch), "checkout": checkout, "missing": missing, "warnings": config.Warnings}
}

func normalJSON(t *testing.T, value any, root string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), root, "${ROOT}")), &decoded); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(decoded)
	return string(again)
}

func TestReadEnvoyConfigMatchesTheBunRecording(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "envoyfile_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string            `json:"name"`
		Files  []testFile        `json:"files"`
		Env    map[string]string `json:"env"`
		Chosen string            `json:"chosen"`
		Cwd    string            `json:"cwd"`
		Want   any               `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			root := testRoot(t)
			expand := func(value, fallback string) string {
				if value == "" {
					value = fallback
				}
				return strings.ReplaceAll(value, "${ROOT}", root)
			}
			writeTestFiles(t, root, c.Files)
			env := map[string]string{}
			for name, value := range c.Env {
				env[name] = expand(value, "")
			}
			if c.Name == "noperm" && os.Getuid() == 0 {
				t.Skip("root reads a file of mode 000")
			}
			got := readEnvoyConfig(expand(c.Chosen, "${ROOT}/home/.config/legion/envoy.json"), testEnv(env), expand(c.Cwd, "${ROOT}/work"))
			if got, want := normalJSON(t, configJSON(got), root), normalJSON(t, c.Want, root); got != want {
				t.Errorf("readEnvoyConfig:\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestMoveNoticeNamesAMountWhenTheDevicesDiffer(t *testing.T) {
	root := testRoot(t)
	device, ok := statDevice(root)
	procDevice, procOK := statDevice("/proc")
	if !ok || !procOK || device == procDevice {
		t.Skip("no second file system to compare with")
	}
	old := filepath.Join(root, "old", "envoy.json")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	got := moveNotice(old, "/proc/missing/deeper/envoy.json", "mv a b")
	want := old + " is not read, and is on another filesystem than /proc/missing/deeper/envoy.json (a mount): create /proc/missing/deeper/envoy.json, and move " + old + " on the machine that owns it"
	if got != want {
		t.Errorf("moveNotice:\n got %q\nwant %q", got, want)
	}
	if got := moveNotice(old, filepath.Join(root, "new", "envoy.json"), "mv a b"); got != old+" is not read: mv a b" {
		t.Errorf("moveNotice on one file system: %q", got)
	}
}

func TestShellQuote(t *testing.T) {
	for input, want := range map[string]string{
		"/a/b-c_d.e":    "/a/b-c_d.e",
		"a@b%c+d=e:f,g": "a@b%c+d=e:f,g",
		"":              "''",
		"my work":       "'my work'",
		"it's":          `'it'\''s'`,
		"é":             "'é'",
	} {
		if got := shellQuote(input); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestResolvePath(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		segments []string
		want     string
	}{
		{[]string{"/a/b/"}, "/a/b"},
		{[]string{"/a", "../b", "c"}, "/b/c"},
		{[]string{"/a", "/b", "c"}, "/b/c"},
		{[]string{"", ".envoy", "envoy.json"}, filepath.Join(wd, ".envoy", "envoy.json")},
		{[]string{"rel", "x"}, filepath.Join(wd, "rel", "x")},
		{[]string{"//a//b"}, "/a/b"},
	} {
		if got := resolvePath(c.segments...); got != c.want {
			t.Errorf("resolvePath(%q) = %q, want %q", c.segments, got, c.want)
		}
	}
}
