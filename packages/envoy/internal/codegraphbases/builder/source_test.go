package builder

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureRepo = "github.com/example/source"

func TestCheckoutSourceFetchesExactShallowCommit(t *testing.T) {
	origin, first, requested, latest := sourceFixture(t)
	installGitFixtureTransport(t, origin)
	target := filepath.Join(t.TempDir(), "checkout")
	if err := CheckoutSource(t.Context(), SourceInputs{Repo: fixtureRepo, Commit: requested, Dir: target}); err != nil {
		t.Fatal(err)
	}
	assertFixtureCheckout(t, target, first, requested, latest)
}

func TestCheckoutSourcePreinstallsBundleShallowBoundary(t *testing.T) {
	origin, first, requested, latest := sourceFixture(t)
	root := t.TempDir()
	staged := filepath.Join(root, "staged")
	sourceFixtureGit(t, root, "init", "-q", staged)
	sourceFixtureGit(t, staged, "fetch", "--depth=1", "file://"+origin, requested)
	sourceFixtureGit(t, staged, "update-ref", "refs/heads/staged", requested)
	bundle := filepath.Join(root, "staged.bundle")
	sourceFixtureGit(t, staged, "bundle", "create", bundle, "refs/heads/staged")

	control := filepath.Join(root, "unprepared")
	sourceFixtureGit(t, root, "init", "-q", control)
	cmd := exec.CommandContext(t.Context(), "git", "-C", control, "fetch", bundle, "refs/heads/staged")
	if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), first) {
		t.Fatalf("fetch without a shallow boundary returned %v, %s", err, output)
	}

	target := filepath.Join(root, "checkout")
	if err := CheckoutSource(t.Context(), SourceInputs{
		Repo: fixtureRepo, Commit: requested, Dir: target, BundlePath: bundle,
		BrokerURL: "https://broker.invalid",
	}); err != nil {
		t.Fatal(err)
	}
	assertFixtureCheckout(t, target, first, requested, latest)
	shallow := sourceFixtureGit(t, target, "rev-parse", "--path-format=absolute", "--git-path", "shallow")
	boundary, err := os.ReadFile(shallow)
	if err != nil || string(boundary) != requested+"\n" {
		t.Fatalf("shallow boundary = %q, %v; want only %q", boundary, err, requested)
	}
	wrongTarget := filepath.Join(root, "wrong-target")
	if err := CheckoutSource(t.Context(), SourceInputs{
		Repo: fixtureRepo, Commit: latest, Dir: wrongTarget, BundlePath: bundle,
	}); err == nil {
		t.Fatal("accepted a bundle that does not contain the requested commit")
	}
}

