package ghconfig

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// RenderAirlock adds the marker after every line Hosts wrote, so the token, the user, the protocol
// and the `users` block stay as gh reads them, and carries the rest of the render through: a pod's
// gh keeps reading its token from the marked file. AirlockOf reads the marker back, its targets
// lowercased, sorted and each once.
func TestRenderAirlockKeepsTheTokenAndGhsShape(t *testing.T) {
	const token = "ghs_airlock_render_token"
	expires := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	plain := Render(token, "implement", expires)
	plain.Owner, plain.Repositories = "acme", []string{"widget", "zeta"}
	marked := RenderAirlock(plain, Airlock{Profile: "GITHUB_WRITE", Targets: []string{"acme/zeta", "Acme/Widget", "acme/widget"}})

	if !strings.HasPrefix(marked.Hosts, Hosts(token)) || marked.Hosts == Hosts(token) {
		t.Fatalf("the marked hosts.yml =\n%s\nwant Hosts(token) whole, then the marker:\n%s", marked.Hosts, Hosts(token))
	}
	carried := marked
	carried.Hosts = plain.Hosts
	if !reflect.DeepEqual(carried, plain) {
		t.Errorf("RenderAirlock changed more than hosts.yml: %+v, want %+v", carried, plain)
	}
	if got, err := TokenFromHosts([]byte(marked.Hosts)); err != nil || got != token {
		t.Errorf("TokenFromHosts(the marked file) = %q, %v; want %q", got, err, token)
	}
	airlock, ok, err := AirlockOf([]byte(marked.Hosts))
	want := Airlock{Profile: "GITHUB_WRITE", Targets: []string{"acme/widget", "acme/zeta"}}
	if err != nil || !ok || !reflect.DeepEqual(airlock, want) {
		t.Errorf("AirlockOf(the marked file) = %+v, %t, %v; want %+v, true", airlock, ok, err, want)
	}
}

// The real gh reads a marked hosts.yml as its own: `gh auth token` prints the token, so a role's
// gh, its git through `gh auth git-credential`, and every tool that asks gh for the token keep the
// pod's lease while the marker is there.
func TestGhReadsTheTokenOfAMarkedFile(t *testing.T) {
	gh := ghBinary(t)
	const token = "ghs_airlock_gh_token"
	root := t.TempDir()
	dir := filepath.Join(root, "gh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marked := RenderAirlock(Render(token, "implement", time.Now().Add(time.Hour)), Airlock{Profile: "GITHUB_WRITE", Targets: []string{"acme/widget"}})
	for name, content := range map[string]string{HostsFile: marked.Hosts, ConfigFile: marked.Config} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "home")
	cmd := exec.Command(gh, "auth", "token")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"), "XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "GH_CONFIG_DIR=" + dir,
		"GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=", "GH_NO_UPDATE_NOTIFIER=1",
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("gh auth token: %v\nstderr:\n%s", err, stderr.String())
	}
	if string(out) != token+"\n" {
		t.Fatalf("gh auth token = %q, want %q", out, token+"\n")
	}
}

// A hosts.yml with no marker is no marker and no error, whether Hosts wrote it or gh wrote it
// before 2.40: the switch off is the key absent, which is how a rollback reaches every pod.
func TestAHostsFileWithoutTheKeyReadsAsNoMarker(t *testing.T) {
	for name, hosts := range map[string]string{
		"Hosts' own":    Hosts("ghs_unmarked_token"),
		"pre-2.40 gh's": "github.com:\n    oauth_token: ghs_unmarked_token\n    user: x-access-token\n    git_protocol: https\n",
	} {
		t.Run(name, func(t *testing.T) {
			airlock, ok, err := AirlockOf([]byte(hosts))
			if err != nil || ok || !reflect.DeepEqual(airlock, Airlock{}) {
				t.Fatalf("AirlockOf = %+v, %t, %v; want no marker and no error", airlock, ok, err)
			}
		})
	}
}

// A marker whose profile is no profile name, or that names no target or a target of no owner's
// shape, is refused naming the key: the keeper would hand each to agent-secrets as an argument.
// A file that does not parse is refused as TokenFromHosts refuses one.
func TestAirlockOfRefusesAMarkerTheKeeperCouldNotHandOn(t *testing.T) {
	marker := func(profile, targets string) string {
		return Hosts("ghs_refused_marker_token") + "    legion_airlock:\n        profile: " + profile + "\n        targets: " + targets + "\n"
	}
	for name, tc := range map[string]struct{ hosts, want string }{
		"an option for a profile": {marker(`"-x"`, "[acme/widget]"), `hosts.yml's legion_airlock names the profile "-x", which is no profile name`},
		"a lower-case profile":    {marker("github_write", "[acme/widget]"), `hosts.yml's legion_airlock names the profile "github_write", which is no profile name`},
		"no profile":              {marker(`""`, "[acme/widget]"), `hosts.yml's legion_airlock names the profile "", which is no profile name`},
		"no target":               {marker("GITHUB_WRITE", "[]"), "hosts.yml's legion_airlock names no target"},
		"an upper-case target":    {marker("GITHUB_WRITE", "[Acme/Widget]"), `hosts.yml's legion_airlock names the target "Acme/Widget", which is no owner or owner/repository`},
		"a path for a target":     {marker("GITHUB_WRITE", "[acme/widget/extra]"), `hosts.yml's legion_airlock names the target "acme/widget/extra", which is no owner or owner/repository`},
		"an option for a target":  {marker("GITHUB_WRITE", `["--wait"]`), `hosts.yml's legion_airlock names the target "--wait", which is no owner or owner/repository`},
		"a file that does not parse": {"github.com:\n    legion_airlock: [GITHUB_WRITE\n",
			"parse hosts.yml: the YAML does not parse at line 1"},
	} {
		t.Run(name, func(t *testing.T) {
			airlock, ok, err := AirlockOf([]byte(tc.hosts))
			if err == nil || err.Error() != tc.want || ok || !reflect.DeepEqual(airlock, Airlock{}) {
				t.Fatalf("AirlockOf = %+v, %t, %v; want the refusal %q", airlock, ok, err, tc.want)
			}
		})
	}
}
