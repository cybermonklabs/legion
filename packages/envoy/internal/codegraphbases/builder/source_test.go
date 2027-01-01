package builder

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

const (
	fixtureRepo   = "github.com/example/source"
	fixtureRepoID = 12345
)

func TestCheckoutSourceFetchesExactShallowCommit(t *testing.T) {
	origin, first, requested, latest := sourceFixture(t)
	installGitFixtureTransport(t, origin)
	target := filepath.Join(t.TempDir(), "checkout")
	if err := CheckoutSource(t.Context(), SourceInputs{Repo: fixtureRepo, RepositoryID: fixtureRepoID, Commit: requested, Dir: target}); err != nil {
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
		Repo: fixtureRepo, RepositoryID: fixtureRepoID, Commit: requested, Dir: target, BundlePath: bundle,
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
		Repo: fixtureRepo, RepositoryID: fixtureRepoID, Commit: latest, Dir: wrongTarget, BundlePath: bundle,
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
	in := SourceInputs{Repo: fixtureRepo, RepositoryID: fixtureRepoID, Commit: requested, Dir: filepath.Join(t.TempDir(), "checkout"), BrokerURL: "https://broker.invalid"}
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
		Repo: fixtureRepo, RepositoryID: fixtureRepoID, Commit: requested, Dir: filepath.Join(t.TempDir(), "checkout"),
		BrokerURL: "https://broker.invalid", BrokerProfile: "GITHUB_READ",
	})
	if body, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Fatalf("broker reached with profile %q, read error %v", body, err)
	}
	if err == nil || !strings.Contains(err.Error(), "GITHUB_CODEGRAPH_BASES_READ") {
		t.Fatalf("expected scoped-profile refusal, got %v", err)
	}
}

func TestCheckoutSourceRefusesInvalidRepositoryIDBeforeGit(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(bin, "git-invoked")
	script := fmt.Sprintf("#!/bin/sh\n: > %q\nexit 1\n", marker)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, id := range []int64{0, -1, 1 << 53} {
		for _, bundle := range []string{"", filepath.Join(bin, "source.bundle")} {
			dir := filepath.Join(t.TempDir(), "checkout")
			err := CheckoutSource(t.Context(), SourceInputs{
				Repo: fixtureRepo, RepositoryID: id, Commit: strings.Repeat("a", 40), Dir: dir, BundlePath: bundle,
			})
			if err == nil {
				t.Fatalf("repository ID %d with bundle %q returned %v", id, bundle, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("Git was invoked for repository ID %d with bundle %q: %v", id, bundle, err)
			}
		}
	}
}

func sourceBuildRequest() Request {
	production := codegraphbases.BucketPair{"central": "example-prod-central", "west": "example-prod-west"}
	return Request{
		Repo: fixtureRepo, RepositoryID: fixtureRepoID, Attempt: 1,
		Engine: codegraphbases.Engine{Hash: strings.Repeat("b", 64), Release: "v1.0.0"},
		Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
			{Repo: fixtureRepo, RepositoryID: fixtureRepoID, DefaultBranch: "main"},
		}},
		Buckets: production, ProductionBuckets: production,
		TestBuckets:   codegraphbases.BucketPair{"central": "example-test-central", "west": "example-test-west"},
		DefaultBranch: "main", Commit: strings.Repeat("a", 40), Run: "example-run-1", RunSequence: 1,
		ArchiveSHA256: strings.Repeat("c", 64), BrokerURL: "https://broker.invalid",
		WithdrawGeneration: "00000000-0000-4000-8000-000000000001",
	}
}

