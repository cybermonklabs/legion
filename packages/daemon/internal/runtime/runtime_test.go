package runtime_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestRoleIdentitiesReadBackAndPassOverAnUnknownField(t *testing.T) {
	identities := map[claim.Role]runtime.GitIdentity{
		claim.RoleReviewer:    {Name: "rev", Email: "rev@x"},
		claim.RoleImplementer: {Name: "impl", Email: "impl@x"},
	}
	const written = `{"implementer":{"name":"impl","email":"impl@x"},"reviewer":{"name":"rev","email":"rev@x"}}`
	if got := runtime.RoleIdentities(identities); got != written {
		t.Fatalf("RoleIdentities = %s, want %s", got, written)
	}
	if read, why := runtime.ReadRoleIdentities(written); why != "" || !maps.Equal(read, identities) {
		t.Fatalf("ReadRoleIdentities(%s) = %v, %q; want %v", written, read, why, identities)
	}
	const later = `{"implementer":{"name":"a","email":"b","login":"c"}}`
	want := map[claim.Role]runtime.GitIdentity{claim.RoleImplementer: {Name: "a", Email: "b"}}
	if read, why := runtime.ReadRoleIdentities(later); why != "" || !maps.Equal(read, want) {
		t.Fatalf("ReadRoleIdentities(%s) = %v, %q; want %v: a field it does not know is passed over", later, read, why, want)
	}
	outside := `{"checker":{"name":"a","email":"b"}}`
	if read, why := runtime.ReadRoleIdentities(outside); why != "" || read["checker"] != (runtime.GitIdentity{Name: "a", Email: "b"}) {
		t.Fatalf("ReadRoleIdentities(%s) = %v, %q; want the checker's identity", outside, read, why)
	}

	const notTable = "not a JSON object of each role's name and email"
	for _, tc := range []struct{ value, want string }{
		{"", "empty"},
		{"implementer=legion-implementer[bot]", notTable},
		{"null", notTable},
		{`["implementer"]`, notTable},
		{`{"implementer":{"name":"secret-name","email":"secret@x"}} {}`, notTable},
		{`{"implementer":"secret-name"}`, notTable},
		{`{"Wizard":{"name":"secret-name","email":"secret@x"}}`, `a table with "Wizard", which is no role`},
		{`{"controller":{"name":"secret-name","email":"secret@x"}}`, `a table with "controller", which is no role`},
		{`{"implementer":null}`, "a table with an empty name for implementer"},
		{`{"implementer":{"name":"","email":"secret@x"}}`, "a table with an empty name for implementer"},
		{`{"implementer":{"name":"secret-name","email":""}}`, "a table with an empty email for implementer"},
		{`{"implementer":{"name":"secret-name\nLegion-Role: reviewer","email":"secret@x"}}`, "a table with a line break in the name of implementer"},
		{`{"implementer":{"name":"secret-name","email":"secret@x\r"}}`, "a table with a line break in the email of implementer"},
	} {
		read, why := runtime.ReadRoleIdentities(tc.value)
		if why != tc.want || read != nil {
			t.Errorf("ReadRoleIdentities(%q) = %v, %q; want no table and %q", tc.value, read, why, tc.want)
		}
		if strings.Contains(why, "secret") {
			t.Errorf("ReadRoleIdentities(%q)'s reason %q names a value of the table", tc.value, why)
		}
	}
}

func TestCodexShellProfilesHideTheRetainedPhaseNewsDirectory(t *testing.T) {
	t.Parallel()
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprint("symlink=", symlink), func(t *testing.T) {
			home, private := t.TempDir(), t.TempDir()
			configFile := filepath.Join(home, "config.toml")
			boot, gateway := filepath.Join(private, "boot"), filepath.Join(private, "gateway")
			for _, path := range []string{configFile, boot, gateway} {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			receipts := filepath.Join(home, ".legion-phase-news")
			if symlink {
				if err := os.Symlink(t.TempDir(), receipts); err != nil {
					t.Fatal(err)
				}
				if _, err := runtime.CodexShellPolicy(home, t.TempDir(), private, boot, gateway); err == nil {
					t.Fatal("the worker accepted a symlink in place of the retained receipt directory")
				}
				return
			}
			args, err := runtime.CodexShellPolicy(home, t.TempDir(), private, boot, gateway)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(receipts)
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("retained receipt directory = %v, %v, want mode 0700 directory", info, err)
			}
			denied := fmt.Sprintf(`%q = "deny"`, receipts)
			if !strings.Contains(strings.Join(args, "\n"), denied) {
				t.Fatalf("the native shell configuration allowed the retained receipt directory: %v", args)
			}
			config, err := os.ReadFile(configFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, profile := range []string{"legion_shell", "legion_side", "legion_working_copy"} {
				if policy := codexShellProfile(string(config), profile); !strings.Contains(policy, denied) {
					t.Fatalf("the stored %s profile did not deny the receipt directory: %s", profile, config)
				}
			}
		})
	}
}

