package leakguard

import (
	"bytes"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func TestAPushsRecordsAreReadFromItsCommits(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	write := func(t *testing.T, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, message string, env ...string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.With(env...).Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	write(t, "README.md", "one\n")
	base := commit(t, "the commit the destination holds")
	fixture.Run(repo, "git", "push", "--quiet", remote, "main")
	branch := func(t *testing.T, name string) {
		t.Helper()
		fixture.Run(repo, "git", "checkout", "--quiet", "-B", name, base)
	}

	for _, tc := range []struct {
		name   string
		build  func(t *testing.T) string
		ref    string
		newRef bool
		want   func(head string) []string
	}{
		{
			name: "the message names a host",
			build: func(t *testing.T) string {
				branch(t, "message")
				write(t, "README.md", "one\ntwo\n")
				return commit(t, "moved the run to "+leakguardtest.RulesHost+" this morning")
			},
			want: func(head string) []string {
				return []string{"commit " + short(head) + " message: " + leakguardtest.RulesHostClass}
			},
		},
		{
			name: "the author identity names a host",
			build: func(t *testing.T) string {
				branch(t, "author")
				write(t, "README.md", "one\nthree\n")
				return commit(t, "a message of no interest", "GIT_AUTHOR_EMAIL=builder@"+leakguardtest.RulesHost)
			},
			want: func(head string) []string {
				return []string{"commit " + short(head) + " author: " + leakguardtest.RulesHostClass}
			},
		},
		{
			name: "an added line of a tracked file names a host",
			build: func(t *testing.T) string {
				branch(t, "line")
				write(t, "README.md", "one\nthe runner answers at "+leakguardtest.RulesHost+"\n")
				return commit(t, "a message of no interest")
			},
			want: func(string) []string { return []string{"README.md: " + leakguardtest.RulesHostClass} },
		},
		{
			name: "the ref name names a host",
			build: func(t *testing.T) string {
				branch(t, "ref-name")
				write(t, "README.md", "one\nfour\n")
				return commit(t, "a message of no interest")
			},
			ref:    "refs/heads/legion/" + leakguardtest.RulesHost,
			newRef: true,
			want:   func(string) []string { return []string{"the ref name: " + leakguardtest.RulesHostClass} },
		},
		{
			name: "a commit that names nothing",
			build: func(t *testing.T) string {
				branch(t, "clean")
				if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o700); err != nil {
					t.Fatal(err)
				}
				write(t, "docs/notes.md", "a line of ordinary prose\n")
				return commit(t, "a message of no interest")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := tc.build(t)
			ref, remoteSHA := tc.ref, base
			if ref == "" {
				ref = "refs/heads/main"
			}
			if tc.newRef {
				remoteSHA = noSHA
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			err := guard.Push(bound(t), PushRequest{
				Dir:    repo,
				Remote: "origin",
				URL:    remote,
				Updates: []Update{{
					LocalRef:  ref,
					LocalSHA:  head,
					RemoteRef: ref,
					RemoteSHA: remoteSHA,
				}},
			})
			if tc.want == nil {
				if err != nil {
					t.Fatalf("a push that names nothing: %v", err)
				}
				return
			}
			reports(t, refusal(t, err).Lines, tc.want(head)...)
		})
	}
}

func TestPushRefusalShowsMatch(t *testing.T) {
	t.Parallel()
	const (
		host  = leakguardtest.RulesHost
		class = leakguardtest.RulesHostClass
	)
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	write := func(t *testing.T, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, message string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	write(t, "README.md", "one\ntwo\nthree\nfour\nfive\n")
	write(t, "notes.md", "first\nsecond\nthird\nfourth\nfifth\n")
	base := commit(t, "the commit the destination holds")
	fixture.Run(repo, "git", "remote", "add", "origin", remote)
	fixture.Run(repo, "git", "push", "--quiet", "origin", "main")
	branch := func(t *testing.T, name string) {
		t.Helper()
		fixture.Run(repo, "git", "checkout", "--quiet", "-B", name, base)
	}

	for _, tc := range []struct {
		name  string
		build func(t *testing.T) string
		ref   string
		want  func(head string) []string
	}{
		{
			name: "the commit message",
			build: func(t *testing.T) string {
				branch(t, "message")
				write(t, "README.md", "one\ntwo\nthree\nfour\nfive\nsix\n")
				return commit(t, "a subject of no interest\n\nmoved the run to "+host+" this morning")
			},
			want: func(head string) []string {
				return []string{leakguardtest.ReportLine("commit "+short(head)+" message", class, host+" ", 3, "moved the run to "+host+" this morning")}
			},
		},
		{
			name: "added lines, in hunks that start past the file's first line",
			build: func(t *testing.T) string {
				branch(t, "lines")
				write(t, "README.md", "one\ntwo\nthree\nan added line\nthe runner answers at "+host+"\nfour\nfive\nsix\nthe spare answers at "+host+"\n")
				return commit(t, "a message of no interest")
			},
			want: func(string) []string {
				return []string{
					leakguardtest.ReportLine("README.md", class, host, 5, "the runner answers at "+host),
					leakguardtest.ReportLine("README.md", class, host, 9, "the spare answers at "+host),
				}
			},
		},
		{
			name: "a line of a merge's own resolution",
			build: func(t *testing.T) string {
				branch(t, "side")
				write(t, "notes.md", "first\nsecond\nthird\nthe side's fourth\nfifth\n")
				commit(t, "the side's commit")
				branch(t, "merged")
				write(t, "notes.md", "the merged first\nsecond\nthird\nfourth\nfifth\n")
				commit(t, "the merged branch's commit")
				fixture.Run(repo, "git", "merge", "--quiet", "--no-ff", "--no-commit", "side")
				write(t, "notes.md", "the merged first\nthe resolution answers at "+host+"\nthird\nthe side's fourth\nfifth\n")
				head := commit(t, "the merge")
				if parents := fixture.Run(repo, "git", "rev-list", "--parents", "-n", "1", head); len(strings.Fields(parents)) != 3 {
					t.Fatalf("the fixture's head is %q, want a commit of two parents", parents)
				}
				return head
			},
			want: func(string) []string {
				return []string{leakguardtest.ReportLine("notes.md", class, host, 2, "the resolution answers at "+host)}
			},
		},
		{
			name: "the ref name",
			build: func(t *testing.T) string {
				branch(t, "ref-name")
				write(t, "README.md", "one\ntwo\nthree\nfour\nfive\nseven\n")
				return commit(t, "a message of no interest")
			},
			ref: "refs/heads/legion/" + host,
			want: func(string) []string {
				return []string{leakguardtest.ReportLine("the ref name", class, host, 1, "refs/heads/legion/"+host)}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := tc.build(t)
			update := Update{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: base}
			if tc.ref != "" {
				update = Update{LocalRef: tc.ref, LocalSHA: head, RemoteRef: tc.ref, RemoteSHA: noSHA}
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			err := guard.Push(bound(t), PushRequest{
				Dir:     repo,
				Remote:  "origin",
				URL:     remote,
				Updates: []Update{update},
			})
			if got, want := refusal(t, err).Lines, tc.want(head); !slices.Equal(got, want) {
				t.Errorf("the report is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func TestAPushReadsItsPathsAsPaths(t *testing.T) {
	t.Parallel()
	const notes = "docs/" + leakguardtest.Word + "-notes.md"
	const line = "var " + leakguardtest.Word + " = require('./lantern')"
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	write := func(t *testing.T, name, content string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, message string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	write(t, "README.md", "one\n")
	base := commit(t, "the commit the destination holds")
	fixture.Run(repo, "git", "remote", "add", "origin", remote)
	fixture.Run(repo, "git", "push", "--quiet", "origin", "main")

	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name:  "a path the path rule matches",
			files: map[string]string{notes: "a line of ordinary prose\nand a second\n"},
			want: []string{
				notes + ": " + leakguardtest.WordPathClass + ": matched the path",
				leakguardtest.ReportLine(notes, leakguardtest.WordClass, "/"+leakguardtest.Word+"-", 1, notes),
			},
		},
		{
			name:  "the vendored file's allowlist",
			files: map[string]string{leakguardtest.AllowedPath: line + "\n", "vendor/glasswing/other.js": line + "\n"},
			want:  []string{leakguardtest.ReportLine("vendor/glasswing/other.js", leakguardtest.WordClass, " "+leakguardtest.Word+" ", 1, line)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture.Run(repo, "git", "checkout", "--quiet", "-B", strings.ReplaceAll(tc.name, " ", "-"), base)
			for name, content := range tc.files {
				write(t, name, content)
			}
			head := commit(t, "a message of no interest")
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			err := guard.Push(bound(t), PushRequest{
				Dir:     repo,
				Remote:  "origin",
				URL:     remote,
				Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: base}},
			})
			if got := refusal(t, err).Lines; !slices.Equal(got, tc.want) {
				t.Errorf("the report is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestAPushNamesAFileWhosePathHoldsASpaceByItsPath(t *testing.T) {
	t.Parallel()
	const (
		host  = leakguardtest.RulesHost
		class = leakguardtest.RulesHostClass
		plain = "docs/a b.md"
		quote = `docs/a "b" c.md`
	)
	const vendored = "vendor/glass wing/bundle.js"
	rules := strings.Replace(leakguardtest.Rules, "^vendor/glasswing/bundle[.]js$", "^vendor/glass wing/bundle[.]js$", 1)
	if rules == leakguardtest.Rules {
		t.Fatal("the fixture's allowlist path was not found, so this test would allow nothing")
	}
	rulesFile := filepath.Join(t.TempDir(), "rules.toml")
	if err := os.WriteFile(rulesFile, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	write := func(t *testing.T, name, content string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, message string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	write(t, "README.md", "one\n")
	base := commit(t, "the commit the destination holds")
	fixture.Run(repo, "git", "remote", "add", "origin", remote)
	fixture.Run(repo, "git", "push", "--quiet", "origin", "main")
	write(t, plain, "the runner answers at "+host+"\n")
	write(t, quote, "the spare answers at "+host+"\n")
	write(t, vendored, "var "+leakguardtest.Word+" = require('./lantern')\n")
	head := commit(t, "a message of no interest")

	guard := New(Options{
		Check:      leakguardtest.Write(t, t.TempDir(), passes),
		Visibility: answers(Public, nil),
		Env:        append(fixtureenv.Isolated(t.TempDir()), RulesFileVar+"="+rulesFile),
	})
	err := guard.Push(bound(t), PushRequest{
		Dir:     repo,
		Remote:  "origin",
		URL:     remote,
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: base}},
	})
	want := []string{
		leakguardtest.ReportLine(quote, class, host, 1, "the spare answers at "+host),
		leakguardtest.ReportLine(plain, class, host, 1, "the runner answers at "+host),
	}
	if got := refusal(t, err).Lines; !slices.Equal(got, want) {
		t.Errorf("the report is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAPushThatAddsNoCommitReadsNoCommit(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	repo := filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", repo)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("the file names "+leakguardtest.RulesHost+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(repo, "git", "add", "-A")
	fixture.Run(repo, "git", "commit", "--quiet", "-m", "a commit naming "+leakguardtest.RulesHost)
	head := fixture.Run(repo, "git", "rev-parse", "HEAD")
	remote := filepath.Join(root, "remote with a space.git")
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	noAutoMaintenance(fixture, "git", remote)
	fixture.Run(repo, "git", "push", "--quiet", remote, "main")
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	err := guard.Push(bound(t), PushRequest{
		Dir:     repo,
		Remote:  remote,
		URL:     remote,
		Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/work", RemoteSHA: noSHA}},
	})
	if err != nil {
		t.Fatalf("a push that adds no commit: %v", err)
	}
}

func TestAPushOverTheDestinationsMainReadsOnlyItsOwnCommits(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	write := func(t *testing.T, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, message string, env ...string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.With(env...).Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	const branch = "refs/heads/legion/LEGION-1"
	write(t, "README.md", "one\n")
	old := commit(t, "the main the branch was cut from")
	fixture.Run(repo, "git", "remote", "add", "origin", remote)
	fixture.Run(repo, "git", "push", "--quiet", "origin", "main", "main:"+branch)
	write(t, "README.md", "one\ntwo\n")
	commit(t, "a main commit", "GIT_AUTHOR_EMAIL=builder@"+leakguardtest.RulesHost)
	write(t, "README.md", "one\ntwo\nthree\n")
	commit(t, "a later main commit")
	fixture.Run(repo, "git", "push", "--quiet", "origin", "main")
	fixture.Run(repo, "git", "checkout", "--quiet", "-b", "legion/LEGION-1", "origin/main")
	push := func(t *testing.T, head string) error {
		t.Helper()
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
		return guard.Push(bound(t), PushRequest{
			Dir:     repo,
			Remote:  "origin",
			URL:     remote,
			Updates: []Update{{LocalRef: branch, LocalSHA: head, RemoteRef: branch, RemoteSHA: old}},
		})
	}
	write(t, "work.md", "a line of the branch's own\n")
	own := commit(t, "the branch's own commit")
	if err := push(t, own); err != nil {
		t.Fatalf("a push over main's commits whose own commit names nothing: %v", err)
	}
	write(t, "work.md", "a line of the branch's own\nand another\n")
	named := commit(t, "a second commit of the branch's own", "GIT_AUTHOR_EMAIL=builder@"+leakguardtest.RulesHost)
	reports(t, refusal(t, push(t, named)).Lines, "commit "+short(named)+" author: "+leakguardtest.RulesHostClass)
}

func TestARootCommitsAddedLinesAreRead(t *testing.T) {
	t.Parallel()
	for _, setting := range outputEncodings {
		t.Run(setting.name, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			repo := filepath.Join(root, "repo")
			fixture := fixturegit.Isolated(t, home)
			fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
			noAutoMaintenance(fixture, "git", repo)
			if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("the runner answers at "+leakguardtest.RulesHost+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			fixture.Run(repo, "git", "add", "-A")
			fixture.Run(repo, "git", "commit", "--quiet", "-m", "the first commit")
			head := fixture.Run(repo, "git", "rev-parse", "HEAD")
			if len(setting.config) > 0 {
				fixture.Run(repo, append([]string{"git", "config"}, setting.config...)...)
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, setting.env...)
			err := guard.Push(bound(t), PushRequest{
				Dir:     repo,
				Remote:  "origin",
				URL:     destinationAt(t, fixture, repo),
				Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}},
			})
			reports(t, refusal(t, err).Lines, "README.md: "+leakguardtest.RulesHostClass)
		})
	}
}

func TestAMergesOwnResolutionIsRead(t *testing.T) {
	t.Parallel()
	for _, setting := range outputEncodings {
		t.Run(setting.name, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			repo := filepath.Join(root, "repo")
			fixture := fixturegit.Isolated(t, home)
			fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
			noAutoMaintenance(fixture, "git", repo)
			write := func(name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			commit := func(message string) string {
				t.Helper()
				fixture.Run(repo, "git", "add", "-A")
				fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
				return fixture.Run(repo, "git", "rev-parse", "HEAD")
			}
			write("README.md", "one\n")
			base := commit("the commit the destination holds")
			fixture.Run(repo, "git", "checkout", "--quiet", "-b", "side")
			write("side.md", "a line of the side branch\n")
			commit("the side commit")
			fixture.Run(repo, "git", "checkout", "--quiet", "main")
			write("main.md", "a line of the main branch\n")
			commit("the main commit")
			fixture.Run(repo, "git", "merge", "--quiet", "--no-ff", "--no-commit", "side")
			write("resolution.md", "the runner answers at "+leakguardtest.RulesHost+"\n")
			head := commit("the merge")
			if parents := fixture.Run(repo, "git", "rev-list", "--parents", "-n", "1", head); len(strings.Fields(parents)) != 3 {
				t.Fatalf("the fixture's head is %q, want a commit of two parents", parents)
			}
			if len(setting.config) > 0 {
				fixture.Run(repo, append([]string{"git", "config"}, setting.config...)...)
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, setting.env...)
			err := guard.Push(bound(t), PushRequest{
				Dir:     repo,
				Remote:  "origin",
				URL:     destinationAt(t, fixture, repo, base+":refs/heads/main"),
				Updates: []Update{{LocalRef: "refs/heads/main", LocalSHA: head, RemoteRef: "refs/heads/main", RemoteSHA: base}},
			})
			reports(t, refusal(t, err).Lines, "resolution.md: "+leakguardtest.RulesHostClass)
		})
	}
}

var outputEncodings = []struct {
	name   string
	config []string
	env    []string
}{
	{name: "no setting"},
	{name: "the repository's configuration sets i18n.logOutputEncoding to UTF-16", config: []string{"i18n.logOutputEncoding", "UTF-16"}},
	{name: "a git -c on the push sets i18n.logOutputEncoding to UTF-16", env: []string{"GIT_CONFIG_PARAMETERS='i18n.logOutputEncoding'='UTF-16'"}},
	{name: "the repository's configuration sets i18n.commitEncoding to UTF-16 after the commit", config: []string{"i18n.commitEncoding", "UTF-16"}},
}

func TestAForwardMergeReadsNoCommitTheDestinationHolds(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	remote, repo := filepath.Join(root, "remote.git"), filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", remote, repo)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	write("README.md", "one\n")
	commit("the first commit")
	fixture.Run(repo, "git", "checkout", "--quiet", "-b", "work")
	write("work.md", "a line of the branch\n")
	tip := commit("the branch's own commit")
	fixture.Run(repo, "git", "checkout", "--quiet", "main")
	write("main.md", "the runner answers at "+leakguardtest.RulesHost+"\n")
	commit("a commit of the default branch")
	fixture.Run(repo, "git", "push", "--quiet", remote, "main", "work")
	fixture.Run(repo, "git", "checkout", "--quiet", "work")
	fixture.Run(repo, "git", "merge", "--quiet", "--no-ff", "-m", "merge main into work", "main")
	merge := fixture.Run(repo, "git", "rev-parse", "HEAD")
	if parents := fixture.Run(repo, "git", "rev-list", "--parents", "-n", "1", merge); len(strings.Fields(parents)) != 3 {
		t.Fatalf("the fixture's merge is %q, want a commit of two parents", parents)
	}
	write("copy.md", "the runner answers at "+leakguardtest.RulesHost+"\n")
	onTop := commit("a commit the destination does not hold")

	for _, tc := range []struct {
		name string
		head string
		want []string
	}{
		{name: "the merge alone", head: merge},
		{
			name: "a commit of the same line on top of the merge",
			head: onTop,
			want: []string{"copy.md: " + leakguardtest.RulesHostClass},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			err := guard.Push(bound(t), PushRequest{
				Dir:     repo,
				Remote:  "origin",
				URL:     remote,
				Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: tc.head, RemoteRef: "refs/heads/work", RemoteSHA: tip}},
			})
			if tc.want == nil {
				if err != nil {
					t.Fatalf("the push of the merge alone: %v", err)
				}
				return
			}
			reports(t, refusal(t, err).Lines, tc.want...)
		})
	}
}

func TestAForwardMergeSkipsTheMainHistoryBehindAnUnfetchedTip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	remote, repo, writer := filepath.Join(root, "remote=history.git"), filepath.Join(root, "repo"), filepath.Join(root, "writer")
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(root, fixturegit.InitBare(remote, "main")...)
	git.Run(remote, "git", "config", "uploadpack.allowFilter", "true")
	git.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	commit := func(dir, message string) string {
		git.Run(dir, "git", "commit", "--quiet", "--allow-empty", "-m", message)
		return git.Run(dir, "git", "rev-parse", "HEAD")
	}
	base := commit(repo, "base")
	git.Run(repo, "git", "checkout", "--quiet", "-b", "work")
	oldWork := commit(repo, "the published work tip")
	git.Run(repo, "git", "checkout", "--quiet", "-b", "previous", base)
	oldForce := commit(repo, "the published tip of a different line of work")
	git.Run(repo, "git", "checkout", "--quiet", "main")
	commit(repo, "the runner answers at "+leakguardtest.RulesHost)
	for range 4 {
		commit(repo, "another change to main")
	}
	main := git.Run(repo, "git", "rev-parse", "HEAD")
	git.Run(repo, "git", "remote", "add", "origin", remote)
	git.Run(repo, "git", "push", "--quiet", "origin", "main", "work", "previous")
	git.Run(repo, "git", "fetch", "--quiet", "origin")
	git.Run(repo, "git", "checkout", "--quiet", "work")
	own := commit(repo, "the new work commit")
	git.Run(repo, "git", "merge", "--quiet", "--no-ff", "-m", "merge main into work", "origin/main")
	merge := git.Run(repo, "git", "rev-parse", "HEAD")
	git.Run(root, "git", "clone", "--quiet", "--no-local", remote, writer)
	advanced := commit(writer, "main advances once more")
	git.Run(writer, "git", "push", "--quiet", "origin", "main")
	git.Run(writer, "git", "checkout", "--quiet", "-b", "unrelated")
	unrelated := commit(writer, "a new commit on an unrelated branch")
	git.Run(writer, "git", "push", "--quiet", "origin", "unrelated")
	if tracking := git.Run(repo, "git", "rev-parse", "origin/main"); tracking != main {
		t.Fatalf("origin/main = %s, want %s", tracking, main)
	}
	for _, id := range []string{advanced, unrelated} {
		if _, err := git.Try(repo, "git", "cat-file", "-e", id); err == nil {
			t.Fatalf("the client unexpectedly has advertised tip %s", id)
		}
	}

	for _, tc := range []struct {
		name, ref, old string
		want           []string
	}{
		{"forward update", "work", oldWork, []string{short(own), short(merge)}},
		{"force update", "previous", oldForce, []string{short(own), short(merge)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			calls := filepath.Join(t.TempDir(), "calls")
			recordingGit(t, bin, realGit(t), calls, onePackObjectDir(t))
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, pathWith(bin))
			guard.tipInventoryPacks = 1
			guard.directTipReadBound = -1 // Exercise the inventory fallback without waiting.
			req := PushRequest{
				Dir: repo, Remote: "origin", URL: remote,
				Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: merge, RemoteRef: "refs/heads/" + tc.ref, RemoteSHA: tc.old}},
			}
			got := readCommits(t, guard, req)
			slices.Sort(got)
			slices.Sort(tc.want)
			if !slices.Equal(got, tc.want) {
				t.Errorf("scanned commits = %v, want %v", got, tc.want)
			}
			if err := guard.Push(bound(t), req); err != nil {
				t.Errorf("the guard refused a commit message already on main: %v", err)
			}
			var fetched []string
			var packReads, inventories int
			for _, call := range gitCalls(t, calls) {
				if slices.Contains(call.args, "fetch") {
					fetched = append(fetched, strings.TrimSpace(call.stdin))
				}
				if slices.Contains(call.args, "objects") {
					packReads++
				}
				if slices.Contains(call.args, "--batch-all-objects") {
					inventories++
				}
				if slices.Contains(call.args, "--batch-check=%(objectname) %(objecttype) %(rest)") &&
					slices.Contains(strings.Fields(call.stdin), unrelated) {
					t.Errorf("the guard individually looked up missing advertised tip %s", unrelated)
				}
			}
			if packReads != 2 || inventories != 2 {
				t.Errorf("two reads of a many-pack clone ran %d pack path probes and %d inventories, want two of each", packReads, inventories)
			}
			if !slices.Equal(fetched, []string{advanced, advanced}) {
				t.Errorf("both reads should fetch only the missing default tip %s; got %q", advanced, fetched)
			}
			if _, err := git.Try(repo, "git", "cat-file", "-e", advanced); err == nil {
				t.Errorf("the guard wrote the advertised tip %s into the pushing clone", advanced)
			}
		})
	}
}

func readCommits(t *testing.T, guard *Guard, req PushRequest) []string {
	t.Helper()
	var commits []string
	ctx := bound(t)
	read, err := guard.readPush(ctx, req, PushName(req.Remote), "")
	if err != nil {
		t.Fatalf("what the push adds: %v", err)
	}
	err = guard.pushRecords(ctx, req, read, func(record Record) error {
		if commit, ok := strings.CutSuffix(record.Label, " author"); ok {
			commits = append(commits, strings.TrimPrefix(commit, "commit "))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("the push's records: %v", err)
	}
	return commits
}

func TestPushListsNoRefOfTheClone(t *testing.T) {
	t.Parallel()
	git := realGit(t)
	home, root := t.TempDir(), t.TempDir()
	repo, destination := filepath.Join(root, "repo"), filepath.Join(root, "destination.git")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	fixture.Run(root, fixturegit.InitBare(destination, "main")...)
	write := func(t *testing.T, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, message string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	const another = "https://github.com/invented-org/another-repo.git"
	write(t, "README.md", "one\n")
	first := commit(t, "the first main commit")
	write(t, "README.md", "one\ntwo\n")
	mainTip := commit(t, "a later main commit")
	fixture.Run(repo, "git", "checkout", "--quiet", "-b", "work")
	write(t, "work.md", "a line the destination holds\n")
	dest := commit(t, "the commit the destination holds at work")
	fixture.Run(repo, "git", "push", "--quiet", destination, "main", "work")
	fixture.Run(repo, "git", "remote", "add", "origin", destination)
	fixture.Run(repo, "git", "remote", "add", "other", another)
	fixture.Run(repo, "git", "update-ref", "refs/remotes/origin/main", mainTip)
	fixture.Run(repo, "git", "update-ref", "refs/remotes/origin/old", first)
	fixture.Run(repo, "git", "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	write(t, "side.md", "a line of another repository\n")
	side := commit(t, "a commit of another repository")
	fixture.Run(repo, "git", "update-ref", "refs/remotes/other/side", side)
	write(t, "own.md", "a line of the push's own\n")
	own := commit(t, "the push's own commit")
	tips := []string{mainTip, dest}
	destinationRefs := []string{"HEAD", "refs/heads/main", "refs/heads/work"}
	var keep strings.Builder
	commits := []string{first, mainTip, dest, side, own}
	for i := range 500 {
		keep.WriteString("create refs/jj/keep/" + strconv.Itoa(i) + " " + commits[i%len(commits)] + "\n")
	}
	update := exec.Command("git", "update-ref", "--stdin")
	update.Dir, update.Env, update.Stdin = repo, fixture.Env, strings.NewReader(keep.String())
	if out, err := update.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref --stdin of the keep refs: %v\n%s", err, out)
	}
	if loose, err := os.ReadDir(filepath.Join(repo, ".git", "refs", "jj", "keep")); err != nil || len(loose) != 500 {
		t.Fatalf("refs/jj/keep holds %d loose refs (%v), want 500", len(loose), err)
	}

	subcommands := map[string]bool{}
	for _, tc := range []struct {
		name      string
		remote    string
		remoteSHA string
	}{
		{name: "origin by name, at a ref the destination has", remote: "origin", remoteSHA: dest},
		{name: "origin by name, a ref the push creates", remote: "origin", remoteSHA: noSHA},
		{name: "the destination's URL, as git hands it for a push to a URL", remote: destination, remoteSHA: noSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, logs := t.TempDir(), t.TempDir()
			calls, trace := filepath.Join(logs, "calls"), filepath.Join(logs, "refs.trace")
			recordingGit(t, bin, git, calls)
			guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "GIT_TRACE_REFS="+trace)})
			read := readCommits(t, guard, PushRequest{
				Dir:     repo,
				Remote:  tc.remote,
				URL:     destination,
				Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: own, RemoteRef: "refs/heads/work", RemoteSHA: tc.remoteSHA}},
			})

			walk := []string{"git", "rev-list", "--reverse", "--parents", own, "--not"}
			held := map[string]bool{}
			if tc.remoteSHA != noSHA {
				walk = append(walk, tc.remoteSHA)
				held[tc.remoteSHA] = true
			}
			tracked := append(slices.Clip(walk), "--remotes")
			walk = append(walk, tips...)
			for _, tip := range tips {
				held[tip] = true
			}
			want := walked(t, fixture.Out(repo, walk...))
			if !slices.Equal(read, want) {
				t.Errorf("the push reads %q, want %q, which `%s` answers", read, want, strings.Join(walk, " "))
			}
			if every := walked(t, fixture.Out(repo, tracked...)); slices.Equal(every, want) {
				t.Fatalf("a read of the clone's remote-tracking refs answers %q too: the fixture does not tell the destination's tips from the clone's refs", every)
			}

			listings, packReads, inventories, walks := 0, 0, 0, 0
			for _, call := range gitCalls(t, calls) {
				if len(call.args) <= len(gitPins) || !slices.Equal(call.args[:len(gitPins)], gitPins) {
					t.Errorf("git %q ran without the guard's pins in front of its subcommand", call.args)
					continue
				}
				sub, args := subcommandOf(call.args[len(gitPins):])
				subcommands[sub] = true
				if arg := listsRefs(args); arg != "" {
					t.Errorf("git %s holds %q, which lists refs of the repository it runs in: %q", sub, arg, args)
				}
				switch sub {
				case "ls-remote":
					listings++
					if !slices.Contains(args, destination) {
						t.Errorf("git ls-remote %q does not name the destination %s", args, destination)
					}
				case "rev-parse":
					if slices.Contains(args, "objects") {
						packReads++
					}
				case "cat-file":
					if slices.Contains(args, "--batch-all-objects") {
						inventories++
						if !slices.Equal(args, []string{"--batch-all-objects", "--unordered", "--batch-check=%(objectname)"}) {
							t.Errorf("git cat-file %q, want only the object IDs for the availability census", args)
						}
					}
				case "rev-list":
					walks++
					if !slices.Contains(args, "--stdin") {
						t.Errorf("git rev-list %q holds no --stdin: the commits the destination holds are not read on its standard input", args)
					}
					given, pushed := map[string]bool{}, 0
					for line := range strings.Lines(call.stdin) {
						id, excluded := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "^")
						if len(id) != len(own) || strings.Trim(id, "0123456789abcdef") != "" {
							t.Errorf("git rev-list read the line %q on its standard input, want a full commit id, after ^ for a commit the destination holds", line)
							continue
						}
						if !excluded {
							if id != own {
								t.Errorf("git rev-list read %s on its standard input as a commit to walk, want only the pushed tip %s", id, own)
							}
							pushed++
							continue
						}
						given[id] = true
					}
					if pushed != 1 {
						t.Errorf("git rev-list read the pushed tip %d times on its standard input, want once", pushed)
					}
					if got, want := slices.Sorted(maps.Keys(given)), slices.Sorted(maps.Keys(held)); !slices.Equal(got, want) {
						t.Errorf("git rev-list read %q after ^ on its standard input, want the destination's tips and its commit at the ref where the clone holds it, %q", got, want)
					}
				}
			}
			if listings != 1 {
				t.Errorf("the guard ran %d ls-remote, want one read of the destination for the push", listings)
			}
			if packReads != 1 || inventories != 0 {
				t.Errorf("a small clone ran %d pack path probes and %d inventories, want one pack path probe and direct verification", packReads, inventories)
			}
			if walks != 1 {
				t.Errorf("the guard ran %d rev-list, want one for the push's one update", walks)
			}

			reached := refsReached(t, trace)
			for _, ref := range reached {
				if !slices.Contains(destinationRefs, ref) {
					t.Errorf("a git's ref iteration reached %s, which the destination does not hold", ref)
				}
			}
			if !slices.Contains(reached, "refs/heads/work") {
				t.Error("the ref trace did not reach the destination's refs/heads/work")
			}
		})
	}
	want := []string{"cat-file", "diff-tree", "ls-remote", "rev-list", "rev-parse", "show"}
	if got := slices.Sorted(maps.Keys(subcommands)); !slices.Equal(got, want) {
		t.Errorf("the guard ran git %q, want %q: read what a new git reads of the repository's refs before it joins the list", got, want)
	}
}

func subcommandOf(args []string) (string, []string) {
	for len(args) >= 2 && args[0] == "-c" {
		args = args[2:]
	}
	if len(args) == 0 {
		return "", nil
	}
	return args[0], args[1:]
}

func walked(t *testing.T, out string) []string {
	t.Helper()
	commits := []string{}
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			t.Fatalf("git rev-list printed an empty line in %q", out)
		}
		commits = append(commits, short(fields[0]))
	}
	return commits
}