func TestRequestRequiresExactSealedSourceIdentity(t *testing.T) {
	for _, kind := range []jobspec.Kind{jobspec.Full, jobspec.Update, jobspec.FetchProbe} {
		t.Run(string(kind), func(t *testing.T) {
			req := sourceBuildRequest()
			if kind == jobspec.FetchProbe {
				req.Buckets = req.TestBuckets
				req.Test = true
				req.DefaultBranch = ""
			}
			if err := req.Validate(kind); err != nil {
				t.Fatalf("valid request: %v", err)
			}
			for _, change := range []struct {
				name   string
				mutate func(*Request)
			}{
				{"missing request repository", func(r *Request) { r.Repo = "" }},
				{"missing request ID", func(r *Request) { r.RepositoryID = 0 }},
				{"missing request engine hash", func(r *Request) { r.Engine.Hash = "" }},
				{"out-of-range request ID", func(r *Request) {
					r.RepositoryID = 1 << 53
					r.Sources.Sources[0].RepositoryID = r.RepositoryID
				}},
				{"wrong source ID", func(r *Request) { r.Sources.Sources[0].RepositoryID++ }},
				{"wrong source name", func(r *Request) { r.Sources.Sources[0].Repo += "-other" }},
				{"missing source", func(r *Request) { r.Sources.Sources = nil }},
			} {
				t.Run(change.name, func(t *testing.T) {
					malformed := req
					malformed.Sources.Sources = append([]codegraphbases.Source(nil), req.Sources.Sources...)
					change.mutate(&malformed)
					if err := malformed.Validate(kind); err == nil {
						t.Fatal("accepted an unbound repository")
					}
				})
			}
			if kind != jobspec.FetchProbe {
				req.DefaultBranch = "different"
				if err := req.Validate(kind); err == nil {
					t.Fatal("accepted a default branch different from the sealed source")
				}
			}
		})
	}
	for _, kind := range []jobspec.Kind{jobspec.Withdraw, jobspec.Retire, jobspec.BucketGC} {
		req := sourceBuildRequest()
		req.Sources.Sources = nil
		if err := req.Validate(kind); err != nil {
			t.Errorf("%s request for a removed source: %v", kind, err)
		}
	}
}

const fixtureListRun = "00000000-0000-4000-8000-000000000031"

func sourceListRequest() Request {
	fixture := sourceBuildRequest()
	return Request{
		Run: fixtureListRun, Attempt: 1, Sources: codegraphbases.Sources{Revision: 2},
		Buckets: fixture.Buckets, TestBuckets: fixture.TestBuckets, ProductionBuckets: fixture.ProductionBuckets,
	}
}

func TestListRequestRejectsUnverifiedIdentity(t *testing.T) {
	if err := sourceListRequest().Validate(jobspec.List); err != nil {
		t.Fatalf("tenant list request with no sources: %v", err)
	}
	for name, change := range map[string]func(*Request){
		"fake repository": func(r *Request) { r.Repo = "github.com/example/synthetic" },
		"fake ID":         func(r *Request) { r.RepositoryID = 1 },
		"zero hash":       func(r *Request) { r.Engine.Hash = strings.Repeat("0", 64) },
		"bad run":         func(r *Request) { r.Run = "../../other" },
		"bad revision":    func(r *Request) { r.Sources.Revision = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			req := sourceListRequest()
			change(&req)
			if err := req.Validate(jobspec.List); err == nil {
				t.Fatal("accepted an invalid list request")
			}
		})
	}
}

func initializeIndexRequest() Request {
	req := sourceBuildRequest()
	req.Engine.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000"}
	req.Run = "00000000-0000-4000-8000-000000000041"
	req.Commit, req.RunSequence, req.WithdrawGeneration, req.BrokerURL = "", 0, "", ""
	return req
}

func TestInitializeIndexRequestCarriesOnlyChainIdentity(t *testing.T) {
	if err := initializeIndexRequest().Validate(jobspec.InitializeIndex); err != nil {
		t.Fatalf("chain initialization request: %v", err)
	}
	for name, change := range map[string]func(*Request){
		"run name":        func(r *Request) { r.Run = "example-run-1" },
		"run sequence":    func(r *Request) { r.RunSequence = 1 },
		"commit":          func(r *Request) { r.Commit = strings.Repeat("a", 40) },
		"predecessor":     func(r *Request) { r.Predecessor = "00000000-0000-4000-8000-000000000001" },
		"withdrawal":      func(r *Request) { r.WithdrawGeneration = "00000000-0000-4000-8000-000000000001" },
		"source bundle":   func(r *Request) { r.Bundle = &SourceBundle{Bucket: "example-source", RepositoryID: r.RepositoryID} },
		"broker":          func(r *Request) { r.BrokerURL = "https://broker.invalid" },
		"engine release":  func(r *Request) { r.Engine.Release = "" },
		"engine settings": func(r *Request) { r.Engine.Settings = nil },
		"removed source":  func(r *Request) { r.Sources.Sources = nil },
	} {
		t.Run(name, func(t *testing.T) {
			req := initializeIndexRequest()
			change(&req)
			if err := req.Validate(jobspec.InitializeIndex); err == nil {
				t.Fatal("accepted an initialize-index request beyond the chain identity")
			}
		})
	}
}

