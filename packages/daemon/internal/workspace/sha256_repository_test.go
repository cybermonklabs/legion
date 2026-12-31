package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

var objectFormats = []string{"sha1", "sha256"}

type formatOrigin struct {
	t      *testing.T
	format string
	remote string
	work   string
	head   string
}

func newFormatOrigin(t *testing.T, format string) *formatOrigin {
	t.Helper()
	root := t.TempDir()
	setup := fixturegit.Runner{TB: t, Env: setupEnvironment()}
	o := &formatOrigin{t: t, format: format, remote: filepath.Join(root, "remote.git"), work: filepath.Join(root, "work")}
	setup.Run(root, "git", "init", "--quiet", "--bare", "--object-format="+format, "--initial-branch=main", o.remote)
	setup.Run(root, "git", "init", "--quiet", "--object-format="+format, "--initial-branch=main", o.work)
	setup.Run(o.work, "git", "remote", "add", "origin", o.remote)
	o.head = o.commit("README.md", "the origin's first file\n")
	return o
}

func (o *formatOrigin) commit(file, content string) string {
	o.t.Helper()
	setup := fixturegit.Runner{TB: o.t, Env: setupEnvironment()}
	if err := os.WriteFile(filepath.Join(o.work, file), []byte(content), 0o644); err != nil {
		o.t.Fatal(err)
	}
	setup.Run(o.work, "git", "add", "--", file)
	setup.Run(o.work, "git", "commit", "--quiet", "-m", "add "+file)
	setup.Run(o.work, "git", "push", "--quiet", "origin", "main")
	return setup.Run(o.work, "git", "rev-parse", "HEAD")
}

func (o *formatOrigin) runner() *recordingRunner {
	o.t.Helper()
	return &recordingRunner{t: o.t, remote: o.remote, timeout: testTimeout, tools: testTools(o.t)}
}

func (o *formatOrigin) requireCloneOf(clone string) {
	o.t.Helper()
	if format := runSetup(o.t, clone, "git", "rev-parse", "--show-object-format"); strings.TrimSpace(format) != o.format {
		o.t.Errorf("the clone's object format is %q, want its origin's %s", strings.TrimSpace(format), o.format)
	}
	if head := strings.TrimSpace(runSetup(o.t, clone, "git", "rev-parse", "refs/remotes/origin/main")); head != o.head {
		o.t.Errorf("the clone's origin/main is %s, want the origin's head %s", head, o.head)
	}
	if head := commitOf(o.t, clone, "main@origin"); head != o.head {
		o.t.Errorf("jj names main@origin %s, want the origin's head %s", head, o.head)
	}
}

func TestAnIssuePodCloneTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), origin.runner(), req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

func TestTheCacheTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			fetch := fetchRequest(t)
			if err := Fetch(context.Background(), run, fetch); err != nil {
				t.Fatalf("the cache's first fill from a %s origin: %v", format, err)
			}
			cache := filepath.Join(fetch.Root, "acme", "widgets.git")
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--show-object-format")); got != format {
				t.Errorf("the cache's object format is %q, want its origin's %s", got, format)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); got != origin.head {
				t.Errorf("the cache's main is %s, want the origin's head %s", got, origin.head)
			}
			served := &fakeCache{body: cacheTar(t, cache)}
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), served.serve(t), testCacheToken, newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from the %s cache: %v", format, err)
			}
			if served.tarAsked != 1 {
				t.Errorf("the cache's tar was asked for %d times, want the clone filled from it once", served.tarAsked)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

func TestProvisionRestoresAWorkspaceWithNoRealParentCommit(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		for _, originCase := range []struct {
			name      string
			populated bool
			issuePod  bool
		}{
			{name: "empty clone"},
			{name: "populated tmux clone", populated: true},
			{name: "populated issue pod clone", populated: true, issuePod: true},
		} {
			for _, dirty := range []bool{false, true} {
				t.Run(format+"/"+originCase.name+map[bool]string{false: "/clean", true: "/dirty"}[dirty], func(t *testing.T) {
					t.Parallel()
					var clone string
					if originCase.populated {
						origin := newFormatOrigin(t, format)
						req := provisionRequest(t)
						req.Source = provisionSource(t, req, originCase.issuePod)
						working, err := Provision(t.Context(), origin.runner(), req)
						if err != nil {
							t.Fatalf("provision a %s from a %s origin: %v", originCase.name, format, err)
						}
						clone = working.Clone
					} else {
						clone = t.TempDir()
						runSetup(t, clone, "git", "init", "--quiet", "--object-format="+format, "--initial-branch=main")
						runSetup(t, clone, fixturegit.JJInit(".", true)...)
					}
					if got := strings.TrimSpace(runSetup(t, clone, "git", "rev-parse", "--show-object-format")); got != format {
						t.Fatalf("the clone's object format = %q, want %s", got, format)
					}
					other := filepath.Join(t.TempDir(), "other")
					add := []string{"jj", "workspace", "add", "--name", "other", "--sparse-patterns", "full"}
					if originCase.populated {
						add = append(add, "-r", "root()")
					}
					runSetup(t, clone, append(add, other, "-R", clone)...)
					root := commitOf(t, clone, "root()")
					if parent := commitOf(t, other, "@-"); parent != root {
						t.Fatalf("the workspace's parent = %s, want the virtual root %s", parent, root)
					}
					if !originCase.populated {
						if commits := strings.TrimSpace(runSetup(t, clone, "jj", "log", "-r", "all() ~ (root() | working_copies())", "--no-graph", "-T", "commit_id", "--ignore-working-copy")); commits != "" {
							t.Fatalf("the empty clone already has non-working-copy commits: %s", commits)
						}
						setup := fixturegit.Runner{TB: t, Env: setupEnvironment()}
						if head, err := setup.Try(other, "git", "rev-parse", "--verify", "HEAD"); err == nil {
							t.Fatalf("the empty workspace already has a real Git HEAD: %s", head)
						}
					}
					wantStatus, wantDiff := "", ""
					dirtyFile := filepath.Join(other, "dirty.txt")
					const content = "work that has not been committed\n"
					if dirty {
						if err := os.WriteFile(dirtyFile, []byte(content), 0o644); err != nil {
							t.Fatal(err)
						}
						wantStatus, wantDiff = "?? dirty.txt", "A dirty.txt"
					}
					admin := gitWorktreeAdmin(t, other)
					if err := os.RemoveAll(admin); err != nil {
						t.Fatal(err)
					}
					var logged []string
					err := restoreGitWorktree(t.Context(), NewRunner(procgroup.NoReaper, testTimeout, testTools(t)), Workspace{Dir: other, Clone: clone}, func(line string) {
						logged = append(logged, line)
					})
					if err != nil {
						t.Fatalf("restore a workspace with no real parent commit: %v", err)
					}
					if got := strings.TrimSpace(runSetup(t, other, "git", "rev-parse", "--show-toplevel")); got != other {
						t.Errorf("restored workspace's top level = %q; want %q", got, other)
					}
					if head, err := os.ReadFile(filepath.Join(admin, "HEAD")); err != nil || strings.TrimSpace(string(head)) != rootHeadRef {
						t.Errorf("HEAD = %q (%v), want %q", head, err, rootHeadRef)
					}
					if got := strings.TrimSpace(runSetup(t, other, "git", "status", "--porcelain")); got != wantStatus {
						t.Errorf("git status in the restored workspace = %q, want %q", got, wantStatus)
					}
					if dirty {
						if got, err := os.ReadFile(dirtyFile); err != nil || string(got) != content {
							t.Errorf("restored working file = %q (%v), want %q", got, err, content)
						}
					}
					if got := strings.TrimSpace(runSetup(t, other, "jj", "diff", "--summary")); got != wantDiff {
						t.Errorf("jj diff in the restored workspace = %q, want %q", got, wantDiff)
					}
					if parent := commitOf(t, other, "@-"); parent != root {
						t.Errorf("the restored workspace's parent = %s, want the virtual root %s", parent, root)
					}
					if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "fresh, with no real commit yet") }) {
						t.Errorf("provisioning logged no fresh restoration: %q", logged)
					}
				})
			}
		}
	}
}

func sha1DefaultCloneJJ(t *testing.T, jj string) (string, string) {
	t.Helper()
	wrapper := jjWrapper(t, jj, "case \" $* \" in\n"+
		"*' git clone '*)\n"+
		"  case \" $* \" in\n"+
		"    *' --object-hash '*) printf 'explicit-format\\n' > \"$0.clone\" ;;\n"+
		"    *) printf 'sha1-default\\n' > \"$0.clone\"; set -- \"$@\" --object-hash sha1 ;;\n"+
		"  esac\n"+
		"  ;;\n"+
		"esac\n")
	return wrapper, wrapper + ".clone"
}

func TestATmuxCloneTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		for _, older := range []bool{false, true} {
			t.Run(format+map[bool]string{false: "/current", true: "/SHA-1-default"}[older], func(t *testing.T) {
				t.Parallel()
				origin := newFormatOrigin(t, format)
				run := origin.runner()
				var cloneRecord string
				if older {
					run.tools["jj"], cloneRecord = sha1DefaultCloneJJ(t, run.tools["jj"])
				}
				req := provisionRequest(t)
				working, err := Provision(t.Context(), run, req)
				if older {
					want := map[string]string{"sha1": "sha1-default", "sha256": "explicit-format"}[format]
					if got, readErr := os.ReadFile(cloneRecord); readErr != nil || strings.TrimSpace(string(got)) != want {
						t.Errorf("the SHA-1-default clone wrapper recorded %q (%v), want %q", got, readErr, want)
					}
				}
				if err != nil {
					t.Fatalf("tmux provision from %s: %v", format, err)
				}
				origin.requireCloneOf(working.Clone)
				clone := findCall(t, run.Calls(), "jj", "git", "clone")
				if format == "sha1" && len(clone.Argv) != 5 {
					t.Errorf("SHA-1 clone = %q; want the ordinary clone command", clone.Argv)
				}
				if format == "sha256" && (!slices.Contains(clone.Argv, "--object-hash") || !slices.Contains(clone.Argv, "sha256")) {
					t.Errorf("SHA-256 clone = %q; want the advertised format named", clone.Argv)
				}
			})
		}
	}
}

func TestATmuxCloneReadsTheFormatOfADetachedOriginHead(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			runSetup(t, origin.remote, "git", "--git-dir="+origin.remote, "update-ref", "--no-deref", "HEAD", origin.head)
			runSetup(t, origin.remote, "git", "--git-dir="+origin.remote, "update-ref", "-d", "refs/heads/main")
			run := origin.runner()
			req := provisionRequest(t)
			source, err := req.Source.open(req.Repo, "legion/WIDGETS-42", "main")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = source.remove() }()
			clone := filepath.Join(t.TempDir(), "clone")
			if err := ensureRepoClone(t.Context(), run, newTestClock(), clone, GitHubURL(req.Repo), source); err != nil {
				t.Fatalf("clone of detached %s origin: %v", format, err)
			}
			if got := strings.TrimSpace(runSetup(t, clone, "git", "rev-parse", "--show-object-format")); got != format {
				t.Fatalf("detached origin's clone format = %q; want %s", got, format)
			}
		})
	}
}

func TestATmuxCloneNamesItsFormatWhenUserSettingsFetchNothing(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			config := filepath.Join(t.TempDir(), "jj.toml")
			if err := os.WriteFile(config, []byte("[remotes.origin]\nfetch-bookmarks = \"exact:no-such-branch\"\nfetch-tags = \"~*\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run.env = []string{"JJ_CONFIG=" + config}
			req := provisionRequest(t)
			source, err := req.Source.open(req.Repo, "legion/WIDGETS-42", "main")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = source.remove() }()
			clone := filepath.Join(t.TempDir(), "clone")
			if err := ensureRepoClone(t.Context(), run, newTestClock(), clone, GitHubURL(req.Repo), source); err != nil {
				t.Fatalf("clone whose user settings fetch nothing: %v", err)
			}
			if got := strings.TrimSpace(runSetup(t, clone, "git", "rev-parse", "--show-object-format")); got != format {
				t.Fatalf("clone format = %q; want %s despite the fetch settings", got, format)
			}
		})
	}
}

func TestATmuxCloneOfAnEmptyOriginKeepsThePlainCloneCommand(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	remote := filepath.Join(root, "empty.git")
	setup := fixturegit.Runner{TB: t, Env: setupEnvironment()}
	setup.Run(root, "git", "init", "--quiet", "--bare", "--object-format=sha1", "--initial-branch=main", remote)
	run := &recordingRunner{t: t, remote: remote, timeout: testTimeout, tools: testTools(t)}
	req := provisionRequest(t)
	source, err := req.Source.open(req.Repo, "legion/WIDGETS-42", "main")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.remove() }()
	cloneDir := filepath.Join(t.TempDir(), "clone")
	if err := ensureRepoClone(t.Context(), run, newTestClock(), cloneDir, GitHubURL(req.Repo), source); err != nil {
		t.Fatalf("ensureRepoClone of empty origin: %v", err)
	}
	clone := findCall(t, run.Calls(), "jj", "git", "clone")
	if len(clone.Argv) != 5 {
		t.Errorf("empty origin clone = %q; want plain clone command", clone.Argv)
	}
	_ = findCall(t, run.Calls(), "git", "--git-dir="+clone.Argv[4], "ls-remote")
}