func listsRefs(args []string) string {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if strings.Contains(arg, "refs/jj") || slices.Contains([]string{"--remotes", "--all", "--branches", "--glob"}, name) {
			return arg
		}
	}
	return ""
}

type gitCall struct {
	args  []string
	stdin string
}

func onePackObjectDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pack := filepath.Join(dir, "pack")
	if err := os.Mkdir(pack, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pack, "pack-test.idx"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func recordingGit(t *testing.T, dir, real, log string, objectDir ...string) {
	t.Helper()
	run := shQuote(real) + ` "$@"`
	if len(objectDir) == 1 {
		run = `{ case " $* " in *" --git-path objects "*) printf '%s\n' ` + shQuote(objectDir[0]) + ` ;; *) ` + run + ` ;; esac; }`
	}
	writeProgram(t, dir, "git", "in="+shQuote(log+".")+`$$
tee -- "$in" | `+run+`
status=$?
{ printf '%s\0' "$#" "$@" && printf '%s\0' "$(wc -c <"$in")" && cat "$in"; } >"$in.record" || exit 125
cat "$in.record" >>`+shQuote(log)+` && rm -f -- "$in" "$in.record" || exit 125
exit "$status"
`)
}

func gitCalls(t *testing.T, log string) []gitCall {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the recording git's log: %v", err)
	}
	field := func() string {
		t.Helper()
		end := bytes.IndexByte(data, 0)
		if end < 0 {
			t.Fatalf("the recording git's log ends inside a record: %q", data)
		}
		value := string(data[:end])
		data = data[end+1:]
		return value
	}
	var calls []gitCall
	for len(data) > 0 {
		count, err := strconv.Atoi(field())
		if err != nil {
			t.Fatalf("the recording git's log holds no argument count: %v", err)
		}
		call := gitCall{args: make([]string, count)}
		for i := range call.args {
			call.args[i] = field()
		}
		size, err := strconv.Atoi(strings.TrimSpace(field()))
		if err != nil || size > len(data) {
			t.Fatalf("the recording git's log holds no input length for %q, or a longer one than is left (%d bytes): %v", call.args, len(data), err)
		}
		call.stdin, data = string(data[:size]), data[size:]
		calls = append(calls, call)
	}
	return calls
}

