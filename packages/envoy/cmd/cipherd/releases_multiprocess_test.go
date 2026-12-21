//go:build multiprocess

package main

import (
	"bytes"
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testcheckout"
)

type releaseBuild struct {
	Name, Commit, Module, Broker, Bootstrap, Budget string
}

type releasePair struct {
	Head, Base releaseBuild
}

var releases struct {
	sync.Once
	pair releasePair
}

// releaseBuilds is the one merge-base builder for tagged broker compatibility
// tests. Both source and executables belong to cmdtest.Main, not the first test's
// TempDir: a later test can run the memoized binaries after that test has ended.
// This merge base is NOT audit-check's pinned previous-serving image.
func releaseBuilds(t *testing.T) releasePair {
	t.Helper()
	base := testbaseline.Commit(t)
	releases.Do(func() {
		root := releaseGit(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
		head := releaseGit(t, root, "rev-parse", "HEAD")
		source := cmdtest.TempDir(t, "broker-merge-base-")
		archiveRelease(t, root, base, source)
		releases.pair = releasePair{
			Head: releaseBuild{Name: "head", Commit: head, Module: filepath.Join(root, "packages/envoy")},
			Base: releaseBuild{Name: "merge-base", Commit: base, Module: filepath.Join(source, "packages/envoy")},
		}
		build := &releases.pair.Base
		build.Broker = cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker-" + build.Name, Dir: build.Module, Target: "./cmd/cipherd", Env: append(os.Environ(), "GOWORK=off"), Flags: []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + build.Commit}})
	})
	if releases.pair.Base.Commit != base || releases.pair.Base.Broker == "" {
		t.Fatal("release builds are incomplete or BASELINE_SHA changed within this test process")
	}
	t.Logf("head source %s (working copy), lock/schema merge base %s; pinned audit previous image remains a separate audit-check input", releases.pair.Head.Commit, base)
	return releases.pair
}

func releaseGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

func archiveRelease(t *testing.T, root, commit, out string) {
	t.Helper()
	archive := exec.Command("git", "-C", root, "archive", commit, "packages/envoy")
	extract := exec.Command("tar", "-x", "-C", out)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var problems bytes.Buffer
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatal(err)
	}
	if err := archive.Start(); err != nil {
		_ = pipe.Close()
		_ = extract.Wait()
		t.Fatal(err)
	}
	// tar holds its own copy of the read end. Closing this process's copy lets git see a broken pipe,
	// rather than block on a full one, when tar exits early.
	_ = pipe.Close()
	archiveErr, extractErr := archive.Wait(), extract.Wait()
	if archiveErr != nil || extractErr != nil {
		t.Fatalf("archive %s: git %v, tar %v: %s", commit, archiveErr, extractErr, problems.String())
	}
}

func buildStoretestBootstrap(t *testing.T, build releaseBuild) string {
	t.Helper()
	// A test executable imports the release's ordinary helper. No template SQL
	// is copied here and no production broker route is added for this test.
	probe := "package storetestprobe\nimport (\"testing\"; \"os\"; \"github.com/sjawhar/envoy/internal/cipher/store/storetest\")\nfunc TestStoretestBootstrap(t *testing.T) { if os.Getenv(\"BROKER_TEST_DATABASE_URL\")==\"\" {t.Fatal(\"BROKER_TEST_DATABASE_URL required\")}; _ = storetest.URL(t) }\n"
	if build.Name == "head" {
		// Head's bootstrap hands back a restricted serving LOGIN, which the probe holds it to.
		probe = headStoretestProbe
	}
	return buildReleaseProbe(t, build, "storetest-bootstrap", probe)
}