func TestRequestRequiresExactStagedBundleIdentity(t *testing.T) {
	const object = "acceptance/example-run-1/v1/github.com/example/source/repositories/12345/source.bundle"
	for _, tc := range []struct {
		name, run, object string
		id                int64
		valid             bool
	}{
		{"exact staged key", "example-run-1", object, fixtureRepoID, true},
		{"missing bundle ID", "example-run-1", object, 0, false},
		{"wrong bundle ID", "example-run-1", object, fixtureRepoID + 1, false},
		{"wrong object ID", "example-run-1", strings.Replace(object, "/12345/", "/54321/", 1), fixtureRepoID, false},
		{"wrong repository", "example-run-1", strings.Replace(object, "/source/", "/other/", 1), fixtureRepoID, false},
		{"wrong run", "different", object, fixtureRepoID, false},
		{"nested run", "other/example-run-1", "acceptance/other/" + strings.TrimPrefix(object, "acceptance/"), fixtureRepoID, false},
		{"traversal", "..", strings.Replace(object, "/example-run-1/", "/../", 1), fixtureRepoID, false},
		{"object suffix", "example-run-1", object + ".bak", fixtureRepoID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := sourceBuildRequest()
			req.Test, req.Buckets = true, req.TestBuckets
			req.Run = tc.run
			req.Bundle = &SourceBundle{Bucket: "example-staged", Object: tc.object, RepositoryID: tc.id}
			if err := req.Validate(jobspec.Full); (err == nil) != tc.valid {
				t.Fatalf("staged bundle validation returned %v, want accepted = %v", err, tc.valid)
			}
		})
	}
}

// Ruling 213 items 2 and 3: on the direct route the builder Job's own fetch decides the target,
// so a full or update request with no commit is valid. The bundle route keeps the scheduler's
// commit: a staged bundle with no commit is refused. A commit that is present must be a full
// commit on both routes, and the fetch probe still needs its commit.
func TestRequestNeedsACommitOnlyOnTheBundleRoute(t *testing.T) {
	short := sourceBuildRequest().Commit[:12]
	for _, kind := range []jobspec.Kind{jobspec.Full, jobspec.Update} {
		t.Run(string(kind), func(t *testing.T) {
			direct := sourceBuildRequest()
			direct.Commit = ""
			if err := direct.Validate(kind); err != nil {
				t.Fatalf("direct-route request with no commit: %v", err)
			}
			direct.Commit = short
			if err := direct.Validate(kind); err == nil {
				t.Fatalf("direct-route request with commit %q accepted", short)
			}
			bundle := sourceBuildRequest()
			bundle.Test, bundle.Buckets = true, bundle.TestBuckets
			bundle.Bundle = &SourceBundle{
				Bucket: "example-staged", RepositoryID: fixtureRepoID,
				Object: "acceptance/" + bundle.Run + "/v1/" + fixtureRepo + "/repositories/" + strconv.FormatInt(fixtureRepoID, 10) + "/source.bundle",
			}
			if err := bundle.Validate(kind); err != nil {
				t.Fatalf("bundle-route request with its commit: %v", err)
			}
			for _, commit := range []string{"", short} {
				bundle.Commit = commit
				if err := bundle.Validate(kind); err == nil {
					t.Errorf("bundle-route request with commit %q accepted", commit)
				}
			}
		})
	}
	probe := sourceBuildRequest()
	probe.Test, probe.Buckets, probe.DefaultBranch, probe.Commit = true, probe.TestBuckets, "", ""
	if err := probe.Validate(jobspec.FetchProbe); err == nil {
		t.Error("fetch probe with no commit accepted")
	}
}

func TestRequestRequiresTwoDisjointRegionalBucketPairs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Request)
	}{
		{"missing test pair", func(r *Request) { r.TestBuckets = nil }},
		{"missing production pair", func(r *Request) { r.ProductionBuckets = nil }},
		{"extra region", func(r *Request) { r.TestBuckets["extra"] = "example-test-extra" }},
		{"wrong configured region", func(r *Request) {
			delete(r.TestBuckets, "central")
			r.TestBuckets["other"] = "example-test-central"
		}},
		{"duplicate test bucket", func(r *Request) { r.TestBuckets["central"] = r.TestBuckets["west"] }},
		{"overlapping bucket names", func(r *Request) { r.TestBuckets["central"] = r.ProductionBuckets["west"] }},
		{"swapped production targets", func(r *Request) {
			r.Buckets = codegraphbases.BucketPair{"central": r.ProductionBuckets["west"], "west": r.ProductionBuckets["central"]}
		}},
		{"production targets in test mode", func(r *Request) { r.Test = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := sourceListRequest()
			tc.mutate(&req)
			if err := req.Validate(jobspec.List); err == nil {
				t.Fatal("accepted an invalid bucket configuration")
			}
		})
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