func refsReached(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the GIT_TRACE_REFS log: %v", err)
	}
	var reached []string
	for line := range strings.Lines(string(data)) {
		if _, rest, ok := strings.Cut(line, "iterator_advance: "); ok && !strings.HasPrefix(rest, "(") {
			ref, _, _ := strings.Cut(rest, " (")
			reached = append(reached, ref)
		}
	}
	return reached
}

func TestAPushPastAShallowBoundaryIsRefusedNamingTheFetch(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	remote, seed, clone := filepath.Join(root, "remote.git"), filepath.Join(root, "seed"), filepath.Join(root, "clone")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitBare(remote, "main")...)
	fixture.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	noAutoMaintenance(fixture, "git", remote, seed)
	write := func(t *testing.T, repo, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(t *testing.T, repo, message string, env ...string) string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		fixture.With(env...).Run(repo, "git", "commit", "--quiet", "-m", message)
		return fixture.Run(repo, "git", "rev-parse", "HEAD")
	}
	write(t, seed, "main.md", "1\n")
	commit(t, seed, "m1")
	write(t, seed, "main.md", "1\n2\n")
	commit(t, seed, "m2")
	write(t, seed, "main.md", "1\n2\n3\n")
	fork := commit(t, seed, "m3", "GIT_AUTHOR_EMAIL=builder@"+leakguardtest.RulesHost)
	fixture.Run(seed, "git", "checkout", "--quiet", "-b", "base")
	write(t, seed, "base.md", "a line of the base branch\n")
	b1 := commit(t, seed, "b1")
	fixture.Run(seed, "git", "checkout", "--quiet", "main")
	for i := 4; i <= 7; i++ {
		write(t, seed, "main.md", strings.Repeat("x\n", i))
		commit(t, seed, "m"+strconv.Itoa(i))
	}
	fixture.Run(seed, "git", "checkout", "--quiet", "base")
	fixture.Run(seed, "git", "merge", "--quiet", "--no-ff", "-m", "b2 merges main", "main")
	b2 := fixture.Run(seed, "git", "rev-parse", "HEAD")
	fixture.Run(seed, "git", "push", "--quiet", remote, "main")

	fixture.Run(root, "git", "clone", "--quiet", "--depth=2", "--branch=main", "file://"+remote, clone)
	noAutoMaintenance(fixture, "git", clone)
	fixture.Run(clone, "git", "fetch", "--quiet", "--depth=3", "file://"+seed, "base")
	if shallow := fixture.Run(clone, "git", "rev-parse", "--is-shallow-repository"); shallow != "true" {
		t.Fatalf("the clone's --is-shallow-repository is %q, want true", shallow)
	}
	fixture.Run(clone, "git", "checkout", "--quiet", "-b", "plain", "origin/main")
	write(t, clone, "plain.md", "a line of the plain branch\n")
	plain := commit(t, clone, "the plain branch's own commit")
	fixture.Run(clone, "git", "checkout", "--quiet", "-b", "work", "origin/main")
	fixture.Run(clone, "git", "merge", "--quiet", "--no-ff", "-m", "work merges base", "FETCH_HEAD")
	merge := fixture.Run(clone, "git", "rev-parse", "HEAD")
	write(t, clone, "work.md", "a line of the branch's own\n")
	own := commit(t, clone, "the branch's own commit")

	request := func(ref, head string) PushRequest {
		return PushRequest{
			Dir:     clone,
			Remote:  "origin",
			URL:     "file://" + remote,
			Updates: []Update{{LocalRef: ref, LocalSHA: head, RemoteRef: ref, RemoteSHA: noSHA}},
		}
	}
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	if read, want := readCommits(t, guard, request("refs/heads/plain", plain)), []string{short(plain)}; !slices.Equal(read, want) {
		t.Errorf("the plain branch's push reads %q, want only its own commit, %q", read, want)
	}
	if err := guard.Push(bound(t), request("refs/heads/plain", plain)); err != nil {
		t.Errorf("the plain branch's push from a shallow clone: %v", err)
	}

	git := shQuote(fixturegit.CompiledGit(t))
	tokenGuard := gitFirst(t, `case " $* " in
*" ls-remote "*) exec `+git+` ls-remote --heads --tags -- `+shQuote(remote)+` ;;
esac
exec `+git+` "$@"
`)
	userinfo := "x-access-token:invented-token"
	withToken := "https://" + userinfo + "@github.com/" + theRepo + ".git"
	fixture.Run(clone, "git", "remote", "add", "up\u2028stream", "file://"+remote)
	for _, tc := range []struct {
		name, remote, url, fetch string
		guard                    *Guard
	}{
		{name: "a push to origin", remote: "origin", url: "file://" + remote, fetch: "origin", guard: guard},
		{name: "a push to a remote whose name holds U+2028", remote: "up\u2028stream", url: "file://" + remote, fetch: "up\u2028stream", guard: guard},
		{name: "a push to a URL with a token in its userinfo", remote: withToken, url: withToken, fetch: "https://" + redact.URLWithCredentials + "/" + theRepo + ".git", guard: tokenGuard},
	} {
		req := request("refs/heads/work", own)
		req.Remote, req.URL = tc.remote, tc.url
		said := setupFailure(t, tc.guard.Push(bound(t), req)).Err.Error()
		if !strings.Contains(said, short(fork)) || !strings.Contains(said, "shallow") {
			t.Errorf("%s: the failure %q does not name shallow commit %s", tc.name, said, short(fork))
		}
		if want := "`git fetch --unshallow " + tc.fetch + "`"; !strings.Contains(said, want) {
			t.Errorf("%s: the failure %q does not say %q", tc.name, said, want)
		}
		if strings.Contains(said, userinfo) {
			t.Errorf("%s: the failure %q holds the URL's userinfo", tc.name, said)
		}
	}

	fixture.Run(clone, "git", "fetch", "--quiet", "--unshallow", "origin")
	read := readCommits(t, guard, request("refs/heads/work", own))
	want := []string{short(b1), short(b2), short(merge), short(own)}
	slices.Sort(read)
	slices.Sort(want)
	if !slices.Equal(read, want) {
		t.Errorf("after the unshallow, the push reads %q, want the base's commits, the merge and its own, %q", read, want)
	}
	if err := guard.Push(bound(t), request("refs/heads/work", own)); err != nil {
		t.Errorf("the push after the unshallow: %v", err)
	}
}

