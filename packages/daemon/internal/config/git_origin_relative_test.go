package config

import (
	"os"
	"path/filepath"
	"testing"
)

// `git_ca_file` is stored absolute, as state_dir is (TestAStateDirThatHoldsALineBreakIsRefused):
// resolved against the configuration file's directory and then made absolute against the working
// directory, so a file named by a relative path, as `legion start --config legion.yaml` names it,
// still gives provisioning's git, which runs in another directory, the bundle the operator named.
// A relative bundle of a file named by its base name, or by a path under the working directory,
// loads absolute under each loader, and an absolute bundle loads as written.
func TestTheGitOriginsBundleIsAbsoluteWhenTheFileIsNamedByARelativePath(t *testing.T) {
	// Not parallel: it changes the process's working directory (t.Chdir).
	for _, tc := range []struct {
		name string
		// under is the directory, inside the working directory, that holds the file, "" for the
		// working directory itself; ca is the value the file gives git_ca_file; and want is the
		// path the load stores, relative to the working directory where it is not absolute.
		under, ca, want string
	}{
		{name: "a relative bundle of a file named by its base name", ca: "certs/git-ca.pem", want: "certs/git-ca.pem"},
		{name: "a relative bundle of a file named under the working directory", under: "deploy", ca: "../certs/git-ca.pem", want: "certs/git-ca.pem"},
		{name: "an absolute bundle of a file named by a relative path", ca: "/etc/legion/git-ca.pem", want: "/etc/legion/git-ca.pem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, minimalFile+"git_base_url: https://git.example.test\ngit_ca_file: "+tc.ca+"\n")
			work := filepath.Dir(path)
			named := filepath.Base(path)
			if tc.under != "" {
				if err := os.Mkdir(filepath.Join(work, tc.under), 0o700); err != nil {
					t.Fatal(err)
				}
				named = filepath.Join(tc.under, named)
				if err := os.Rename(path, filepath.Join(work, named)); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(work)
			// The load makes the bundle absolute against the working directory as the process reads
			// it, as it makes state_dir.
			wd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if !filepath.IsAbs(want) {
				want = filepath.Join(wd, want)
			}
			for loader, load := range map[string]func(string, func(string) string) (Config, error){
				"Load": Load, "LoadForValidation": LoadForValidation, "LoadForLookup": LoadForLookup,
			} {
				cfg, err := load(named, noEnv)
				if err != nil {
					t.Fatalf("%s(%s): %v", loader, named, err)
				}
				if got := cfg.GitOrigin.CAFile; got != want {
					t.Errorf("%s(%s) stores git_ca_file %q as %q, want %q", loader, named, tc.ca, got, want)
				}
			}
		})
	}
}