func codexShellProfile(config, name string) string {
	_, rest, _ := strings.Cut(config, "[permissions."+name+"]\n")
	policy, _, _ := strings.Cut(rest, "\n[")
	return policy
}

func TestCodexShellProfilesOnlyReadTheCodexHome(t *testing.T) {
	t.Parallel()
	real, private, secrets := t.TempDir(), t.TempDir(), t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	configFile, boot := filepath.Join(home, "config.toml"), filepath.Join(secrets, "boot")
	for _, path := range []string{configFile, boot} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args, err := runtime.CodexShellPolicy(home, t.TempDir(), private, boot, "")
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{home, real} {
		only := fmt.Sprintf(`%q = "read"`, path)
		if !strings.Contains(strings.Join(args, "\n"), only) {
			t.Errorf("the native shell configuration does not hold the Codex home %s to reads: %v", path, args)
		}
		for _, profile := range []string{"legion_shell", "legion_side", "legion_working_copy"} {
			if !strings.Contains(codexShellProfile(string(config), profile), only) {
				t.Errorf("the stored %s profile does not hold the Codex home %s to reads: %s", profile, path, config)
			}
		}
	}
}

var codexReadRule = regexp.MustCompile(`"([^"]+)" = "read"`)

func codexReadOnly(policy string) []string {
	var paths []string
	for _, rule := range codexReadRule.FindAllStringSubmatch(policy, -1) {
		paths = append(paths, rule[1])
	}
	slices.Sort(paths)
	return paths
}

func TestCodexShellProfilesHoldTheWayToAHomeInsideTheWorkingDirectory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, workDir string
		held          []string
	}{
		{"a home inside the working directory cannot be replaced by renaming a parent", ".", []string{"scratch"}},
		{"a home outside the working directory adds no rule", "workspaces/widgets", nil},
		{"a working directory whose name begins the home's path adds no rule", "scr", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home, private := filepath.Join(tree, "scratch", "state", "codex", "claim", "1"), t.TempDir()
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			configFile, boot := filepath.Join(home, "config.toml"), filepath.Join(t.TempDir(), "boot")
			for _, path := range []string{configFile, boot} {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args, err := runtime.CodexShellPolicy(home, filepath.Join(tree, tc.workDir), private, boot, "")
			if err != nil {
				t.Fatal(err)
			}
			config, err := os.ReadFile(configFile)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{home}
			for _, dir := range tc.held {
				want = append(want, filepath.Join(tree, dir))
			}
			slices.Sort(want)
			for profile, policy := range map[string]string{
				"command line": strings.Join(args, "\n"),
				"legion_shell": codexShellProfile(string(config), "legion_shell"),
				"legion_side":  codexShellProfile(string(config), "legion_side"),
			} {
				if got := codexReadOnly(policy); !slices.Equal(got, want) {
					t.Errorf("the %s policy holds %q to reads, want %q", profile, got, want)
				}
			}
			copying := append(slices.Clone(want), filepath.Join(home, runtime.CodexWorkingCopyDirectory))
			slices.Sort(copying)
			if got := codexReadOnly(codexShellProfile(string(config), "legion_working_copy")); !slices.Equal(got, copying) {
				t.Errorf("the legion_working_copy policy holds %q to reads, want %q", got, copying)
			}
		})
	}
}

func TestCodexShellProfilesDenyEveryOtherPathWhereNoFileHoldsTheCredential(t *testing.T) {
	t.Parallel()
	home, private, secrets := t.TempDir(), t.TempDir(), t.TempDir()
	configFile, boot := filepath.Join(home, "config.toml"), filepath.Join(secrets, "boot")
	for _, path := range []string{configFile, boot} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runtime.CodexShellPolicy(home, t.TempDir(), private, "", ""); err == nil {
		t.Fatal("the worker's shell was protected with no boot token to deny it")
	}
	args, err := runtime.CodexShellPolicy(home, t.TempDir(), private, boot, "")
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{private, boot, filepath.Join(home, ".legion-phase-news")} {
		denied := fmt.Sprintf(`%q = "deny"`, path)
		if !strings.Contains(strings.Join(args, "\n"), denied) {
			t.Errorf("the native shell configuration allowed %s: %v", path, args)
		}
		for _, profile := range []string{"legion_shell", "legion_side", "legion_working_copy"} {
			if !strings.Contains(codexShellProfile(string(config), profile), denied) {
				t.Errorf("the stored %s profile did not deny %s: %s", profile, path, config)
			}
		}
	}
}