func noAutoMaintenance(fixture fixturegit.Runner, git string, repos ...string) {
	fixture.TB.Helper()
	for _, repo := range repos {
		fixture.Run(repo, git, "config", "gc.auto", "0")
		fixture.Run(repo, git, "config", "maintenance.auto", "false")
	}
}

func commitFiles(t *testing.T, fixture fixturegit.Runner, repo string, files map[string]string, message string) string {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixture.Run(repo, "git", "add", "-A")
	fixture.Run(repo, "git", "commit", "--quiet", "-m", message)
	return fixture.Run(repo, "git", "rev-parse", "HEAD")
}

func TestParseUpdates(t *testing.T) {
	t.Parallel()
	lines := "refs/heads/main abc refs/heads/main def\n\nrefs/heads/work 123 refs/heads/work " + noSHA + "\n"
	updates, err := ParseUpdates(strings.NewReader(lines))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []Update{
		{LocalRef: "refs/heads/main", LocalSHA: "abc", RemoteRef: "refs/heads/main", RemoteSHA: "def"},
		{LocalRef: "refs/heads/work", LocalSHA: "123", RemoteRef: "refs/heads/work", RemoteSHA: noSHA},
	}
	if !slices.Equal(updates, want) {
		t.Errorf("read %v, want %v", updates, want)
	}
	if updates[0].Line() != "refs/heads/main abc refs/heads/main def" {
		t.Errorf("the line is %q", updates[0].Line())
	}
	if _, err := ParseUpdates(strings.NewReader("refs/heads/main abc\n")); err == nil {
		t.Error("a line of three fields was read as a pre-push line")
	}
	const pushed = "526535010edcccc909451457b8b5e5791940c464"
	for _, tc := range []struct {
		name string
		line string
		want Update
	}{
		{
			name: "a local ref that holds U+2028",
			line: "refs/heads/a\u2028b " + pushed + " refs/heads/main " + noSHA,
			want: Update{LocalRef: "refs/heads/a\u2028b", LocalSHA: pushed, RemoteRef: "refs/heads/main", RemoteSHA: noSHA},
		},
		{
			name: "a remote ref that holds U+2028",
			line: "refs/heads/main " + pushed + " refs/heads/a\u2028b " + noSHA,
			want: Update{LocalRef: "refs/heads/main", LocalSHA: pushed, RemoteRef: "refs/heads/a\u2028b", RemoteSHA: noSHA},
		},
		{
			name: "a local name that starts with U+2028",
			line: "\u2028lead~0 " + pushed + " refs/heads/plain " + noSHA,
			want: Update{LocalRef: "\u2028lead~0", LocalSHA: pushed, RemoteRef: "refs/heads/plain", RemoteSHA: noSHA},
		},
		{
			name: "a local ref that holds U+00A0 and a remote ref that holds U+0085",
			line: "refs/heads/c\u00a0d " + pushed + " refs/heads/e\u0085f " + noSHA,
			want: Update{LocalRef: "refs/heads/c\u00a0d", LocalSHA: pushed, RemoteRef: "refs/heads/e\u0085f", RemoteSHA: noSHA},
		},
		{
			name: "a source expression that holds ASCII spaces",
			line: "HEAD^{/two words} b458caaea342c2f3cfe2e3e602540ef8e3576d6b refs/heads/spaced3 " + noSHA,
			want: Update{LocalRef: "HEAD^{/two words}", LocalSHA: "b458caaea342c2f3cfe2e3e602540ef8e3576d6b", RemoteRef: "refs/heads/spaced3", RemoteSHA: noSHA},
		},
		{
			name: "a source expression that holds two ASCII spaces together and a tab",
			line: "HEAD^{/two  words\there} " + pushed + " refs/heads/spaced " + noSHA,
			want: Update{LocalRef: "HEAD^{/two  words\there}", LocalSHA: pushed, RemoteRef: "refs/heads/spaced", RemoteSHA: noSHA},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			updates, err := ParseUpdates(strings.NewReader(tc.line + "\n"))
			if err != nil {
				t.Fatalf("parse %q: %v", tc.line, err)
			}
			if want := []Update{tc.want}; !slices.Equal(updates, want) {
				t.Errorf("read %q as %q, want %q", tc.line, updates, want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		line string
		want string
	}{
		{
			name: "a line of two fields",
			line: "refs/heads/main " + pushed,
			want: "a pre-push line holds 2 fields, not the four git writes",
		},
		{
			name: "a line of three fields",
			line: "refs/heads/main " + pushed + " refs/heads/main",
			want: "a pre-push line holds 3 fields, not the four git writes",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseUpdates(strings.NewReader(tc.line + "\n"))
			if err == nil || err.Error() != tc.want {
				t.Errorf("parse %q gave %v, want the refusal %q", tc.line, err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		line string
	}{
		{name: "an empty local field", line: " " + pushed + " refs/heads/main " + noSHA},
		{name: "an empty local object name", line: "refs/heads/main  " + pushed + " refs/heads/main"},
		{name: "an empty remote ref", line: "refs/heads/main " + pushed + "  " + noSHA},
		{name: "an empty remote object name after a trailing space", line: "refs/heads/main " + pushed + " refs/heads/main " + noSHA + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if updates, err := ParseUpdates(strings.NewReader(tc.line + "\n")); err == nil {
				t.Errorf("read %q as %q, want a refusal", tc.line, updates)
			}
		})
	}
}

func TestAFailedGitReadQuotesItsCappedStandardErrorAlone(t *testing.T) {
	t.Parallel()
	failingGit := func(t *testing.T, script string) *Guard {
		t.Helper()
		dir := t.TempDir()
		if err := testexec.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+script+"\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))})
	}
	const content = "+the pushed line"
	t.Run("a megabyte of the push's content on standard output", func(t *testing.T) {
		guard := failingGit(t, "yes '"+content+"' | head -c 1048576\necho 'fatal: bad object HEAD' >&2")
		_, err := guard.git(bound(t), t.TempDir(), "diff-tree", "HEAD")
		if want := "git diff-tree exited 1: fatal: bad object HEAD"; err == nil || err.Error() != want {
			t.Errorf("git = %.200v, want %q", err, want)
		}
	})
	t.Run("a standard error past the cap, its reason last", func(t *testing.T) {
		const reason = "fatal: unable to read tree"
		guard := failingGit(t, "yes 'warning: refname is ambiguous' | head -n 4000 >&2\necho '"+reason+"' >&2")
		_, err := guard.git(bound(t), t.TempDir(), "diff-tree", "HEAD")
		if err == nil {
			t.Fatal("git = nil, want its failure")
		}
		said := strings.TrimPrefix(err.Error(), "git diff-tree exited 1: ")
		count, kept, found := strings.Cut(said, " bytes left out) …")
		if !found || !strings.HasPrefix(count, "(") || len(kept) > gitErrorBytes || !strings.HasSuffix(kept, "\n"+reason) {
			t.Errorf("git quoted %d bytes, from %q to %q, want the count of the bytes left out and at most the last %d bytes of its standard error, its reason included",
				len(said), said[:min(len(said), 40)], said[max(0, len(said)-40):], gitErrorBytes)
		}
	})
	t.Run("a cut inside a character moves to the next one", func(t *testing.T) {
		said := gitSaid(strings.Repeat("é", gitErrorBytes) + "x")
		if want := "(4098 bytes left out) …" + strings.Repeat("é", gitErrorBytes/2-1) + "x"; said != want {
			t.Errorf("gitSaid = %d bytes ending %q, want %d bytes ending %q: whole characters after the count",
				len(said), said[max(0, len(said)-25):], len(want), want[len(want)-25:])
		}
	})
	t.Run("a run that starts no character keeps the whole cap", func(t *testing.T) {
		said := gitSaid(strings.Repeat("\x80", gitErrorBytes+10))
		if want := "(10 bytes left out) …" + strings.Repeat("\x80", gitErrorBytes); said != want {
			t.Errorf("gitSaid = %d bytes, want %d: the count of 10 and the last %d bytes", len(said), len(want), gitErrorBytes)
		}
	})
}