func TestCheckoutSourceRequestsOnlyScopedBrokerCredential(t *testing.T) {
	origin, first, requested, latest := sourceFixture(t)
	bin := installGitFixtureTransport(t, origin)
	broker := `#!/bin/sh
set -eu
[ "$AGENT_SECRETS_URL" = 'https://broker.invalid' ]
[ "$1 $2 $3" = 'GITHUB_CODEGRAPH_BASES_READ --target example/source' ]
[ "${GITHUB_CODEGRAPH_BASES_READ+x}${GH_TOKEN+x}${GIT_TRACE+x}" = '' ]
shift 3
[ "$1" = '--reason' ] && [ -n "$2" ]
shift 2
[ "$1 $2 $3" = '--wait 0s --' ]
shift 3
[ "${1##*/}" = git ]
case " $* " in *' fetch '*' --depth=1 '*"` + requested + ` "*) ;; *) exit 1;; esac
GITHUB_CODEGRAPH_BASES_READ=synthetic-fixture-token exec "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(broker), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_CODEGRAPH_BASES_READ", "synthetic-ambient-token")
	t.Setenv("GH_TOKEN", "synthetic-other-ambient-token")
	t.Setenv("GIT_TRACE", "1")
	in := SourceInputs{Repo: fixtureRepo, Commit: requested, Dir: filepath.Join(t.TempDir(), "checkout"), BrokerURL: "https://broker.invalid"}
	if err := CheckoutSource(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	assertFixtureCheckout(t, in.Dir, first, requested, latest)
	configPath := sourceFixtureGit(t, in.Dir, "rev-parse", "--path-format=absolute", "--git-path", "config")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "token") || strings.Contains(string(config), "credential") {
		t.Fatalf("the checkout persisted authentication settings: %s", config)
	}

	bad := "#!/bin/sh\nprintf '%s\\n' synthetic-fixture-token\nprintf '%s\\n' synthetic-fixture-token >&2\nexit 77\n"
	if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(bad), 0700); err != nil {
		t.Fatal(err)
	}
	in.Dir = filepath.Join(t.TempDir(), "refused")
	err = CheckoutSource(t.Context(), in)
	if err == nil || strings.Contains(err.Error(), "synthetic-fixture-token") {
		t.Fatalf("broker failure error = %v, want failure without credential output", err)
	}
}

func TestCheckoutSourceRefusesBroadBrokerCredentialBeforeRequestingIt(t *testing.T) {
	origin, _, requested, _ := sourceFixture(t)
	bin := installGitFixtureTransport(t, origin)
	marker := filepath.Join(bin, "requested-profile")
	broker := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$1\" > %q\nexit 1\n", marker)
	if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(broker), 0700); err != nil {
		t.Fatal(err)
	}
	err := CheckoutSource(t.Context(), SourceInputs{
		Repo: fixtureRepo, Commit: requested, Dir: filepath.Join(t.TempDir(), "checkout"),
		BrokerURL: "https://broker.invalid", BrokerProfile: "GITHUB_READ",
	})
	if body, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Fatalf("broker reached with profile %q, read error %v", body, err)
	}
	if err == nil || !strings.Contains(err.Error(), "GITHUB_CODEGRAPH_BASES_READ") {
		t.Fatalf("expected scoped-profile refusal, got %v", err)
	}
}

func sourceFixture(t *testing.T) (repo, first, requested, latest string) {
	t.Helper()
	repo = t.TempDir()
	sourceFixtureGit(t, repo, "init", "-q", "-b", "main")
	sourceFixtureGit(t, repo, "config", "user.name", "Source Fixture")
	sourceFixtureGit(t, repo, "config", "user.email", "fixture@example.com")
	commit := func(body string) string {
		if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		sourceFixtureGit(t, repo, "add", "tracked")
		sourceFixtureGit(t, repo, "commit", "-qm", body)
		return sourceFixtureGit(t, repo, "rev-parse", "HEAD")
	}
	first = commit("initial\n")
	requested = commit("requested\n")
	sourceFixtureGit(t, repo, "branch", "requested", requested)
	latest = commit("latest\n")
	return repo, first, requested, latest
}

func installGitFixtureTransport(t *testing.T, origin string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *' fetch '*) exec env GIT_ALLOW_PROTOCOL=file %q -c %q "$@";;
  *) exec %q "$@";;
esac
`, git, "url.file://"+origin+".insteadOf=https://github.com/example/source", git)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func sourceFixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func assertFixtureCheckout(t *testing.T, dir, first, requested, latest string) {
	t.Helper()
	for _, match := range []struct {
		args []string
		want string
	}{
		{[]string{"rev-parse", "HEAD"}, requested},
		{[]string{"rev-parse", "--is-shallow-repository"}, "true"},
		{[]string{"rev-list", "--count", "--all"}, "1"},
		{[]string{"config", "--local", "--get", "remote.origin.url"}, "https://github.com/example/source"},
	} {
		if got := sourceFixtureGit(t, dir, match.args...); got != match.want {
			t.Errorf("git %v returned %q, want %q", match.args, got, match.want)
		}
	}
	for _, absent := range []string{first, latest} {
		cmd := exec.CommandContext(t.Context(), "git", "-C", dir, "cat-file", "-e", absent)
		if err := cmd.Run(); err == nil {
			t.Errorf("checkout holds unwanted commit %s", absent)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "tracked")); err != nil || string(got) != "requested\n" {
		t.Fatalf("checkout file = %q, %v", got, err)
	}
}