const headStoretestProbe = `package storetestprobe

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestStoretestBootstrap(t *testing.T) {
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL required")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CheckServingAuthority(ctx); err != nil {
		t.Fatalf("bootstrap returned unsafe serving authority: %v", err)
	}
	var restricted bool
	if err := st.Pool.QueryRow(ctx, "select current_user=session_user and pg_has_role(current_user,'cipher_serving','MEMBER') and not pg_has_role(current_user,'cipher_migrate','MEMBER')").Scan(&restricted); err != nil || !restricted {
		t.Fatalf("bootstrap returned no distinct restricted serving LOGIN: restricted=%t, %v", restricted, err)
	}
}
`

// The release's own migrations create the request count, and its budget chooses the lock.
const budgetSpendProbe = `package budgetprobe

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

func TestBudgetSpend(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL required")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	paid, err := onepassword.NewBudget(st.SecretStoreDatabase(), 900, nil, nil).Spend(t.Context(), onepassword.SpendRead, 1)
	if err != nil || !paid {
		t.Fatalf("Spend = %t, %v; want one read paid", paid, err)
	}
}
`

// headBudgetSpendProbe spends on a database head's explicit migrate command already migrated, as
// head's serving LOGIN: head serving runs no migration.
const headBudgetSpendProbe = `package budgetprobe

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

func TestBudgetSpend(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL required")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	paid, err := onepassword.NewBudget(st.SecretStoreDatabase(), 900, nil, nil).Spend(t.Context(), onepassword.SpendRead, 1)
	if err != nil || !paid {
		t.Fatalf("Spend = %t, %v; want one read paid", paid, err)
	}
}
`

func buildBudgetSpend(t *testing.T, build releaseBuild) string {
	t.Helper()
	if build.Name == "head" {
		return buildReleaseProbe(t, build, "budget-spend", headBudgetSpendProbe)
	}
	return buildReleaseProbe(t, build, "budget-spend", budgetSpendProbe)
}

// Build against this release's module so a probe runs its code, not the driver's.
func buildReleaseProbe(t *testing.T, build releaseBuild, name, test string) string {
	t.Helper()
	dir := cmdtest.TempDir(t, name+"-"+build.Name+"-")
	mod, err := releaseProbeModule(build.Module)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		"go.mod":        mod,
		"probe_test.go": test,
	} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(dir, name+".test")
	cmd := exec.Command("go", "test", "-c", "-trimpath", "-mod=mod", "-o", binary, ".")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s %s: %v\n%s", build.Name, name, err, out)
	}
	return binary
}

func releaseProbeModule(module string) (string, error) {
	data, err := os.ReadFile(filepath.Join(module, "go.mod"))
	if err != nil {
		return "", err
	}
	var goVersion string
	for line := range strings.SplitSeq(string(data), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "go" {
			continue
		}
		if len(fields) != 2 || !version.IsValid("go"+fields[1]) || goVersion != "" {
			return "", fmt.Errorf("%s/go.mod has an invalid or duplicate go directive", module)
		}
		goVersion = fields[1]
	}
	if goVersion == "" {
		return "", fmt.Errorf("%s/go.mod has no go directive", module)
	}
	return fmt.Sprintf("module github.com/sjawhar/envoy/releaseprobe\n\ngo %s\n\nrequire github.com/sjawhar/envoy v0.0.0\nreplace github.com/sjawhar/envoy => %q\n", goVersion, filepath.ToSlash(module)), nil
}

func TestReleaseProbeModuleRefusesMissingOrInvalidGoVersions(t *testing.T) {
	t.Parallel()
	for _, directive := range []string{"", "go invalid\n", "go 1.27.3 extra\n", "go 1.23\ngo 1.27.3\n"} {
		t.Run(directive, func(t *testing.T) {
			module := t.TempDir()
			if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module github.com/sjawhar/envoy\n"+directive), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := releaseProbeModule(module); err == nil {
				t.Fatalf("probe accepted %q: %s", directive, got)
			}
		})
	}
	if got, err := releaseProbeModule(t.TempDir()); err == nil {
		t.Fatalf("probe accepted a missing go.mod: %s", got)
	}
}
