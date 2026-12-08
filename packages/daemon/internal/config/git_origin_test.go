package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// `git_base_url` and `git_ca_file` settle into one origin: neither key is GitHub, the zero origin
// every clone reached before the keys existed; a base must be an https URL with a host and nothing
// that would ride every clone's configuration, its trailing slash dropped; the bundle resolves
// against the file's directory as every path key does; and a bundle with no base is refused.
func TestTheGitOriginIsAnHTTPSBaseWithItsOptionalBundle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, lines string
		// want is the origin, where the configuration file's directory stands for {dir}.
		want    workspace.GitOrigin
		refused string
	}{
		{name: "neither"},
		{name: "a base alone", lines: "git_base_url: https://git.example.test/\n", want: workspace.GitOrigin{Base: "https://git.example.test"}},
		{
			name: "a base and an absolute bundle", lines: "git_base_url: https://git.example.test:8443/mirror\ngit_ca_file: /etc/legion/git-ca.pem\n",
			want: workspace.GitOrigin{Base: "https://git.example.test:8443/mirror", CAFile: "/etc/legion/git-ca.pem"},
		},
		{
			name: "a relative bundle, against the file's directory", lines: "git_base_url: https://git.example.test\ngit_ca_file: certs/git-ca.pem\n",
			want: workspace.GitOrigin{Base: "https://git.example.test", CAFile: "{dir}/certs/git-ca.pem"},
		},
		{name: "a bundle with no base", lines: "git_ca_file: /etc/legion/git-ca.pem\n", refused: "git_ca_file is set and git_base_url is not"},
		{name: "http", lines: "git_base_url: http://git.example.test\n", refused: "git_base_url must be an https:// URL"},
		{name: "user information", lines: "git_base_url: https://x-access-token:secret@git.example.test\n", refused: "git_base_url must not carry user information"},
		{name: "a query", lines: "git_base_url: https://git.example.test/?ref=main\n", refused: "git_base_url must not include a query string or fragment"},
		{name: "a fragment", lines: "git_base_url: https://git.example.test/#top\n", refused: "git_base_url must not include a query string or fragment"},
		{name: "no host", lines: "git_base_url: https:///acme\n", refused: "git_base_url names no host"},
		{name: "a blank base", lines: "git_base_url: \" \"\n", refused: "git_base_url must not be empty"},
		{name: "a blank bundle", lines: "git_base_url: https://git.example.test\ngit_ca_file: \" \"\n", refused: "git_ca_file must not be empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeConfigFile(t, minimalFile+tc.lines)
			cfg, err := Load(path, envMap(nil))
			if tc.refused != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.refused) {
					t.Fatalf("Load = %+v, %v; want a refusal beginning %q", cfg.GitOrigin, err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			want := tc.want
			want.CAFile = strings.ReplaceAll(want.CAFile, "{dir}", filepath.Dir(path))
			if cfg.GitOrigin != want {
				t.Errorf("GitOrigin = %+v, want %+v", cfg.GitOrigin, want)
			}
		})
	}
}
